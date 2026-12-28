package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAdminUsername = "admin"
const testAdminPassword = "Test-only-Admin#2026"

var fixtureAdminOnce sync.Once
var fixtureAdminRecord adminCredentials
var fixtureAdminError error

func fixtureAdmin(t *testing.T, folder string) {
	t.Helper()
	fixtureAdminOnce.Do(func() {
		fixtureAdminRecord, fixtureAdminError = makeAdminCredentials(testAdminUsername, testAdminPassword)
	})
	if fixtureAdminError != nil {
		t.Fatal(fixtureAdminError)
	}
	a := fixtureAdminRecord
	a.Revision = randomHex()
	if e := saveAdminCredentials(folder, a, ""); e != nil {
		t.Fatal(e)
	}
}
func testLoginData(_ Config) map[string]string {
	return map[string]string{"Username": testAdminUsername, "Password": testAdminPassword}
}
func testLogin(c Config) string { b, _ := json.Marshal(testLoginData(c)); return string(b) }

func TestAdminPasswordRecordAndValidation(t *testing.T) {
	folder := t.TempDir()
	fixtureAdmin(t, folder)
	a, e := loadAdminCredentials(folder)
	if e != nil {
		t.Fatal(e)
	}
	if !a.matches(testAdminUsername, testAdminPassword) || a.matches(testAdminUsername, "wrong") || a.matches("another", testAdminPassword) {
		t.Fatal("password validation")
	}
	b, e := os.ReadFile(filepath.Join(folder, adminAuthFile))
	if e != nil || strings.Contains(string(b), testAdminPassword) {
		t.Fatal("plaintext password stored", e)
	}
	if validAdminUsername("../admin") || validAdminPassword("short") || validAdminPassword("long-enough-password\n") || !validAdminPassword("  long password with spaces  ") {
		t.Fatal("credential input validation")
	}
	if _, e = makeAdminCredentials("bad/name", testAdminPassword); e == nil {
		t.Fatal("invalid username accepted")
	}
	if _, e = makeAdminCredentials(testAdminUsername, "short"); e == nil {
		t.Fatal("weak password accepted")
	}
}
func TestAdminPasswordLoginRejectsLegacyKey(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("POST", adminPath+"login", `{"Key":"old-management-key"}`, 400)
	do("POST", adminPath+"login", `{"Username":"unknown","Password":"Test-only-Admin#2026"}`, 401)
	do("POST", adminPath+"login", testLogin(c), 204)
	b := do("GET", adminPath+"auth/profile", "", 200)
	if !strings.Contains(b, `"Username":"admin"`) || strings.Contains(b, "Hash") || strings.Contains(b, "Salt") {
		t.Fatal("unsafe profile", b)
	}
}
func TestAdminPasswordChangeInvalidatesAllSessions(t *testing.T) {
	p, c := webFixture(t)
	first, second := webClient(t, p), webClient(t, p)
	first("POST", adminPath+"login", testLogin(c), 204)
	second("POST", adminPath+"login", testLogin(c), 204)
	old, _ := os.ReadFile(filepath.Join(p.folder, adminAuthFile))
	first("POST", adminPath+"auth/password", `{"Username":"owner","CurrentPassword":"wrong","Password":"New-test-password#2026"}`, 403)
	now, _ := os.ReadFile(filepath.Join(p.folder, adminAuthFile))
	if string(now) != string(old) {
		t.Fatal("failed update changed credentials")
	}
	first("POST", adminPath+"auth/password", `{"Username":"owner","CurrentPassword":"Test-only-Admin#2026","Password":"New-test-password#2026"}`, 204)
	first("GET", adminPath+"status", "", 401)
	second("GET", adminPath+"status", "", 401)
	first("POST", adminPath+"login", testLogin(c), 401)
	first("POST", adminPath+"login", `{"Username":"owner","Password":"New-test-password#2026"}`, 204)
	first("GET", adminPath+"status", "", 200)
}
func TestLocalAdminResetRevokesExistingSessions(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("POST", adminPath+"login", testLogin(c), 204)
	if e := setAdminFromReader(p.folder, strings.NewReader("restored\nRecovered-test-password#2026\n")); e != nil {
		t.Fatal(e)
	}
	do("GET", adminPath+"status", "", 401)
	do("POST", adminPath+"login", `{"Username":"restored","Password":"Recovered-test-password#2026"}`, 204)
}
func TestAdminResetDoesNotOverwriteConcurrentUpdate(t *testing.T) {
	folder := t.TempDir()
	fixtureAdmin(t, folder)
	old, _ := loadAdminCredentials(folder)
	next := old
	next.Revision = randomHex()
	next.Username = "next-owner"
	if e := saveAdminCredentials(folder, next, old.Revision); e != nil {
		t.Fatal(e)
	}
	stale := old
	stale.Revision = randomHex()
	if e := saveAdminCredentials(folder, stale, old.Revision); e == nil {
		t.Fatal("stale update accepted")
	}
	current, _ := loadAdminCredentials(folder)
	if current.Username != "next-owner" {
		t.Fatal("new administrator overwritten")
	}
}
func TestMissingOrCorruptAdminConfigurationFailsClosed(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	if e := os.Remove(filepath.Join(p.folder, adminAuthFile)); e != nil {
		t.Fatal(e)
	}
	do("POST", adminPath+"login", testLogin(c), 503)
	if e := os.WriteFile(filepath.Join(p.folder, adminAuthFile), []byte(`{"Username":"admin","Password":"plaintext"}`), 0600); e != nil {
		t.Fatal(e)
	}
	do("POST", adminPath+"login", testLogin(c), 503)
	do("GET", adminPath+"accounts", "", 401)
}
func TestAdminLoginRateLimit(t *testing.T) {
	p, _ := webFixture(t)
	do := webClient(t, p)
	p.mu.Lock()
	p.attempts = 12
	p.window = time.Now().Add(time.Minute)
	p.mu.Unlock()
	do("POST", adminPath+"login", `{"Username":"admin","Password":"wrong"}`, 429)
}

