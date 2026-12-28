package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const discoveryFixture = `{"total":40,"subject_collection_items":[{"id":"1001","type":"movie","title":"测试<script>电影</script>","year":2026,"rating":{"value":8.9},"cover":{"url":"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p1001.jpg"},"card_subtitle":"2026 / 中国大陆 / 剧情"},{"id":"1001","title":"重复"},{"id":1002,"type":"tv","title":"测试剧集","year":"2025","rating":null,"pic":{"normal":"https://evil.example/poster.jpg"}},{"id":"invalid<script>","title":"无效标识"},{"id":"1003","type":"person","title":"不是影片"}]}`

func TestDiscoveryNormalizesMetadataAndDoesNotInventMissingValues(t *testing.T) {
	var data struct {
		Subjects []doubanSubject `json:"subject_collection_items"`
	}
	if e := json.Unmarshal([]byte(discoveryFixture), &data); e != nil {
		t.Fatal(e)
	}
	items := normalizeSubjects(data.Subjects, "movie", 0)
	if len(items) != 2 || items[0].Rating != 8.9 || items[0].Year != "2026" || items[0].URL != "https://movie.douban.com/subject/1001/" || items[1].Poster != "" || items[1].Rating != 0 {
		t.Fatal(items)
	}
	filtered := normalizeSubjects(data.Subjects, "movie", 2025)
	if len(filtered) != 1 || filtered[0].ID != "tv_1002" {
		t.Fatal("year filtering failed", filtered)
	}
	var legacy []doubanSubject
	_ = json.Unmarshal([]byte(`[{"id":"1004","title":"旧榜单","rate":"9.1","cover":"https://img9.doubanio.com/view/photo/s_ratio_poster/public/p4.jpg"}]`), &legacy)
	items = normalizeSubjects(legacy, "movie", 0)
	if len(items) != 1 || items[0].Year != "" || items[0].Rating != 9.1 || items[0].Poster == "" {
		t.Fatal(items)
	}
	if len(normalizeSubjects(legacy, "movie", 2025)) != 0 {
		t.Fatal("unknown year was fabricated")
	}
}

