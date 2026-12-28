package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type transferFixtureAPI struct {
	mu                   sync.Mutex
	Calls                []string
	Saved                map[string]any
	SaveCount, TaskCount int
	Status               int
	SaveBody, TaskBody   string
	SaveHTTP             int
	Started, Release     chan struct{}
	Mobile               bool
	WrongCredentials     bool
}

func (f *transferFixtureAPI) serve(r *http.Request) *http.Response {
	f.mu.Lock()
	f.Calls = append(f.Calls, r.URL.Path)
	if f.Mobile {
		if r.URL.Hostname() != "drive-m.quark.cn" || r.Header.Get("Cookie") != "" || r.URL.Query().Get("kps") != "fixture-kps" || r.URL.Query().Get("fr") != "android" {
			f.WrongCredentials = true
		}
	} else if r.URL.Hostname() != "drive.quark.cn" || r.Header.Get("Cookie") == "" {
		f.WrongCredentials = true
	}
	path := r.URL.Path
	switch path {
	case "/1/clouddrive/share/sharepage/token":
		f.mu.Unlock()
		return reply(200, `{"data":{"stoken":"fixture-private-stoken","title":"分享资料"}}`)
	case "/1/clouddrive/share/sharepage/detail":
		var list []map[string]any
		if r.URL.Query().Get("pdir_fid") == "0" {
			list = []map[string]any{{"fid": "file1", "file_name": "文件<script>.mp4", "file": true, "size": 10, "share_fid_token": "fixture-private-file-token"}, {"fid": "dir1", "file_name": "子目录", "dir": true, "share_fid_token": "fixture-private-dir-token"}}
		} else {
			list = []map[string]any{{"fid": "child", "file_name": "子文件.mkv", "file": true, "share_fid_token": "fixture-private-child-token"}}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": list}, "metadata": map[string]int{"_total": len(list)}})
		f.mu.Unlock()
		return reply(200, string(b))
	case "/1/clouddrive/share/sharepage/save":
		f.SaveCount++
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &f.Saved)
		started, release := f.Started, f.Release
		body, status := f.SaveBody, f.SaveHTTP
		f.mu.Unlock()
		if started != nil {
			close(started)
			<-release
		}
		if body == "" {
			body = `{"data":{"task_id":"fixture-private-task"}}`
		}
		if status == 0 {
			status = 200
		}
		return reply(status, body)
	case "/1/clouddrive/task":
		f.TaskCount++
		status, body := f.Status, f.TaskBody
		f.mu.Unlock()
		if body != "" {
			return reply(200, body)
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]int{"status": status}})
		return reply(200, string(b))
	case "/1/clouddrive/file/sort":
		list := directoryTree()[r.URL.Query().Get("pdir_fid")]
		if list == nil {
			list = []Entry{}
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"list": list}})
		f.mu.Unlock()
		return reply(200, string(b))
	default:
		f.mu.Unlock()
		return reply(500, `{"code":500,"message":"unexpected fixture endpoint"}`)
	}
}
func newTransferFixture(t *testing.T) (*panel, func(string, string, string, int) string, *transferFixtureAPI) {
	t.Helper()
	p, c := webFixture(t)
	f := &transferFixtureAPI{Status: 2}
	p.l.drive.client.Transport = transport(f.serve)
	return p, selectionClient(t, p, c), f
}
func openTestShare(t *testing.T, do func(string, string, string, int) string) map[string]any {
	t.Helper()
	var pv map[string]any
	b := do("POST", adminPath+"share/open", `{"URL":"https://pan.quark.cn/s/abc123","Password":"1234"}`, 200)
	if json.Unmarshal([]byte(b), &pv) != nil {
		t.Fatal(b)
	}
	if strings.Contains(b, "fixture-private") {
		t.Fatal("share credentials exposed", b)
	}
	return pv
}
func shareSaveBody(pv map[string]any, root string, destination []string, files ...string) string {
	b, _ := json.Marshal(shareSaveRequest{Preview: pv["Preview"].(string), Listing: pv["Listing"].(string), Root: root, Destination: destination, Files: files, Confirmed: true})
	return string(b)
}
func parseTransferView(t *testing.T, body string) transferView {
	t.Helper()
	var j transferView
	if json.Unmarshal([]byte(body), &j) != nil {
		t.Fatal(body)
	}
	if strings.Contains(body, "fixture-private") || strings.Contains(body, `"Scope"`) || strings.Contains(body, `"Fingerprint"`) {
		t.Fatal("private job details exposed", body)
	}
	return j
}
func resetTaskThrottle(t *testing.T, p *panel, id string) {
	t.Helper()
	s, e := p.transferStore()
	if e != nil {
		t.Fatal(e)
	}
	s.mu.Lock()
	s.findLocked(id).LastChecked = time.Time{}
	s.mu.Unlock()
}

