package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResourceSettingsRequireLoginAndNeverReturnToken(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("GET", adminPath+"resources/settings", "", 401)
	do("POST", adminPath+"resources/search", `{"Keyword":"资料"}`, 401)
	do("POST", adminPath+"login", testLogin(c), 204)
	secret := "search-only-private-token"
	body := do("POST", adminPath+"resources/settings", `{"URL":"http://pansou:8888/api/search/","Token":"`+secret+`"}`, 200)
	if strings.Contains(body, secret) || !strings.Contains(body, `"HasToken":true`) {
		t.Fatal("token exposure or missing status", body)
	}
	if strings.Contains(do("GET", adminPath+"resources/settings", "", 200), secret) {
		t.Fatal("token read back")
	}
	s, e := p.readResourceSettings()
	if e != nil || s.URL != "http://pansou:8888" || s.Token != secret {
		t.Fatal("configuration not persisted", e)
	}
	do("POST", adminPath+"resources/settings", `{"URL":"http://pansou:8888"}`, 200)
	s, _ = p.readResourceSettings()
	if s.Token != secret {
		t.Fatal("same-service token was lost")
	}
	do("POST", adminPath+"resources/settings", `{"URL":"http://different:8888"}`, 200)
	s, _ = p.readResourceSettings()
	if s.Token != "" {
		t.Fatal("token was carried to a new service")
	}
	do("POST", adminPath+"resources/settings", `{"URL":""}`, 200)
	do("POST", adminPath+"resources/search", `{"Keyword":"资料"}`, 400)
}

func TestResourceInputValidationAndConfigurationRecovery(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("POST", adminPath+"login", testLogin(c), 204)
	for _, raw := range []string{"file:///etc/passwd", "ftp://pansou/", "https://u:p@pansou/", "http://pansou/?token=private", "http://pansou/#frag", "http://pansou/\n"} {
		b, _ := json.Marshal(map[string]string{"URL": raw})
		do("POST", adminPath+"resources/settings", string(b), 400)
	}
	do("POST", adminPath+"resources/settings", `{"URL":"http://pansou/","Token":"bad\nheader"}`, 400)
	if e := os.WriteFile(p.authFolder+"/"+resourceSettingsFile, []byte("invalid"), 0600); e != nil {
		t.Fatal(e)
	}
	do("GET", adminPath+"resources/settings", "", 500)
	do("POST", adminPath+"resources/settings", `{"URL":"http://pansou/"}`, 200)
	for _, body := range []string{`{}`, `{"Keyword":"  "}`, `{"Keyword":"x\ny"}`, `{"Keyword":"` + strings.Repeat("字", 101) + `"}`, `{"Keyword":"ok","URL":"http://other"}`} {
		do("POST", adminPath+"resources/search", body, 400)
	}
}

func TestPanSouSearchProtocolAndCredentialIsolation(t *testing.T) {
	var seen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(true)
		if r.Method != "GET" || r.URL.Path != "/prefix/api/search" || r.URL.Query().Get("kw") != "中文 & 资料" || r.URL.Query().Get("cloud_types") != "quark" || r.URL.Query().Get("res") != "merge" || r.URL.Query().Get("refresh") != "true" {
			t.Error("wrong search protocol", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer fixture-search-token" || r.Header.Get("Cookie") != "" {
			t.Error("incorrect credential handling")
		}
		io.WriteString(w, `{"code":0,"data":{"merged_by_type":{"quark":[{"url":"http://pan.quark.cn/s/Ab12?pwd=cd34","note":"示例资料","source":"plugin:demo"}]}}}`)
	}))
	defer srv.Close()
	items, truncated, e := fetchResources(t.Context(), resourceSettings{URL: srv.URL + "/prefix", Token: "fixture-search-token"}, "中文 & 资料", true, nil)
	if e != nil || truncated || !seen.Load() || len(items) != 1 || items[0].URL != "https://pan.quark.cn/s/Ab12" || items[0].Password != "cd34" {
		t.Fatal("search failed", items, e)
	}
}

func TestPanSouMergedAndLegacyResultNormalization(t *testing.T) {
	cases := []string{
		`{"merged_by_type":{"quark":[{"url":"https://pan.quark.cn/s/a","work_title":"资料","password":"1234"},{"url":"http://pan.quark.cn/s/a?other=1"},{"url":"https://pan.quark.cn.evil/s/b"},{"url":"javascript:alert(1)"},{"url":"https://pan.quark.cn@evil/s/c"},{"url":"https://pan.quark.cn/s/a/nested"},{"url":"https://pan.quark.cn/s/%2e%2e"}],"baidu":[{"url":"https://pan.baidu.com/s/x"}]}}`,
		`{"code":200,"data":{"results":[{"title":"资料","channel":"tg:demo","links":[{"url":"https://pan.quark.cn/s/a","password":"1234"},{"url":"https://pan.baidu.com/s/x"}]}]}}`,
	}
	for _, raw := range cases {
		items, truncated, e := decodeResources([]byte(raw), "fallback")
		if e != nil || truncated || len(items) != 1 || items[0].Title != "资料" || items[0].Password != "1234" {
			t.Fatal("normalization", items, e)
		}
	}
	items, _, e := decodeResources([]byte(`{"merged_by_type":{"quark":[]}}`), "空")
	if e != nil || items == nil || len(items) != 0 {
		t.Fatal("empty response", e)
	}
	for _, raw := range []string{`null`, `[]`, `<html>failure</html>`, `{"code":500,"message":"private-token"}`, `{"data":null}`, `{"error":"private-token"}`} {
		if _, _, e = decodeResources([]byte(raw), "x"); e == nil || strings.Contains(e.Error(), "private-token") {
			t.Fatal("bad payload accepted or leaked")
		}
	}
}

