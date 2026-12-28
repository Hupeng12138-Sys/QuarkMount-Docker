package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const watchesFile = "watches.json"

type watchConfig struct {
	ID, Title, Year, Keyword, Account, Root, Scope, SourceURL, SourcePassword string
	Destination                                                               selectedDirectory
	Season, Start, End, Minutes                                               int
	Enabled                                                                   bool
	Revision                                                                  int64
}
type watchItem struct {
	Config                                            watchConfig
	Saved                                             []int
	LastCheck, Next                                   int64
	State, Message, LastSourceURL, LastSourcePassword string
	Blocked                                           bool
}
type watchDisk struct {
	Version int
	Items   []watchItem
}
type watchManager struct {
	mu      sync.Mutex
	items   []watchItem
	front   *panel
	manager *accountManager
	folder  string
	wake    chan struct{}
	runs    map[string]context.CancelFunc
	started bool
	done    chan struct{}
}

func (p *panel) watches() (*watchManager, error) {
	if p.manager == nil {
		return nil, errors.New("追剧需要多账号管理服务")
	}
	m := p.manager
	m.watchMu.Lock()
	defer m.watchMu.Unlock()
	if m.watchState != nil {
		return m.watchState, nil
	}
	w := &watchManager{front: m.front, manager: m, folder: m.state, items: []watchItem{}, wake: make(chan struct{}, 1), runs: map[string]context.CancelFunc{}}
	b, e := os.ReadFile(w.folder + "/" + watchesFile)
	if e == nil {
		var data watchDisk
		if len(b) > 8<<20 || json.Unmarshal(b, &data) != nil || data.Version != 1 || len(data.Items) > 100 {
			return nil, errors.New("追剧配置格式无效，请检查 state/watches.json 备份")
		}
		seen := map[string]bool{}
		for _, item := range data.Items {
			if !validWatchConfig(item.Config) || seen[item.Config.ID] || len(item.Saved) > 999 {
				return nil, errors.New("追剧配置内容无效，请检查备份")
			}
			seen[item.Config.ID] = true
			for _, n := range item.Saved {
				if n < 1 || n > 999 {
					return nil, errors.New("追剧集数记录无效")
				}
			}
		}
		w.items = data.Items
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, errors.New("无法读取追剧配置，请检查 state 权限")
	}
	m.watchState = w
	return w, nil
}
func validWatchText(s string, max int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= max && strings.IndexFunc(s, unicode.IsControl) < 0
}
func validWatchConfig(c watchConfig) bool {
	if len(c.ID) != 64 || !validID.MatchString(c.ID) || c.Revision < 1 || !validWatchText(c.Title, 100) || strings.TrimSpace(c.Title) == "" || !validWatchText(c.Keyword, 100) || !validAccountID(c.Account) || !validID.MatchString(c.Root) || len(c.Scope) != 64 || !validID.MatchString(c.Scope) || c.Season < 1 || c.Season > 99 || c.Start < 1 || c.Start > 999 || c.End != 0 && (c.End < c.Start || c.End > 999) || c.Minutes < 5 || c.Minutes > 10080 || !validWatchText(c.SourcePassword, 64) {
		return false
	}
	if c.Year != "" {
		n, e := strconv.Atoi(c.Year)
		if e != nil || n < 1900 || n > time.Now().Year()+2 {
			return false
		}
	}
	if c.SourceURL != "" {
		_, addr, e := parseShareURL(c.SourceURL)
		if e != nil || addr != c.SourceURL {
			return false
		}
	}
	return (&directorySelection{Root: c.Root, Folders: []selectedDirectory{c.Destination}}).valid()
}
func (w *watchManager) writeLocked() error {
	dir, e := os.OpenRoot(w.folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	b, e := json.Marshal(watchDisk{Version: 1, Items: w.items})
	if e != nil {
		return e
	}
	return atomicWrite(dir, watchesFile, b, 0600)
}
func (w *watchManager) indexLocked(id string) int {
	for i := range w.items {
		if w.items[i].Config.ID == id {
			return i
		}
	}
	return -1
}
func (w *watchManager) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}
func (w *watchManager) views() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]map[string]any, 0, len(w.items))
	for _, item := range w.items {
		c := item.Config
		last := 0
		for _, n := range item.Saved {
			if n >= c.Start && (c.End == 0 || n <= c.End) && n > last {
				last = n
			}
		}
		state := item.State
		if !c.Enabled && item.State != "completed" {
			state = "paused"
		}
		if w.runs[c.ID] != nil {
			state = "checking"
		}
		name := c.Account
		if e := w.manager.get(c.Account); e != nil {
			name = e.meta.Name
		}
		out = append(out, map[string]any{"ID": c.ID, "Revision": c.Revision, "Title": c.Title, "Year": c.Year, "Keyword": c.Keyword, "Season": c.Season, "Start": c.Start, "End": c.End, "Minutes": c.Minutes, "Enabled": c.Enabled, "Account": c.Account, "AccountName": name, "Root": c.Root, "Destination": c.Destination, "SourceURL": c.SourceURL, "HasPassword": c.SourcePassword != "", "LastSourceURL": item.LastSourceURL, "Saved": append([]int{}, item.Saved...), "LastEpisode": last, "LastCheck": item.LastCheck, "Next": item.Next, "State": state, "Message": item.Message, "Blocked": item.Blocked})
	}
	return out
}
func (p *panel) watchOperation(rw http.ResponseWriter, r *http.Request, op string) bool {
	if op != "GET watches" && op != "POST watches/save" && op != "POST watches/toggle" && op != "POST watches/run" && op != "POST watches/remove" && op != "POST watches/review" {
		return false
	}
	w, e := p.watches()
	if e != nil {
		http.Error(rw, e.Error(), 500)
		return true
	}
	if op == "GET watches" {
		sendJSON(rw, 200, w.views())
		return true
	}
	if op == "POST watches/save" {
		w.saveHTTP(rw, r)
		return true
	}
	var req struct {
		ID                 string
		Revision           int64
		Enabled, Confirmed bool
	}
	if !readJSON(rw, r, &req) {
		http.Error(rw, "追剧操作格式无效", 400)
		return true
	}
	w.mu.Lock()
	idx := w.indexLocked(req.ID)
	if idx < 0 {
		w.mu.Unlock()
		http.Error(rw, "追剧记录不存在", 404)
		return true
	}
	old := w.items[idx]
	if old.Config.Revision != req.Revision {
		w.mu.Unlock()
		http.Error(rw, "追剧设置已变化，请刷新", 409)
		return true
	}
	if op == "POST watches/review" {
		w.mu.Unlock()
		if !req.Confirmed || !old.Blocked {
			http.Error(rw, "请先核对目标网盘和后台任务，再确认继续", 400)
			return true
		}
		if e = w.acknowledge(old); e != nil {
			http.Error(rw, e.Error(), 409)
			return true
		}
		sendJSON(rw, 200, map[string]bool{"OK": true})
		return true
	}
	if op == "POST watches/remove" && !req.Confirmed {
		w.mu.Unlock()
		http.Error(rw, "请确认取消追剧，不会删除云端文件或 STRM", 400)
		return true
	}
	if op == "POST watches/run" && (!old.Config.Enabled || old.Blocked) {
		w.mu.Unlock()
		http.Error(rw, "请先启用追剧并处理待确认状态", 409)
		return true
	}
	if op == "POST watches/run" && w.runs[req.ID] != nil {
		w.mu.Unlock()
		http.Error(rw, "追剧已在检查中，请等待本次完成", 409)
		return true
	}
	next := append([]watchItem(nil), w.items...)
	if op == "POST watches/remove" {
		next = append(next[:idx], next[idx+1:]...)
	} else if op == "POST watches/toggle" {
		next[idx].Config.Enabled = req.Enabled
		next[idx].Config.Revision++
		next[idx].Next = time.Now().UnixMilli()
	} else {
		next[idx].Next = time.Now().UnixMilli()
	}
	previous := w.items
	w.items = next
	if e = w.writeLocked(); e != nil {
		w.items = previous
		w.mu.Unlock()
		http.Error(rw, "追剧设置保存失败", 500)
		return true
	}
	cancel := w.runs[req.ID]
	w.mu.Unlock()
	if op != "POST watches/run" && cancel != nil {
		cancel()
	}
	if op == "POST watches/remove" {
		w.ackRemoved(old.Config)
	}
	w.signal()
	sendJSON(rw, 200, map[string]bool{"OK": true})
	return true
}