func TestSharePreviewAuthenticationAncestryAndSecrets(t *testing.T) {
	p, c := webFixture(t)
	f := &transferFixtureAPI{}
	p.l.drive.client.Transport = transport(f.serve)
	do := webClient(t, p)
	do("POST", adminPath+"share/open", `{"URL":"https://pan.quark.cn/s/test"}`, 401)
	do("GET", adminPath+"share/jobs", "", 401)
	do("POST", adminPath+"login", testLogin(c), 204)
	for _, addr := range []string{"https://evil.example/s/abc", "https://pan.quark.cn.evil/s/abc", "file:///etc/passwd", "https://pan.quark.cn/s/abc/extra", "https://pan.quark.cn@evil/s/abc"} {
		b, _ := json.Marshal(map[string]string{"URL": addr})
		do("POST", adminPath+"share/open", string(b), 400)
	}
	f.mu.Lock()
	calls := len(f.Calls)
	f.mu.Unlock()
	if calls != 0 {
		t.Fatal("invalid URL caused network access")
	}
	pv := openTestShare(t, do)
	b, _ := json.Marshal(map[string]any{"Preview": pv["Preview"], "Parent": "forged", "Page": 1})
	do("POST", adminPath+"share/browse", string(b), 409)
	b, _ = json.Marshal(map[string]any{"Preview": pv["Preview"], "Parent": "dir1", "Page": 1})
	body := do("POST", adminPath+"share/browse", string(b), 200)
	if !strings.Contains(body, "子文件") || strings.Contains(body, "fixture-private") {
		t.Fatal(body)
	}
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1"), 409)
}

func TestShareTransferSubmitsOnceAndPollsBeforeScan(t *testing.T) {
	p, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	body := shareSaveBody(pv, "root", []string{"a", "season"}, "file1", "dir1")
	j := parseTransferView(t, do("POST", adminPath+"share/save", body, 200))
	if j.State != "pending" || j.ScanQueued || j.Count != 2 || j.Destination != "Movies/Season" {
		t.Fatal(j)
	}
	duplicate := parseTransferView(t, do("POST", adminPath+"share/save", body, 200))
	if duplicate.ID != j.ID {
		t.Fatal("duplicate created job")
	}
	f.mu.Lock()
	count := f.SaveCount
	saved := f.Saved
	f.mu.Unlock()
	if count != 1 || saved["to_pdir_fid"] != "season" || saved["stoken"] != "fixture-private-stoken" || saved["pwd_id"] != "abc123" || saved["pdir_fid"] != "0" {
		t.Fatal("wrong transfer payload", saved)
	}
	tokens := saved["fid_token_list"].([]any)
	if tokens[0] != "fixture-private-file-token" || tokens[1] != "fixture-private-dir-token" {
		t.Fatal("file tokens mismatched")
	}
	p.mu.RLock()
	queued := p.queued
	p.mu.RUnlock()
	if queued {
		t.Fatal("scan started before transfer completed")
	}
	poll := `{"ID":"` + j.ID + `"}`
	f.mu.Lock()
	f.Status = 1
	f.mu.Unlock()
	running := parseTransferView(t, do("POST", adminPath+"share/status", poll, 200))
	if running.State != "pending" {
		t.Fatal(running)
	}
	resetTaskThrottle(t, p, j.ID)
	f.mu.Lock()
	f.Status = 2
	f.mu.Unlock()
	done := parseTransferView(t, do("POST", adminPath+"share/status", poll, 200))
	if done.State != "success" || !done.ScanQueued {
		t.Fatal("finished transfer did not scan", done)
	}
	select {
	case <-p.trigger:
	default:
		t.Fatal("no scan trigger")
	}
	f.mu.Lock()
	wrong := f.WrongCredentials
	f.mu.Unlock()
	if wrong {
		t.Fatal("wrong account credential route")
	}
	history := do("GET", adminPath+"share/jobs", "", 200)
	parseTransferView(t, strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(history), "["), "]"))
}

