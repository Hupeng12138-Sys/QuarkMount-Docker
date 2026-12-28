package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMuxedAudioAndQualityCeiling(t *testing.T) {
	d := mock(func(*http.Request) *http.Response {
		return reply(200, `{"data":{"video_list":[{"resolution":"4k","video_info":{"url":"https://cdn.quark.cn/silent.mp4","width":3840,"height":2160},"normal_video_info":{"url":"https://cdn.quark.cn/with-audio.mp4","width":3840,"height":2160}},{"resolution":"super","video_info":{"url":"https://cdn.quark.cn/1080.m3u8","width":1920,"height":800}}]}}`)
	})
	link, e := d.playbackLink(t.Context(), "film", "auto")
	if e != nil || !strings.Contains(link.URL, "with-audio") || link.Quality != "4k" {
		t.Fatal(link, e)
	}
	link, e = d.playbackLink(t.Context(), "film", "super")
	if e != nil || !strings.Contains(link.URL, "1080") || !link.HLS {
		t.Fatal(link, e)
	}
	if _, e = d.playbackLink(t.Context(), "film", "high"); e == nil {
		t.Fatal("exceeded requested ceiling")
	}
}

func TestInvalidMuxedURLFallsBack(t *testing.T) {
	d := mock(func(*http.Request) *http.Response {
		return reply(200, `{"data":{"video_list":[{"resolution":"super","normal_video_info":{"url":"https://127.0.0.1/private"},"video_info":{"url":"https://cdn.quark.cn/good.mp4"}}]}}`)
	})
	link, e := d.playback(t.Context(), "film")
	if e != nil || link != "https://cdn.quark.cn/good.mp4" {
		t.Fatal(link, e)
	}
}

func TestMobileLiteralPlusPreserved(t *testing.T) {
	for _, value := range []string{"a+b%2Bc", "a%2Bb%2Bc"} {
		a, e := parseMobile(strings.Replace(mobileFixture, "fixture-kps", value, 1))
		if e != nil || a.Params.Get("kps") != "a+b+c" {
			t.Fatal(a, e)
		}
	}
}

func TestPlaybackErrorCodesAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		http, code int
		kind       string
	}{{200, 14018, "platform"}, {400, 14018, "platform"}, {200, 50051, "auth"}, {401, 31001, "auth"}, {429, 0, "busy"}} {
		d := mock(func(*http.Request) *http.Response {
			b, _ := json.Marshal(map[string]any{"status": 400, "code": tc.code, "message": "private https://secret.example/?kps=private"})
			return reply(tc.http, string(b))
		})
		_, e := d.playback(t.Context(), "film")
		p := describePlayback(e)
		if p.Kind != tc.kind || p.Code != tc.code || strings.Contains(e.Error(), "private") {
			t.Fatal(p, e)
		}
		l := fixture(t, d)
		v := l.project([]Entry{{ID: "film", Name: "a.mp4", File: true}})[0]
		w := httptest.NewRecorder()
		l.ServeHTTP(w, httptest.NewRequest("GET", strings.TrimSpace(v.Inline), nil))
		want := 502
		if tc.kind == "busy" {
			want = 429
		}
		if w.Code != want || w.Header().Get("X-QuarkMount-Error") != tc.kind || strings.Contains(w.Body.String(), "private") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestPlaybackRequestsShareAndFreshProbeBypassesCache(t *testing.T) {
	var count atomic.Int32
	d := mock(func(*http.Request) *http.Response {
		count.Add(1)
		time.Sleep(10 * time.Millisecond)
		return reply(200, `{"data":{"video_list":[{"video_info":{"url":"https://cdn.quark.cn/a.mp4"}}]}}`)
	})
	l := fixture(t, d)
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			link, e := l.getPlayback(t.Context(), "film", "auto", false)
			if e != nil || link.URL == "" {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatal("duplicate requests", count.Load())
	}
	if _, e := l.getPlayback(t.Context(), "film", "auto", true); e != nil {
		t.Fatal(e)
	}
	if count.Load() != 2 {
		t.Fatal("probe reused cached result")
	}
	l.play.mu.Lock()
	l.play.cache["film\x00auto"] = cachedPlayback{until: time.Now().Add(-time.Second)}
	l.play.mu.Unlock()
	if _, e := l.getPlayback(t.Context(), "film", "auto", false); e != nil || count.Load() != 3 {
		t.Fatal("expired URL reused", e)
	}
}

func TestPlaybackFailureIsNotCached(t *testing.T) {
	var calls atomic.Int32
	d := mock(func(*http.Request) *http.Response { calls.Add(1); return reply(401, "") })
	l := fixture(t, d)
	for i := 0; i < 2; i++ {
		if _, e := l.getPlayback(t.Context(), "film", "auto", false); !errors.Is(e, expired) {
			t.Fatal(e)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("failure cached")
	}
}

func TestPersistedPlaybackSurvivesListOutageAndRejectsOtherAccounts(t *testing.T) {
	p, c := webFixture(t)
	folder := t.TempDir()
	p.scan(t.Context(), folder)
	token := p.l.token("alpha")
	oldScope := p.l.scope()
	p.l.drive.cookie = "session=private; __puus=rotated"
	if p.l.scope() != oldScope {
		t.Fatal("cookie refresh changed binding")
	}
	d := mock(func(r *http.Request) *http.Response {
		if strings.HasSuffix(r.URL.Path, "/sort") {
			return reply(503, "")
		}
		return reply(200, `{"data":{"video_list":[{"video_info":{"url":"https://cdn.quark.cn/a.mp4"}}]}}`)
	})
	d.cookie = p.l.drive.cookie
	l := fixture(t, d)
	panel, e := newPanel(l, c, p.folder, p.mounted)
	if e != nil {
		t.Fatal(e)
	}
	l.panel = panel
	if e = l.restore(folder); e != nil {
		t.Fatal(e)
	}
	if len(panel.items) != 3 {
		t.Fatal("UI catalog not restored")
	}
	if _, _, e = l.sync(context.Background(), folder); e == nil {
		t.Fatal("expected list outage")
	}
	w := httptest.NewRecorder()
	l.ServeHTTP(w, httptest.NewRequest("GET", "/v/"+token, nil))
	if w.Code != 302 {
		t.Fatal("saved route lost", w.Code)
	}
	d2 := mock(func(*http.Request) *http.Response { t.Fatal("other account route reached upstream"); return nil })
	d2.cookie = "session=other"
	other := fixture(t, d2)
	if e = other.restore(folder); e != nil {
		t.Fatal(e)
	}
	w = httptest.NewRecorder()
	other.ServeHTTP(w, httptest.NewRequest("GET", "/v/"+token, nil))
	if w.Code != 404 {
		t.Fatal("cross-account restore")
	}
}

func TestTamperedPlaybackMapRejected(t *testing.T) {
	l := fixture(t, mock(nil))
	folder := t.TempDir()
	state := catalog{Files: map[string]string{}, Scope: l.scope(), Videos: map[string]string{"bad": "film"}}
	b, _ := json.Marshal(state)
	if e := os.WriteFile(folder+"/"+indexFile, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e := l.restore(folder); e == nil || len(l.videos) != 0 {
		t.Fatal("invalid token accepted")
	}
}

func TestRefreshedCookieSavedAndErrorResponseCannotReplaceIt(t *testing.T) {
	p, _ := webFixture(t)
	status := 200
	p.l.drive.client.Transport = transport(func(*http.Request) *http.Response {
		r := reply(status, `{"data":{"list":[]}}`)
		r.Header.Set("Set-Cookie", "__puus=renewed; Path=/")
		return r
	})
	if _, e := p.l.drive.list(t.Context(), "root", true); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(p.folder + "/account.cookie")
	if e != nil || !strings.Contains(string(b), "__puus=renewed") {
		t.Fatal("renewal not saved", e)
	}
	status = 401
	p.l.drive.cookie = "session=private; __puus=retained"
	_, _ = p.l.drive.list(t.Context(), "root", true)
	if !strings.Contains(p.l.drive.cookie, "retained") {
		t.Fatal("error response replaced credential")
	}
	if e := p.replaceAccountState("account.cookie", []byte("session=new-account")); e != nil {
		t.Fatal(e)
	}
	status = 200
	_, _ = p.l.drive.list(t.Context(), "root", true)
	b, e = os.ReadFile(p.folder + "/account.cookie")
	if e != nil || string(b) != "session=new-account" {
		t.Fatal("old session refresh overwrote new account", e)
	}
}

func TestCapabilitiesSeparateDirectoryAndPlayback(t *testing.T) {
	p, c := webFixture(t)
	p.scan(t.Context(), t.TempDir())
	p.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		if strings.HasSuffix(r.URL.Path, "/play/project") {
			return reply(200, `{"status":400,"code":14018,"message":"private"}`)
		}
		return reply(200, `{"data":{"list":[]}}`)
	})
	do := webClient(t, p)
	do("POST", adminPath+"capabilities", "{}", 401)
	do("GET", adminPath+"playback/logs", "", 401)
	do("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	var result capabilityReport
	b := do("POST", adminPath+"capabilities", "{}", 200)
	if e := json.Unmarshal([]byte(b), &result); e != nil {
		t.Fatal(e)
	}
	if result.Directory.State != "ok" || result.Playback.State != "error" || result.Playback.Code != 14018 {
		t.Fatal(result)
	}
	if b = do("GET", adminPath+"playback/logs", "", 200); !strings.Contains(b, `"Code":14018`) || strings.Contains(b, "private") || strings.Contains(b, p.l.token("alpha")) {
		t.Fatal("unsafe or missing log", b)
	}
	do("POST", adminPath+"playback/settings", `{"Quality":"high","HLSCompat":true}`, 204)
	if p.prefs.Quality != "high" || !p.prefs.HLSCompat {
		t.Fatal("policy not applied")
	}
	do("POST", adminPath+"playback/settings", `{"Quality":"invalid"}`, 400)
	do("POST", adminPath+"playback/check", `{"Token":"unknown"}`, 404)
}

func TestHLSAbsoluteSegmentsAndSafety(t *testing.T) {
	base := "https://cdn.quark.cn/path/master.m3u8?auth=private"
	body := []byte("\ufeff#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"keys/key.bin\"\n#EXT-X-MAP:URI=\"init.mp4\"\n../seg.ts?x=1\n")
	b, e := absolutePlaylist(body, base)
	if e != nil || !strings.Contains(string(b), `URI="https://cdn.quark.cn/path/keys/key.bin"`) || !strings.Contains(string(b), "https://cdn.quark.cn/seg.ts?x=1") {
		t.Fatal(string(b), e)
	}
	for _, line := range []string{"http://cdn.quark.cn/a.ts", "https://127.0.0.1/a.ts", "https://cdn.quark.cn.evil.example/a.ts", "file:///etc/passwd"} {
		if _, e = absolutePlaylist([]byte("#EXTM3U\n"+line), base); e == nil {
			t.Fatal("unsafe segment", line)
		}
	}
}

func TestHLSCompatibilityIsClientSpecificAndDoesNotSendCredentials(t *testing.T) {
	p, _ := webFixture(t)
	p.prefs.HLSCompat = true
	var fetches int
	p.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		if r.URL.Host == "cdn.quark.cn" {
			fetches++
			if r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
				t.Error("manifest leaked credentials")
			}
			return reply(200, "#EXTM3U\nsegment.ts\n")
		}
		return reply(200, `{"data":{"video_list":[{"video_info":{"url":"https://cdn.quark.cn/path/master.m3u8"}}]}}`)
	})
	v := p.l.project([]Entry{{ID: "film", Name: "a.mp4", File: true}})[0]
	for _, tc := range []struct {
		ua, method string
		status     int
	}{{"Infuse", "GET", 302}, {"Hills", "GET", 200}, {"Yamby", "HEAD", 200}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, strings.TrimSpace(v.Inline), nil)
		r.Header.Set("User-Agent", tc.ua)
		p.l.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Fatal(w.Code)
		}
		if tc.status == 200 && tc.method == "GET" && !strings.Contains(w.Body.String(), "https://cdn.quark.cn/path/segment.ts") {
			t.Fatal(w.Body.String())
		}
		if tc.method == "HEAD" && w.Body.Len() != 0 {
			t.Fatal("HEAD body")
		}
	}
	if fetches != 2 {
		t.Fatal(fetches)
	}
}