type watchRequest struct {
	ID, Title, Year, Keyword, Account, Root, SourceURL string
	SourcePassword                                     *string
	Destination                                        []string
	Season, Start, End, Minutes                        int
	Revision                                           int64
	Enabled, IncludeSTRM, Confirmed                    bool
}

func (w *watchManager) saveHTTP(rw http.ResponseWriter, r *http.Request) {
	var req watchRequest
	if !readJSON(rw, r, &req) || !req.Confirmed || req.Destination == nil || len(req.Destination) > 32 {
		http.Error(rw, "请确认追剧、目标账号与目录及自动转存授权", 400)
		return
	}
	if req.Root == "0" && len(req.Destination) == 0 {
		http.Error(rw, "请进入剧集专用子目录，避免将整个网盘纳入追剧", 400)
		return
	}
	entry := w.manager.get(req.Account)
	if entry == nil || entry.panel == nil || !entry.meta.Enabled || !entry.panel.transferReady() {
		http.Error(rw, "目标账号未登录或已停用", 409)
		return
	}
	p := entry.panel
	if req.Root != p.l.root {
		http.Error(rw, "目标网盘根目录已变化，请重新选择", 409)
		return
	}
	c := watchConfig{ID: req.ID, Title: strings.TrimSpace(req.Title), Year: strings.TrimSpace(req.Year), Keyword: strings.TrimSpace(req.Keyword), Season: req.Season, Start: req.Start, End: req.End, Minutes: req.Minutes, Enabled: req.Enabled, Account: req.Account, Root: req.Root, Scope: p.l.scope(), Revision: 1}
	if c.ID == "" {
		c.ID = randomHex()
	}
	if c.Keyword == "" {
		c.Keyword = c.Title
	}
	w.mu.Lock()
	idx := w.indexLocked(c.ID)
	var old watchItem
	if idx >= 0 {
		old = w.items[idx]
		if old.Config.Revision != req.Revision || w.runs[c.ID] != nil {
			w.mu.Unlock()
			http.Error(rw, "追剧正在检查或设置已变化，请暂停并刷新后编辑", 409)
			return
		}
		c.Revision = old.Config.Revision + 1
	} else if req.ID != "" || len(w.items) >= 100 {
		w.mu.Unlock()
		http.Error(rw, "追剧记录不存在或已达 100 条上限", 409)
		return
	}
	w.mu.Unlock()
	if req.SourceURL != "" {
		_, addr, e := parseShareURL(req.SourceURL)
		if e != nil {
			http.Error(rw, e.Error(), 400)
			return
		}
		c.SourceURL = addr
	}
	if req.SourcePassword != nil {
		c.SourcePassword = strings.TrimSpace(*req.SourcePassword)
	} else if old.Config.SourceURL == c.SourceURL {
		c.SourcePassword = old.Config.SourcePassword
	} else if u, e := url.Parse(req.SourceURL); e == nil {
		c.SourcePassword = firstText(u.Query().Get("pwd"), u.Query().Get("passcode"))
	}
	// Validate cheap fields before contacting Quark.
	c.Destination = selectedDirectory{ID: c.Root, Trail: []directoryStep{}}
	if !validWatchConfig(c) {
		http.Error(rw, "剧名、年份、季度、集数、检查间隔或分享信息无效", 400)
		return
	}
	if idx >= 0 && w.hasUnapplied(old.Config) {
		http.Error(rw, "上次转存尚未处理，请先检查进度或处理待确认状态", 409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	_ = http.NewResponseController(rw).SetWriteDeadline(time.Now().Add(30 * time.Second))
	sel, e := p.l.resolveSelection(ctx, [][]string{req.Destination})
	if e != nil {
		http.Error(rw, "目标目录验证失败："+friendlySelection(e), 400)
		return
	}
	c.Destination = sel.Folders[0]
	if e = w.includeSTRM(p, c.Destination, req.IncludeSTRM); e != nil {
		http.Error(rw, e.Error(), 409)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	idx = w.indexLocked(c.ID)
	if old.Config.ID != "" && (idx < 0 || w.items[idx].Config.Revision != req.Revision || w.runs[c.ID] != nil) {
		http.Error(rw, "追剧设置已变化，请刷新", 409)
		return
	}
	for _, item := range w.items {
		if item.Config.ID != c.ID && item.Config.Account == c.Account && item.Config.Root == c.Root && item.Config.Destination.ID == c.Destination.ID {
			http.Error(rw, "此目录已有追剧，请为每部剧和每季选择独立目录", 409)
			return
		}
	}
	item := watchItem{Config: c, Saved: []int{}, Next: time.Now().UnixMilli(), State: "waiting", Message: "已关注，等待后台检查缺集"}
	if old.Config.ID != "" && watchIdentity(old.Config) == watchIdentity(c) {
		item.Saved = append([]int{}, old.Saved...)
		item.LastCheck = old.LastCheck
		item.LastSourceURL = old.LastSourceURL
		item.LastSourcePassword = old.LastSourcePassword
	}
	previous := w.items
	w.items = append([]watchItem(nil), w.items...)
	if idx >= 0 {
		w.items[idx] = item
	} else {
		w.items = append(w.items, item)
	}
	if w.writeLocked() != nil {
		w.items = previous
		http.Error(rw, "无法保存追剧，未启动自动转存；请检查 state 权限及已确认的 STRM 目录范围", 500)
		return
	}
	w.signal()
	sendJSON(rw, 200, map[string]any{"ID": c.ID, "Revision": c.Revision})
}
func watchIdentity(c watchConfig) string {
	b, _ := json.Marshal([]any{c.Title, c.Season, c.Account, c.Root, c.Scope, stepIDs(c.Destination.Trail)})
	return digest(b)
}
func (w *watchManager) includeSTRM(p *panel, dest selectedDirectory, allow bool) error {
	m := w.manager
	m.editMu.Lock()
	defer m.editMu.Unlock()
	e := m.get(p.accountID)
	if e == nil || e.panel != p || !e.meta.Enabled {
		return accountInactive
	}
	if p.l.selection().inside(stepIDs(dest.Trail)) {
		return nil
	}
	if !allow {
		return errors.New("请先将目标目录加入 STRM，或勾选自动加入此目录")
	}
	p.mu.RLock()
	stop := p.scanCancel
	p.mu.RUnlock()
	if stop != nil {
		stop()
	}
	p.selectionCommit.Lock()
	defer p.selectionCommit.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	old := p.prefs.Selection
	next := emptySelection(p.l.root)
	if old != nil && old.Root == p.l.root {
		for _, v := range old.Folders {
			if !trailPrefix(stepIDs(dest.Trail), stepIDs(v.Trail)) {
				next.Folders = append(next.Folders, v)
			}
		}
	}
	next.Folders = append(next.Folders, dest)
	if !next.valid() {
		return errors.New("STRM 目录已达上限，请先整理选择范围")
	}
	prefs := p.prefs
	prefs.Selection = next
	if err := p.writePreferencesLocked(prefs); err != nil {
		return errors.New("无法保存 STRM 目录，未启用自动追剧")
	}
	if p.scanCancel != nil {
		p.scanCancel()
	}
	p.queued = true
	select {
	case p.trigger <- struct{}{}:
	default:
	}
	return nil
}
func (w *watchManager) start(ctx context.Context) {
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return
	}
	w.started = true
	w.done = make(chan struct{})
	w.mu.Unlock()
	go func() {
		defer close(w.done)
		timer := time.NewTicker(30 * time.Second)
		defer timer.Stop()
		w.runDue(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-w.wake:
			}
			w.runDue(ctx)
		}
	}()
}
func (w *watchManager) wait() {
	w.mu.Lock()
	started, done := w.started, w.done
	w.mu.Unlock()
	if started {
		<-done
	}
}
func (w *watchManager) runDue(ctx context.Context) {
	for count := 0; count < 100 && ctx.Err() == nil; count++ {
		w.mu.Lock()
		id := ""
		next := int64(0)
		for _, v := range w.items {
			if v.Config.Enabled && !v.Blocked && w.runs[v.Config.ID] == nil && v.Next <= time.Now().UnixMilli() && (id == "" || v.Next < next) {
				id, next = v.Config.ID, v.Next
			}
		}
		w.mu.Unlock()
		if id == "" {
			return
		}
		w.runOne(ctx, id)
	}
}
func (w *watchManager) runOne(parent context.Context, id string) {
	w.mu.Lock()
	idx := w.indexLocked(id)
	if idx < 0 || !w.items[idx].Config.Enabled || w.items[idx].Blocked || w.runs[id] != nil {
		w.mu.Unlock()
		return
	}
	item := w.items[idx]
	item.Saved = append([]int{}, item.Saved...)
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	w.runs[id] = cancel
	w.mu.Unlock()
	result := w.check(ctx, item)
	cancel()
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.runs, id)
	idx = w.indexLocked(id)
	if idx < 0 || w.items[idx].Config.Revision != item.Config.Revision {
		return
	}
	current := w.items[idx]
	current.LastCheck = time.Now().UnixMilli()
	current.State = result.State
	current.Message = result.Message
	current.Blocked = result.Blocked
	current.Saved = mergeEpisodes(current.Saved, result.Saved)
	if result.SourceURL != "" {
		current.LastSourceURL = result.SourceURL
		current.LastSourcePassword = result.SourcePassword
	}
	if result.Delay <= 0 {
		result.Delay = time.Duration(current.Config.Minutes) * time.Minute
	}
	current.Next = time.Now().Add(result.Delay).UnixMilli()
	if current.Config.End > 0 && allEpisodes(current) {
		current.Config.Enabled = false
		current.State = "completed"
		current.Message = "已确认目标范围全部集数，追剧已完成"
	}
	old := w.items[idx]
	w.items[idx] = current
	if w.writeLocked() != nil {
		w.items[idx] = old
		w.items[idx].Blocked = true
		w.items[idx].Message = "追剧进度保存失败，自动操作已暂停，请检查 state 权限"
		return
	}
	if result.JobID != "" {
		w.applyJob(current.Config, result.JobID)
	}
}

type watchResult struct {
	State, Message, SourceURL, SourcePassword, JobID string
	Saved                                            []int
	Delay                                            time.Duration
	Blocked                                          bool
}

func mergeEpisodes(a, b []int) []int {
	seen := map[int]bool{}
	out := []int{}
	for _, list := range [][]int{a, b} {
		for _, n := range list {
			if n > 0 && n <= 999 && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	sort.Ints(out)
	return out
}
func allEpisodes(v watchItem) bool {
	seen := map[int]bool{}
	for _, n := range v.Saved {
		seen[n] = true
	}
	for n := v.Config.Start; n <= v.Config.End; n++ {
		if !seen[n] {
			return false
		}
	}
	return true
}
