package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

var platformDenied = errors.New("夸克拒绝当前平台取链，请检查 Android 手机凭据")
var upstreamDenied = errors.New("夸克拒绝了请求，请检查账号权益和文件状态")
var playbackBusy = errors.New("取链请求较多，请稍后重试")

// Only numeric fields from upstream may reach logs or the management API.
type providerError struct{ Status, Code int }

func (e *providerError) Unwrap() error {
	switch {
	case e.Code == 14018:
		return platformDenied
	case e.Code == 50051 || e.Code == 31001 || e.Code == 401 || e.Status == 401 || e.Status == 403:
		return expired
	case e.Status == 429:
		return playbackBusy
	default:
		return upstreamDenied
	}
}
func (e *providerError) Error() string {
	return fmt.Sprintf("%s（状态 %d，错误码 %d）", e.Unwrap().Error(), e.Status, e.Code)
}

type playbackProblem struct {
	Kind, Message string
	Status, Code  int
}

func describePlayback(e error) playbackProblem {
	p := playbackProblem{Kind: "unavailable", Message: "没有可用转码地址，请检查转码状态、账号权益或尝试其他画质"}
	var upstream *providerError
	if errors.As(e, &upstream) {
		p.Status, p.Code = upstream.Status, upstream.Code
	}
	switch {
	case e == nil:
		return playbackProblem{Kind: "ok", Message: "已取得播放地址，最终播放仍需播放器和云端网络验证"}
	case errors.Is(e, accountInactive):
		p.Kind, p.Message = "inactive", accountInactive.Error()
	case errors.Is(e, platformDenied):
		p.Kind, p.Message = "platform", "当前平台无法取链，请导入有效 Android 手机凭据；目录可读不代表能够取链"
	case errors.Is(e, expired):
		p.Kind, p.Message = "auth", "夸克拒绝访问，登录凭据失效或账号权限不足，请更新当前使用的手机凭据或网页 Cookie"
	case errors.Is(e, playbackBusy):
		p.Kind, p.Message = "busy", "取链请求较多，请稍后重试"
	case errors.Is(e, network), errors.Is(e, context.DeadlineExceeded), errors.Is(e, context.Canceled):
		p.Kind, p.Message = "network", "无法完成夸克请求，请检查网络、DNS 和系统时间"
	case errors.Is(e, malformed):
		p.Kind, p.Message = "format", "夸克响应格式异常，可能需要更新应用"
	case errors.Is(e, upstreamDenied):
		p.Kind, p.Message = "denied", "夸克拒绝了请求，请检查账号权益和文件状态"
	}
	return p
}

type playLink struct {
	URL, Quality string
	HLS          bool
}
type cachedPlayback struct {
	link  playLink
	until time.Time
}
type playbackFlight struct {
	done chan struct{}
	link playLink
	err  error
}
type playbackState struct {
	mu      sync.Mutex
	cache   map[string]cachedPlayback
	flights map[string]*playbackFlight
}

