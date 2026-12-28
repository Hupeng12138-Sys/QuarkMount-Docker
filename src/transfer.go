package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const transferFile = "transfer-jobs.json"

type sharedEntry struct {
	ID    string `json:"fid"`
	Name  string `json:"file_name"`
	Token string `json:"share_fid_token"`
	Size  int64  `json:"size"`
	Dir   bool   `json:"dir"`
	File  *bool  `json:"file"`
}
type shareRow struct {
	ID, Name     string
	Size         int64
	Dir, Savable bool
}
type sharePage struct {
	ID, Parent string
	Number     int
	Items      []sharedEntry
	More       bool
}
type sharePreview struct {
	ID, Owner, ShareID, Stoken, Title, URL string
	Drive                                  *Drive
	Expires                                time.Time
	Dirs                                   map[string][]directoryStep
	Page                                   sharePage
	Revision                               int
	JobID                                  string
}
type transferJob struct {
	ID, State, Title, ShareURL, Destination, Message string
	Count                                            int
	Started, Updated                                 int64
	ScanQueued                                       bool
	RemoteTask, Scope, Fingerprint                   string
	Trail                                            []string
	WatchID                                          string    `json:",omitempty"`
	WatchEpisodes                                    []int     `json:",omitempty"`
	WatchApplied                                     bool      `json:",omitempty"`
	Checking                                         bool      `json:"-"`
	LastChecked                                      time.Time `json:"-"`
	Polls                                            int       `json:"-"`
}
type transferView struct {
	ID, State, Title, ShareURL, Destination, Message string
	Count                                            int
	Started, Updated                                 int64
	ScanQueued                                       bool
}

func (j transferJob) view() transferView {
	return transferView{j.ID, j.State, j.Title, j.ShareURL, j.Destination, j.Message, j.Count, j.Started, j.Updated, j.ScanQueued}
}

type transferStore struct {
	mu         sync.Mutex
	folder     string
	Previews   map[string]*sharePreview
	Jobs       []transferJob
	Submitting bool
}

