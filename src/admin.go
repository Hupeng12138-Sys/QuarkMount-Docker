package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var dashboard string

const adminPath = "/api/admin/"
const sessionName = "qm_session"
const settingsFile = "preferences.json"

type preferences struct {
	Minutes   int
	Automatic bool
	Original  bool
	Quality   string
	HLSCompat bool
	Selection *directorySelection `json:",omitempty"`
}
type mediaItem struct {
	Name, Path, Token string
	Size, Updated     int64
	Trail             []string `json:",omitempty"`
}
type scanRecord struct {
	Started, Finished       int64
	Count, Changed, Skipped int
	Error                   string
}
type panel struct {
	manager              *accountManager
	accountID            string
	accountMu            sync.Mutex
	qr                   qrLogin
	restart              func()
	mu                   sync.RWMutex
	l                    *Library
	authFolder, folder   string
	shared               bool
	mounted              func() (bool, error)
	sessions             map[string]webSession
	attempts             int
	window               time.Time
	trigger, reset       chan struct{}
	prefs                preferences
	items                []mediaItem
	runs                 []scanRecord
	running, queued      bool
	started, next        int64
	found, dirs, skipped int
	plays                []playbackRecord
	capabilities         *capabilityReport
	scanCancel           context.CancelFunc
	selectionCommit      sync.Mutex
	resourceMu           sync.Mutex
	resourceBusy         bool
	resourceTransport    http.RoundTripper
	shareMu              sync.Mutex
	transfers            *transferStore
	discoveryMu          sync.Mutex
	discovery            *discoveryState
}