// Share simultaneous requests for the same video. Cache URLs for at most 10s.
// The shared operation has its own bounded lifetime so one client cannot cancel others.
func (l *Library) getPlayback(ctx context.Context, id, quality string, fresh bool) (playLink, error) {
	if err := ctx.Err(); err != nil {
		return playLink{}, err
	}
	key := id + "\x00" + quality
	if fresh {
		key += "\x00probe"
	}
	s := &l.play
	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]cachedPlayback{}
		s.flights = map[string]*playbackFlight{}
	}
	if item, ok := s.cache[key]; !fresh && ok && time.Now().Before(item.until) {
		s.mu.Unlock()
		return item.link, nil
	}
	f := s.flights[key]
	if f == nil {
		select {
		case l.slots <- struct{}{}:
		default:
			s.mu.Unlock()
			return playLink{}, playbackBusy
		}
		f = &playbackFlight{done: make(chan struct{})}
		s.flights[key] = f
		go func() {
			defer func() { <-l.slots }()
			work, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			link, err := l.drive.playbackLink(work, id, quality)
			s.mu.Lock()
			defer s.mu.Unlock()
			f.link, f.err = link, err
			if err == nil && !fresh {
				for k, v := range s.cache {
					if time.Now().After(v.until) {
						delete(s.cache, k)
					}
				}
				if len(s.cache) >= 256 {
					for k := range s.cache {
						delete(s.cache, k)
						break
					}
				}
				s.cache[key] = cachedPlayback{link, time.Now().Add(10 * time.Second)}
			}
			delete(s.flights, key)
			close(f.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return playLink{}, ctx.Err()
	case <-f.done:
		return f.link, f.err
	}
}

func validQuality(s string) bool {
	switch s {
	case "", "auto", "low", "normal", "high", "super", "2k", "4k":
		return true
	}
	return false
}
func (l *Library) playbackPrefs() (string, bool) {
	if l.panel == nil {
		return "auto", false
	}
	l.panel.mu.RLock()
	defer l.panel.mu.RUnlock()
	return l.panel.prefs.Quality, l.panel.prefs.HLSCompat
}

type playbackRecord struct {
	At                                            int64
	Action, Video, Client, Quality, Kind, Message string
	Status, Code                                  int
	DurationMS                                    int64
}

func playerName(ua string) string {
	ua = strings.ToLower(ua)
	for _, s := range []string{"hills", "yamby", "infuse", "kodi", "vidhub", "emby", "jellyfin"} {
		if strings.Contains(ua, s) {
			return s
		}
	}
	return "其他"
}
func (l *Library) recordPlayback(action, token, ua, quality string, started time.Time, e error) {
	p := describePlayback(e)
	if len(token) > 8 {
		token = token[:8] + "…"
	}
	r := playbackRecord{At: time.Now().UnixMilli(), Action: action, Video: token, Client: playerName(ua), Quality: quality, Kind: p.Kind, Message: p.Message, Status: p.Status, Code: p.Code, DurationMS: time.Since(started).Milliseconds()}
	if l.panel != nil {
		l.panel.mu.Lock()
		l.panel.plays = append([]playbackRecord{r}, l.panel.plays...)
		if len(l.panel.plays) > 100 {
			l.panel.plays = l.panel.plays[:100]
		}
		l.panel.mu.Unlock()
	}
	b, _ := json.Marshal(r)
	report("[playback]", string(b))
}

type capabilityResult struct {
	State, Kind, Message string
	Status, Code         int
}
type capabilityReport struct {
	At                  int64
	Mobile              bool
	Directory, Playback capabilityResult
}

func capability(e error) capabilityResult {
	p := describePlayback(e)
	state := "ok"
	if e != nil {
		state = "error"
	}
	return capabilityResult{State: state, Kind: p.Kind, Message: p.Message, Status: p.Status, Code: p.Code}
}
func (p *panel) checkCapabilities(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result := capabilityReport{At: time.Now().UnixMilli(), Mobile: p.l.drive.mobile != nil}
	_, e := p.l.drive.list(ctx, p.l.root, true)
	result.Directory = capability(e)
	if e == nil {
		result.Directory.Message = "网盘目录可读取"
	}
	p.mu.RLock()
	token := ""
	if len(p.items) > 0 {
		token = p.items[0].Token
	}
	p.mu.RUnlock()
	result.Playback = capabilityResult{State: "not_tested", Kind: "not_tested", Message: "请先扫描至少一个视频，再检测取链"}
	if token != "" {
		p.l.mu.RLock()
		id, ok := p.l.videos[token]
		p.l.mu.RUnlock()
		if ok {
			quality, _ := p.l.playbackPrefs()
			started := time.Now()
			link, err := p.l.getPlayback(ctx, id, quality, true)
			result.Playback = capability(err)
			p.l.recordPlayback("check", token, r.UserAgent(), link.Quality, started, err)
		}
	}
	p.mu.Lock()
	p.capabilities = &result
	p.mu.Unlock()
	sendJSON(w, 200, result)
}
func (p *panel) checkVideo(w http.ResponseWriter, r *http.Request) {
	var req struct{ Token string }
	if !readJSON(w, r, &req) {
		http.Error(w, "请求无效", 400)
		return
	}
	p.l.mu.RLock()
	id, ok := p.l.videos[req.Token]
	trail, known := p.l.videoTrails[req.Token]
	p.l.mu.RUnlock()
	if !ok || !p.l.playbackPermitted(trail, known) {
		http.NotFound(w, r)
		return
	}
	quality, _ := p.l.playbackPrefs()
	started := time.Now()
	link, e := p.l.getPlayback(r.Context(), id, quality, true)
	p.l.recordPlayback("check", req.Token, r.UserAgent(), link.Quality, started, e)
	sendJSON(w, 200, map[string]any{"Result": capability(e), "Quality": link.Quality})
}
