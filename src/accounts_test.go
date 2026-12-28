package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func managerFixture(t *testing.T) *accountManager {
	t.Helper()
	v, e := videoConfig("192.168.1.88", "9868", "60", "strm", []byte(strings.Repeat("s", 32)))
	if e != nil {
		t.Fatal(e)
	}
	c := Config{Root: "root", Cookie: "session=primary; __puus=old", Video: v, UID: 1000}
	state, out, extra := t.TempDir(), t.TempDir(), t.TempDir()
	fixtureAdmin(t, state)
	b, _ := json.Marshal(preferences{Minutes: 60, Automatic: true, Selection: entireSelection(c.Root)})
	if e := os.WriteFile(filepath.Join(state, settingsFile), b, 0600); e != nil {
		t.Fatal(e)
	}
	c.AuthFolder = state
	factory := func(cookie string) *Drive {
		d := newDrive(cookie)
		d.client.Transport = transport(func(r *http.Request) *http.Response {
			if strings.HasSuffix(r.URL.Path, "/play/project") {
				return reply(200, `{"data":{"video_list":[{"resolution":"super","normal_video_info":{"url":"https://cdn.quark.cn/a.mp4"}}]}}`)
			}
			return reply(200, `{"data":{"list":[{"fid":"same-fid","file_name":"同名影片.mp4","file":true,"size":42}]}}`)
		})
		return d
	}
	m, e := newAccountManager(c, state, out, extra, func() (bool, error) { return true, nil }, factory)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(m.close)
	return m
}
func managerClient(t *testing.T, m *accountManager) func(string, string, any, string, int) string {
	t.Helper()
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.Jar, _ = cookiejar.New(nil)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(method, path string, body any, id string, want int) string {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(string(raw)))
		r.Header.Set("X-QuarkMount", "1")
		if id != "" {
			r.Header.Set("X-QuarkMount-Account", id)
		}
		res, e := client.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s %s account=%s got=%d want=%d body=%s", method, path, id, res.StatusCode, want, string(b))
		}
		return string(b)
	}
}
func loginManager(t *testing.T, m *accountManager) func(string, string, any, string, int) string {
	t.Helper()
	do := managerClient(t, m)
	do("POST", adminPath+"login", testLoginData(m.base), "", 204)
	return do
}
func createManagedAccount(t *testing.T, do func(string, string, any, string, int) string, name, mount string) accountMeta {
	t.Helper()
	var a accountMeta
	b := do("POST", adminPath+"accounts/create", map[string]string{"Name": name, "Mount": mount}, "", 201)
	if e := json.Unmarshal([]byte(b), &a); e != nil {
		t.Fatal(e)
	}
	do("POST", adminPath+"selection", map[string]any{"Root": "0", "Paths": [][]string{{}}}, a.ID, 200)
	return a
}
func TestMultiAccountAuthAndManagement(t *testing.T) {
	m := managerFixture(t)
	do := managerClient(t, m)
	do("GET", adminPath+"accounts", nil, "", 401)
	do("POST", adminPath+"accounts/create", map[string]string{"Name": "a", "Mount": "a"}, "", 401)
	do("POST", adminPath+"login", testLoginData(m.base), "", 204)
	a := createManagedAccount(t, do, "第二账号", "家庭影视")
	if a.ID == "default" || !validAccountID(a.ID) {
		t.Fatal(a)
	}
	do("POST", adminPath+"accounts/create", map[string]string{"Name": "重复", "Mount": "家庭影视"}, "", 409)
	do("POST", adminPath+"accounts/create", map[string]string{"Name": "穿越", "Mount": "../escape"}, "", 400)
	do("POST", adminPath+"accounts/create", map[string]string{"Name": "绝对", "Mount": "/etc/test"}, "", 400)
	do("GET", adminPath+"status", nil, "missing", 404)
	b := do("GET", adminPath+"status", nil, a.ID, 200)
	if !strings.Contains(b, `"AccountID":"`+a.ID+`"`) || !strings.Contains(b, `/a/`+a.ID+`/v/`) {
		t.Fatal(b)
	}
	a.Name = "改名"
	a.Mount = "独立目录"
	a.Enabled = false
	do("POST", adminPath+"accounts/save", a, "", 204)
	do("POST", adminPath+"scan", map[string]string{}, a.ID, 409)
	if m.get(a.ID).meta.Enabled || m.get(a.ID).meta.Mount != "独立目录" {
		t.Fatal("account update not applied")
	}
	do("POST", adminPath+"accounts/remove", map[string]string{"ID": "default"}, "", 400)
	list := do("GET", adminPath+"accounts", nil, "", 200)
	if strings.Contains(list, "session=") || strings.Contains(list, "__puus=") || strings.Contains(list, "fixture-kps") {
		t.Fatal("credential leak")
	}
	do("POST", adminPath+"logout", map[string]string{}, a.ID, 204)
	do("GET", adminPath+"status", nil, "default", 401)
}
func TestMultiAccountSTRMIsolationAndDisable(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "second")
	primary, extra := m.get("default"), m.get(a.ID)
	var wg sync.WaitGroup
	for _, e := range []*accountRuntime{primary, extra} {
		wg.Add(1)
		go func(e *accountRuntime) { defer wg.Done(); e.panel.scan(t.Context(), e.output) }(e)
	}
	wg.Wait()
	oldToken := primary.lib.token("same-fid")
	newToken := extra.lib.token("same-fid")
	if oldToken == newToken {
		t.Fatal("account playback keys not separated")
	}
	old, _ := os.ReadFile(filepath.Join(primary.output, "同名影片.strm"))
	newSTRM, _ := os.ReadFile(filepath.Join(extra.output, "同名影片.strm"))
	if string(old) != primary.lib.conf.Base+"/v/"+oldToken+"\n" || !strings.Contains(string(newSTRM), "/a/"+a.ID+"/v/"+newToken) {
		t.Fatal("legacy or new STRM path wrong")
	}
	do("GET", "/v/"+oldToken, nil, "", 302)
	do("GET", "/a/"+a.ID+"/v/"+newToken, nil, "", 302)
	do("GET", "/a/"+a.ID+"/v/"+oldToken, nil, "", 404)
	do("GET", "/v/"+newToken, nil, "", 404)
	a.Enabled = false
	do("POST", adminPath+"accounts/save", a, "", 204)
	do("GET", "/a/"+a.ID+"/v/"+newToken, nil, "", 404)
	do("GET", "/v/"+oldToken, nil, "", 302)
	if extra.lib.drive.allowed() {
		t.Fatal("old account runtime still authorized")
	}
	if _, e := os.Stat(filepath.Join(extra.output, "同名影片.strm")); e != nil {
		t.Fatal("disabled account STRM lost", e)
	}
	do("POST", adminPath+"accounts/remove", map[string]string{"ID": a.ID}, "", 204)
	if _, e := os.Stat(extra.folder); e != nil {
		t.Fatal("removed account config should be retained", e)
	}
	if m.get("default") != primary {
		t.Fatal("other account restarted")
	}
}
func TestMultiAccountCredentialsAndSettingsStayIndependent(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "second")
	primary := m.get("default")
	extra := m.get(a.ID)
	do("POST", adminPath+"settings", preferences{Minutes: 30, Automatic: false, Quality: "high"}, a.ID, 204)
	if primary.panel.prefs.Minutes == 30 || extra.panel.prefs.Minutes != 30 {
		t.Fatal("scan settings mixed")
	}
	do("POST", adminPath+"account/mobile", map[string]string{"URL": mobileFixture}, a.ID, 204)
	if _, e := os.Stat(filepath.Join(m.state, mobileFile)); !os.IsNotExist(e) {
		t.Fatal("mobile credential written to primary")
	}
	if a, e := loadMobile(extra.folder); e != nil || a == nil {
		t.Fatal("mobile credential not saved", e)
	}
	if e := m.reload(a.ID); e != nil {
		t.Fatal(e)
	}
	if m.get(a.ID).lib.drive.mobile == nil || primary.lib.drive.mobile != nil || m.get("default") != primary {
		t.Fatal("credential or runtime mixed")
	}
	do("POST", adminPath+"runtime", runtimeSettings{Root: "new-root", Base: m.base.Video.Base}, a.ID, 204)
	if e := m.reload(a.ID); e != nil {
		t.Fatal(e)
	}
	if m.get(a.ID).lib.root != "new-root" || primary.lib.root != "root" {
		t.Fatal("remote roots mixed")
	}
	if strings.Contains(do("GET", adminPath+"accounts", nil, "", 200), "fixture-kps") {
		t.Fatal("secret exposed")
	}
}
func TestMultiAccountRegistryAndPlaybackRestore(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "second")
	for _, e := range m.snapshot() {
		e.panel.scan(t.Context(), e.output)
	}
	primaryToken, extraToken := m.get("default").lib.token("same-fid"), m.get(a.ID).lib.token("same-fid")
	m.close()
	again, e := newAccountManager(m.base, m.state, m.primaryOutput, m.extraOutput, m.mounted, m.makeDrive)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(again.close)
	for _, e := range again.snapshot() {
		if err := e.lib.restore(e.output); err != nil {
			t.Fatal(err)
		}
	}
	if len(again.snapshot()) != 2 {
		t.Fatal("registry not restored")
	}
	do = loginManager(t, again)
	do("GET", "/v/"+primaryToken, nil, "", 302)
	do("GET", "/a/"+a.ID+"/v/"+extraToken, nil, "", 302)
	if again.get(a.ID).panel.prefs.Minutes != m.get(a.ID).panel.prefs.Minutes {
		t.Fatal("settings changed")
	}
}
func TestMultiAccountFailuresDoNotBlockOthers(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "bad", "bad")
	bad := m.get(a.ID)
	bad.lib.drive.client.Transport = transport(func(*http.Request) *http.Response { return reply(401, "") })
	bad.panel.scan(t.Context(), bad.output)
	good := m.get("default")
	good.panel.scan(t.Context(), good.output)
	if len(good.panel.items) != 1 || len(bad.panel.items) != 0 {
		t.Fatal("account scans mixed")
	}
	do("GET", "/v/"+good.lib.token("same-fid"), nil, "", 302)
	do("POST", adminPath+"check", map[string]string{}, a.ID, 502)
}
func TestMultiAccountLimitAndRegistryValidation(t *testing.T) {
	m := managerFixture(t)
	reg := m.registry
	for i := 1; i < maxAccounts; i++ {
		id := randomHex()[:16]
		reg.Accounts = append(reg.Accounts, accountMeta{ID: id, Name: id, Mount: id, Enabled: false})
	}
	if validateRegistry(reg) != nil {
		t.Fatal("valid registry rejected")
	}
	m.registry = reg
	do := loginManager(t, m)
	do("POST", adminPath+"accounts/create", map[string]string{"Name": "overflow", "Mount": "overflow"}, "", 400)
	reg.Accounts = append(reg.Accounts, accountMeta{ID: randomHex()[:16], Name: "overflow", Mount: "overflow", Enabled: true})
	if validateRegistry(reg) == nil {
		t.Fatal("limit ignored")
	}
	reg = m.registry
	reg.Accounts[1].Mount = "主账号"
	if validateRegistry(reg) == nil {
		t.Fatal("duplicate mount accepted")
	}
}
func TestMultiAccountReloadWaitsForCredentialRefresh(t *testing.T) {
	m := managerFixture(t)
	old := m.get("default")
	entered, release := make(chan struct{}), make(chan struct{})
	old.lib.drive.client.Transport = transport(func(*http.Request) *http.Response {
		close(entered)
		<-release
		res := reply(200, `{"data":{"list":[]}}`)
		res.Header.Set("Set-Cookie", "__puus=renewed; Path=/")
		return res
	})
	readDone := make(chan struct{})
	go func() { defer close(readDone); _, _ = old.lib.drive.list(t.Context(), "root", true) }()
	<-entered
	reloaded := make(chan struct{})
	go func() { defer close(reloaded); _ = m.reload("default") }()
	select {
	case <-reloaded:
		t.Fatal("reload did not wait for in-flight credential refresh")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-readDone
	<-reloaded
	if !strings.Contains(m.get("default").lib.drive.cookie, "__puus=renewed") {
		t.Fatal("refreshed credential lost during reload")
	}
}

func TestMultiAccountSchedulersAndScopedReload(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "second")
	primary, extra := m.get("default"), m.get(a.ID)
	stop, e := m.start("127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(stop)
	wait := func(p *panel) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			p.mu.RLock()
			done := len(p.runs) > 0 && !p.running
			p.mu.RUnlock()
			if done {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("account scheduler did not complete")
	}
	wait(primary.panel)
	wait(extra.panel)
	a.Name = "renamed"
	do("POST", adminPath+"accounts/save", a, "", 204)
	current := m.get(a.ID)
	wait(current.panel)
	if current == extra || m.get("default") != primary {
		t.Fatal("reload affected the wrong account")
	}
	select {
	case <-extra.done:
	default:
		t.Fatal("old scheduler still running")
	}
	primary.panel.mu.RLock()
	runs := len(primary.panel.runs)
	primary.panel.mu.RUnlock()
	if runs != 1 {
		t.Fatal("other account rescanned during scoped reload", runs)
	}
}

func TestSingleAccountUpgradePreservesCredentialsAndSTRM(t *testing.T) {
	legacy, c := webFixture(t)
	output := t.TempDir()
	legacy.scan(t.Context(), output)
	oldToken, oldScope := legacy.l.token("alpha"), legacy.l.scope()
	oldFile, e := os.ReadFile(filepath.Join(output, "旅行.strm"))
	if e != nil {
		t.Fatal(e)
	}
	base := Config{Root: legacy.l.root, Cookie: legacy.l.drive.cookie, AuthFolder: c.AuthFolder, Video: legacy.l.conf, UID: 1000}
	factory := func(cookie string) *Drive {
		d := newDrive(cookie)
		d.client.Transport = legacy.l.drive.client.Transport
		return d
	}
	m, e := newAccountManager(base, legacy.folder, output, t.TempDir(), legacy.mounted, factory)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(m.close)
	primary := m.get("default")
	if primary.lib.token("alpha") != oldToken || primary.lib.scope() != oldScope || primary.lib.drive.cookie != legacy.l.drive.cookie {
		t.Fatal("migration changed identity, credentials or playback key")
	}
	if e = primary.lib.restore(output); e != nil {
		t.Fatal(e)
	}
	do := loginManager(t, m)
	do("GET", "/v/"+oldToken, nil, "", 302)
	primary.panel.scan(t.Context(), output)
	now, e := os.ReadFile(filepath.Join(output, "旅行.strm"))
	if e != nil || string(now) != string(oldFile) {
		t.Fatal("legacy STRM rewritten during migration", e)
	}
}