func TestDiscoveryFetchesYearAndCategoryUsingFixedDoubanEndpoints(t *testing.T) {
	p, _ := webFixture(t)
	s := p.discoveryData()
	s.transport = transport(func(r *http.Request) *http.Response {
		if r.URL.Host != "m.douban.com" || r.URL.Path != "/rexxar/api/v2/tv/recommend" || r.URL.Query().Get("tags") != "2025,韩剧" || r.URL.Query().Get("start") != "18" || r.URL.Query().Get("count") != "18" {
			t.Error("wrong recommendation request", r.URL)
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.URL.Query().Get("kps") != "" {
			t.Error("credentials sent to metadata provider")
		}
		return reply(200, `{"items":[{"id":"123","type":"tv","title":"年度剧集","year":"2025"},{"id":"124","title":"其他年份","year":"2024"}]}`)
	})
	page, e := s.board(t.Context(), "tv_kr", 2025, 2, false)
	if e != nil || len(page.Items) != 1 || page.Year != 2025 || page.Page != 2 || page.Board != "韩剧" {
		t.Fatal(page, e)
	}
}

func TestDiscoveryCacheCoalescesRequestsAndFallsBackToStaleData(t *testing.T) {
	p, _ := webFixture(t)
	s := p.discoveryData()
	var calls atomic.Int32
	var fail atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.transport = transport(func(r *http.Request) *http.Response {
		n := calls.Add(1)
		if fail.Load() {
			return reply(503, "fixture-private-cookie session=private")
		}
		if n == 1 {
			close(started)
			<-release
		}
		return reply(200, discoveryFixture)
	})
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	results := make(chan discoveryPage, 6)
	errs := make(chan error, 6)
	for range 6 {
		go func() { d, e := s.board(t.Context(), "movie_hot", 0, 1, false); results <- d; errs <- e }()
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("fetch not started")
	}
	once.Do(func() { close(release) })
	for range 6 {
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
		d := <-results
		if len(d.Items) != 2 || !strings.HasPrefix(d.Items[0].Poster, adminPath+"discover/poster?id=") {
			t.Fatal(d)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate upstream requests", calls.Load())
	}
	cached, e := s.board(t.Context(), "movie_hot", 0, 1, true)
	if e != nil || !cached.Cached || calls.Load() != 1 {
		t.Fatal("refresh minimum interval ignored", e)
	}
	s.mu.Lock()
	old := s.pages["movie_hot:0:1"]
	old.At = time.Now().Add(-11 * time.Minute)
	s.pages["movie_hot:0:1"] = old
	s.mu.Unlock()
	fail.Store(true)
	stale, e := s.board(t.Context(), "movie_hot", 0, 1, false)
	if e != nil || !stale.Stale || !stale.Cached || stale.Updated != cached.Updated || strings.Contains(stale.Message, "fixture-private") {
		t.Fatal(stale, e)
	}
	if calls.Load() != 3 {
		t.Fatal("expected primary and legacy failures", calls.Load())
	}
}

func TestDiscoveryRequestCancellationDoesNotPoisonSharedCache(t *testing.T) {
	p, _ := webFixture(t)
	s := p.discoveryData()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	s.transport = transport(func(r *http.Request) *http.Response {
		calls.Add(1)
		close(started)
		<-release
		return reply(200, discoveryFixture)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, e := s.board(ctx, "movie_hot", 0, 1, false); done <- e }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request stuck")
	}
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("canceled request succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation stuck")
	}
	once.Do(func() { close(release) })
	data, e := s.board(t.Context(), "movie_hot", 0, 1, false)
	if e != nil || len(data.Items) != 2 || calls.Load() != 1 {
		t.Fatal("canceled request poisoned cache", e)
	}
}

func TestDiscoveryLegacyFallbackAndEmptyBoard(t *testing.T) {
	p, _ := webFixture(t)
	s := p.discoveryData()
	var calls atomic.Int32
	s.transport = transport(func(r *http.Request) *http.Response {
		calls.Add(1)
		if r.URL.Host == "m.douban.com" {
			return reply(403, "private-upstream-details")
		}
		if r.URL.Path != "/j/search_subjects" || r.URL.Query().Get("type") != "movie" {
			t.Error("unexpected fallback", r.URL)
		}
		return reply(200, `{"subjects":[{"id":"11","title":"备用电影","rate":"7.8"}]}`)
	})
	data, e := s.board(t.Context(), "movie_hot", 0, 1, false)
	if e != nil || len(data.Items) != 1 || !strings.Contains(data.Message, "备用") || data.Items[0].Year != "" {
		t.Fatal(data, e)
	}
	s.transport = transport(func(r *http.Request) *http.Response {
		calls.Add(1)
		return reply(200, `{"subject_collection_items":[],"total":0}`)
	})
	empty, e := s.board(t.Context(), "tv_hot", 0, 1, false)
	if e != nil || empty.Items == nil || len(empty.Items) != 0 || empty.More {
		t.Fatal(empty, e)
	}
	if calls.Load() != 3 {
		t.Fatal("empty board triggered unnecessary fallback")
	}
}

func TestDiscoveryAndNativePostersRequireCurrentAdminSession(t *testing.T) {
	p, c := webFixture(t)
	s := p.discoveryData()
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Yl6IO0AAAAASUVORK5CYII=")
	var calls atomic.Int32
	s.transport = transport(func(r *http.Request) *http.Response {
		calls.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("account credential leak")
		}
		if r.URL.Host == "m.douban.com" {
			return reply(200, discoveryFixture)
		}
		if r.URL.Host != "img3.doubanio.com" {
			t.Error("unexpected image host", r.URL.Host)
		}
		return reply(200, string(png))
	})
	srv := httptest.NewServer(p)
	defer srv.Close()
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	do := func(path, body, site string, header bool, want int) []byte {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if header {
			r.Header.Set("X-QuarkMount", "1")
		}
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		res, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s got %d want %d: %s", path, res.StatusCode, want, string(b))
		}
		if path == "/" && !strings.Contains(res.Header.Get("Content-Security-Policy"), "img-src 'self' data:") {
			t.Fatal("posters blocked by CSP")
		}
		if want == 200 && strings.Contains(path, "discover/poster") {
			if res.Header.Get("Content-Type") != "image/png" || res.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(res.Header.Get("Cache-Control"), "private") {
				t.Fatal("unsafe image headers")
			}
		}
		return b
	}
	do("/", "", "", false, 200)
	do(adminPath+"discover/list", "", "", true, 401)
	do(adminPath+"discover/poster?id="+strings.Repeat("a", 64), "", "", false, 401)
	do(adminPath+"login", testLogin(c), "", true, 204)
	do(adminPath+"discover/list", "", "", false, 403)
	var page discoveryPage
	_ = json.Unmarshal(do(adminPath+"discover/list?board=movie_hot", "", "", true, 200), &page)
	poster := page.Items[0].Poster
	do(poster, "", "cross-site", false, 403)
	if string(do(poster, "", "same-origin", false, 200)) != string(png) {
		t.Fatal("wrong poster bytes")
	}
	do(poster, "", "same-origin", false, 200)
	do(adminPath+"discover/poster?url=http://127.0.0.1/", "", "", false, 400)
	do(adminPath+"discover/poster?id="+strings.Repeat("a", 64), "", "", false, 404)
	if calls.Load() != 2 {
		t.Fatal("unexpected image fetch or cache miss", calls.Load())
	}
}

