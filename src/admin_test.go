package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func webFixture(t *testing.T) (*panel, Config) {
	t.Helper()
	d := mock(func(r *http.Request) *http.Response {
		if strings.HasSuffix(r.URL.Path, "/play/project") {
			return reply(200, "{\"data\":{\"video_list\":[{\"video_info\":{\"url\":\"https://cdn.example/play\"}}]}}")
		}
		data, _ := json.Marshal(map[string]any{"data": map[string]any{"list": []Entry{
			{ID: "alpha", Name: "旅行.mov", File: true, Size: 700, Updated: 201},
			{ID: "beta", Name: "山野.mp4", File: true, Size: 900, Updated: 206},
			{ID: "gamma", Name: "脚本<script>.mkv", File: true, Size: 600, Updated: 198},
			{ID: "doc", Name: "notes.txt", File: true, Size: 900},
		}}})
		return reply(200, string(data))
	})
	l := fixture(t, d)
	folder := t.TempDir()
	fixtureAdmin(t, folder)
	c := Config{AuthFolder: folder}
	p, e := newPanel(l, c, folder, func() (bool, error) { return true, nil })
	if e != nil {
		t.Fatal(e)
	}
	l.panel = p
	p.prefs.Selection = entireSelection(l.root)
	if e := p.save(p.prefs); e != nil {
		t.Fatal(e)
	}
	return p, c
}
func webClient(t *testing.T, p *panel) func(string, string, string, int) string {
	t.Helper()
	srv := httptest.NewServer(p.l)
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar, _ = cookiejar.New(nil)
	return func(method, path, body string, want int) string {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("X-QuarkMount", "1")
		resp, e := client.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		s := string(b)
		if resp.StatusCode != want {
			t.Fatal(method, path, resp.StatusCode, want)
		}
		if strings.Contains(s, testAdminPassword) || strings.Contains(s, "session=private") {
			t.Fatal("sensitive data in response")
		}
		if path == "/" && (strings.Contains(s, "__NONCE__") || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") || !strings.Contains(s, "管理中心")) {
			t.Fatal("dashboard headers")
		}
		if path == adminPath+"login" && want == 204 {
			if len(resp.Cookies()) != 1 {
				t.Fatal("missing session")
			}
			x := resp.Cookies()[0]
			if !x.HttpOnly || x.SameSite != http.SameSiteStrictMode || x.Path != adminPath {
				t.Fatal("cookie policy")
			}
		}
		return s
	}
}
func TestWebAuth(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("GET", "/", "", 200)
	do("GET", "/health", "", 204)
	for _, path := range []string{"status", "videos", "settings", "scan", "check"} {
		do("GET", adminPath+path, "", 401)
	}
	do("POST", adminPath+"login", `{"Username":"admin","Password":"wrong"}`, 401)
	do("POST", adminPath+"login", testLogin(c), 204)
	do("GET", adminPath+"status", "", 200)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", adminPath+"scan", strings.NewReader("{}"))
	p.l.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	do("POST", adminPath+"logout", "{}", 204)
	do("GET", adminPath+"status", "", 401)
}
func TestWebSettingsPersistence(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("POST", adminPath+"login", testLogin(c), 204)
	do("POST", adminPath+"settings", "{\"Minutes\":0}", 400)
	do("POST", adminPath+"settings", "{\"Minutes\":10,\"Cookie\":\"x\"}", 400)
	do("POST", adminPath+"settings", "{\"Minutes\":30,\"Automatic\":false,\"Original\":true}", 204)
	if !p.l.original() {
		t.Fatal("mode not applied")
	}
	again, e := newPanel(p.l, c, p.folder, p.mounted)
	if e != nil || again.prefs.Minutes != 30 || again.prefs.Automatic || !again.prefs.Original {
		t.Fatal("settings not retained", e)
	}
}
func TestWebScanAndPlayback(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	dir := t.TempDir()
	do("POST", adminPath+"login", testLogin(c), 204)
	do("POST", adminPath+"check", "{}", 204)
	do("POST", adminPath+"scan", "{}", 204)
	do("POST", adminPath+"scan", "{}", 409)
	select {
	case <-p.trigger:
	case <-time.After(time.Second):
		t.Fatal("no scan")
	}
	p.scan(t.Context(), dir)
	if _, e := os.Stat(filepath.Join(dir, "旅行.strm")); e != nil {
		t.Fatal(e)
	}
	var data struct {
		Total int
		Items []mediaItem
	}
	s := do("GET", adminPath+"videos?q="+url.QueryEscape("山野")+"&page=1&size=1", "", 200)
	if json.Unmarshal([]byte(s), &data) != nil || data.Total != 1 || data.Items[0].Size != 900 || data.Items[0].Name != "山野.mp4" {
		t.Fatal("search")
	}
	x := do("GET", adminPath+"videos?page=2&size=1", "", 200)
	if !strings.Contains(x, "旅行.mov") || strings.Contains(x, "山野.mp4") {
		t.Fatal("paging")
	}
	do("POST", adminPath+"logout", "{}", 204)
	do("GET", "/v/"+data.Items[0].Token, "", 302)
}
func TestWebScheduler(t *testing.T) {
	p, _ := webFixture(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.schedule(ctx, dir) }()
	defer func() { cancel(); <-done }()
	wait := func(n int, auto bool) {
		t.Helper()
		for i := 0; i < 500; i++ {
			p.mu.RLock()
			ok := len(p.runs) == n && !p.running && (p.next > 0) == auto
			p.mu.RUnlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("scheduler stalled")
	}
	wait(1, true)
	if err := p.save(preferences{Minutes: 15}); err != nil {
		t.Fatal(err)
	}
	wait(1, false)
	p.trigger <- struct{}{}
	wait(2, false)
}
func TestWebConnectionError(t *testing.T) {
	p, c := webFixture(t)
	p.l.drive = mock(func(*http.Request) *http.Response { return reply(401, "credential rejected") })
	p.scan(t.Context(), t.TempDir())
	do := webClient(t, p)
	do("POST", adminPath+"login", testLogin(c), 204)
	if !strings.Contains(do("GET", adminPath+"status", "", 200), "夸克拒绝访问") {
		t.Fatal("error not displayed")
	}
	do("POST", adminPath+"check", "{}", 502)
}
