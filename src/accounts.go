package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const accountsFile = "accounts.json"
const accountNamespace = "@accounts"
const maxAccounts = 20

var accountInactive = errors.New("账号已停用或配置已更新，请启用或刷新后重试")

type accountMeta struct {
	ID, Name, Mount string
	Enabled         bool
}
type accountRegistry struct {
	Version  int
	Accounts []accountMeta
}
type accountRuntime struct {
	meta                    accountMeta
	panel                   *panel
	lib                     *Library
	cfg                     Config
	folder, output, problem string
	cancel                  context.CancelFunc
	done                    chan struct{}
}
type accountManager struct {
	mu                                sync.RWMutex
	editMu                            sync.Mutex
	registry                          accountRegistry
	entries                           map[string]*accountRuntime
	base                              Config
	state, primaryOutput, extraOutput string
	mounted                           func() (bool, error)
	makeDrive                         func(string) *Drive
	front                             *panel
	ctx                               context.Context
	cancel                            context.CancelFunc
	running, closed                   bool
	transferMu                        sync.Mutex
	transfers                         map[string]*transferStore
	watchMu                           sync.Mutex
	watchState                        *watchManager
}

func validAccountID(id string) bool {
	if id == "default" {
		return true
	}
	if len(id) != 16 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func validAccountMeta(a accountMeta) bool {
	return validAccountID(a.ID) && validAccountName(a.Name) && validMountName(a.Mount)
}
func validAccountName(s string) bool {
	return strings.TrimSpace(s) == s && s != "" && len(s) <= 120 && strings.IndexFunc(s, unicode.IsControl) < 0
}
func validMountName(s string) bool {
	return validAccountName(s) && s != "." && s != ".." && !strings.ContainsAny(s, "/\\<>:\"|?*") && !strings.HasSuffix(s, ".")
}
func validateRegistry(r accountRegistry) error {
	if r.Version != 1 || len(r.Accounts) < 1 || len(r.Accounts) > maxAccounts {
		return malformed
	}
	ids, mounts := map[string]bool{}, map[string]bool{}
	for _, a := range r.Accounts {
		key := strings.ToLower(a.Mount)
		if !validAccountMeta(a) || ids[a.ID] || mounts[key] {
			return malformed
		}
		ids[a.ID], mounts[key] = true, true
	}
	if !ids["default"] {
		return malformed
	}
	return nil
}
func newAccountManager(c Config, state, primaryOutput, extraOutput string, mounted func() (bool, error), factory func(string) *Drive) (*accountManager, error) {
	c.AuthFolder = state
	ctx, cancel := context.WithCancel(context.Background())
	m := &accountManager{base: c, state: state, primaryOutput: primaryOutput, extraOutput: extraOutput, mounted: mounted, makeDrive: factory, entries: map[string]*accountRuntime{}, ctx: ctx, cancel: cancel}
	m.registry = accountRegistry{Version: 1, Accounts: []accountMeta{{ID: "default", Name: "主账号", Mount: "主账号", Enabled: true}}}
	b, e := os.ReadFile(filepath.Join(state, accountsFile))
	if e == nil {
		if json.Unmarshal(b, &m.registry) != nil || validateRegistry(m.registry) != nil {
			cancel()
			return nil, errors.New("多账号配置无效，请检查 state/accounts.json")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		cancel()
		return nil, e
	} else if e = m.saveRegistry(m.registry); e != nil {
		cancel()
		return nil, e
	}
	for _, a := range m.registry.Accounts {
		m.entries[a.ID] = m.build(a)
	}
	primary := m.entries["default"]
	if primary.panel == nil {
		cancel()
		return nil, errors.New("主账号配置无法读取，请检查原有 state 配置和权限")
	}
	m.front = primary.panel
	return m, nil
}
func (m *accountManager) saveRegistry(r accountRegistry) error {
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	dir, e := os.OpenRoot(m.state)
	if e != nil {
		return e
	}
	defer dir.Close()
	return atomicWrite(dir, accountsFile, b, 0600)
}
func (m *accountManager) build(a accountMeta) *accountRuntime {
	e := &accountRuntime{meta: a, cfg: m.base, cancel: func() {}, done: make(chan struct{})}
	close(e.done)
	e.folder, e.output = m.state, m.primaryOutput
	if a.ID != "default" {
		e.folder = filepath.Join(m.state, "accounts", a.ID)
		e.output = filepath.Join(m.extraOutput, a.ID)
		e.cfg.Cookie = "unconfigured=1"
		e.cfg.Mobile = nil
		e.cfg.Root = "0"
		mac := hmac.New(sha256.New, m.base.Video.Key)
		mac.Write([]byte("account\x00" + a.ID))
		e.cfg.Video.Key = mac.Sum(nil)
	}
	for _, folder := range []string{e.folder, e.output} {
		if err := os.MkdirAll(folder, 0700); err != nil {
			e.problem = "无法创建账号数据目录，请检查权限"
			return e
		}
		if st, err := os.Lstat(folder); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			e.problem = "账号数据目录无效，不能使用符号链接"
			return e
		}
	}
	mode := os.FileMode(0700)
	if e.cfg.Shared {
		mode = 0755
	}
	if err := os.Chmod(e.output, mode); err != nil {
		e.problem = "无法设置账号 STRM 目录权限"
		return e
	}
	if b, err := os.ReadFile(filepath.Join(e.folder, "account.cookie")); err == nil {
		e.cfg.Cookie = string(b)
	} else if !errors.Is(err, os.ErrNotExist) {
		e.problem = "无法读取账号凭据"
		return e
	}
	var err error
	if e.cfg.Mobile, err = loadMobile(e.folder); err != nil {
		e.problem = "手机凭据文件无效"
		return e
	}
	if err = e.cfg.validate(); err != nil {
		e.problem = "账号配置无效"
		return e
	}
	if err = applyRuntime(&e.cfg, e.folder); err != nil {
		e.problem = "账号目录或播放地址配置无效"
		return e
	}
	d := m.makeDrive(e.cfg.Cookie)
	d.lifecycle, d.revoke = context.WithCancel(m.ctx)
	d.mobile = e.cfg.Mobile
	e.lib = newLibrary(d, e.cfg)
	d.video = e.lib
	e.lib.accountID = a.ID
	e.panel, err = newPanel(e.lib, e.cfg, e.folder, m.mounted)
	if err != nil {
		e.problem = "无法读取账号设置，请检查配置文件和权限"
		return e
	}
	e.lib.panel = e.panel
	e.panel.manager = m
	e.panel.accountID = a.ID
	e.panel.restart = func() {
		if err := m.reload(a.ID); err != nil {
			report("账号重新加载失败", a.ID)
		}
	}
	d.allowed = func() bool {
		m.mu.RLock()
		defer m.mu.RUnlock()
		current := m.entries[a.ID]
		return current == e && current.meta.Enabled
	}
	return e
}
func (m *accountManager) get(id string) *accountRuntime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.entries[id]
}
func (m *accountManager) snapshot() []*accountRuntime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := make([]*accountRuntime, 0, len(m.registry.Accounts))
	for _, a := range m.registry.Accounts {
		if e := m.entries[a.ID]; e != nil {
			list = append(list, e)
		}
	}
	return list
}
func (m *accountManager) startEntry(e *accountRuntime) {
	if e.lib == nil || e.panel == nil {
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	e.cancel = cancel
	e.done = make(chan struct{})
	go func() {
		defer close(e.done)
		if err := e.lib.restore(e.output); err != nil {
			report("无法恢复账号播放索引", e.meta.ID)
		}
		if e.meta.Enabled {
			e.panel.schedule(ctx, e.output)
		}
	}()
}
func (m *accountManager) replaceLocked(id string) {
	old := m.get(id)
	if old == nil {
		return
	}
	m.mu.RLock()
	var meta accountMeta
	for _, a := range m.registry.Accounts {
		if a.ID == id {
			meta = a
			break
		}
	}
	m.mu.RUnlock()
	if old.lib != nil && old.lib.drive.revoke != nil {
		old.lib.drive.revoke()
	}
	old.cancel()
	<-old.done
	if old.lib != nil {
		old.lib.drive.useMu.Lock()
		defer old.lib.drive.useMu.Unlock()
	}
	fresh := m.build(meta)
	m.mu.Lock()
	m.entries[id] = fresh
	m.mu.Unlock()
	if m.running {
		m.startEntry(fresh)
	}
}
func (m *accountManager) reload(id string) error {
	m.editMu.Lock()
	defer m.editMu.Unlock()
	if m.closed {
		return nil
	}
	if m.get(id) == nil {
		return os.ErrNotExist
	}
	m.replaceLocked(id)
	return nil
}
func (m *accountManager) close() {
	m.editMu.Lock()
	defer m.editMu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.cancel()
	for _, e := range m.snapshot() {
		e.cancel()
		<-e.done
	}
	m.watchMu.Lock()
	watch := m.watchState
	m.watchMu.Unlock()
	if watch != nil {
		watch.wait()
	}
}
func (m *accountManager) start(addr string) (func(), error) {
	ln, e := net.Listen("tcp4", addr)
	if e != nil {
		return nil, e
	}
	server := &http.Server{Handler: m, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 35 * time.Second, MaxHeaderBytes: 16 << 10}
	m.editMu.Lock()
	m.running = true
	for _, entry := range m.snapshot() {
		m.startEntry(entry)
	}
	m.editMu.Unlock()
	if watch, err := m.front.watches(); err == nil {
		watch.start(m.ctx)
	} else {
		report("追剧配置无法读取，自动追剧未启动")
	}
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			report("多账号 Web 服务异常退出")
		}
	}()
	return func() { server.Close(); m.close() }, nil
}
func (m *accountManager) scanAll() {
	for _, e := range m.snapshot() {
		if e.panel != nil && e.meta.Enabled {
			select {
			case e.panel.trigger <- struct{}{}:
			default:
			}
		}
	}
}

