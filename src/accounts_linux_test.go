package main

import (
	"net/http"
	"strings"
	"syscall"
	"testing"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

func TestMultiAccountFUSENodesAndLegacyPaths(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "第二网盘")
	if e := m.get(a.ID).panel.replaceAccountState("account.cookie", []byte("session=second")); e != nil {
		t.Fatal(e)
	}
	if e := m.reload(a.ID); e != nil {
		t.Fatal(e)
	}
	root := &multiRoot{manager: m, owner: fuse.Owner{Uid: 1000, Gid: 1000}}
	fs.NewNodeFS(root, &fs.Options{})
	ent := &fuse.EntryOut{}
	legacy, errno := root.Lookup(t.Context(), "同名影片.strm", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	if !strings.Contains(legacy.Operations().(*Node).item.Inline, "/v/") {
		t.Fatal("legacy URL changed")
	}
	group, errno := root.Lookup(t.Context(), accountNamespace, ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	directory := group.Operations().(*accountDirectory)
	first, errno := directory.Lookup(t.Context(), "主账号", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	second, errno := directory.Lookup(t.Context(), "第二网盘", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	pn, sn := first.Operations().(*Node), second.Operations().(*Node)
	if pn.d == sn.d || pn.d.cookie == sn.d.cookie || sn.d.cookie != "session=second" {
		t.Fatal("FUSE credentials mixed")
	}
	film, errno := sn.Lookup(t.Context(), "同名影片.strm", ent)
	if errno != 0 {
		t.Fatal(errno)
	}
	if !strings.Contains(film.Operations().(*Node).item.Inline, "/a/"+a.ID+"/v/") {
		t.Fatal("secondary playback path wrong")
	}
	a.Enabled = false
	do("POST", adminPath+"accounts/save", a, "", 204)
	if _, _, errno = film.Operations().(*Node).Open(t.Context(), syscall.O_RDONLY); errno != syscall.ENOENT {
		t.Fatal("disabled cached inode still opens", errno)
	}
	if errno = pn.Getattr(t.Context(), nil, &fuse.AttrOut{}); errno != 0 {
		t.Fatal("primary affected", errno)
	}
	if _, errno = directory.Lookup(t.Context(), "第二网盘", ent); errno != syscall.ENOENT {
		t.Fatal("disabled mount remains")
	}
}

func TestUnavailablePrimaryStillExposesOtherAccountDirectory(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	createManagedAccount(t, do, "second", "second")
	m.get("default").lib.drive.client.Transport = transport(func(*http.Request) *http.Response { return reply(401, "") })
	root := &multiRoot{manager: m, owner: fuse.Owner{Uid: 1000}}
	fs.NewNodeFS(root, &fs.Options{})
	stream, errno := root.Readdir(t.Context())
	if errno != 0 || !stream.HasNext() {
		t.Fatal("account namespace hidden", errno)
	}
	entry, errno := stream.Next()
	if errno != 0 || entry.Name != accountNamespace {
		t.Fatal(entry, errno)
	}
	group, errno := root.Lookup(t.Context(), accountNamespace, &fuse.EntryOut{})
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = group.Operations().(*accountDirectory).Lookup(t.Context(), "second", &fuse.EntryOut{}); errno != 0 {
		t.Fatal(errno)
	}
	list := []Entry{{Name: accountNamespace}, {Name: accountNamespace + "（网盘）"}}
	projected := legacyNames(list)
	if projected[0].Name == accountNamespace || projected[0].Name == projected[1].Name || list[0].Name != accountNamespace {
		t.Fatal("namespace collision")
	}
}
