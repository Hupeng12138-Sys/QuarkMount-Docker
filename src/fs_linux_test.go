package main

import (
	"context"
	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"net/http"
	"syscall"
	"testing"
	"time"
)

func TestLinuxNodes(t *testing.T) {
	count := 0
	d := mock(func(*http.Request) *http.Response {
		count++
		return reply(200, "{\"data\":{\"list\":[{\"fid\":\"id1\",\"file_name\":\"测试.txt\",\"size\":5,\"file\":true}]}}")
	})
	n := &Node{item: Entry{ID: "0"}, d: d, owner: fuse.Owner{Uid: 1000, Gid: 1001}}
	fs.NewNodeFS(n, &fs.Options{})
	ctx := context.Background()
	ent := &fuse.EntryOut{}
	child, err := n.Lookup(ctx, "测试.txt", ent)
	if err != 0 || ent.Uid != 1000 || ent.Mode != syscall.S_IFREG|0400 || ent.Size != 5 {
		t.Fatal(err, ent)
	}
	if _, err = n.Lookup(ctx, "missing", ent); err != syscall.ENOENT {
		t.Fatal("missing entry")
	}
	file := child.Operations().(*Node)
	if _, _, err = file.Open(ctx, syscall.O_WRONLY); err != syscall.EROFS {
		t.Fatal("write accepted")
	}
	if _, _, err = file.Open(ctx, syscall.O_RDONLY); err != 0 {
		t.Fatal("read rejected")
	}
	if count != 1 {
		t.Fatal("cache missed")
	}
	n.expires = time.Now().Add(-time.Second)
	n.shared = true
	_, err = n.Lookup(ctx, "测试.txt", ent)
	if count != 2 || err != 0 || ent.Mode != syscall.S_IFREG|0444 {
		t.Fatal("shared mode or refresh")
	}
}