func newPanel(l *Library, c Config, folder string, mount func() (bool, error)) (*panel, error) {
	authFolder := c.AuthFolder
	if authFolder == "" {
		authFolder = folder
	}
	p := &panel{l: l, authFolder: authFolder, folder: folder, shared: c.Shared, mounted: mount, sessions: map[string]webSession{}, trigger: make(chan struct{}, 1), reset: make(chan struct{}, 1),
		prefs: preferences{Minutes: l.conf.Minutes, Automatic: true, Original: l.conf.Original, Selection: emptySelection(l.root)}}
	dir, e := os.OpenRoot(folder)
	if e != nil {
		return nil, errors.New("无法读取管理配置目录 state，请检查权限")
	}
	defer dir.Close()
	epoch, e := dir.ReadFile("account.epoch")
	if errors.Is(e, os.ErrNotExist) {
		epoch = []byte(randomHex())
		e = atomicWrite(dir, "account.epoch", epoch, 0600)
	}
	if decoded, err := hex.DecodeString(string(epoch)); e != nil || err != nil || len(decoded) != 32 {
		return nil, errors.New("账号索引标识无效，请检查 state/account.epoch")
	}
	l.epoch = string(epoch)
	b, e := dir.ReadFile(settingsFile)
	if e == nil {
		if json.Unmarshal(b, &p.prefs) != nil || !p.prefs.valid() {
			return nil, errors.New("state/preferences.json 设置无效")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, errors.New("读取管理配置失败")
	}
	l.drive.saveCookie = func(cookie string) error {
		p.accountMu.Lock()
		defer p.accountMu.Unlock()
		epoch, e := os.ReadFile(p.folder + "/account.epoch")
		if e != nil {
			return e
		}
		if string(epoch) != l.epoch {
			return nil
		} // A new account is pending restart.
		return p.writeState("account.cookie", []byte(cookie))
	}
	return p, nil
}
func (s preferences) valid() bool {
	return s.Minutes >= 5 && s.Minutes <= 10080 && validQuality(s.Quality) && s.Selection.valid()
}
func (l *Library) original() bool {
	if l.panel == nil {
		return l.conf.Original
	}
	l.panel.mu.RLock()
	defer l.panel.mu.RUnlock()
	return l.panel.prefs.Original
}
func (p *panel) progress(n int) { p.mu.Lock(); p.found = n; p.dirs++; p.mu.Unlock() }
func (p *panel) publish(items []mediaItem, files map[string]string, skipped int) {
	list := items[:0]
	for _, m := range items {
		if _, ok := files[m.Path]; ok {
			list = append(list, m)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Updated == list[j].Updated {
			return list[i].Path < list[j].Path
		}
		return list[i].Updated > list[j].Updated
	})
	p.mu.Lock()
	selection := p.prefs.Selection
	if selection == nil || selection.Root != p.l.root {
		selection = p.l.emptySelection
	}
	visible := make([]mediaItem, 0, len(list))
	for _, m := range list {
		if selection.inside(m.Trail) {
			visible = append(visible, m)
		}
	}
	p.items = visible
	p.skipped = skipped
	p.mu.Unlock()
}
func friendly(e error) string {
	if errors.Is(e, accountInactive) {
		return accountInactive.Error()
	}
	var upstream *providerError
	if errors.As(e, &upstream) {
		return describePlayback(e).Message + fmt.Sprintf("（状态 %d，错误码 %d）", upstream.Status, upstream.Code)
	}
	switch {
	case e == nil:
		return ""
	case errors.Is(e, expired):
		return "夸克拒绝访问，请检查登录凭据、账号权限或目录 ID。"
	case errors.Is(e, network):
		return "无法连接夸克，请检查网络和 DNS。"
	case errors.Is(e, malformed):
		return "夸克返回的数据不完整，请稍后重试。"
	case errors.Is(e, os.ErrPermission):
		return "无法写入 STRM 目录，请检查文件夹权限。"
	default:
		return "扫描未完成，请查看容器日志。"
	}
}
func (p *panel) scan(ctx context.Context, dir string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	p.scanCancel = cancel
	p.started = time.Now().UnixMilli()
	p.running = true
	p.queued = false
	p.next = 0
	p.found = 0
	p.dirs = 0
	p.skipped = 0
	p.mu.Unlock()
	n, w, e := p.l.sync(ctx, dir)
	if e == nil {
		report("STRM 扫描完成，视频总数", n, "，新建或更新", w)
	} else {
		report("STRM 扫描未完成", e)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.running = false
	p.scanCancel = nil
	p.runs = append([]scanRecord{{p.started, time.Now().UnixMilli(), n, w, p.skipped, friendly(e)}}, p.runs...)
	if len(p.runs) > 50 {
		p.runs = p.runs[:50]
	}
}
func (p *panel) schedule(ctx context.Context, dir string) {
	for ctx.Err() == nil {
		p.scan(ctx, dir)
		finished := time.Now()
	wait:
		for {
			p.mu.Lock()
			var timeout <-chan time.Time
			p.next = 0
			if p.prefs.Automatic && p.prefs.Selection != nil && p.prefs.Selection.Root == p.l.root && len(p.prefs.Selection.Folders) > 0 {
				next := finished.Add(time.Duration(p.prefs.Minutes) * time.Minute)
				p.next = next.UnixMilli()
				timeout = time.After(time.Until(next))
			}
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-p.reset:
				continue
			case <-timeout:
				break wait
			case <-p.trigger:
				break wait
			}
		}
	}
}
func (p *panel) save(s preferences) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Selection changes require ancestry validation through their own endpoint.
	s.Selection = p.prefs.Selection
	return p.writePreferencesLocked(s)
}
func (p *panel) writePreferencesLocked(s preferences) error {
	dir, e := os.OpenRoot(p.folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	b, e := json.Marshal(s)
	if e != nil {
		return e
	}
	if e = atomicWrite(dir, settingsFile, b, 0600); e != nil {
		return e
	}
	p.prefs = s
	select {
	case p.reset <- struct{}{}:
	default:
	}
	return nil
}
func (p *panel) status() any {
	mounted, e := p.mounted()
	p.mu.RLock()
	defer p.mu.RUnlock()
	p.l.drive.lock.RLock()
	isMobile := p.l.drive.mobile != nil
	connected := isMobile || (p.l.drive.cookie != "" && !strings.Contains(p.l.drive.cookie, "unconfigured=1"))
	p.l.drive.lock.RUnlock()
	status := map[string]any{"Mobile": isMobile, "Account": connected, "Mounted": mounted && e == nil, "Root": p.l.root, "Shared": p.shared, "Base": p.l.conf.Base, "Prefs": p.prefs, "Count": len(p.items), "Runs": p.runs, "Running": p.running || p.queued, "Started": p.started, "Next": p.next, "Found": p.found, "Dirs": p.dirs, "Capabilities": p.capabilities, "PlayPrefix": p.l.playPrefix(), "Enabled": true, "MountPath": "mount/Quark", "STRMPath": "strm/", "AccountID": "default", "AccountName": "主账号"}
	selected := p.prefs.Selection
	if selected == nil || selected.Root != p.l.root {
		selected = p.l.emptySelection
	}
	status["Selection"] = selected
	status["SelectionRootChanged"] = p.prefs.Selection != nil && p.prefs.Selection.Root != p.l.root
	if p.manager != nil {
		if entry := p.manager.get(p.accountID); entry != nil {
			status["Enabled"] = entry.meta.Enabled
			status["Mounted"] = mounted && e == nil && entry.meta.Enabled
			status["MountPath"] = "mount/Quark/" + accountNamespace + "/" + entry.meta.Mount
			status["AccountID"] = entry.meta.ID
			status["AccountName"] = entry.meta.Name
			if entry.meta.ID != "default" {
				status["STRMPath"] = "strm-accounts/" + entry.meta.ID
			}
		}
	}
	return status
}
func (p *panel) page(q string, page, size int) any {
	p.mu.RLock()
	items := p.items
	p.mu.RUnlock()
	q = strings.ToLower(strings.TrimSpace(q))
	if size < 1 || size > 100 {
		size = 15
	}
	if page < 1 {
		page = 1
	}
	total := 0
	out := make([]mediaItem, 0, size)
	for _, m := range items {
		if q != "" && !strings.Contains(strings.ToLower(m.Path), q) && !strings.Contains(strings.ToLower(m.Name), q) {
			continue
		}
		if total/size == page-1 {
			out = append(out, m)
		}
		total++
	}
	return map[string]any{"Total": total, "Items": out}
}
func randomHex() string { b := make([]byte, 32); rand.Read(b); return hex.EncodeToString(b) }
func sendJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
}
func (p *panel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/" && r.Method == "GET" {
		nonce := randomHex()
		digest := dashboardDigest()
		w.Header().Set("X-Yunqiao-Version", appVersion)
		w.Header().Set("X-Yunqiao-UI", digest)
		w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'", nonce))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.NewReplacer("__NONCE__", nonce, "__UI_DIGEST__", digest).Replace(dashboard))
		return
	}
	// Require an explicit same-origin request. No cross-origin grants.
	poster := r.Method == "GET" && r.URL.Path == adminPath+"discover/poster"
	if !poster && r.Header.Get("X-QuarkMount") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "拒绝跨站请求", 403)
		return
	}
	op := r.Method + " " + strings.TrimPrefix(r.URL.Path, adminPath)
	if op == "POST login" {
		p.login(w, r)
		return
	}
	cookie, err := r.Cookie(sessionName)
	if err != nil {
		http.Error(w, "请登录", 401)
		return
	}
	p.mu.RLock()
	session := p.sessions[cookie.Value]
	p.mu.RUnlock()
	if !session.Until.After(time.Now()) {
		http.Error(w, "登录已过期", 401)
		return
	}
	auth, e := loadAdminCredentials(p.authFolder)
	if e != nil || session.Revision != auth.Revision {
		p.mu.Lock()
		delete(p.sessions, cookie.Value)
		p.mu.Unlock()
		expireAdminCookie(w)
		http.Error(w, "管理账号已更新，请重新登录", 401)
		return
	}
	if op == "GET auth/profile" {
		sendJSON(w, 200, map[string]string{"Username": auth.Username})
		return
	}
	if op == "POST auth/password" {
		p.changeAdminPassword(w, r)
		return
	}
	if p.resourceOperation(w, r, op) {
		return
	}
	if p.discoverOperation(w, r, op) {
		return
	}
	if p.watchOperation(w, r, op) {
		return
	}
	if p.manager != nil && op != "POST logout" {
		p.manager.admin(w, r, op, cookie.Value)
		return
	}
	p.operation(w, r, op, cookie.Value)
}
func (p *panel) operation(w http.ResponseWriter, r *http.Request, op, owner string) {
	if p.transferOperation(w, r, op, owner) {
		return
	}
	switch op {
	case "GET selection":
		sendJSON(w, 200, p.selectionStatus())
	case "POST selection":
		p.saveSelection(w, r)
	case "POST capabilities":
		p.checkCapabilities(w, r)
	case "POST playback/check":
		p.checkVideo(w, r)
	case "GET playback/logs":
		p.mu.RLock()
		logs := append([]playbackRecord{}, p.plays...)
		p.mu.RUnlock()
		sendJSON(w, 200, logs)
	case "POST playback/settings":
		var req struct {
			Quality   string
			HLSCompat bool
		}
		if !readJSON(w, r, &req) || !validQuality(req.Quality) {
			http.Error(w, "请选择有效画质", 400)
			return
		}
		p.mu.RLock()
		prefs := p.prefs
		p.mu.RUnlock()
		prefs.Quality, prefs.HLSCompat = req.Quality, req.HLSCompat
		if p.save(prefs) != nil {
			http.Error(w, "保存失败，请检查 state 权限", 500)
			return
		}
		w.WriteHeader(204)
	case "POST account/mobile":
		p.importMobile(w, r)
	case "POST account/mobile/clear":
		p.clearMobile(w, r)
	case "POST account/qr", "POST account/poll", "POST account/cancel":
		p.account(w, r, op, owner)
	case "POST runtime":
		p.runtime(w, r)
	case "POST logout":
		p.mu.Lock()
		delete(p.sessions, owner)
		p.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: sessionName, Path: adminPath, MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		w.WriteHeader(204)
	case "GET status":
		sendJSON(w, 200, p.status())
	case "GET videos":
		args := r.URL.Query()
		page, _ := strconv.Atoi(args.Get("page"))
		size, _ := strconv.Atoi(args.Get("size"))
		sendJSON(w, 200, p.page(args.Get("q"), page, size))
	case "GET folders":
		id := r.URL.Query().Get("id")
		if !validID.MatchString(id) {
			http.Error(w, "目录 ID 无效", 400)
			return
		}
		entries, e := p.l.drive.list(r.Context(), id, false)
		if e != nil {
			http.Error(w, friendly(e), 502)
			return
		}
		type folder struct{ ID, Name string }
		out := []folder{}
		for _, v := range entries {
			if !v.File {
				out = append(out, folder{v.ID, v.Name})
			}
		}
		sendJSON(w, 200, out)
	case "POST settings":
		var req struct {
			Minutes             int
			Automatic, Original bool
			Quality             string
			HLSCompat           bool
		}
		if !readJSON(w, r, &req) {
			http.Error(w, "扫描间隔应为 5 至 10080 分钟", 400)
			return
		}
		prefs := preferences{Minutes: req.Minutes, Automatic: req.Automatic, Original: req.Original, Quality: req.Quality, HLSCompat: req.HLSCompat}
		if !prefs.valid() {
			http.Error(w, "扫描间隔或画质设置无效", 400)
			return
		}
		if p.save(prefs) != nil {
			http.Error(w, "保存失败，请检查 state 目录权限", 500)
			return
		}
		w.WriteHeader(204)
	case "POST scan":
		if len(p.l.selection().Folders) == 0 {
			http.Error(w, "请先在 STRM 目录页面选择转换范围", 400)
			return
		}
		p.mu.Lock()
		if p.running || p.queued {
			p.mu.Unlock()
			http.Error(w, "扫描已经在进行中", 409)
			return
		}
		p.queued = true
		select {
		case p.trigger <- struct{}{}:
		default:
		}
		p.mu.Unlock()
		w.WriteHeader(204)
	case "POST check":
		_, e := p.l.drive.list(r.Context(), p.l.root, true)
		if e != nil {
			http.Error(w, friendly(e), 502)
			return
		}
		w.WriteHeader(204)
	default:
		http.NotFound(w, r)
	}
}
