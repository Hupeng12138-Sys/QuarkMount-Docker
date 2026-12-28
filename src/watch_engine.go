package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

var watchTargetUnavailable = errors.New("目标账号不可用，请检查登录及启用状态")

func (w *watchManager) target(c watchConfig) (*panel, error) {
	e := w.manager.get(c.Account)
	if e == nil || e.panel == nil || !e.meta.Enabled || !e.panel.transferReady() {
		return nil, watchTargetUnavailable
	}
	p := e.panel
	if p.l.root != c.Root || p.l.scope() != c.Scope {
		return nil, errors.New("目标账号凭据或挂载根目录已变化，请编辑追剧重新确认")
	}
	return p, nil
}
func (w *watchManager) current(c watchConfig) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := w.indexLocked(c.ID)
	return i >= 0 && w.items[i].Config.Revision == c.Revision && w.items[i].Config.Enabled && !w.items[i].Blocked
}
func (w *watchManager) hasUnapplied(c watchConfig) bool {
	e := w.manager.get(c.Account)
	if e == nil || e.panel == nil {
		return false
	}
	s, err := e.panel.transferStore()
	if err != nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.Jobs {
		if j.WatchID == c.ID && !j.WatchApplied {
			return true
		}
	}
	return false
}
func (w *watchManager) applyJob(c watchConfig, id string) {
	e := w.manager.get(c.Account)
	if e == nil || e.panel == nil {
		return
	}
	s, err := e.panel.transferStore()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.findLocked(id)
	if j != nil && j.WatchID == c.ID {
		j.WatchApplied = true
		_ = s.writeLocked()
	}
}
func (w *watchManager) ackRemoved(c watchConfig) {
	e := w.manager.get(c.Account)
	if e == nil || e.panel == nil {
		return
	}
	s, err := e.panel.transferStore()
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Jobs {
		if s.Jobs[i].WatchID == c.ID {
			s.Jobs[i].WatchApplied = true
		}
	}
	_ = s.writeLocked()
}
func sameWatchPath(a, b []string) bool { return len(a) == len(b) && trailPrefix(a, b) }
func (w *watchManager) acknowledge(old watchItem) error {
	e := w.manager.get(old.Config.Account)
	if e == nil || e.panel == nil {
		return errors.New("原目标账号不存在，请取消此追剧后重新创建")
	}
	p := e.panel
	s, err := p.transferStore()
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	i := w.indexLocked(old.Config.ID)
	if i < 0 || w.items[i].Config.Revision != old.Config.Revision || w.runs[old.Config.ID] != nil {
		return errors.New("追剧状态已变化，请刷新")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, j := range s.Jobs {
		if (j.WatchID == old.Config.ID || j.Scope == old.Config.Scope && sameWatchPath(j.Trail, stepIDs(old.Config.Destination.Trail))) && !j.WatchApplied && (j.State == "pending" || j.State == "submitting") && j.Scope == p.l.scope() {
			return errors.New("仍有已提交任务处理中，请先检查任务进度")
		}
	}
	for k := range s.Jobs {
		j := &s.Jobs[k]
		if (j.WatchID == old.Config.ID || j.Scope == old.Config.Scope && sameWatchPath(j.Trail, stepIDs(old.Config.Destination.Trail))) && !j.WatchApplied {
			if j.Scope != p.l.scope() && (j.State == "pending" || j.State == "submitting") {
				j.State = "uncertain"
			}
			j.WatchApplied = true
			j.Message += "；用户已核对并允许重新检查"
		}
	}
	if err = s.writeLocked(); err != nil {
		return errors.New("无法保存任务核对状态")
	}
	next := w.items[i]
	next.Blocked = false
	next.Config.Revision++
	next.Next = time.Now().UnixMilli()
	next.State = "waiting"
	next.Message = "已核对，下一次先重新检查目标目录，跳过已保存集数"
	if p.l.scope() != old.Config.Scope {
		next.Config.Enabled = false
		next.Message = "已核对旧任务，请编辑追剧重新确认目标账号"
	}
	w.items[i] = next
	if w.writeLocked() != nil {
		w.items[i] = old
		return errors.New("无法保存追剧核对状态")
	}
	w.signal()
	return nil
}
func limitedWatchList(ctx context.Context, d *Drive, parent string) ([]Entry, error) {
	out := []Entry{}
	seen := map[string]bool{}
	for page := 1; page <= 10; page++ {
		var data struct{ List []Entry }
		q := url.Values{"pdir_fid": {parent}, "_page": {strconv.Itoa(page)}, "_size": {"100"}, "_fetch_total": {"1"}, "_sort": {"file_type:asc,file_name:asc"}}
		total, e := d.call(ctx, "sort", q, nil, &data)
		if e != nil {
			return nil, e
		}
		if data.List == nil || len(data.List) > 100 {
			return nil, malformed
		}
		old := len(out)
		for _, v := range data.List {
			if !validID.MatchString(v.ID) || v.Size < 0 {
				return nil, malformed
			}
			if !seen[v.ID] {
				seen[v.ID] = true
				v.Name = resourceText(html.UnescapeString(v.Name), 255)
				out = append(out, v)
			}
		}
		if len(data.List) == 0 || total != nil && len(out) >= *total || total == nil && len(data.List) < 100 {
			return out, nil
		}
		if len(out) == old {
			return nil, malformed
		}
	}
	return nil, errors.New("目标目录超过 1000 项，请使用剧集专用目录")
}
func watchExisting(ctx context.Context, p *panel, c watchConfig) ([]int, error) {
	type dir struct {
		ID            string
		Season, Depth int
	}
	queue := []dir{{c.Destination.ID, c.Season, 0}}
	seen := map[string]bool{}
	episodes := []int{}
	count := 0
	for len(queue) > 0 {
		j := queue[0]
		queue = queue[1:]
		if seen[j.ID] {
			continue
		}
		seen[j.ID] = true
		if len(seen) > 40 {
			return nil, errors.New("目标子目录过多，请选择本季专用目录")
		}
		entries, e := limitedWatchList(ctx, p.l.drive, j.ID)
		if e != nil {
			return nil, e
		}
		for _, v := range entries {
			count++
			if count > 1000 {
				return nil, errors.New("目标内容过多，请选择本季专用目录")
			}
			if v.File {
				if n, ok := episodeNumber(v.Name, c.Season, j.Season, true); ok {
					episodes = append(episodes, n)
				}
			} else if j.Depth < 4 {
				season := j.Season
				if n := seasonFrom(v.Name); n != 0 {
					season = n
				}
				if season == c.Season {
					queue = append(queue, dir{v.ID, season, j.Depth + 1})
				}
			} else {
				return nil, errors.New("目标目录层级过深，请选择具体剧集目录")
			}
		}
	}
	return mergeEpisodes(nil, episodes), nil
}

type watchCandidate struct {
	Episode int
	Entry   sharedEntry
	Parent  string
}
type watchSource struct {
	Preview       *sharePreview
	Items         map[int]watchCandidate
	URL, Password string
}

func sourceFits(c watchConfig, item resourceItem) bool {
	name := seriesName(namedSeasonRE.ReplaceAllString(chineseSeasonRE.ReplaceAllString(c.Title, ""), " "))
	if len([]rune(name)) < 2 || !strings.Contains(seriesName(item.Title), name) {
		return false
	}
	if c.Year != "" && !strings.Contains(item.Title, c.Year) {
		return false
	}
	if s := seasonFrom(item.Title); s != 0 && s != c.Season {
		return false
	}
	return true
}
func watchFolder(name, title string) bool {
	base := seriesName(namedSeasonRE.ReplaceAllString(chineseSeasonRE.ReplaceAllString(title, ""), " "))
	if base != "" && strings.Contains(seriesName(name), base) || seasonFrom(name) != 0 {
		return true
	}
	lower := strings.ToLower(name)
	for _, word := range []string{"正片", "视频", "剧集", "全集", "更新", "集", "1080", "2160", "4k", "episode", "season"} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	_, e := strconv.Atoi(strings.TrimSpace(name))
	return e == nil
}
func readWatchSource(ctx context.Context, p *panel, c watchConfig, item resourceItem, bound bool) (watchSource, error) {
	id, addr, e := parseShareURL(item.URL)
	if e != nil {
		return watchSource{}, e
	}
	b, _ := json.Marshal(map[string]string{"pwd_id": id, "passcode": item.Password})
	var token struct{ Stoken, Title string }
	if _, e = p.l.drive.cloudCall(ctx, "share/sharepage/token", url.Values{}, b, &token); e != nil {
		return watchSource{}, e
	}
	if !opaqueShareToken(token.Stoken, 16384) {
		return watchSource{}, malformed
	}
	pv := &sharePreview{ShareID: id, Stoken: token.Stoken, Title: token.Title, URL: addr}
	rootSeason := seasonFrom(firstText(item.Title, token.Title))
	if rootSeason == 0 && bound {
		rootSeason = c.Season
	}
	type dir struct {
		ID            string
		Season, Depth int
		Matched       bool
	}
	baseName := seriesName(namedSeasonRE.ReplaceAllString(chineseSeasonRE.ReplaceAllString(c.Title, ""), " "))
	queue := []dir{{"0", rootSeason, 0, bound || strings.Contains(seriesName(token.Title), baseName)}}
	seen := map[string]bool{}
	out := watchSource{Preview: pv, Items: map[int]watchCandidate{}, URL: addr, Password: item.Password}
	count := 0
	for len(queue) > 0 {
		j := queue[0]
		queue = queue[1:]
		if seen[j.ID] {
			continue
		}
		seen[j.ID] = true
		if len(seen) > 40 {
			return out, errors.New("分享目录过多，请绑定只包含本剧的分享")
		}
		for page := 1; page <= 10; page++ {
			data, e := p.l.drive.sharedPage(ctx, pv, j.ID, page)
			if e != nil {
				return out, e
			}
			for _, v := range data.Items {
				count++
				if count > 1000 {
					return out, errors.New("分享超过 1000 项，请绑定本剧专用分享")
				}
				if v.Dir {
					if !watchFolder(v.Name, c.Title) {
						continue
					}
					season := j.Season
					if n := seasonFrom(v.Name); n != 0 {
						season = n
					}
					if season != 0 && season != c.Season {
						continue
					}
					if j.Depth >= 4 {
						return out, errors.New("分享层级过深，请绑定具体剧集分享")
					}
					queue = append(queue, dir{v.ID, season, j.Depth + 1, j.Matched || strings.Contains(seriesName(v.Name), baseName)})
					continue
				}
				if !j.Matched && !strings.Contains(seriesName(v.Name), baseName) {
					continue
				}
				if !opaqueShareToken(v.Token, 8192) {
					continue
				}
				n, ok := episodeNumber(v.Name, c.Season, j.Season, bound || j.Season == c.Season || c.Season == 1)
				if !ok || n < c.Start || c.End > 0 && n > c.End {
					continue
				}
				previous, exists := out.Items[n]
				if !exists || episodeQuality(v.Name, v.Size) > episodeQuality(previous.Entry.Name, previous.Entry.Size) {
					out.Items[n] = watchCandidate{n, v, j.ID}
				}
			}
			if !data.More {
				break
			}
			if page == 10 {
				return out, errors.New("分享分页过多，请绑定具体剧集分享")
			}
		}
	}
	return out, nil
}
func watchMissing(source watchSource, known []int) []watchCandidate {
	seen := map[int]bool{}
	for _, n := range known {
		seen[n] = true
	}
	out := []watchCandidate{}
	for n, v := range source.Items {
		if !seen[n] {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Episode < out[j].Episode })
	return out
}
func (w *watchManager) pendingResult(ctx context.Context, p *panel, s *transferStore, c watchConfig) (watchResult, bool) {
	s.mu.Lock()
	var job *transferJob
	for _, j := range s.Jobs {
		if j.WatchID == c.ID && !j.WatchApplied {
			copy := j
			job = &copy
			break
		}
	}
	if job == nil {
		for _, j := range s.Jobs {
			if j.Scope == c.Scope && sameWatchPath(j.Trail, stepIDs(c.Destination.Trail)) && !j.WatchApplied && (j.State == "pending" || j.State == "submitting" || j.State == "uncertain") {
				copy := j
				job = &copy
				break
			}
		}
	}
	s.mu.Unlock()
	if job == nil {
		return watchResult{}, false
	}
	if job.Scope != c.Scope || !sameWatchPath(job.Trail, stepIDs(c.Destination.Trail)) {
		return watchResult{State: "blocked", Blocked: true, Message: "上次任务的目标账号或目录已变化，请核对后重新配置"}, true
	}
	view := job.view()
	if job.State == "pending" {
		var e error
		view, e = p.pollTransfer(ctx, s, job.ID)
		if e != nil {
			return watchResult{State: "pending", Delay: 30 * time.Second, Message: "暂时无法查询已提交任务，不会重复转存"}, true
		}
	}
	result := watchResult{State: view.State, Message: view.Message, Delay: 30 * time.Second}
	switch view.State {
	case "success":
		if job.WatchID == c.ID {
			result.Saved = append([]int{}, job.WatchEpisodes...)
			result.JobID = job.ID
		}
		result.Message = "转存完成；目标已不在 STRM 范围，请重新确认目录设置"
		if view.ScanQueued {
			result.Message = "转存完成，已安排 STRM 更新；继续核对其他缺集"
		}
	case "failed":
		if job.WatchID == c.ID {
			result.JobID = job.ID
		}
		result.Delay = time.Duration(c.Minutes) * time.Minute
	case "uncertain":
		result.Blocked = true
		result.Message = "目标目录有未确认的转存，请核对网盘与任务后再继续"
	}
	return result, true
}
func (w *watchManager) check(ctx context.Context, item watchItem) watchResult {
	c := item.Config
	p, e := w.target(c)
	if e != nil {
		return watchResult{State: "error", Blocked: !errors.Is(e, watchTargetUnavailable), Message: e.Error()}
	}
	s, e := p.transferStore()
	if e != nil {
		return watchResult{State: "blocked", Blocked: true, Message: "无法读取目标账号转存记录"}
	}
	if result, ok := w.pendingResult(ctx, p, s, c); ok {
		return result
	}
	if !p.l.selection().inside(stepIDs(c.Destination.Trail)) {
		return watchResult{State: "blocked", Blocked: true, Message: "追剧目录已移出 STRM 范围，请重新确认设置"}
	}
	s.mu.Lock()
	if s.Submitting {
		s.mu.Unlock()
		return watchResult{State: "waiting", Delay: 30 * time.Second, Message: "目标账号正在提交转存，稍后再检查"}
	}
	s.Submitting = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.Submitting = false; s.mu.Unlock() }()
	selection, e := p.l.resolveSelection(ctx, [][]string{stepIDs(c.Destination.Trail)})
	if e != nil {
		return watchResult{State: "blocked", Blocked: true, Message: "无法验证原目标目录，请重新选择目录"}
	}
	dest := selection.Folders[0]
	existing, e := watchExisting(ctx, p, c)
	if e != nil {
		return watchResult{State: "error", Message: "检查已有集数失败：" + friendlySelection(e)}
	}
	known := mergeEpisodes(item.Saved, existing)
	base := watchResult{State: "waiting", Message: "未发现需要转存的新集", Saved: existing}
	if c.End > 0 && allEpisodes(watchItem{Config: c, Saved: known}) {
		return base
	}
	var chosen watchSource
	var missing []watchCandidate
	tried := map[string]bool{}
	for _, bound := range []resourceItem{{URL: c.SourceURL, Password: c.SourcePassword}, {URL: item.LastSourceURL, Password: item.LastSourcePassword}} {
		if bound.URL == "" || tried[bound.URL] {
			continue
		}
		tried[bound.URL] = true
		source, err := readWatchSource(ctx, p, c, bound, bound.URL == c.SourceURL && c.SourceURL != "")
		if err == nil && len(source.Items) > 0 {
			base.SourceURL, base.SourcePassword = source.URL, source.Password
			if files := watchMissing(source, known); len(files) > 0 {
				chosen, missing = source, files
				break
			}
		}
	}
	if len(missing) == 0 {
		w.front.resourceMu.Lock()
		settings, err := w.front.readResourceSettings()
		w.front.resourceMu.Unlock()
		if err != nil || settings.URL == "" {
			base.State = "error"
			base.Message = "未找到新集，且尚未配置可用的 PanSou 搜索服务"
			return base
		}
		resources, _, err := fetchResources(ctx, settings, c.Keyword, false, w.front.resourceTransport)
		if err != nil {
			base.State = "error"
			base.Message = "自动搜索失败，请检查 PanSou 服务与令牌"
			return base
		}
		attempts := 0
		for _, r := range resources {
			if tried[r.URL] || !sourceFits(c, r) {
				continue
			}
			attempts++
			if attempts > 5 {
				break
			}
			tried[r.URL] = true
			source, err := readWatchSource(ctx, p, c, r, false)
			if err != nil || len(source.Items) == 0 {
				continue
			}
			base.SourceURL, base.SourcePassword = source.URL, source.Password
			if files := watchMissing(source, known); len(files) > 0 {
				chosen, missing = source, files
				break
			}
		}
		if len(missing) == 0 {
			base.Message = "未发现符合剧名、年份和季度的新集；可绑定本剧分享提高匹配准确度"
			return base
		}
	}
	if ctx.Err() != nil || !w.current(c) || !p.transferReady() {
		return watchResult{State: "waiting", Saved: existing, Message: "检查已取消，未提交新的转存"}
	}
	if p.l.scope() != c.Scope || !p.l.selection().inside(stepIDs(c.Destination.Trail)) {
		return watchResult{State: "blocked", Blocked: true, Saved: existing, Message: "目标账号或 STRM 范围已变化，尚未提交转存，请重新确认"}
	}
	parent := missing[0].Parent
	files := []string{}
	tokens := []string{}
	episodes := []int{}
	for _, v := range missing {
		if v.Parent == parent && len(files) < 20 {
			files = append(files, v.Entry.ID)
			tokens = append(tokens, v.Entry.Token)
			episodes = append(episodes, v.Episode)
		}
	}
	job := transferJob{ID: randomHex(), State: "submitting", Title: c.Title + " · 自动追剧", ShareURL: chosen.URL, Destination: firstText(dest.Path, "挂载根目录"), Message: "自动追剧正在提交转存", Count: len(files), Started: time.Now().UnixMilli(), Updated: time.Now().UnixMilli(), Scope: c.Scope, Trail: stepIDs(dest.Trail), WatchID: c.ID, WatchEpisodes: episodes}
	b, _ := json.Marshal([]any{c.ID, c.Revision, chosen.Preview.ShareID, parent, files, job.Trail})
	job.Fingerprint = digest(b)
	s.mu.Lock()
	previous := s.Jobs
	if len(s.Jobs) >= 50 {
		remove := -1
		for i := len(s.Jobs) - 1; i >= 0; i-- {
			j := s.Jobs[i]
			if j.State != "pending" && j.State != "submitting" && (j.WatchID == "" || j.WatchApplied) {
				remove = i
				break
			}
		}
		if remove < 0 {
			s.mu.Unlock()
			return watchResult{State: "error", Message: "转存记录已满，请先处理未确认任务"}
		}
		next := append([]transferJob(nil), s.Jobs...)
		s.Jobs = append(next[:remove], next[remove+1:]...)
	}
	s.Jobs = append([]transferJob{job}, s.Jobs...)
	if s.writeLocked() != nil {
		s.Jobs = previous
		s.mu.Unlock()
		return watchResult{State: "blocked", Blocked: true, Message: "无法保存转存记录，尚未向夸克提交"}
	}
	s.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{"fid_list": files, "fid_token_list": tokens, "to_pdir_fid": dest.ID, "pwd_id": chosen.Preview.ShareID, "stoken": chosen.Preview.Stoken, "pdir_fid": parent, "scene": "link"})
	view := p.executeTransfer(ctx, s, job.ID, payload)
	result := watchResult{State: view.State, Message: view.Message, SourceURL: chosen.URL, SourcePassword: chosen.Password, Saved: existing, Delay: 30 * time.Second}
	if view.State == "success" {
		result.Saved = mergeEpisodes(existing, episodes)
		result.JobID = job.ID
	} else if view.State == "failed" {
		result.JobID = job.ID
		result.Delay = time.Duration(c.Minutes) * time.Minute
	} else if view.State == "uncertain" {
		result.Blocked = true
	}
	return result
}
