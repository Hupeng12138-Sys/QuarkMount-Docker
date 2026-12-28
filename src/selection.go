package main

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"
)

type directoryStep struct{ ID, Name string }
type selectedDirectory struct {
	ID, Path string
	Trail    []directoryStep
}
type directorySelection struct {
	Root    string
	Folders []selectedDirectory
}

func emptySelection(root string) *directorySelection {
	return &directorySelection{Root: root, Folders: []selectedDirectory{}}
}
func entireSelection(root string) *directorySelection {
	return &directorySelection{Root: root, Folders: []selectedDirectory{{ID: root, Path: "", Trail: []directoryStep{}}}}
}
func (s *directorySelection) valid() bool {
	if s == nil {
		return true
	}
	if !validID.MatchString(s.Root) || len(s.Folders) > 64 {
		return false
	}
	for _, f := range s.Folders {
		if !validID.MatchString(f.ID) || len(f.Trail) > 32 {
			return false
		}
		id := s.Root
		var names []string
		seen := map[string]bool{s.Root: true}
		for _, step := range f.Trail {
			if !validID.MatchString(step.ID) || seen[step.ID] || step.Name == "" || step.Name == "." || step.Name == ".." || strings.ContainsAny(step.Name, "/\x00") || len(step.Name) > 255 {
				return false
			}
			seen[step.ID] = true
			id = step.ID
			names = append(names, step.Name)
		}
		if f.ID != id || f.Path != strings.Join(names, "/") {
			return false
		}
	}
	return true
}
func stepIDs(trail []directoryStep) []string {
	out := make([]string, len(trail))
	for i, s := range trail {
		out[i] = s.ID
	}
	return out
}
func trailPrefix(parent, child []string) bool {
	if len(parent) > len(child) {
		return false
	}
	for i, id := range parent {
		if child[i] != id {
			return false
		}
	}
	return true
}
func (s *directorySelection) inside(trail []string) bool {
	for _, f := range s.Folders {
		if trailPrefix(stepIDs(f.Trail), trail) {
			return true
		}
	}
	return false
}
func (s *directorySelection) visible(trail []string) bool {
	if s.inside(trail) {
		return true
	}
	for _, f := range s.Folders {
		if trailPrefix(trail, stepIDs(f.Trail)) {
			return true
		}
	}
	return false
}
func (s *directorySelection) children(trail []string) []Entry {
	seen := map[string]bool{}
	var out []Entry
	for _, f := range s.Folders {
		ids := stepIDs(f.Trail)
		if len(ids) <= len(trail) || !trailPrefix(trail, ids) {
			continue
		}
		next := f.Trail[len(trail)]
		if !seen[next.ID] {
			out = append(out, Entry{ID: next.ID, Name: next.Name})
			seen[next.ID] = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
func (s *directorySelection) managesPath(p string) bool {
	for _, f := range s.Folders {
		if f.Path == "" || strings.HasPrefix(p, f.Path+"/") {
			return true
		}
	}
	return false
}
func (l *Library) selection() *directorySelection {
	if l.panel == nil {
		return l.fallbackSelection
	}
	l.panel.mu.RLock()
	s := l.panel.prefs.Selection
	l.panel.mu.RUnlock()
	if s == nil || s.Root != l.root {
		return l.emptySelection
	}
	return s
}
func (l *Library) playbackPermitted(trail []string, known bool) bool {
	s := l.selection()
	if !known {
		return s.inside(nil)
	}
	return s.inside(trail)
}

// Verify ancestry from the configured account root. Client-provided names and
// output paths are never accepted. Only the selected directories are traversed.
func (l *Library) resolveSelection(ctx context.Context, paths [][]string) (*directorySelection, error) {
	if len(paths) > 64 {
		return nil, errors.New("最多选择 64 个目录")
	}
	s := emptySelection(l.root)
	cache := map[string][]Entry{}
	for _, ids := range paths {
		if len(ids) > 32 {
			return nil, errors.New("目录层级不能超过 32 层")
		}
		current := l.root
		seen := map[string]bool{current: true}
		trail := []directoryStep{}
		names := []string{}
		for _, id := range ids {
			if !validID.MatchString(id) || seen[id] {
				return nil, errors.New("目录选择包含无效 ID 或重复层级")
			}
			entries, ok := cache[current]
			if !ok {
				var e error
				entries, e = l.drive.list(ctx, current, false)
				if e != nil {
					return nil, e
				}
				cache[current] = entries
			}
			var found *Entry
			for _, entry := range entries {
				if entry.ID == id && !entry.File {
					copy := entry
					found = &copy
					break
				}
			}
			if found == nil {
				return nil, errors.New("所选目录不在当前挂载根目录内，或目录已移动，请重新选择")
			}
			trail = append(trail, directoryStep{ID: id, Name: found.Name})
			names = append(names, found.Name)
			seen[id] = true
			current = id
		}
		s.Folders = append(s.Folders, selectedDirectory{ID: current, Path: strings.Join(names, "/"), Trail: trail})
	}
	// Selecting an ancestor includes its descendants. Keep just one scan root.
	sort.SliceStable(s.Folders, func(i, j int) bool { return len(s.Folders[i].Trail) < len(s.Folders[j].Trail) })
	var normalized []selectedDirectory
	seenIDs := map[string]bool{}
	for _, f := range s.Folders {
		covered := seenIDs[f.ID]
		for _, parent := range normalized {
			if trailPrefix(stepIDs(parent.Trail), stepIDs(f.Trail)) {
				covered = true
				break
			}
		}
		if !covered {
			normalized = append(normalized, f)
			seenIDs[f.ID] = true
		}
	}
	s.Folders = normalized
	if s.Folders == nil {
		s.Folders = []selectedDirectory{}
	}
	if !s.valid() {
		return nil, errors.New("目录名称或相对路径无效，请重新选择")
	}
	return s, nil
}
func (p *panel) selectionStatus() any {
	p.mu.RLock()
	saved := p.prefs.Selection
	p.mu.RUnlock()
	return map[string]any{"Root": p.l.root, "Selection": p.l.selection(), "RootChanged": saved != nil && saved.Root != p.l.root}
}
func (p *panel) saveSelection(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Root  string
		Paths [][]string
	}
	if !readJSON(w, r, &req) || req.Paths == nil {
		http.Error(w, "请提交要转换的目录列表；空列表表示暂停转换", 400)
		return
	}
	if req.Root != p.l.root {
		http.Error(w, "挂载根目录已变化，请重新读取目录后保存", 409)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	selection, e := p.l.resolveSelection(ctx, req.Paths)
	if e != nil {
		http.Error(w, "目录验证失败："+friendlySelection(e), 400)
		return
	}
	if p.manager != nil {
		p.manager.editMu.Lock()
		defer p.manager.editMu.Unlock()
		entry := p.manager.get(p.accountID)
		if entry == nil || entry.panel != p {
			http.Error(w, "账号已重新加载，请刷新后选择目录", 409)
			return
		}
	}
	// Cancel before waiting for the commit lock, so a large old scan stops quickly.
	p.mu.RLock()
	stop := p.scanCancel
	p.mu.RUnlock()
	if stop != nil {
		stop()
	}
	p.selectionCommit.Lock()
	defer p.selectionCommit.Unlock()
	p.mu.Lock()
	if p.scanCancel != nil {
		p.scanCancel()
	}
	prefs := p.prefs
	prefs.Selection = selection
	if p.writePreferencesLocked(prefs) != nil {
		p.mu.Unlock()
		http.Error(w, "无法保存目录选择，请检查 state 权限", 500)
		return
	}
	visible := make([]mediaItem, 0, len(p.items))
	for _, item := range p.items {
		if selection.inside(item.Trail) {
			visible = append(visible, item)
		}
	}
	p.items = visible
	enabled := true
	if p.manager != nil {
		enabled = p.manager.get(p.accountID).meta.Enabled
	}
	if enabled {
		p.queued = true
		select {
		case p.trigger <- struct{}{}:
		default:
		}
	} else {
		p.queued = false
	}
	select {
	case p.reset <- struct{}{}:
	default:
	}
	p.mu.Unlock()
	p.l.mu.Lock()
	for token := range p.l.videos {
		trail, known := p.l.videoTrails[token]
		if !(known && selection.inside(trail) || !known && selection.inside(nil)) {
			delete(p.l.videos, token)
			delete(p.l.videoTrails, token)
		}
	}
	p.l.mu.Unlock()
	sendJSON(w, 200, map[string]any{"Selection": selection, "Message": "目录范围已保存，只扫描所选目录；未选中目录的旧 STRM 文件保留，播放入口停用"})
}
func friendlySelection(e error) string {
	if errors.Is(e, expired) || errors.Is(e, network) || errors.Is(e, malformed) || errors.Is(e, accountInactive) {
		return friendly(e)
	}
	var provider *providerError
	if errors.As(e, &provider) {
		return friendly(e)
	}
	// Validation errors are local, fixed messages and contain no credentials.
	return e.Error()
}
func appendTrail(parent []string, id string) []string {
	out := append([]string(nil), parent...)
	return append(out, id)
}
