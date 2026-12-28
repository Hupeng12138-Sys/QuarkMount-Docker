package main

import (
	"sync"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

func TestSelectiveFUSEShowsOnlySelectedAncestorsAndRevokesCachedNodes(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	entry := m.get("default")
	calls := map[string]int{}
	mu := &sync.Mutex{}
	entry.lib.drive.client.Transport = directoryTransport(&calls, mu)
	do("POST", adminPath+"selection", map[string]any{"Root": "root", "Paths": [][]string{{"a", "season"}}}, "default", 200)
	mu.Lock()
	calls = map[string]int{}
	mu.Unlock()
	root := &multiRoot{manager: m, owner: fuse.Owner{Uid: 1000}}
	fs.NewNodeFS(root, &fs.Options{})
	ent := &fuse.EntryOut{}
	if _, errno := root.Lookup(t.Context(), "TV", ent); errno != syscall.ENOENT {
		t.Fatal("unselected directory exposed", errno)
	}
	if _, errno := root.Lookup(t.Context(), "root.strm", ent); errno != syscall.ENOENT {
		t.Fatal("unselected root video exposed", errno)
	}
	a, errno := root.Lookup(t.Context(), "Movies", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	ancestor := a.Operations().(*Node)
	if _, errno = ancestor.Lookup(t.Context(), "outside.strm", ent); errno != syscall.ENOENT {
		t.Fatal("file at ancestor level exposed")
	}
	season, errno := ancestor.Lookup(t.Context(), "Season", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	film, errno := season.Operations().(*Node).Lookup(t.Context(), "episode.strm", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	node := film.Operations().(*Node)
	handle, _, errno := node.Open(t.Context(), syscall.O_RDONLY)
	if errno != 0 {
		t.Fatal(errno)
	}
	mu.Lock()
	visited := len(calls)
	seasonCalls := calls["season"]
	mu.Unlock()
	if visited != 1 || seasonCalls != 1 {
		t.Fatal("FUSE listed unselected folders", calls)
	}
	do("POST", adminPath+"selection", map[string]any{"Root": "root", "Paths": [][]string{}}, "default", 200)
	if _, _, errno = node.Open(t.Context(), syscall.O_RDONLY); errno != syscall.ENOENT {
		t.Fatal("cached excluded inode still opens")
	}
	if _, e := handle.(*Reader).read(t.Context(), make([]byte, 128), 0); e == nil {
		t.Fatal("open handle still reads excluded data")
	}
	if _, errno = root.Lookup(t.Context(), "Movies", ent); errno != syscall.ENOENT {
		t.Fatal("cached ancestor still exposed")
	}
}