func (m *accountManager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, adminPath) {
		m.front.ServeHTTP(w, r)
		return
	}
	if r.URL.Path == "/health" && (r.Method == "GET" || r.Method == "HEAD") {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(204)
		return
	}
	id := "default"
	if strings.HasPrefix(r.URL.Path, "/a/") {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/a/"), "/", 2)
		if len(parts) != 2 || !validAccountID(parts[0]) || !strings.HasPrefix(parts[1], "v/") {
			http.NotFound(w, r)
			return
		}
		id = parts[0]
		copy := r.Clone(r.Context())
		u := *r.URL
		copy.URL = &u
		copy.URL.Path = "/" + parts[1]
		r = copy
	}
	e := m.get(id)
	if e == nil || !e.meta.Enabled || e.lib == nil {
		http.NotFound(w, r)
		return
	}
	e.lib.ServeHTTP(w, r)
}
func (m *accountManager) accountList() []map[string]any {
	var out []map[string]any
	for _, e := range m.snapshot() {
		row := map[string]any{"ID": e.meta.ID, "Name": e.meta.Name, "Mount": e.meta.Mount, "Enabled": e.meta.Enabled, "MountPath": "mount/Quark/" + accountNamespace + "/" + e.meta.Mount, "Error": e.problem, "Root": "0", "Count": 0, "Account": false, "Mobile": false}
		row["STRMPath"] = "strm-accounts/" + e.meta.ID
		if e.meta.ID == "default" {
			row["STRMPath"] = "strm/"
		}
		if e.panel != nil {
			p := e.panel
			p.mu.RLock()
			row["Count"] = len(p.items)
			row["Running"] = p.running || p.queued
			p.mu.RUnlock()
			d := e.lib.drive
			d.lock.RLock()
			row["Mobile"] = d.mobile != nil
			row["Account"] = d.mobile != nil || d.cookie != "" && !strings.Contains(d.cookie, "unconfigured=1")
			d.lock.RUnlock()
			row["Root"] = e.lib.root
		}
		out = append(out, row)
	}
	return out
}
func (m *accountManager) admin(w http.ResponseWriter, r *http.Request, op, owner string) {
	switch op {
	case "GET accounts":
		sendJSON(w, 200, m.accountList())
		return
	case "POST accounts/create":
		m.createAccount(w, r)
		return
	case "POST accounts/save":
		m.saveAccount(w, r)
		return
	case "POST accounts/remove":
		m.removeAccount(w, r)
		return
	}
	id := r.Header.Get("X-QuarkMount-Account")
	if id == "" {
		id = "default"
	}
	e := m.get(id)
	if e == nil {
		http.Error(w, "账号不存在，请刷新账号列表", 404)
		return
	}
	if e.panel == nil {
		http.Error(w, "该账号配置无法读取，可在账号管理中停用或移除；其他账号不受影响", 503)
		return
	}
	if op == "POST scan" && !e.meta.Enabled {
		http.Error(w, accountInactive.Error(), 409)
		return
	}
	e.panel.operation(w, r, op, owner)
}
func (m *accountManager) createAccount(w http.ResponseWriter, r *http.Request) {
	var req struct{ Name, Mount string }
	if !readJSON(w, r, &req) || !validAccountName(req.Name) || !validMountName(req.Mount) {
		http.Error(w, "名称不能为空，挂载目录须为不含路径分隔符的有效目录名，最长 120 字节", 400)
		return
	}
	m.editMu.Lock()
	defer m.editMu.Unlock()
	if m.closed {
		http.Error(w, "服务正在退出", 503)
		return
	}
	m.mu.RLock()
	reg := accountRegistry{Version: 1, Accounts: append([]accountMeta(nil), m.registry.Accounts...)}
	m.mu.RUnlock()
	if len(reg.Accounts) >= maxAccounts {
		http.Error(w, "最多支持 20 个账号", 400)
		return
	}
	a := accountMeta{ID: randomHex()[:16], Name: req.Name, Mount: req.Mount, Enabled: true}
	reg.Accounts = append(reg.Accounts, a)
	if validateRegistry(reg) != nil {
		http.Error(w, "挂载目录名不能与其他账号重复", 409)
		return
	}
	e := m.build(a)
	if e.panel == nil {
		http.Error(w, e.problem, 500)
		return
	}
	if m.saveRegistry(reg) != nil {
		http.Error(w, "无法保存账号列表，请检查 state 权限", 500)
		return
	}
	m.mu.Lock()
	m.registry = reg
	m.entries[a.ID] = e
	m.mu.Unlock()
	if m.running {
		m.startEntry(e)
	}
	sendJSON(w, 201, a)
}
func (m *accountManager) saveAccount(w http.ResponseWriter, r *http.Request) {
	var req accountMeta
	if !readJSON(w, r, &req) || !validAccountMeta(req) {
		http.Error(w, "账号名称或挂载目录名无效", 400)
		return
	}
	m.editMu.Lock()
	defer m.editMu.Unlock()
	if m.closed {
		http.Error(w, "服务正在退出", 503)
		return
	}
	m.mu.RLock()
	reg := accountRegistry{Version: 1, Accounts: append([]accountMeta(nil), m.registry.Accounts...)}
	m.mu.RUnlock()
	found := false
	for i, a := range reg.Accounts {
		if a.ID == req.ID {
			reg.Accounts[i] = req
			found = true
		}
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if validateRegistry(reg) != nil {
		http.Error(w, "挂载目录名不能与其他账号重复", 409)
		return
	}
	if m.saveRegistry(reg) != nil {
		http.Error(w, "保存失败，请检查 state 权限", 500)
		return
	}
	m.mu.Lock()
	m.registry = reg
	m.mu.Unlock()
	m.replaceLocked(req.ID)
	w.WriteHeader(204)
}
func (m *accountManager) removeAccount(w http.ResponseWriter, r *http.Request) {
	var req struct{ ID string }
	if !readJSON(w, r, &req) || !validAccountID(req.ID) || req.ID == "default" {
		http.Error(w, "主账号不能移除，可以停用；请选择一个附加账号", 400)
		return
	}
	m.editMu.Lock()
	defer m.editMu.Unlock()
	old := m.get(req.ID)
	if old == nil {
		http.NotFound(w, r)
		return
	}
	m.mu.RLock()
	reg := accountRegistry{Version: 1}
	for _, a := range m.registry.Accounts {
		if a.ID != req.ID {
			reg.Accounts = append(reg.Accounts, a)
		}
	}
	m.mu.RUnlock()
	if m.saveRegistry(reg) != nil {
		http.Error(w, "无法保存账号列表", 500)
		return
	}
	if old.lib != nil && old.lib.drive.revoke != nil {
		old.lib.drive.revoke()
	}
	old.cancel()
	<-old.done
	m.mu.Lock()
	m.registry = reg
	delete(m.entries, req.ID)
	m.mu.Unlock()
	m.transferMu.Lock()
	delete(m.transfers, req.ID)
	m.transferMu.Unlock()
	w.WriteHeader(204)
}
func (m *accountManager) mountedAccounts() []*accountRuntime {
	var out []*accountRuntime
	for _, e := range m.snapshot() {
		if e.meta.Enabled && e.lib != nil && e.panel != nil {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].meta.Mount < out[j].meta.Mount })
	return out
}