func TestAdministratorLoginIsGlobalAcrossCloudAccounts(t *testing.T) {
	m := managerFixture(t)
	do := loginManager(t, m)
	a := createManagedAccount(t, do, "second", "second")
	oldEpoch := m.get("default").lib.epoch
	do("POST", adminPath+"auth/password", map[string]string{"Username": "owner", "CurrentPassword": testAdminPassword, "Password": "Global-new-password#2026"}, a.ID, 204)
	do("GET", adminPath+"accounts", nil, "", 401)
	do("POST", adminPath+"login", map[string]string{"Username": "owner", "Password": "Global-new-password#2026"}, "", 204)
	do("GET", adminPath+"status", nil, a.ID, 200)
	if e := m.reload("default"); e != nil {
		t.Fatal(e)
	}
	do("GET", adminPath+"accounts", nil, "", 200)
	if m.get("default").lib.epoch != oldEpoch {
		t.Fatal("admin password change altered cloud credentials")
	}
	if _, e := os.Stat(filepath.Join(m.get(a.ID).folder, adminAuthFile)); !os.IsNotExist(e) {
		t.Fatal("administrator credentials were stored in a cloud account")
	}
}
func TestAdminInputProtocolAndCorruptHash(t *testing.T) {
	folder := t.TempDir()
	for _, raw := range []string{"", "admin\n", "admin\nshort\n", "admin\nValid-test-password#2026\nextra\n"} {
		if e := setAdminFromReader(folder, strings.NewReader(raw)); e == nil {
			t.Fatal("invalid local input accepted")
		}
	}
	fixtureAdmin(t, folder)
	a, _ := loadAdminCredentials(folder)
	a.Iterations = 1
	b, _ := json.Marshal(a)
	if e := os.WriteFile(filepath.Join(folder, adminAuthFile), b, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := loadAdminCredentials(folder); e == nil {
		t.Fatal("unexpected password parameters accepted")
	}
}
