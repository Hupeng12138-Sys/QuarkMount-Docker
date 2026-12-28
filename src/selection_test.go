package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func directoryTree() map[string][]Entry {
	return map[string][]Entry{
		"root":   {{ID: "a", Name: "Movies"}, {ID: "b", Name: "TV"}, {ID: "docs", Name: "Other"}, {ID: "root-video", Name: "root.mp4", File: true}},
		"a":      {{ID: "season", Name: "Season"}, {ID: "a-direct", Name: "outside.mp4", File: true}},
		"season": {{ID: "chosen", Name: "episode.mkv", File: true}},
		"b":      {{ID: "tv-video", Name: "show.mp4", File: true}},
		"docs":   {{ID: "other-video", Name: "other.mp4", File: true}},
	}
}
func directoryTransport(calls *map[string]int, mu *sync.Mutex) transport {
	return transport(func(r *http.Request) *http.Response {
		if strings.HasSuffix(r.URL.Path, "/play/project") {
			return reply(200, `{"data":{"video_list":[{"video_info":{"url":"https://cdn.quark.cn/play.mp4"}}]}}`)
		}
		id := r.URL.Query().Get("pdir_fid")
		mu.Lock()
		(*calls)[id]++
		mu.Unlock()
		list, ok := directoryTree()[id]
		if !ok {
			list = []Entry{}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": list}})
		return reply(200, string(b))
	})
}
func selectionFixture(t *testing.T) (*panel, Config, *map[string]int, *sync.Mutex) {
	t.Helper()
	p, c := webFixture(t)
	calls := map[string]int{}
	mu := &sync.Mutex{}
	p.l.drive.client.Transport = directoryTransport(&calls, mu)
	return p, c, &calls, mu
}
func selectionClient(t *testing.T, p *panel, c Config) func(string, string, string, int) string {
	t.Helper()
	do := webClient(t, p)
	do("POST", adminPath+"login", testLogin(c), 204)
	return do
}
func setTestSelection(t *testing.T, do func(string, string, string, int) string, paths [][]string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"Root": "root", "Paths": paths})
	do("POST", adminPath+"selection", string(b), 200)
}

