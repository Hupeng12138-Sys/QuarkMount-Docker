package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, d *Drive) *Library {
	t.Helper()
	v, e := videoConfig("192.168.1.88", "9868", "60", "strm", []byte(strings.Repeat("s", 32)))
	if e != nil {
		t.Fatal(e)
	}
	return newLibrary(d, Config{Video: v, Root: "root"})
}
func TestStreamSettings(t *testing.T) {
	for _, args := range [][4]string{{"0.0.0.0", "9868", "60", "strm"}, {"8.8.8.8", "9868", "60", "strm"}, {"10.0.0.1", "9868", "0", "original"}, {"10.0.0.1", "65536", "60", "strm"}, {"10.0.0.1", "9868", "60", "bad"}} {
		if _, err := videoConfig(args[0], args[1], args[2], args[3], make([]byte, 32)); err == nil {
			t.Fatal("accepted invalid settings")
		}
	}
}
func TestProjection(t *testing.T) {
	l := fixture(t, nil)
	files := []Entry{{Name: "剧集.mkv", ID: "dir"}, {Name: "第1集.MP4", ID: "1", File: true}, {Name: "第1集.mkv", ID: "2", File: true}, {Name: "第1集.strm", ID: "3", File: true}, {Name: "第1集.ass", File: true}, {Name: "电影.abc", Category: 1, File: true, ID: "4"}}
	a := l.project(files)
	if a[0].Inline != "" || a[1].Name != "第1集 (2).strm" || a[2].Name != "第1集 (3).strm" || a[3].Inline != "" || a[4].Inline != "" || a[5].Name != "电影.strm" {
		t.Fatal("projection error")
	}
	if files[1].Name != "第1集.MP4" || a[2].Inline == a[1].Inline || a[1].Inline != fixture(t, nil).project(files)[1].Inline {
		t.Fatal("unstable")
	}
	b := make([]byte, 256)
	r := Reader{f: a[1]}
	n, e := r.read(t.Context(), b, 7)
	if e != nil || string(b[:n]) != a[1].Inline[7:] {
		t.Fatal(n, e)
	}
}
func TestPlaybackHTTP(t *testing.T) {
	calls := 0
	d := mock(func(r *http.Request) *http.Response {
		calls++
		b, _ := io.ReadAll(r.Body)
		if !strings.HasSuffix(r.URL.Path, "/file/v2/play/project") || r.Method != "POST" || !strings.Contains(string(b), "video1") || r.Header.Get("Cookie") != "session=private; __puus=old" {
			t.Error("wrong upstream")
		}
		return reply(200, fmt.Sprintf(`{"data":{"video_list":[{"resolution":"low","video_info":{"url":"https://cdn.example/low"}},{"resolution":"4k","video_info":{"success":false,"url":"https://cdn.example/failed"}},{"resolution":"super","video_info":{"url":"https://cdn.example/video?play=%d"}}]}}`, calls))
	})
	l := fixture(t, d)
	entry := l.project([]Entry{{ID: "video1", Name: "video.mp4", File: true}})[0]
	if strings.Contains(entry.Inline, "video1") || strings.Contains(entry.Inline, "private") || strings.Contains(entry.Inline, "cdn.") {
		t.Fatal("leaked metadata")
	}
	server := httptest.NewServer(l)
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = func(r *http.Request, v []*http.Request) error { return http.ErrUseLastResponse }
	addr := strings.Replace(strings.TrimSpace(entry.Inline), l.conf.Base, server.URL, 1)
	for _, method := range []string{"GET", "HEAD"} {
		req, _ := http.NewRequest(method, addr, nil)
		req.Header.Set("Range", "bytes=200-")
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 302 || resp.Header.Get("Location") != "https://cdn.example/video?play=1" || len(b) > 0 || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") || resp.Header.Get("Set-Cookie") != "" {
			t.Fatal("redirect or confidentiality failure")
		}
	}
	if calls != 1 {
		t.Fatal("HEAD and GET should share the short-lived URL without downloading media")
	}
}
func TestRejectUnsignedAndUnavailable(t *testing.T) {
	calls := 0
	d := mock(func(*http.Request) *http.Response { calls++; return reply(200, "{\"data\":{\"video_list\":[]}}") })
	l := fixture(t, d)
	e := l.project([]Entry{{ID: "hidden", Name: "video.mkv", File: true}})[0]
	addr := strings.TrimSpace(e.Inline)
	for _, tc := range []struct {
		method, url string
		code        int
	}{{"GET", "/v/hidden", 404}, {"POST", addr, 405}, {"GET", addr + "?url=anything", 404}, {"HEAD", "/health", 204}, {"GET", addr, 502}} {
		w := httptest.NewRecorder()
		l.ServeHTTP(w, httptest.NewRequest(tc.method, tc.url, nil))
		if w.Code != tc.code || w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), "private") {
			t.Fatal(w.Code)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	for _, u := range []string{"file:///etc/passwd", "http://cdn.example/foo", "https://user@cdn.example", "https://127.0.0.1/a", "https://cdn.example/x\r\nCookie: a"} {
		if playable(u) {
			t.Fatal(u)
		}
	}
}
func TestLocalSync(t *testing.T) {
	folder := t.TempDir()
	fail, empty := false, false
	d := mock(func(r *http.Request) *http.Response {
		var list []Entry
		if r.URL.Query().Get("pdir_fid") == "root" {
			list = []Entry{{ID: "dir", Name: "剧集"}, {ID: "doc", Name: "文本.txt", File: true}}
		} else if fail {
			return reply(401, "")
		} else {
			list = []Entry{{ID: "b", Name: "二.mp4", File: true}}
			if !empty {
				list = append(list, Entry{ID: "a", Name: "一.MKV", File: true})
			}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": list}})
		return reply(200, string(b))
	})
	l := fixture(t, d)
	sync := func() (int, int, error) { return l.sync(context.Background(), folder) }
	if n, w, e := sync(); n != 2 || w != 2 || e != nil {
		t.Fatal(n, w, e)
	}
	p := filepath.Join(folder, "剧集", "一.strm")
	data, e := os.ReadFile(p)
	if e != nil || string(data) != l.conf.Base+"/v/"+l.token("a")+"\n" {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(folder, "文本.txt")); !os.IsNotExist(e) {
		t.Fatal("copied non-video")
	}
	if _, w, e := sync(); w != 0 || e != nil {
		t.Fatal(w, e)
	}
	fail = true
	if _, _, e := sync(); e == nil {
		t.Fatal("failed scan returned success")
	}
	if _, e = os.Stat(p); e != nil {
		t.Fatal("deleted after error")
	}
	fail = false
	empty = true
	other := filepath.Join(folder, "剧集", "二.strm")
	if err := os.WriteFile(other, []byte("user"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, e := sync(); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(p); !os.IsNotExist(e) {
		t.Fatal("stale file")
	}
	b, err := os.ReadFile(other)
	if err != nil || string(b) != "user" {
		t.Fatal("edited file changed")
	}
	w := httptest.NewRecorder()
	l.ServeHTTP(w, httptest.NewRequest("GET", strings.TrimSpace(string(data)), nil))
	if w.Code != 404 {
		t.Fatal("removed link still active")
	}
}
