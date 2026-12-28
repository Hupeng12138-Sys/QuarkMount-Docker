package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type watchAPI struct {
	mu                            sync.Mutex
	Existing                      []Entry
	Source                        []sharedEntry
	Pending                       []Entry
	Saves, Polls, Searches, Opens int
	LastPayload                   struct {
		FIDs   []string `json:"fid_list"`
		Target string   `json:"to_pdir_fid"`
	}
	SaveBody                  string
	TaskStatus                int
	ResourceTitle, ShareTitle string
	SourceStarted             chan struct{}
}

func watchVideo(id, name string) sharedEntry {
	yes := true
	return sharedEntry{ID: id, Name: name, File: &yes, Token: "fixture-watch-file-token", Size: 100}
}
func (f *watchAPI) serve(r *http.Request) *http.Response {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Host == "pansou" {
		f.Searches++
		title := firstText(f.ResourceTitle, "Test Show 2026 S01")
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"merged_by_type": map[string]any{"quark": []resourceItem{{URL: "https://pan.quark.cn/s/watchshare", Title: title, Password: "fixture-share-code"}}}}})
		return reply(200, string(b))
	}
	switch r.URL.Path {
	case "/1/clouddrive/file/sort":
		id := r.URL.Query().Get("pdir_fid")
		list := []Entry{}
		if id == "root" || id == "0" {
			list = []Entry{{ID: "a", Name: "TestShow"}, {ID: "b", Name: "Other"}}
		} else if id == "a" {
			list = append(list, f.Existing...)
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": list}, "metadata": map[string]int{"_total": len(list)}})
		return reply(200, string(b))
	case "/1/clouddrive/share/sharepage/token":
		f.Opens++
		if f.SourceStarted != nil {
			close(f.SourceStarted)
			<-r.Context().Done()
			return reply(499, `{"code":499}`)
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]string{"stoken": "fixture-watch-private-stoken", "title": firstText(f.ShareTitle, "Test Show")}})
		return reply(200, string(b))
	case "/1/clouddrive/share/sharepage/detail":
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": f.Source}, "metadata": map[string]int{"_total": len(f.Source)}})
		return reply(200, string(b))
	case "/1/clouddrive/share/sharepage/save":
		f.Saves++
		_ = json.NewDecoder(r.Body).Decode(&f.LastPayload)
		f.Pending = nil
		for _, id := range f.LastPayload.FIDs {
			for _, v := range f.Source {
				if id == v.ID {
					f.Pending = append(f.Pending, Entry{ID: v.ID, Name: v.Name, File: true, Size: v.Size})
				}
			}
		}
		if f.SaveBody != "" {
			return reply(200, f.SaveBody)
		}
		return reply(200, `{"data":{"task_id":"fixture-watch-private-task"}}`)
	case "/1/clouddrive/task":
		f.Polls++
		if f.TaskStatus == 2 {
			f.Existing = append(f.Existing, f.Pending...)
			f.Pending = nil
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]int{"status": f.TaskStatus}})
		return reply(200, string(b))
	case "/1/clouddrive/file/v2/play/project":
		return reply(200, `{"data":{"video_list":[{"video_info":{"url":"https://cdn.quark.cn/play.mp4"}}]}}`)
	}
	return reply(500, `{"code":500}`)
}
func watchFixture(t *testing.T) (*accountManager, *watchManager, func(string, string, any, string, int) string, *watchAPI) {
	t.Helper()
	m := managerFixture(t)
	do := loginManager(t, m)
	f := &watchAPI{TaskStatus: 2, Source: []sharedEntry{watchVideo("e1", "Test.Show.S01E01.mkv"), watchVideo("e2", "Test.Show.S01E02.mkv"), watchVideo("e3", "Test.Show.S01E03.mkv")}, Existing: []Entry{{ID: "e1", Name: "Test.Show.S01E01.mkv", File: true}}}
	m.front.l.drive.client.Transport = transport(f.serve)
	m.front.resourceTransport = transport(f.serve)
	do("POST", adminPath+"resources/settings", map[string]string{"URL": "http://pansou"}, "default", 200)
	do("POST", adminPath+"selection", map[string]any{"Root": "root", "Paths": [][]string{}}, "default", 200)
	w, e := m.front.watches()
	if e != nil {
		t.Fatal(e)
	}
	return m, w, do, f
}
func watchBody() watchRequest {
	return watchRequest{Title: "Test Show", Year: "2026", Account: "default", Root: "root", Destination: []string{"a"}, Season: 1, Start: 1, Minutes: 60, Enabled: true, IncludeSTRM: true, Confirmed: true}
}
func addTestWatch(t *testing.T, w *watchManager, do func(string, string, any, string, int) string, req watchRequest) string {
	t.Helper()
	var result struct{ ID string }
	_ = json.Unmarshal([]byte(do("POST", adminPath+"watches/save", req, "default", 200)), &result)
	if result.ID == "" {
		t.Fatal("missing watch id")
	}
	return result.ID
}
func snapshotWatch(w *watchManager, id string) watchItem {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.items[w.indexLocked(id)]
}
func watchAction(t *testing.T, w *watchManager, do func(string, string, any, string, int) string, id, action string, fields map[string]any, want int) {
	t.Helper()
	item := snapshotWatch(w, id)
	req := map[string]any{"ID": id, "Revision": item.Config.Revision}
	for k, v := range fields {
		req[k] = v
	}
	do("POST", adminPath+"watches/"+action, req, "default", want)
}