func TestPanSouFailuresAreBoundedAndRedacted(t *testing.T) {
	for _, status := range []int{401, 403, 500, 302} {
		tr := transport(func(r *http.Request) *http.Response { return reply(status, "fixture-private-token session=private") })
		_, _, e := fetchResources(t.Context(), resourceSettings{URL: "http://pansou", Token: "fixture-private-token"}, "x", false, tr)
		if e == nil || strings.Contains(e.Error(), "private-token") || strings.Contains(e.Error(), "session=") {
			t.Fatal("unsafe error", e)
		}
	}
	tr := transport(func(r *http.Request) *http.Response { return reply(200, strings.Repeat(" ", maxResourceResponse+1)) })
	if _, _, e := fetchResources(t.Context(), resourceSettings{URL: "http://pansou"}, "x", false, tr); e == nil {
		t.Fatal("oversized response accepted")
	}
	var redirectTargetCalled atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirectTargetCalled.Store(true) }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer origin.Close()
	if _, _, e := fetchResources(t.Context(), resourceSettings{URL: origin.URL, Token: "private"}, "x", false, nil); e == nil || redirectTargetCalled.Load() {
		t.Fatal("redirect followed")
	}
}

func TestResourceSearchIsSharedWithoutQuarkCredentials(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	p := m.get("default").panel
	p.resourceTransport = transport(func(r *http.Request) *http.Response {
		if r.Header.Get("Cookie") != "" {
			t.Error("Quark credential leak")
		}
		return reply(200, `{"data":{"merged_by_type":{"quark":[{"url":"https://pan.quark.cn/s/test","note":"资料"}]}}}`)
	})
	do("POST", adminPath+"resources/settings", map[string]string{"URL": "http://pansou:8888"}, "default", 200)
	got := do("POST", adminPath+"resources/search", map[string]string{"Keyword": "资料"}, "account-does-not-exist", 200)
	if !strings.Contains(got, "https://pan.quark.cn/s/test") {
		t.Fatal("global search routed to account", got)
	}
	before, _ := os.ReadFile(p.folder + "/" + settingsFile)
	do("POST", adminPath+"resources/settings", map[string]string{"URL": ""}, "default", 200)
	after, _ := os.ReadFile(p.folder + "/" + settingsFile)
	if string(before) != string(after) {
		t.Fatal("search settings changed directory selection")
	}
}

type canceledResourceTransport struct{ started chan struct{} }

func (tr canceledResourceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	close(tr.started)
	<-r.Context().Done()
	return nil, r.Context().Err()
}

func TestResourceSearchCancellationReleasesBusySlot(t *testing.T) {
	p, _ := webFixture(t)
	if e := os.WriteFile(p.authFolder+"/"+resourceSettingsFile, []byte(`{"URL":"http://pansou"}`), 0600); e != nil {
		t.Fatal(e)
	}
	started := make(chan struct{})
	p.resourceTransport = canceledResourceTransport{started}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"Keyword":"资料"}`)).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); p.searchResources(httptest.NewRecorder(), r) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request not started")
	}
	w := httptest.NewRecorder()
	p.searchResources(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"Keyword":"second"}`)))
	if w.Code != 429 {
		t.Fatal("concurrent search not limited", w.Code)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled request stuck")
	}
	p.resourceMu.Lock()
	busy := p.resourceBusy
	p.resourceMu.Unlock()
	if busy {
		t.Fatal("busy slot leaked")
	}
}

func TestPanSouResultsLimitAndTextBounds(t *testing.T) {
	links := make([]map[string]string, 501)
	for i := range links {
		links[i] = map[string]string{"url": "https://pan.quark.cn/s/id" + strconv.Itoa(i), "note": strings.Repeat("长", 600)}
	}
	b, _ := json.Marshal(map[string]any{"merged_by_type": map[string]any{"quark": links}})
	items, truncated, e := decodeResources(b, "x")
	if e != nil || !truncated || len(items) != 500 || len([]rune(items[0].Title)) != 500 {
		t.Fatal("limits not enforced", len(items), e)
	}
}

func TestResourceSearchExtendsOnlyItsResponseDeadline(t *testing.T) {
	p, _ := webFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		io.WriteString(w, `{"merged_by_type":{"quark":[]}}`)
	}))
	defer upstream.Close()
	b, _ := json.Marshal(resourceSettings{URL: upstream.URL})
	if e := os.WriteFile(p.authFolder+"/"+resourceSettingsFile, b, 0600); e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(p.searchResources))
	srv.Config.WriteTimeout = 20 * time.Millisecond
	srv.Start()
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 3 * time.Second
	res, e := client.Post(srv.URL, "application/json", strings.NewReader(`{"Keyword":"资料"}`))
	if e != nil {
		t.Fatal("normal server timeout cut off external search", e)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("search did not complete", res.StatusCode)
	}
}
