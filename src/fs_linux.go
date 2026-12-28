package main

import (
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

type Node struct {
	fs.Inode
	item            Entry
	d               *Drive
	owner           fuse.Owner
	shared          bool
	mu              sync.Mutex
	expires         time.Time
	children        []Entry
	index           map[string]int
	trail           []string
	cachedSelection *directorySelection
}

func (n *Node) scopeAllowed() bool {
	if n.d == nil || n.d.video == nil {
		return true
	}
	s := n.d.video.selection()
	if n.item.File {
		return s.inside(n.trail)
	}
	return len(n.trail) == 0 || s.visible(n.trail)
}

func (n *Node) attrs(out *fuse.Attr) {
	out.Owner = n.owner
	out.Nlink = 1
	if n.item.File {
		out.Mode = syscall.S_IFREG | 0400
		out.Size = uint64(n.item.Size)
		out.Blocks = (out.Size + 511) / 512
		if n.shared {
			out.Mode |= 0044
		}
	} else {
		out.Mode = syscall.S_IFDIR | 0500
		out.Nlink = 2
		if n.shared {
			out.Mode |= 0055
		}
	}
	if n.item.Updated > 0 {
		tm := time.UnixMilli(n.item.Updated)
		out.SetTimes(&tm, &tm, &tm)
	}
}
func (n *Node) Statfs(_ context.Context, out *fuse.StatfsOut) syscall.Errno {
	// A read-only projection has no allocatable blocks.
	out.Bsize, out.Frsize, out.NameLen = 4096, 4096, 255
	return 0
}
func (n *Node) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if !n.scopeAllowed() {
		return syscall.ENOENT
	}
	if n.d != nil && n.d.allowed != nil && !n.d.allowed() {
		return syscall.ENOENT
	}
	n.attrs(&out.Attr)
	return 0
}
func (n *Node) listing(ctx context.Context) ([]Entry, map[string]int, syscall.Errno) {
	if !n.scopeAllowed() {
		return nil, nil, syscall.ENOENT
	}
	if n.d != nil && n.d.allowed != nil && !n.d.allowed() {
		return nil, nil, syscall.ENOENT
	}
	if n.item.File {
		return nil, nil, syscall.ENOTDIR
	}
	var selection *directorySelection
	if n.d.video != nil {
		selection = n.d.video.selection()
		if !selection.inside(n.trail) {
			entries := selection.children(n.trail)
			idx := map[string]int{}
			for i, e := range entries {
				idx[e.Name] = i
			}
			return entries, idx, 0
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cachedSelection != selection {
		n.expires = time.Time{}
		n.cachedSelection = selection
	}
	if time.Now().After(n.expires) {
		entries, err := n.d.list(ctx, n.item.ID, false)
		if err != nil {
			return nil, nil, syscall.EIO
		}
		if n.d.video != nil && n.d.video.selection() != selection {
			return nil, nil, syscall.EAGAIN
		}
		if v := n.d.video; v != nil && !v.original() {
			entries = v.projectAt(entries, n.trail)
		}
		idx := make(map[string]int, len(entries))
		for i, e := range entries {
			idx[e.Name] = i
		}
		n.children = entries
		n.index = idx
		n.expires = time.Now().Add(45 * time.Second)
	}
	return n.children, n.index, 0
}
func (n *Node) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	items, index, errno := n.listing(ctx)
	if errno != 0 {
		return nil, errno
	}
	i, ok := index[name]
	if !ok {
		return nil, syscall.ENOENT
	}
	child := &Node{item: items[i], owner: n.owner, shared: n.shared, d: n.d}
	child.trail = append([]string(nil), n.trail...)
	if !items[i].File {
		child.trail = append(child.trail, items[i].ID)
	}
	child.attrs(&out.Attr)
	return n.NewInode(ctx, child, fs.StableAttr{Mode: out.Mode & syscall.S_IFMT}), 0
}
func (n *Node) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, _, errno := n.listing(ctx)
	if errno != 0 {
		return nil, errno
	}
	result := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		mode := uint32(syscall.S_IFDIR)
		if e.File {
			mode = syscall.S_IFREG
		}
		result = append(result, fuse.DirEntry{Name: e.Name, Mode: mode})
	}
	return fs.NewListDirStream(result), 0
}
func (n *Node) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	if !n.scopeAllowed() {
		return nil, 0, syscall.ENOENT
	}
	if n.d != nil && n.d.allowed != nil && !n.d.allowed() {
		return nil, 0, syscall.ENOENT
	}
	if flags&(syscall.O_ACCMODE|syscall.O_TRUNC|syscall.O_APPEND) != 0 {
		return nil, 0, syscall.EROFS
	}
	if !n.item.File {
		return nil, 0, syscall.EISDIR
	}
	return &Reader{d: n.d, f: n.item, scopeAllowed: n.scopeAllowed}, 0, 0
}
func (r *Reader) Read(ctx context.Context, dst []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	count, err := r.read(ctx, dst, off)
	if err != nil {
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dst[:count]), 0
}
func serve(c Config) error {
	manager, err := newAccountManager(c, "/state", "/library", "/libraries", mounted, newDrive)
	if err != nil {
		return err
	}
	defer manager.close()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	defer signal.Stop(signals)
	go func() {
		for range signals {
			manager.scanAll()
		}
	}()
	root := &multiRoot{manager: manager, owner: fuse.Owner{Uid: c.UID, Gid: c.GID}, shared: c.Shared}
	ttl := 5 * time.Second
	srv, err := fs.Mount("/dev/fd/3", root, &fs.Options{MountOptions: fuse.MountOptions{MaxWrite: 128 << 10, DisableXAttrs: true}, AttrTimeout: &ttl, EntryTimeout: &ttl})
	if err != nil {
		return err
	}
	stop, err := manager.start(":9868")
	if err != nil {
		return err
	}
	defer stop()
	ready()
	srv.Wait()
	return nil
}