func TestDiscoveryRejectsInvalidQueriesBeforeNetwork(t *testing.T) {
	p, c := webFixture(t)
	do := selectionClient(t, p, c)
	var calls atomic.Int32
	p.discoveryData().transport = transport(func(r *http.Request) *http.Response { calls.Add(1); return reply(200, discoveryFixture) })
	for _, q := range []string{"board=http://127.0.0.1/", "page=0", "page=101", "page=oops", "year=1899", "year=" + strconv.Itoa(time.Now().Year()+2)} {
		do("GET", adminPath+"discover/list?"+q, "", 400)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid query reached provider")
	}
}

func TestDiscoveryPosterWhitelistAndResponseValidation(t *testing.T) {
	for _, addr := range []string{"http://127.0.0.1/p.png", "file:///etc/passwd", "https://img3.doubanio.com.evil/view/photo/p.jpg", "https://img3.doubanio.com@evil/view/photo/p.jpg", "https://img3.doubanio.com:443/view/photo/p.jpg", "https://img3.doubanio.com/other/p.jpg", "https://img3.doubanio.com/view/photo/p.jpg?url=private", "https://img3.doubanio.com/view/photo/" + strings.Repeat("a", 2048)} {
		if safePoster(addr) != "" {
			t.Fatal("unsafe image URL accepted", addr)
		}
	}
	for _, kind := range []string{"redirect", "svg", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			p, _ := webFixture(t)
			s := p.discoveryData()
			id := strings.Repeat("b", 64)
			s.posters[id] = posterReference{URL: "https://img3.doubanio.com/view/photo/p.jpg", At: time.Now()}
			var calls atomic.Int32
			s.transport = transport(func(r *http.Request) *http.Response {
				calls.Add(1)
				if kind == "redirect" {
					res := reply(302, "")
					res.Header.Set("Location", "http://127.0.0.1/private")
					return res
				}
				if kind == "svg" {
					res := reply(200, `<svg onload="alert(1)"></svg>`)
					res.Header.Set("Content-Type", "image/png")
					return res
				}
				return reply(200, strings.Repeat("x", maxPosterBytes+1))
			})
			if _, e := s.poster(t.Context(), id); e == nil {
				t.Fatal("unsafe poster response accepted")
			}
			if calls.Load() != 1 {
				t.Fatal("image redirect followed")
			}
		})
	}
}

func TestDiscoveryPosterCacheIsBounded(t *testing.T) {
	p, _ := webFixture(t)
	s := p.discoveryData()
	payload := string(append([]byte{137, 80, 78, 71, 13, 10, 26, 10}, make([]byte, maxPosterBytes-8)...))
	s.transport = transport(func(r *http.Request) *http.Response { return reply(200, payload) })
	for i := range 17 {
		id := digest([]byte(strconv.Itoa(i)))
		s.mu.Lock()
		s.posters[id] = posterReference{URL: "https://img3.doubanio.com/view/photo/p" + strconv.Itoa(i) + ".png", At: time.Now()}
		s.mu.Unlock()
		if _, e := s.poster(t.Context(), id); e != nil {
			t.Fatal(e)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.imageBytes > posterCacheBudget || len(s.images) > 16 {
		t.Fatal("unbounded poster cache", s.imageBytes, len(s.images))
	}
}

func TestDiscoveryIsGlobalAndDoesNotRequireSelectedQuarkAccount(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	m.front.discoveryData().transport = transport(func(r *http.Request) *http.Response { return reply(200, discoveryFixture) })
	body := do("GET", adminPath+"discover/list?board=movie_hot", nil, "nonexistent-account", 200)
	if !strings.Contains(body, "movie_1001") || strings.Contains(body, "session=") {
		t.Fatal(body)
	}
}