func TestShareTransferRejectsForgedDestinationAndUnconfirmedSave(t *testing.T) {
	_, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	do("POST", adminPath+"share/save", strings.Replace(shareSaveBody(pv, "root", []string{}, "file1"), `"Confirmed":true`, `"Confirmed":false`, 1), 400)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "changed", []string{}, "file1"), 409)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", nil, "file1"), 400)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{"forged"}, "file1"), 400)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{"a", "a-direct"}, "file1"), 400)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "forged-file"), 400)
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1", "file1"), 400)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 0 {
		t.Fatal("invalid operation wrote to cloud")
	}
}

func TestShareTransferOutsideSTRMScopeDoesNotWidenSelection(t *testing.T) {
	p, do, _ := newTransferFixture(t)
	setTestSelection(t, do, [][]string{{"a", "season"}})
	// Consume the scan queued by choosing a scope.
	p.mu.Lock()
	p.queued = false
	p.mu.Unlock()
	select {
	case <-p.trigger:
	default:
	}
	before, _ := os.ReadFile(filepath.Join(p.folder, settingsFile))
	pv := openTestShare(t, do)
	j := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{"docs"}, "file1"), 200))
	j = parseTransferView(t, do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200))
	if j.State != "success" || j.ScanQueued {
		t.Fatal("outside scope incorrectly scanned", j)
	}
	after, _ := os.ReadFile(filepath.Join(p.folder, settingsFile))
	if string(before) != string(after) {
		t.Fatal("STRM settings changed")
	}
}

func TestShareTransferMobileUsesMobileCredentialsOnly(t *testing.T) {
	p, do, f := newTransferFixture(t)
	p.l.drive.mobile = &mobileAccount{Params: url.Values{"kps": {"fixture-kps"}, "sign": {"fixture-sign"}, "vcode": {"fixture-vcode"}, "fr": {"android"}, "pr": {"ucpro"}}}
	f.Mobile = true
	pv := openTestShare(t, do)
	j := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{"a"}, "file1"), 200))
	do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.WrongCredentials || f.SaveCount != 1 || f.TaskCount != 1 {
		t.Fatal("mobile API mixed credentials")
	}
}

func TestShareTransferPersistsWithoutShareTokensAndRestoresPending(t *testing.T) {
	p, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	j := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "dir1"), 200))
	b, e := os.ReadFile(filepath.Join(p.folder, transferFile))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(b), "fixture-private-stoken") || strings.Contains(string(b), "fixture-private-dir-token") || strings.Contains(string(b), "session=") {
		t.Fatal("share/account credential persisted in job")
	}
	s, e := loadTransfers(p.folder)
	if e != nil || len(s.Jobs) != 1 || s.Jobs[0].State != "pending" || s.Jobs[0].ID != j.ID {
		t.Fatal("pending job lost", e)
	}
	p.shareMu.Lock()
	p.transfers = s
	p.shareMu.Unlock()
	j = parseTransferView(t, do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200))
	if j.State != "success" {
		t.Fatal(j)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 1 {
		t.Fatal("restored job resubmitted")
	}
}

