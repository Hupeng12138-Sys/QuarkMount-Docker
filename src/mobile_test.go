package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

const mobileFixture = "https://drive-m.quark.cn/1/clouddrive/file/sort?kps=fixture-kps&sign=fixture-sign&vcode=123&st=fixture-st&fr=android&ve=7.4.5.680&device_model=test&fid=old-file&pdir_fid=old-dir&_page=9&url=https%3A%2F%2Fevil.example"

func TestMobileURLValidation(t *testing.T) {
	a, e := parseMobile(mobileFixture)
	if e != nil || a.Params.Get("st") != "fixture-st" || a.Params.Get("fid") != "" || a.Params.Get("_page") != "" || a.Params.Get("url") != "" {
		t.Fatal("incorrect mobile parameters")
	}
	for _, bad := range []string{
		strings.Replace(mobileFixture, "https:", "http:", 1),
		strings.Replace(mobileFixture, "drive-m.quark.cn", "drive-m.quark.cn.evil.example", 1),
		strings.Replace(mobileFixture, "drive-m.quark.cn", "u:p@drive-m.quark.cn", 1),
		strings.Replace(mobileFixture, "fr=android", "fr=tv", 1),
		strings.Replace(mobileFixture, "/1/clouddrive/", "/account/", 1),
		strings.Replace(mobileFixture, "kps=fixture-kps", "kps=", 1),
		mobileFixture + "&sign=duplicate", mobileFixture + "&kps=%0D%0Aevil", mobileFixture + "#frag",
	} {
		if _, e := parseMobile(bad); e == nil {
			t.Fatal("invalid URL accepted")
		}
	}
}
func TestAndroidRequests(t *testing.T) {
	d := mock(func(r *http.Request) *http.Response {
		q := r.URL.Query()
		if r.URL.Host != "drive-m.quark.cn" || q.Get("fr") != "android" || q.Get("kps") != "fixture-kps" || q.Get("st") != "fixture-st" || q.Get("pdir_fid") != "new-dir" || q.Get("_page") != "1" {
			t.Error("incorrect Android request")
		}
		if r.Header.Get("Cookie") != "" || !strings.Contains(r.UserAgent(), "Android") {
			t.Error("incorrect Android headers")
		}
		return reply(200, `{"code":0,"data":{"list":[]}}`)
	})
	d.mobile, _ = parseMobile(mobileFixture)
	if _, e := d.list(t.Context(), "new-dir", true); e != nil {
		t.Fatal(e)
	}
}
func TestMobileWebImport(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	b, _ := json.Marshal(map[string]string{"URL": mobileFixture})
	do("POST", adminPath+"account/mobile", string(b), 401)
	do("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	do("POST", adminPath+"account/mobile", string(b), 204)
	a, e := loadMobile(p.folder)
	if e != nil || !a.valid() {
		t.Fatal("not persisted", e)
	}
	p.l.drive.mobile = a
	status := do("GET", adminPath+"status", "", 200)
	if !strings.Contains(status, `"Mobile":true`) || strings.Contains(status, "fixture-") {
		t.Fatal("unsafe mobile status")
	}
	// Rejected updates must preserve a working credential.
	old, _ := os.ReadFile(p.folder + "/" + mobileFile)
	p.l.drive.client.Transport = transport(func(*http.Request) *http.Response { return reply(401, "") })
	do("POST", adminPath+"account/mobile", string(b), 502)
	now, _ := os.ReadFile(p.folder + "/" + mobileFile)
	if string(now) != string(old) {
		t.Fatal("credential lost")
	}
	do("POST", adminPath+"account/mobile/clear", "{}", 204)
	if a, e = loadMobile(p.folder); e != nil || a != nil {
		t.Fatal("not removed")
	}
}
func TestMobileDoesNotFollowRedirect(t *testing.T) {
	d := newDrive("")
	d.mobile, _ = parseMobile(mobileFixture)
	count := 0
	d.client.Transport = transport(func(r *http.Request) *http.Response {
		count++
		res := reply(302, "")
		res.Header.Set("Location", "https://elsewhere.quark.cn/collect")
		return res
	})
	if _, e := d.list(t.Context(), "0", true); e == nil || count != 1 {
		t.Fatal("mobile credentials redirected")
	}
}
func TestMobilePlayback(t *testing.T) {
	d := mock(func(r *http.Request) *http.Response {
		if r.URL.Host != "drive-m.quark.cn" || r.URL.Path != "/1/clouddrive/file/v2/play/project" || r.Method != "POST" || r.URL.Query().Get("fr") != "android" {
			t.Error("wrong mobile playback endpoint")
		}
		return reply(200, `{"code":0,"data":{"video_list":[{"video_info":{"url":"https://cdn.example/video.m3u8","width":1920,"height":1080}}]}}`)
	})
	d.mobile, _ = parseMobile(mobileFixture)
	if link, e := d.playback(t.Context(), "movie"); e != nil || link != "https://cdn.example/video.m3u8" {
		t.Fatal("mobile playback failed", e)
	}
}