func TestEpisodeRecognitionRejectsYearsResolutionsRangesAndWrongSeasons(t *testing.T) {
	valid := map[string]int{"Show.S01E02.1080p.mkv": 2, "Test.1x03.mp4": 3, "Test EP04.mkv": 4, "第十五集.mp4": 15, "第一〇三集.mp4": 103, "01.mkv": 1, "Test.S01E103.mkv": 103}
	for name, want := range valid {
		if n, ok := episodeNumber(name, 1, 1, true); !ok || n != want {
			t.Errorf("%s got %d %v", name, n, ok)
		}
	}
	for _, name := range []string{"2026.mkv", "1080p.mkv", "1920x1080.mp4", "Show.S02E01.mkv", "Show.S01E01-E02.mkv", "Show.S01E01 EP02.mkv", "Show.E01 E02.mkv", "Show.S01E01.S01E02.mkv", "第1-2集.mp4", "Show.E01.trailer.mp4", "第十五集.txt"} {
		if n, ok := episodeNumber(name, 1, 1, true); ok {
			t.Errorf("ambiguous file accepted: %s episode %d", name, n)
		}
	}
	if _, ok := episodeNumber("E01.mkv", 2, 0, false); ok {
		t.Fatal("unknown season guessed")
	}
	if n, ok := episodeNumber("Show.S02E01.mkv", 2, 0, false); !ok || n != 1 {
		t.Fatal("explicit second season rejected")
	}
}
func TestWatchAuthorizationAndNarrowSTRMEnrollment(t *testing.T) {
	m, w, do, f := watchFixture(t)
	unauth := managerClient(t, m)
	unauth("GET", adminPath+"watches", nil, "", 401)
	req := watchBody()
	req.Confirmed = false
	do("POST", adminPath+"watches/save", req, "", 400)
	req.Confirmed = true
	req.IncludeSTRM = false
	do("POST", adminPath+"watches/save", req, "", 409)
	if len(m.front.l.selection().Folders) != 0 {
		t.Fatal("scope widened without confirmation")
	}
	req.IncludeSTRM = true
	id := addTestWatch(t, w, do, req)
	sel := m.front.l.selection()
	if len(sel.Folders) != 1 || sel.Folders[0].ID != "a" {
		t.Fatal("whole drive enrolled", sel)
	}
	item := snapshotWatch(w, id)
	if item.Config.Scope == "" || !item.Config.Enabled {
		t.Fatal(item)
	}
	public := do("GET", adminPath+"watches", nil, "default", 200)
	if strings.Contains(public, "Scope") || strings.Contains(public, "session=") {
		t.Fatal("private tracking state exposed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 {
		t.Fatal("creation directly transferred without scheduler")
	}
}
func TestWatchTransfersOnlyMissingEpisodesAndUpdatesSTRMWithoutBrowser(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	f.mu.Lock()
	if f.Saves != 1 || strings.Join(f.LastPayload.FIDs, ",") != "e2,e3" || f.LastPayload.Target != "a" {
		t.Fatal("incorrect missing set", f.LastPayload)
	}
	f.mu.Unlock()
	if snapshotWatch(w, id).State != "pending" {
		t.Fatal("submission treated as completed")
	}
	w.runOne(t.Context(), id)
	item := snapshotWatch(w, id)
	if len(item.Saved) != 3 || item.Blocked {
		t.Fatal("confirmed episodes not persisted", item)
	}
	if _, _, e := m.front.l.sync(t.Context(), m.primaryOutput); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(filepath.Join(m.primaryOutput, "TestShow", "Test.Show.S01E02.strm")); e != nil {
		t.Fatal("STRM missing", e)
	}
	w.runOne(t.Context(), id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 1 {
		t.Fatal("episode duplicated")
	}
}
func TestWatchRecoversPendingJournalAfterRestart(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	m.watchMu.Lock()
	m.watchState = nil
	m.watchMu.Unlock()
	m.transferMu.Lock()
	m.transfers = nil
	m.transferMu.Unlock()
	restored, e := m.front.watches()
	if e != nil {
		t.Fatal(e)
	}
	restored.runOne(t.Context(), id)
	if len(snapshotWatch(restored, id).Saved) != 3 {
		t.Fatal("pending task not recovered")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 1 || f.Polls != 1 {
		t.Fatal("restart resubmitted task")
	}
}
func TestWatchUncertainSubmissionBlocksUntilExplicitReview(t *testing.T) {
	_, w, do, f := watchFixture(t)
	f.SaveBody = `{"data":{}}`
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	if !snapshotWatch(w, id).Blocked {
		t.Fatal("unknown submission did not block")
	}
	watchAction(t, w, do, id, "run", nil, 409)
	watchAction(t, w, do, id, "review", map[string]any{"Confirmed": false}, 400)
	f.mu.Lock()
	f.Existing = append(f.Existing, f.Pending...)
	f.Pending = nil
	f.mu.Unlock()
	watchAction(t, w, do, id, "review", map[string]any{"Confirmed": true}, 200)
	w.runOne(t.Context(), id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 1 {
		t.Fatal("review copied already present episodes")
	}
}
func TestWatchCredentialOrScopeChangesStopAutomaticWrites(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.mu.Lock()
	m.front.l.epoch = "changed"
	w.mu.Unlock()
	w.runOne(t.Context(), id)
	if !snapshotWatch(w, id).Blocked {
		t.Fatal("changed identity was followed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 || f.Opens != 0 {
		t.Fatal("changed account used")
	}
}
func TestWatchSeasonAndYearFiltersRequireStrongCandidateAndContentMatch(t *testing.T) {
	for _, tc := range []struct{ name, resource, share string }{{"wrong year", "Test Show 2025 S01", "Test Show"}, {"wrong season", "Test Show 2026 S02E01", "Test Show"}, {"misleading title", "Test Show 2026 S01", "Different Series"}} {
		t.Run(tc.name, func(t *testing.T) {
			_, w, do, f := watchFixture(t)
			f.ResourceTitle = tc.resource
			f.ShareTitle = tc.share
			if tc.name == "misleading title" {
				f.Source = []sharedEntry{watchVideo("generic", "E02.mkv")}
			}
			id := addTestWatch(t, w, do, watchBody())
			w.runOne(t.Context(), id)
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.Saves != 0 {
				t.Fatal("wrong resource transferred")
			}
		})
	}
}
func TestWatchDedicatedAccountAndDestination(t *testing.T) {
	m, w, do, f := watchFixture(t)
	a := createManagedAccount(t, do, "追剧账号", "Series")
	p := m.get(a.ID).panel
	p.l.drive.lock.Lock()
	p.l.drive.cookie = "session=watch-extra"
	p.l.drive.lock.Unlock()
	p.l.drive.client.Transport = transport(f.serve)
	req := watchBody()
	req.Account = a.ID
	req.Root = "0"
	id := addTestWatch(t, w, do, req)
	w.runOne(t.Context(), id)
	w.runOne(t.Context(), id)
	if len(snapshotWatch(w, id).Saved) != 3 || len(m.front.l.selection().Folders) != 0 {
		t.Fatal("cross-account scope changed")
	}
	s, e := p.transferStore()
	if e != nil {
		t.Fatal(e)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Jobs) != 1 || s.Jobs[0].WatchID != id {
		t.Fatal("task stored in wrong account")
	}
}
func TestWatchPauseResumeAndCompletedRange(t *testing.T) {
	_, w, do, f := watchFixture(t)
	req := watchBody()
	req.End = 2
	id := addTestWatch(t, w, do, req)
	watchAction(t, w, do, id, "toggle", map[string]any{"Enabled": false}, 200)
	w.runOne(t.Context(), id)
	f.mu.Lock()
	n := f.Saves
	f.mu.Unlock()
	if n != 0 {
		t.Fatal("paused tracker submitted")
	}
	watchAction(t, w, do, id, "toggle", map[string]any{"Enabled": true}, 200)
	w.runOne(t.Context(), id)
	w.runOne(t.Context(), id)
	item := snapshotWatch(w, id)
	if item.Config.Enabled || item.State != "completed" || len(item.Saved) != 2 {
		t.Fatal(item)
	}
}
func TestWatchStateWriteFailurePreventsSubmission(t *testing.T) {
	m, w, do, f := watchFixture(t)
	if e := os.Mkdir(filepath.Join(m.state, watchesFile), 0700); e != nil {
		t.Fatal(e)
	}
	do("POST", adminPath+"watches/save", watchBody(), "default", 500)
	w.runDue(t.Context())
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 || len(w.items) != 0 {
		t.Fatal("config failure started tracking")
	}
}
func TestWatchTransferJournalWriteFailurePreventsCloudMutation(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	if e := os.Mkdir(filepath.Join(m.state, transferFile), 0700); e != nil {
		t.Fatal(e)
	}
	w.runOne(t.Context(), id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 || !snapshotWatch(w, id).Blocked {
		t.Fatal("journal failure was ignored")
	}
}
func TestWatchRemovedSTRMScopeBlocksAndDuplicateTargetRejected(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	do("POST", adminPath+"watches/save", watchBody(), "default", 409)
	do("POST", adminPath+"selection", map[string]any{"Root": "root", "Paths": [][]string{}}, "default", 200)
	w.runOne(t.Context(), id)
	if !snapshotWatch(w, id).Blocked || len(m.front.l.selection().Folders) != 0 {
		t.Fatal("scope automatically restored after removal")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 {
		t.Fatal("removed scope still copied")
	}
}
func TestWatchWorkerRunsAfterFollowingWithoutOpenWebPage(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.start(m.ctx)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		f.mu.Lock()
		saved := f.Saves
		f.mu.Unlock()
		w.mu.Lock()
		running := w.runs[id] != nil
		w.mu.Unlock()
		if saved == 1 && !running {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	saved := f.Saves
	f.mu.Unlock()
	if saved != 1 {
		t.Fatal("background worker never submitted")
	}
	watchAction(t, w, do, id, "run", nil, 200)
	for time.Now().Before(deadline) {
		if len(snapshotWatch(w, id).Saved) == 3 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background worker never confirmed remote task")
}
func TestWatchDeletesSubscriptionAndPreservesFiles(t *testing.T) {
	m, w, do, _ := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	file := filepath.Join(m.primaryOutput, "keep.strm")
	_ = os.WriteFile(file, []byte("keep"), 0644)
	watchAction(t, w, do, id, "remove", map[string]any{"Confirmed": false}, 400)
	watchAction(t, w, do, id, "remove", map[string]any{"Confirmed": true}, 200)
	if len(w.items) != 0 {
		t.Fatal("watch not removed")
	}
	if _, e := os.Stat(file); e != nil {
		t.Fatal("STRM removed")
	}
}

func TestWatchPauseCancelsInFlightReadBeforeAnyCloudMutation(t *testing.T) {
	_, w, do, f := watchFixture(t)
	f.SourceStarted = make(chan struct{})
	id := addTestWatch(t, w, do, watchBody())
	done := make(chan struct{})
	go func() { defer close(done); w.runOne(t.Context(), id) }()
	select {
	case <-f.SourceStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("source read never started")
	}
	watchAction(t, w, do, id, "toggle", map[string]any{"Enabled": false}, 200)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("pause did not cancel worker")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 0 {
		t.Fatal("paused worker submitted")
	}
}
func TestWatchAndroidRequestsKeepCredentialsIsolated(t *testing.T) {
	m, w, do, f := watchFixture(t)
	m.front.l.drive.mobile = &mobileAccount{Params: url.Values{"pr": {"ucpro"}, "fr": {"android"}, "kps": {"fixture-watch-kps"}, "sign": {"fixture-sign"}, "vcode": {"fixture-vcode"}}}
	var wrong atomic.Bool
	m.front.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		if r.URL.Host != "drive-m.quark.cn" || r.URL.Query().Get("kps") != "fixture-watch-kps" || r.Header.Get("Cookie") != "" {
			wrong.Store(true)
		}
		return f.serve(r)
	})
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	w.runOne(t.Context(), id)
	if wrong.Load() || len(snapshotWatch(w, id).Saved) != 3 {
		t.Fatal("mobile credentials mixed or tracker failed")
	}
}
func TestWatchDoesNotExposeStoredSharePasswords(t *testing.T) {
	_, w, do, _ := watchFixture(t)
	req := watchBody()
	req.SourceURL = "https://pan.quark.cn/s/watchshare"
	secret := "watch-personal-share-code"
	req.SourcePassword = &secret
	id := addTestWatch(t, w, do, req)
	body := do("GET", adminPath+"watches", nil, "default", 200)
	if strings.Contains(body, secret) || strings.Contains(body, "SourcePassword") || !strings.Contains(body, `"HasPassword":true`) {
		t.Fatal("share password exposed", body)
	}
	if snapshotWatch(w, id).Config.SourcePassword != secret {
		t.Fatal("share password not persisted")
	}
}
func TestWatchDeduplicatesQualitiesAndTracksNewEpisodesAcrossSources(t *testing.T) {
	_, w, do, f := watchFixture(t)
	f.Source = append(f.Source, watchVideo("e2high", "Test.Show.S01E02.2160p.mkv"), watchVideo("ad", "Test.Show.S01E04.trailer.mkv"))
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	f.mu.Lock()
	selected := strings.Join(f.LastPayload.FIDs, ",")
	f.mu.Unlock()
	if selected != "e2high,e3" {
		t.Fatal("wrong quality or promo selected", selected)
	}
	w.runOne(t.Context(), id)
	f.mu.Lock()
	f.Source = []sharedEntry{watchVideo("new-e1", "Test.Show.S01E01.mkv"), watchVideo("new-e2", "Test.Show.S01E02.mkv"), watchVideo("new-e3", "Test.Show.S01E03.mkv"), watchVideo("e4", "Test.Show.S01E04.mkv")}
	f.mu.Unlock()
	w.runOne(t.Context(), id)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 2 || strings.Join(f.LastPayload.FIDs, ",") != "e4" {
		t.Fatal("episodes redownloaded across sources")
	}
}

func TestWatchFinishesPendingTaskAfterSTRMScopeRemovalWithoutWideningIt(t *testing.T) {
	m, w, do, f := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	do("POST", adminPath+"selection", map[string]any{"Root": "root", "Paths": [][]string{}}, "default", 200)
	w.runOne(t.Context(), id)
	item := snapshotWatch(w, id)
	if len(item.Saved) != 3 || strings.Contains(item.Message, "已安排 STRM 更新") || len(m.front.l.selection().Folders) != 0 {
		t.Fatal("scope removal was ignored", item)
	}
	w.runOne(t.Context(), id)
	if !snapshotWatch(w, id).Blocked {
		t.Fatal("tracker did not stop after confirming pending task")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Saves != 1 {
		t.Fatal("scope removal caused new transfer")
	}
}
func TestWatchChangedCredentialsCanAcknowledgeOldTaskAndReconfirmConfiguration(t *testing.T) {
	m, w, do, _ := watchFixture(t)
	id := addTestWatch(t, w, do, watchBody())
	w.runOne(t.Context(), id)
	w.mu.Lock()
	m.front.l.epoch = "new-account-identity"
	w.mu.Unlock()
	w.runOne(t.Context(), id)
	if !snapshotWatch(w, id).Blocked {
		t.Fatal("identity change ignored")
	}
	watchAction(t, w, do, id, "review", map[string]any{"Confirmed": true}, 200)
	item := snapshotWatch(w, id)
	if item.Config.Enabled {
		t.Fatal("old automation resumed with new credentials")
	}
	req := watchBody()
	req.ID = id
	req.Revision = item.Config.Revision
	do("POST", adminPath+"watches/save", req, "default", 200)
	if snapshotWatch(w, id).Config.Scope != m.front.l.scope() {
		t.Fatal("explicit reconfirmation failed")
	}
}