func TestShareTransferUnknownSubmissionNeverAutoRetries(t *testing.T) {
	for _, payload := range []string{`{"data":{}}`, `{"data":null}`, `not-json`} {
		t.Run(payload, func(t *testing.T) {
			p, do, f := newTransferFixture(t)
			f.SaveBody = payload
			pv := openTestShare(t, do)
			body := shareSaveBody(pv, "root", []string{}, "file1")
			j := parseTransferView(t, do("POST", adminPath+"share/save", body, 200))
			if j.State != "uncertain" || j.ScanQueued {
				t.Fatal("unknown response treated as success", j)
			}
			do("POST", adminPath+"share/save", body, 200)
			do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200)
			fresh := openTestShare(t, do)
			again := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(fresh, "root", []string{}, "file1"), 200))
			if again.ID != j.ID {
				t.Fatal("duplicate not recovered")
			}
			f.mu.Lock()
			calls := f.SaveCount
			f.mu.Unlock()
			if calls != 1 {
				t.Fatal("unsafe retry")
			}
			p.mu.RLock()
			queued := p.queued
			p.mu.RUnlock()
			if queued {
				t.Fatal("unknown transfer scanned")
			}
		})
	}
}

func TestShareTransferTaskFailureAndChangedScope(t *testing.T) {
	p, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	j := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1"), 200))
	f.mu.Lock()
	f.TaskBody = `{"code":500,"message":"fixture-private-stoken"}`
	f.mu.Unlock()
	j = parseTransferView(t, do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200))
	if j.State != "pending" {
		t.Fatal("transient query failure changed job", j)
	}
	resetTaskThrottle(t, p, j.ID)
	f.mu.Lock()
	f.TaskBody = ""
	f.Status = 3
	f.mu.Unlock()
	j = parseTransferView(t, do("POST", adminPath+"share/status", `{"ID":"`+j.ID+`"}`, 200))
	if j.State != "failed" || j.ScanQueued {
		t.Fatal(j)
	}
	pv = openTestShare(t, do)
	second := parseTransferView(t, do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1"), 200))
	s, _ := p.transferStore()
	s.mu.Lock()
	p.l.epoch = "changed"
	s.mu.Unlock()
	second = parseTransferView(t, do("POST", adminPath+"share/status", `{"ID":"`+second.ID+`"}`, 200))
	if second.State != "uncertain" {
		t.Fatal("changed identity queried old task", second)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.TaskCount != 2 {
		t.Fatal("cross-scope task query")
	}
}

func TestShareTransferRefusesMutationWhenJobCannotPersist(t *testing.T) {
	p, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	if e := os.Mkdir(filepath.Join(p.folder, transferFile), 0700); e != nil {
		t.Fatal(e)
	}
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1"), 500)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 0 {
		t.Fatal("cloud mutated without durable intent")
	}
}

func TestShareTransferPreviewBoundToAccountSessionAndRuntime(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	primary := m.get("default").panel
	f := &transferFixtureAPI{Status: 2}
	primary.l.drive.client.Transport = transport(f.serve)
	a := createManagedAccount(t, do, "第二账号", "第二目录")
	extra := m.get(a.ID).panel
	extra.l.drive.lock.Lock()
	extra.l.drive.cookie = "session=extra"
	extra.l.drive.lock.Unlock()
	extra.l.drive.client.Transport = transport(f.serve)
	var pv map[string]any
	b := do("POST", adminPath+"share/open", map[string]string{"URL": "https://pan.quark.cn/s/abc123"}, "default", 200)
	_ = json.Unmarshal([]byte(b), &pv)
	var req map[string]any
	_ = json.Unmarshal([]byte(shareSaveBody(pv, "0", []string{}, "file1")), &req)
	do("POST", adminPath+"share/save", req, a.ID, 409)
	other := loginManager(t, m)
	req["Root"] = "root"
	other("POST", adminPath+"share/save", req, "default", 409)
	if e := m.reload("default"); e != nil {
		t.Fatal(e)
	}
	m.get("default").lib.drive.client.Transport = transport(f.serve)
	do("POST", adminPath+"share/save", req, "default", 409)
	a.Enabled = false
	do("POST", adminPath+"accounts/save", a, "", 204)
	do("POST", adminPath+"share/open", map[string]string{"URL": "https://pan.quark.cn/s/abc123"}, a.ID, 409)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 0 {
		t.Fatal("wrong account/session wrote to cloud")
	}
}