func loadTransfers(folder string) (*transferStore, error) {
	s := &transferStore{folder: folder, Previews: map[string]*sharePreview{}, Jobs: []transferJob{}}
	b, e := os.ReadFile(folder + "/" + transferFile)
	if errors.Is(e, os.ErrNotExist) {
		return s, nil
	}
	if e != nil || len(b) > 1<<20 || json.Unmarshal(b, &s.Jobs) != nil || len(s.Jobs) > 50 {
		return nil, errors.New("转存记录无法读取，请检查账号的 transfer-jobs.json 文件")
	}
	seen := map[string]bool{}
	for i := range s.Jobs {
		j := &s.Jobs[i]
		if len(j.ID) != 64 || !validID.MatchString(j.ID) || seen[j.ID] || j.Count < 1 || j.Count > 100 || !transferStateValid(j.State) || j.RemoteTask != "" && !opaqueShareToken(j.RemoteTask, 256) || len(j.Trail) > 32 {
			return nil, errors.New("转存记录格式无效，请检查备份")
		}
		seen[j.ID] = true
		if j.WatchID != "" {
			if len(j.WatchID) != 64 || !validID.MatchString(j.WatchID) || len(j.WatchEpisodes) < 1 || len(j.WatchEpisodes) > 20 {
				return nil, errors.New("追剧转存记录格式无效，请检查备份")
			}
			for _, n := range j.WatchEpisodes {
				if n < 1 || n > 999 {
					return nil, errors.New("追剧任务集数无效")
				}
			}
		}
		if j.State == "submitting" {
			j.State = "uncertain"
			j.Message = "应用已重启，提交结果未确认；请先检查网盘，不会自动重复转存"
		}
	}
	return s, nil
}
func transferStateValid(s string) bool {
	return s == "submitting" || s == "pending" || s == "success" || s == "failed" || s == "uncertain"
}
func (s *transferStore) writeLocked() error {
	dir, e := os.OpenRoot(s.folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	b, e := json.Marshal(s.Jobs)
	if e != nil {
		return e
	}
	return atomicWrite(dir, transferFile, b, 0600)
}
func (s *transferStore) findLocked(id string) *transferJob {
	for i := range s.Jobs {
		if s.Jobs[i].ID == id {
			return &s.Jobs[i]
		}
	}
	return nil
}
func (p *panel) transferStore() (*transferStore, error) {
	if p.manager != nil {
		m := p.manager
		m.transferMu.Lock()
		defer m.transferMu.Unlock()
		if m.transfers == nil {
			m.transfers = map[string]*transferStore{}
		}
		if s := m.transfers[p.accountID]; s != nil {
			return s, nil
		}
		s, e := loadTransfers(p.folder)
		if e == nil {
			m.transfers[p.accountID] = s
		}
		return s, e
	}
	p.shareMu.Lock()
	defer p.shareMu.Unlock()
	if p.transfers == nil {
		s, e := loadTransfers(p.folder)
		if e != nil {
			return nil, e
		}
		p.transfers = s
	}
	return p.transfers, nil
}
func opaqueShareToken(s string, max int) bool {
	return len(s) > 0 && len(s) <= max && strings.IndexFunc(s, unicode.IsControl) < 0
}
func parseShareURL(raw string) (string, string, error) {
	bad := errors.New("请使用 pan.quark.cn/s/ 开头的夸克分享链接")
	if len(raw) > 2048 {
		return "", "", bad
	}
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host != "pan.quark.cn" || u.User != nil {
		return "", "", bad
	}
	m := sharePath.FindStringSubmatch(u.Path)
	if m == nil {
		return "", "", bad
	}
	return m[1], "https://pan.quark.cn/s/" + m[1], nil
}
func (p *panel) transferReady() bool {
	d := p.l.drive
	if d.allowed != nil && !d.allowed() {
		return false
	}
	if d.lifecycle != nil && d.lifecycle.Err() != nil {
		return false
	}
	d.lock.RLock()
	defer d.lock.RUnlock()
	return d.mobile != nil || d.cookie != "" && !strings.Contains(d.cookie, "unconfigured=1")
}
func transferError(e error) string {
	var provider *providerError
	if errors.As(e, &provider) {
		return fmt.Sprintf("请检查分享有效期、提取码、账号权限及剩余空间（状态 %d，错误码 %d）", provider.Status, provider.Code)
	}
	if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) {
		return "请求已取消或超时，请先检查网盘及转存记录"
	}
	if errors.Is(e, malformed) {
		return "夸克返回的数据无法确认，请刷新分享或检查网盘"
	}
	return friendly(e)
}
func (p *panel) transferOperation(w http.ResponseWriter, r *http.Request, op, owner string) bool {
	if op != "POST share/open" && op != "POST share/browse" && op != "POST share/save" && op != "POST share/status" && op != "GET share/jobs" {
		return false
	}
	s, e := p.transferStore()
	if e != nil {
		http.Error(w, e.Error(), 500)
		return true
	}
	if op == "GET share/jobs" {
		s.mu.Lock()
		out := make([]transferView, 0, len(s.Jobs))
		for _, j := range s.Jobs {
			out = append(out, j.view())
		}
		s.mu.Unlock()
		sendJSON(w, 200, out)
		return true
	}
	if !p.transferReady() {
		http.Error(w, "目标账号未登录、已停用或配置已变化，请登录并刷新后重试", 409)
		return true
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(50 * time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	switch op {
	case "POST share/open":
		p.openShare(w, r, ctx, s, owner)
	case "POST share/browse":
		p.browseShare(w, r, ctx, s, owner)
	case "POST share/save":
		p.saveShare(w, r, ctx, s, owner)
	case "POST share/status":
		p.transferStatus(w, r, ctx, s)
	}
	return true
}
func (d *Drive) sharedPage(ctx context.Context, pv *sharePreview, parent string, page int) (sharePage, error) {
	q := url.Values{"pwd_id": {pv.ShareID}, "stoken": {pv.Stoken}, "pdir_fid": {parent}, "_page": {strconv.Itoa(page)}, "_size": {"100"}, "_fetch_total": {"1"}, "_fetch_share": {"0"}, "_fetch_banner": {"0"}, "force": {"0"}, "_sort": {"file_type:asc,file_name:asc"}}
	var data struct{ List []sharedEntry }
	total, e := d.cloudCall(ctx, "share/sharepage/detail", q, nil, &data)
	if e != nil {
		return sharePage{}, e
	}
	if data.List == nil || len(data.List) > 100 || total != nil && *total < 0 {
		return sharePage{}, malformed
	}
	seen := map[string]bool{}
	for i := range data.List {
		v := &data.List[i]
		if !validID.MatchString(v.ID) || v.ID == "0" || v.Size < 0 || seen[v.ID] {
			return sharePage{}, malformed
		}
		seen[v.ID] = true
		v.Name = resourceText(v.Name, 255)
		if v.Name == "" {
			v.Name = "未命名"
		}
		v.Dir = v.Dir || v.File != nil && !*v.File
	}
	more := len(data.List) == 100
	if total != nil {
		more = page*100 < *total
	}
	return sharePage{ID: randomHex(), Parent: parent, Number: page, Items: data.List, More: more}, nil
}
func sharePageView(pv *sharePreview) any {
	rows := make([]shareRow, 0, len(pv.Page.Items))
	for _, v := range pv.Page.Items {
		rows = append(rows, shareRow{v.ID, v.Name, v.Size, v.Dir, opaqueShareToken(v.Token, 8192)})
	}
	return map[string]any{"Preview": pv.ID, "Listing": pv.Page.ID, "Title": pv.Title, "URL": pv.URL, "Parent": pv.Page.Parent, "Trail": pv.Dirs[pv.Page.Parent], "Page": pv.Page.Number, "More": pv.Page.More, "Items": rows, "Expires": pv.Expires.UnixMilli()}
}
func registerShareDirs(pv *sharePreview) {
	trail := pv.Dirs[pv.Page.Parent]
	for _, v := range pv.Page.Items {
		if v.Dir && len(trail) < 32 && len(pv.Dirs) < 2048 {
			if _, known := pv.Dirs[v.ID]; !known {
				next := append([]directoryStep(nil), trail...)
				pv.Dirs[v.ID] = append(next, directoryStep{ID: v.ID, Name: v.Name})
			}
		}
	}
}
func (p *panel) openShare(w http.ResponseWriter, r *http.Request, ctx context.Context, s *transferStore, owner string) {
	var req struct{ URL, Password string }
	if !readJSON(w, r, &req) || len(req.Password) > 64 || strings.IndexFunc(req.Password, unicode.IsControl) >= 0 {
		http.Error(w, "分享链接或提取码格式无效", 400)
		return
	}
	id, addr, e := parseShareURL(req.URL)
	if e != nil {
		http.Error(w, e.Error(), 400)
		return
	}
	if req.Password == "" {
		u, _ := url.Parse(req.URL)
		req.Password = firstText(u.Query().Get("pwd"), u.Query().Get("passcode"))
	}
	if len(req.Password) > 64 || strings.IndexFunc(req.Password, unicode.IsControl) >= 0 {
		http.Error(w, "提取码格式无效", 400)
		return
	}
	s.mu.Lock()
	for key, pv := range s.Previews {
		if time.Now().After(pv.Expires) {
			delete(s.Previews, key)
		}
	}
	full := len(s.Previews) >= 32
	s.mu.Unlock()
	if full {
		http.Error(w, "分享预览过多，请稍后再试", 429)
		return
	}
	b, _ := json.Marshal(map[string]string{"pwd_id": id, "passcode": req.Password})
	var token struct{ Stoken, Title string }
	if _, e = p.l.drive.cloudCall(ctx, "share/sharepage/token", url.Values{}, b, &token); e != nil {
		http.Error(w, "分享验证失败："+transferError(e), 502)
		return
	}
	if !opaqueShareToken(token.Stoken, 16384) {
		http.Error(w, "分享验证未返回有效授权", 502)
		return
	}
	pv := &sharePreview{ID: randomHex(), Owner: owner, ShareID: id, Stoken: token.Stoken, Title: resourceText(firstText(token.Title, "夸克分享"), 255), URL: addr, Drive: p.l.drive, Expires: time.Now().Add(10 * time.Minute), Dirs: map[string][]directoryStep{"0": {}}}
	pv.Page, e = p.l.drive.sharedPage(ctx, pv, "0", 1)
	if e != nil {
		http.Error(w, "读取分享失败："+transferError(e), 502)
		return
	}
	registerShareDirs(pv)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Previews) >= 32 {
		http.Error(w, "分享预览过多，请稍后再试", 429)
		return
	}
	s.Previews[pv.ID] = pv
	sendJSON(w, 200, sharePageView(pv))
}
func (p *panel) previewLocked(s *transferStore, id, owner string) (*sharePreview, bool) {
	pv := s.Previews[id]
	return pv, pv != nil && pv.Owner == owner && pv.Drive == p.l.drive && time.Now().Before(pv.Expires)
}
func (p *panel) browseShare(w http.ResponseWriter, r *http.Request, ctx context.Context, s *transferStore, owner string) {
	var req struct {
		Preview, Parent string
		Page            int
	}
	if !readJSON(w, r, &req) || !validID.MatchString(req.Parent) || req.Page < 1 || req.Page > 1000 {
		http.Error(w, "分享目录或页码无效", 400)
		return
	}
	s.mu.Lock()
	pv, ok := p.previewLocked(s, req.Preview, owner)
	if !ok {
		s.mu.Unlock()
		http.Error(w, "分享预览已失效，请重新读取", 409)
		return
	}
	if _, ok = pv.Dirs[req.Parent]; !ok || pv.JobID != "" {
		s.mu.Unlock()
		http.Error(w, "请从分享根目录浏览，已提交的预览需要重新读取", 409)
		return
	}
	pv.Revision++
	rev := pv.Revision
	copy := *pv
	s.mu.Unlock()
	page, e := p.l.drive.sharedPage(ctx, &copy, req.Parent, req.Page)
	if e != nil {
		http.Error(w, "读取分享失败："+transferError(e), 502)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := p.previewLocked(s, req.Preview, owner)
	if !ok || current != pv || pv.Revision != rev || pv.JobID != "" {
		http.Error(w, "分享预览已变化，请刷新", 409)
		return
	}
	pv.Page = page
	registerShareDirs(pv)
	sendJSON(w, 200, sharePageView(pv))
}

type shareSaveRequest struct {
	Preview, Listing, Root string
	Files, Destination     []string
	Confirmed              bool
}

func transferFingerprint(req shareSaveRequest, pv *sharePreview, scope string) string {
	ids := append([]string(nil), req.Files...)
	sort.Strings(ids)
	b, _ := json.Marshal([]any{scope, pv.ShareID, pv.Page.Parent, ids, req.Root, req.Destination})
	return digest(b)
}
func (p *panel) saveShare(w http.ResponseWriter, r *http.Request, ctx context.Context, s *transferStore, owner string) {
	var req shareSaveRequest
	if !readJSON(w, r, &req) || !req.Confirmed || len(req.Files) < 1 || len(req.Files) > 100 || req.Destination == nil || len(req.Destination) > 32 {
		http.Error(w, "请确认所选分享内容和目标目录后提交", 400)
		return
	}
	if req.Root != p.l.root {
		http.Error(w, "目标账号根目录已变化，请重新选择转存目录", 409)
		return
	}
	s.mu.Lock()
	pv, ok := p.previewLocked(s, req.Preview, owner)
	if !ok {
		s.mu.Unlock()
		http.Error(w, "分享预览或目标账号已变化，请重新读取分享", 409)
		return
	}
	fingerprint := transferFingerprint(req, pv, p.l.scope())
	if pv.JobID != "" {
		job := s.findLocked(pv.JobID)
		if job == nil || job.Fingerprint != fingerprint {
			s.mu.Unlock()
			http.Error(w, "此预览已提交转存，请重新读取分享", 409)
			return
		}
		view := job.view()
		s.mu.Unlock()
		sendJSON(w, 200, view)
		return
	}
	if pv.Page.ID != req.Listing {
		s.mu.Unlock()
		http.Error(w, "分享列表已变化，请重新勾选", 409)
		return
	}
	selected := map[string]bool{}
	tokens := make([]string, 0, len(req.Files))
	for _, id := range req.Files {
		if selected[id] {
			s.mu.Unlock()
			http.Error(w, "所选内容重复", 400)
			return
		}
		selected[id] = true
		found := false
		for _, v := range pv.Page.Items {
			if v.ID == id && opaqueShareToken(v.Token, 8192) {
				tokens = append(tokens, v.Token)
				found = true
				break
			}
		}
		if !found {
			s.mu.Unlock()
			http.Error(w, "所选内容不在当前预览或缺少转存授权，请重新读取分享", 400)
			return
		}
	}
	for i := range s.Jobs {
		j := &s.Jobs[i]
		if j.Fingerprint == fingerprint && j.State != "failed" && time.Since(time.UnixMilli(j.Started)) < 15*time.Minute {
			pv.JobID = j.ID
			view := j.view()
			s.mu.Unlock()
			sendJSON(w, 200, view)
			return
		}
	}
	if s.Submitting {
		s.mu.Unlock()
		http.Error(w, "此账号已有转存提交正在进行，请稍后查看记录", 429)
		return
	}
	s.Submitting = true
	copy := *pv
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.Submitting = false; s.mu.Unlock() }()
	dest, e := p.l.resolveSelection(ctx, [][]string{req.Destination})
	if e != nil {
		http.Error(w, "目标目录验证失败："+friendlySelection(e), 400)
		return
	}
	if ctx.Err() != nil || !p.transferReady() {
		http.Error(w, "目标账号已变化或请求已取消，请重新读取分享", 409)
		return
	}
	s.mu.Lock()
	current, ok := p.previewLocked(s, req.Preview, owner)
	if !ok || current != pv || pv.Page.ID != req.Listing || pv.JobID != "" {
		s.mu.Unlock()
		http.Error(w, "分享列表已变化，请重新读取", 409)
		return
	}
	job := transferJob{ID: randomHex(), State: "submitting", Title: copy.Title, ShareURL: copy.URL, Destination: firstText(dest.Folders[0].Path, "挂载根目录"), Count: len(req.Files), Started: time.Now().UnixMilli(), Updated: time.Now().UnixMilli(), Message: "正在向夸克提交转存，请勿重复操作", Scope: p.l.scope(), Fingerprint: fingerprint, Trail: append([]string{}, req.Destination...)}
	previous := s.Jobs
	if len(s.Jobs) >= 50 {
		keep := make([]transferJob, 0, 49)
		removed := false
		for i := len(s.Jobs) - 1; i >= 0; i-- {
			j := s.Jobs[i]
			if !removed && j.State != "pending" && j.State != "submitting" && (j.WatchID == "" || j.WatchApplied) {
				removed = true
				continue
			}
			keep = append([]transferJob{j}, keep...)
		}
		if !removed {
			s.mu.Unlock()
			http.Error(w, "待确认转存任务过多，请先检查任务进度", 429)
			return
		}
		s.Jobs = keep
	}
	s.Jobs = append([]transferJob{job}, s.Jobs...)
	if s.writeLocked() != nil {
		s.Jobs = previous
		s.mu.Unlock()
		http.Error(w, "无法保存转存记录，尚未向夸克提交，请检查 state 权限", 500)
		return
	}
	pv.JobID = job.ID
	s.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"fid_list": req.Files, "fid_token_list": tokens, "to_pdir_fid": dest.Folders[0].ID, "pwd_id": copy.ShareID, "stoken": copy.Stoken, "pdir_fid": copy.Page.Parent, "scene": "link"})
	sendJSON(w, 200, p.executeTransfer(ctx, s, job.ID, b))
}
func (p *panel) executeTransfer(ctx context.Context, s *transferStore, id string, b []byte) transferView {
	var result struct {
		TaskID string `json:"task_id"`
		Status *int   `json:"status"`
	}
	_, e := p.l.drive.cloudCall(ctx, "share/sharepage/save", url.Values{}, b, &result)
	s.mu.Lock()
	j := s.findLocked(id)
	j.Updated = time.Now().UnixMilli()
	if e != nil {
		var provider *providerError
		if errors.As(e, &provider) && provider.Status < 500 {
			j.State = "failed"
			j.Message = "夸克拒绝转存：" + transferError(e)
		} else {
			j.State = "uncertain"
			j.Message = "转存提交结果未确认，请先检查网盘；应用不会自动重复提交"
		}
	} else if result.TaskID != "" {
		if opaqueShareToken(result.TaskID, 256) {
			j.State = "pending"
			j.RemoteTask = result.TaskID
			j.Message = "夸克已接收，后台转存中，请检查进度"
		} else {
			j.State = "uncertain"
			j.Message = "夸克返回的任务标识无法确认，请先检查网盘"
		}
	} else if result.Status != nil && *result.Status == 2 {
		j.State = "success"
		j.Message = "夸克已确认转存完成"
		j.ScanQueued = p.queueTransferScan(j.Trail)
	} else {
		j.State = "uncertain"
		j.Message = "夸克已响应但没有可查询的完成状态，请直接检查网盘；不会自动重复转存"
	}
	if s.writeLocked() != nil {
		j.Message += "；转存记录保存失败，请先检查网盘，避免重复提交"
	}
	view := j.view()
	s.mu.Unlock()
	return view
}
func (p *panel) queueTransferScan(trail []string) bool {
	if !p.transferReady() || !p.l.selection().inside(trail) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queued = true
	select {
	case p.trigger <- struct{}{}:
	default:
	}
	return true
}
func (p *panel) transferStatus(w http.ResponseWriter, r *http.Request, ctx context.Context, s *transferStore) {
	var req struct{ ID string }
	if !readJSON(w, r, &req) {
		http.Error(w, "任务标识无效", 400)
		return
	}
	view, e := p.pollTransfer(ctx, s, req.ID)
	if e != nil {
		http.Error(w, "找不到此账号的转存记录", 404)
		return
	}
	sendJSON(w, 200, view)
}
func (p *panel) pollTransfer(ctx context.Context, s *transferStore, id string) (transferView, error) {
	s.mu.Lock()
	j := s.findLocked(id)
	if j == nil {
		s.mu.Unlock()
		return transferView{}, os.ErrNotExist
	}
	if j.State != "pending" || j.Checking || time.Since(j.LastChecked) < 1500*time.Millisecond {
		view := j.view()
		s.mu.Unlock()
		return view, nil
	}
	if j.Scope != p.l.scope() {
		j.State = "uncertain"
		j.Message = "账号或根目录配置已变化，请直接检查网盘；不会重复转存"
		_ = s.writeLocked()
		view := j.view()
		s.mu.Unlock()
		return view, nil
	}
	j.Checking = true
	j.LastChecked = time.Now()
	task, index := j.RemoteTask, j.Polls
	j.Polls++
	s.mu.Unlock()
	var result struct {
		Status *int `json:"status"`
	}
	_, e := p.l.drive.cloudCall(ctx, "task", url.Values{"task_id": {task}, "retry_index": {strconv.Itoa(index)}}, nil, &result)
	s.mu.Lock()
	defer s.mu.Unlock()
	j = s.findLocked(id)
	j.Checking = false
	if e != nil || result.Status == nil {
		j.Message = "暂时无法确认进度，请稍后检查；不会重复提交转存"
		return j.view(), nil
	}
	j.Updated = time.Now().UnixMilli()
	switch *result.Status {
	case 0, 1:
		j.Message = "夸克后台正在处理，尚未完成"
	case 2:
		j.State = "success"
		j.Message = "夸克后台确认转存成功"
		j.ScanQueued = p.queueTransferScan(j.Trail)
	case 3:
		j.State = "failed"
		j.Message = "夸克后台转存失败，请检查空间、分享有效期及账号权限"
	default:
		j.State = "uncertain"
		j.Message = "夸克返回未知任务状态，请直接检查网盘"
	}
	if s.writeLocked() != nil {
		j.Message += "；进度保存失败，请先检查网盘"
	}
	return j.view(), nil
}
