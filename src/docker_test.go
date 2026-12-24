package main

import "testing"

func TestConfigFile(t *testing.T) {
	c, e := configFrom("\ufeffCookie: a=b; h=a$#\r\n", "", "1012", "owner")
	if e != nil || c.UID != 1012 || c.Shared || c.Cookie != "a=b; h=a$#" || c.Root != "0" {
		t.Fatal("config")
	}
	for _, uid := range []string{"-1", "", "0", "4294967295", "1.2", "abc"} {
		if _, e := configFrom("a=b", "", uid, "owner"); e == nil {
			t.Fatal(uid)
		}
	}
	if _, e := configFrom("a=b", "0", "1000", "any"); e == nil {
		t.Fatal("invalid access")
	}
}
func TestMountDetection(t *testing.T) {
	base := "22 1 0:1 /export /export rw shared:9 - ext4 /dev/vda rw\n"
	ours := "23 22 0:2 / /export/Quark ro shared:8 - fuse.quarkmount quarkmount-docker ro\n"
	other := "24 22 0:3 / /export/Quark rw - ext4 /dev/vdb rw\n"
	if ok, e := mounts(base); ok || e != nil {
		t.Fatal("empty target")
	}
	if ok, e := mounts(base + ours); !ok || e != nil {
		t.Fatal("our mount")
	}
	for _, s := range []string{ours, base + other, base + ours + other, base + ours + ours, "22 1 0:1 / /export rw master:4 - ext4 x rw\n"} {
		if _, e := mounts(s); e == nil {
			t.Fatal("unsafe mount accepted")
		}
	}
}