func TestShareTransferConcurrentDoubleClickReusesInFlightJob(t *testing.T) {
	_, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	body := shareSaveBody(pv, "root", []string{}, "file1")
	f.Started = make(chan struct{})
	f.Release = make(chan struct{})
	done := make(chan string, 1)
	go func() { done <- do("POST", adminPath+"share/save", body, 200) }()
	select {
	case <-f.Started:
	case <-time.After(3 * time.Second):
		t.Fatal("submission never started")
	}
	j := parseTransferView(t, do("POST", adminPath+"share/save", body, 200))
	if j.State != "submitting" {
		t.Fatal(j)
	}
	close(f.Release)
	select {
	case result := <-done:
		if parseTransferView(t, result).ID != j.ID {
			t.Fatal("different job")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("submission stuck")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 1 {
		t.Fatal("double submission")
	}
}

func TestInterruptedShareSubmissionBecomesUncertainOnRestart(t *testing.T) {
	folder := t.TempDir()
	jobs := []transferJob{{ID: strings.Repeat("a", 64), State: "submitting", Count: 1}}
	b, _ := json.Marshal(jobs)
	if e := os.WriteFile(filepath.Join(folder, transferFile), b, 0600); e != nil {
		t.Fatal(e)
	}
	s, e := loadTransfers(folder)
	if e != nil || s.Jobs[0].State != "uncertain" {
		t.Fatal("interrupted transfer repeated", e)
	}
}

func TestShareTransferExpiredPreviewCannotWrite(t *testing.T) {
	p, do, f := newTransferFixture(t)
	pv := openTestShare(t, do)
	s, _ := p.transferStore()
	s.mu.Lock()
	s.Previews[pv["Preview"].(string)].Expires = time.Now().Add(-time.Second)
	s.mu.Unlock()
	do("POST", adminPath+"share/save", shareSaveBody(pv, "root", []string{}, "file1"), 409)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 0 {
		t.Fatal("expired preview wrote to cloud")
	}
}

func TestShareTransferSurvivesAccountReloadWithoutResubmission(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	f := &transferFixtureAPI{Status: 2}
	m.get("default").lib.drive.client.Transport = transport(f.serve)
	var pv map[string]any
	_ = json.Unmarshal([]byte(do("POST", adminPath+"share/open", map[string]string{"URL": "https://pan.quark.cn/s/abc123"}, "default", 200)), &pv)
	var req shareSaveRequest
	_ = json.Unmarshal([]byte(shareSaveBody(pv, "root", []string{}, "file1")), &req)
	j := parseTransferView(t, do("POST", adminPath+"share/save", req, "default", 200))
	if e := m.reload("default"); e != nil {
		t.Fatal(e)
	}
	m.get("default").lib.drive.client.Transport = transport(f.serve)
	done := parseTransferView(t, do("POST", adminPath+"share/status", map[string]string{"ID": j.ID}, "default", 200))
	if done.State != "success" {
		t.Fatal("pending job lost on account reload", done)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.SaveCount != 1 || f.TaskCount != 1 {
		t.Fatal("account reload repeated save or lost task")
	}
}
