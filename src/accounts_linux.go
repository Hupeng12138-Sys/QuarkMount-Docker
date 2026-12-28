package main

import (
	"context"
	"sync"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// One read-only FUSE filesystem exposes independent account roots. The legacy
// primary root remains available alongside the virtual account namespace.
type multiRoot struct {
	fs.Inode
	manager       *accountManager
	owner         fuse.Owner
	shared        bool
	mu            sync.Mutex
	legacyRuntime *accountRuntime
	legacy        *Node
}

func directoryAttrs(owner fuse.Owner, shared bool, out *fuse.Attr) {
	out.Owner = owner
	out.Nlink = 2
	out.Mode = syscall.S_IFDIR | 0500
	if shared {
		out.Mode |= 0055
	}
}
func (n *multiRoot) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	directoryAttrs(n.owner, n.shared, &out.Attr)
	return 0
}
func (n *multiRoot) Statfs(_ context.Context, out *fuse.StatfsOut) syscall.Errno {
	out.Bsize, out.Frsize, out.NameLen = 4096, 4096, 255
	return 0
}
func (n *multiRoot) listing(ctx context.Context) ([]Entry, *accountRuntime, syscall.Errno) {
	e := n.manager.get("default")
	if e == nil || !e.meta.Enabled || e.lib == nil {
		return nil, nil, 0
	}
	n.mu.Lock()
	if n.legacyRuntime != e {
		n.legacyRuntime = e
		n.legacy = &Node{item: Entry{ID: e.cfg.Root}, d: e.lib.drive, owner: n.owner, shared: n.shared}
	}
	legacy := n.legacy
	n.mu.Unlock()
	entries, _, errno := legacy.listing(ctx)
	if errno != 0 {
		return nil, e, errno
	}
	return legacyNames(entries), e, 0
}
func legacyNames(entries []Entry) []Entry {
	out := append([]Entry(nil), entries...)
	used := map[string]bool{accountNamespace: true}
	for _, e := range entries {
		used[e.Name] = true
	}
	for i, e := range out {
		if e.Name != accountNamespace {
			continue
		}
		name := accountNamespace + "（网盘）"
		for used[name] {
			name += "_"
		}
		out[i].Name = name
		used[name] = true
	}
	return out
}
func (n *multiRoot) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if name == accountNamespace {
		child := &accountDirectory{manager: n.manager, owner: n.owner, shared: n.shared}
		directoryAttrs(n.owner, n.shared, &out.Attr)
		return n.NewInode(ctx, child, fs.StableAttr{Mode: syscall.S_IFDIR}), 0
	}
	entries, current, errno := n.listing(ctx)
	if errno != 0 {
		return nil, errno
	}
	for _, e := range entries {
		if e.Name != name {
			continue
		}
		if current == nil || current.lib == nil {
			return nil, syscall.ENOENT
		}
		child := &Node{item: e, d: current.lib.drive, owner: n.owner, shared: n.shared}
		if !e.File {
			child.trail = []string{e.ID}
		}
		child.attrs(&out.Attr)
		return n.NewInode(ctx, child, fs.StableAttr{Mode: out.Mode & syscall.S_IFMT}), 0
	}
	return nil, syscall.ENOENT
}
func (n *multiRoot) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	entries, _, _ := n.listing(ctx) // An unavailable primary account must not hide other accounts.
	out := []fuse.DirEntry{{Name: accountNamespace, Mode: syscall.S_IFDIR}}
	for _, e := range entries {
		mode := uint32(syscall.S_IFDIR)
		if e.File {
			mode = syscall.S_IFREG
		}
		out = append(out, fuse.DirEntry{Name: e.Name, Mode: mode})
	}
	return fs.NewListDirStream(out), 0
}

type accountDirectory struct {
	fs.Inode
	manager *accountManager
	owner   fuse.Owner
	shared  bool
}

func (n *accountDirectory) Getattr(_ context.Context, _ fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	directoryAttrs(n.owner, n.shared, &out.Attr)
	return 0
}
func (n *accountDirectory) Readdir(_ context.Context) (fs.DirStream, syscall.Errno) {
	var out []fuse.DirEntry
	for _, e := range n.manager.mountedAccounts() {
		out = append(out, fuse.DirEntry{Name: e.meta.Mount, Mode: syscall.S_IFDIR})
	}
	return fs.NewListDirStream(out), 0
}
func (n *accountDirectory) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	for _, e := range n.manager.mountedAccounts() {
		if e.meta.Mount != name {
			continue
		}
		child := &Node{item: Entry{ID: e.cfg.Root}, d: e.lib.drive, owner: n.owner, shared: n.shared}
		child.attrs(&out.Attr)
		return n.NewInode(ctx, child, fs.StableAttr{Mode: syscall.S_IFDIR}), 0
	}
	return nil, syscall.ENOENT
}