func TestDirectorySelectionScansOnlyChosenRoots(t *testing.T) {
	p, c, calls, mu := selectionFixture(t)
	do := selectionClient(t, p, c)
	setTestSelection(t, do, [][]string{{"a", "season"}, {"b"}})
	mu.Lock()
	*calls = map[string]int{}
	mu.Unlock()
	folder := t.TempDir()
	p.scan(t.Context(), folder)
	mu.Lock()
	defer mu.Unlock()
	if (*calls)["season"] != 1 || (*calls)["b"] != 1 || len(*calls) != 2 {
		t.Fatal("unselected directory visited", *calls)
	}
	for _, name := range []string{"Movies/Season/episode.strm", "TV/show.strm"} {
		if _, e := os.Stat(filepath.Join(folder, filepath.FromSlash(name))); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := os.Stat(filepath.Join(folder, "root.strm")); !os.IsNotExist(e) {
		t.Fatal("root file generated outside selected directories")
	}
	if len(p.items) != 2 {
		t.Fatal("wrong visible library size")
	}
}
func TestLegacyAndFreshSettingsWaitForDirectorySelection(t *testing.T) {
	p, c, calls, mu := selectionFixture(t)
	if e := os.WriteFile(filepath.Join(p.folder, settingsFile), []byte(`{"Minutes":60,"Automatic":true}`), 0600); e != nil {
		t.Fatal(e)
	}
	l := fixture(t, p.l.drive)
	again, e := newPanel(l, c, p.folder, p.mounted)
	if e != nil {
		t.Fatal(e)
	}
	l.panel = again
	folder := t.TempDir()
	legacyFile := filepath.Join(folder, "old.strm")
	legacyIndex := filepath.Join(folder, indexFile)
	if e = os.WriteFile(legacyFile, []byte("old-content\n"), 0644); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(legacyIndex, []byte("old-index-kept"), 0600); e != nil {
		t.Fatal(e)
	}
	if n, w, e := l.sync(t.Context(), folder); n != 0 || w != 0 || e != nil {
		t.Fatal(n, w, e)
	}
	b, _ := os.ReadFile(legacyIndex)
	if string(b) != "old-index-kept" {
		t.Fatal("old index overwritten before selection")
	}
	b, _ = os.ReadFile(legacyFile)
	if string(b) != "old-content\n" {
		t.Fatal("old STRM lost")
	}
	mu.Lock()
	count := len(*calls)
	mu.Unlock()
	if count != 0 {
		t.Fatal("migration enumerated cloud folders")
	}
	fresh, e := newPanel(fixture(t, p.l.drive), c, t.TempDir(), p.mounted)
	if e != nil {
		t.Fatal(e)
	}
	if len(fresh.prefs.Selection.Folders) != 0 || len(again.prefs.Selection.Folders) != 0 {
		t.Fatal("default selection should be empty")
	}
}
func TestSelectionPreservesOutsideFilesAndDisablesTheirPlayback(t *testing.T) {
	p, c, _, _ := selectionFixture(t)
	do := selectionClient(t, p, c)
	folder := t.TempDir()
	p.scan(t.Context(), folder)
	oldFile := filepath.Join(folder, "TV", "show.strm")
	old, _ := os.ReadFile(oldFile)
	outside, chosen := p.l.token("tv-video"), p.l.token("chosen")
	setTestSelection(t, do, [][]string{{"a", "season"}})
	do("GET", "/v/"+outside, "", 404)
	p.scan(t.Context(), folder)
	b, e := os.ReadFile(oldFile)
	if e != nil || string(b) != string(old) {
		t.Fatal("unselected old file deleted or changed", e)
	}
	if len(p.items) != 1 || p.items[0].Token != chosen {
		t.Fatal("unselected entries visible")
	}
	do("GET", "/v/"+chosen, "", 302)
	again := fixture(t, p.l.drive)
	panel, e := newPanel(again, c, p.folder, p.mounted)
	if e != nil {
		t.Fatal(e)
	}
	again.panel = panel
	if e = again.restore(folder); e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	again.ServeHTTP(w, httptest.NewRequest("GET", "/v/"+outside, nil))
	if w.Code != 404 {
		t.Fatal("excluded route restored")
	}
	w = httptest.NewRecorder()
	again.ServeHTTP(w, httptest.NewRequest("GET", "/v/"+chosen, nil))
	if w.Code != 302 {
		t.Fatal("selected route not restored", w.Code)
	}
}
func TestSelectionValidationAndSettingsCannotBypassScope(t *testing.T) {
	p, c, _, _ := selectionFixture(t)
	unauth := webClient(t, p)
	unauth("GET", adminPath+"selection", "", 401)
	unauth("POST", adminPath+"selection", `{"Root":"root","Paths":[]}`, 401)
	do := selectionClient(t, p, c)
	do("POST", adminPath+"selection", `{"Root":"wrong","Paths":[]}`, 409)
	for _, body := range []string{`{"Root":"root","Paths":[["root-video"]]}`, `{"Root":"root","Paths":[["not-a-child"]]}`, `{"Root":"root","Paths":[["a","a"]]}`, `{"Root":"root","Paths":null}`, `{"Root":"root","Paths":[],"Path":"../escape"}`} {
		do("POST", adminPath+"selection", body, 400)
	}
	setTestSelection(t, do, [][]string{{"a", "season"}})
	do("POST", adminPath+"settings", `{"Minutes":30,"Automatic":true,"Selection":{"Root":"root","Folders":[]}}`, 400)
	do("POST", adminPath+"settings", `{"Minutes":30,"Automatic":true}`, 204)
	do("POST", adminPath+"playback/settings", `{"Quality":"high","HLSCompat":false}`, 204)
	if p.l.selection().Folders[0].ID != "season" {
		t.Fatal("ordinary preferences overwrote validated selection")
	}
}

func TestChangedAccountRootPausesPreviouslySelectedDirectories(t *testing.T) {
	p, c, calls, mu := selectionFixture(t)
	c.Root = "other-root"
	c.Video = p.l.conf
	l := newLibrary(p.l.drive, c)
	panel, e := newPanel(l, c, p.folder, p.mounted)
	if e != nil {
		t.Fatal(e)
	}
	l.panel = panel
	if len(l.selection().Folders) != 0 {
		t.Fatal("old selection applied to new root")
	}
	if _, _, e = l.sync(t.Context(), t.TempDir()); e != nil {
		t.Fatal(e)
	}
	mu.Lock()
	count := len(*calls)
	mu.Unlock()
	if count != 0 {
		t.Fatal("new root scanned without selection")
	}
}
func TestOverlappingSelectionsDoNotScanTwice(t *testing.T) {
	p, c, calls, mu := selectionFixture(t)
	do := selectionClient(t, p, c)
	setTestSelection(t, do, [][]string{{"a", "season"}, {"a"}, {"a"}})
	if len(p.l.selection().Folders) != 1 || p.l.selection().Folders[0].ID != "a" {
		t.Fatal("overlaps not normalized")
	}
	mu.Lock()
	*calls = map[string]int{}
	mu.Unlock()
	p.scan(t.Context(), t.TempDir())
	mu.Lock()
	defer mu.Unlock()
	if (*calls)["a"] != 1 || (*calls)["season"] != 1 || len(*calls) != 2 {
		t.Fatal(*calls)
	}
}
func TestSelectionChangeCancelsOldScan(t *testing.T) {
	p, c, _, _ := selectionFixture(t)
	do := selectionClient(t, p, c)
	entered := make(chan struct{})
	var once sync.Once
	base := p.l.drive.client.Transport
	p.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		if r.URL.Query().Get("pdir_fid") == "a" {
			once.Do(func() { close(entered) })
			<-r.Context().Done()
			return reply(499, "")
		}
		res, _ := base.RoundTrip(r)
		return res
	})
	folder := t.TempDir()
	if e := os.WriteFile(filepath.Join(folder, "keep.strm"), []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { defer close(done); p.scan(context.Background(), folder) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("scan did not start")
	}
	setTestSelection(t, do, [][]string{})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("old scan did not stop")
	}
	if _, e := os.Stat(filepath.Join(folder, "root.strm")); !os.IsNotExist(e) {
		t.Fatal("old scan wrote files after selection changed")
	}
	if b, e := os.ReadFile(filepath.Join(folder, "keep.strm")); e != nil || string(b) != "keep" {
		t.Fatal("user file lost")
	}
	do("POST", adminPath+"scan", `{}`, 400)
}
func TestNewAccountsHaveIndependentEmptySelection(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	var a accountMeta
	b := do("POST", adminPath+"accounts/create", map[string]string{"Name": "new", "Mount": "new"}, "", 201)
	if e := json.Unmarshal([]byte(b), &a); e != nil {
		t.Fatal(e)
	}
	if len(m.get(a.ID).lib.selection().Folders) != 0 || len(m.get("default").lib.selection().Folders) != 1 {
		t.Fatal("account selection defaults mixed")
	}
	do("POST", adminPath+"selection", map[string]any{"Root": "0", "Paths": [][]string{{}}}, a.ID, 200)
	do("POST", adminPath+"selection", map[string]any{"Root": "0", "Paths": [][]string{}}, a.ID, 200)
	if len(m.get("default").lib.selection().Folders) != 1 {
		t.Fatal("another account scope changed")
	}
}
