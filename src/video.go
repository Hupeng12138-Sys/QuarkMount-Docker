package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type VideoConfig struct {
	Base     string
	Key      []byte
	Minutes  int
	Original bool
}

func videoConfig(ip, port, interval, mode string, key []byte) (VideoConfig, error) {
	v := VideoConfig{Key: key}
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return v, errors.New("STRM_HOST 必须填写飞牛的局域网 IPv4 地址")
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1024 || p > 65535 {
		return v, errors.New("STRM_PORT 范围为 1024 至 65535")
	}
	v.Base = "http://" + net.JoinHostPort(ip, strconv.Itoa(p))
	if len(key) != 32 {
		return v, errors.New("播放密钥应为 32 字节，请检查 secrets/strm.key")
	}
	v.Minutes, err = strconv.Atoi(interval)
	if err != nil || v.Minutes < 5 || v.Minutes > 10080 {
		return v, errors.New("STRM_INTERVAL 应为 5 至 10080 分钟")
	}
	switch mode {
	case "strm":
	case "original":
		v.Original = true
	default:
		return v, errors.New("VIDEO_MODE 只支持 strm 或 original")
	}
	return v, nil
}

type Library struct {
	panel                             *panel
	conf                              VideoConfig
	root                              string
	drive                             *Drive
	slots                             chan struct{}
	mu                                sync.RWMutex
	videos                            map[string]string
	play                              playbackState
	epoch                             string
	accountID                         string
	videoTrails                       map[string][]string
	fallbackSelection, emptySelection *directorySelection
}

func newLibrary(d *Drive, c Config) *Library {
	return &Library{conf: c.Video, root: c.Root, drive: d, slots: make(chan struct{}, 4), videos: make(map[string]string), videoTrails: map[string][]string{}, fallbackSelection: entireSelection(c.Root), emptySelection: emptySelection(c.Root)}
}
func (l *Library) token(id string) string {
	mac := hmac.New(sha256.New, l.conf.Key)
	mac.Write([]byte(l.root + "\x00" + id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func (l *Library) playPrefix() string {
	if l.accountID != "" && l.accountID != "default" {
		return "/a/" + l.accountID + "/v/"
	}
	return "/v/"
}
func isVideo(e Entry) bool {
	if !e.File {
		return false
	}
	switch strings.ToLower(path.Ext(e.Name)) {
	case ".strm", ".nfo", ".srt", ".ass", ".sup", ".vtt", ".ssa", ".jpg", ".png", ".txt", ".mp3", ".flac", ".m4a":
		return false
	case ".mp4", ".mkv", ".mov", ".webm", ".m4v", ".ts", ".m2ts", ".mts", ".avi", ".flv", ".wmv", ".rmvb", ".rm", ".mpeg", ".mpg", ".vob", ".asf", ".3gp", ".f4v", ".divx", ".m2v", ".ogv", ".mxf":
		return true
	}
	return e.Category == 1
}
func short(s string, n int) string {
	for len(s) > n {
		_, k := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-k]
	}
	return s
}

// Keep generated file names readable on SMB clients that disallow these characters.
var strmNames = strings.NewReplacer("<", "＜", ">", "＞", ":", "：", "?", "？", "*", "＊", "|", "｜", "\\", "＼", "\"", "＂", "\r", "_", "\n", "_")

// Use the same deterministic names and one-line URLs in FUSE and on disk.
func (l *Library) project(list []Entry) []Entry {
	return l.projectAt(list, nil)
}
func (l *Library) projectAt(list []Entry, trail []string) []Entry {
	items := append([]Entry(nil), list...)
	used := map[string]bool{}
	for _, v := range items {
		if !isVideo(v) {
			used[strings.ToLower(v.Name)] = true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, v := range items {
		if !isVideo(v) {
			continue
		}
		stem := strmNames.Replace(strings.TrimSpace(strings.TrimSuffix(v.Name, path.Ext(v.Name))))
		if stem == "" || stem == "." || stem == ".." {
			stem = "video-" + v.ID
		}
		suffix := ".strm"
		for n := 2; ; n++ {
			name := short(stem, 255-len(suffix)) + suffix
			if !used[strings.ToLower(name)] {
				v.Name = name
				used[strings.ToLower(name)] = true
				break
			}
			suffix = fmt.Sprintf(" (%d).strm", n)
		}
		token := l.token(v.ID)
		l.videos[token] = v.ID
		l.videoTrails[token] = append([]string(nil), trail...)
		v.Inline = l.conf.Base + l.playPrefix() + token + "\n"
		v.Size = int64(len(v.Inline))
		items[i] = v
	}
	return items
}

type videoInfo struct {
	URL, Resolution, Format string
	Height, Width           int
	Success, Finish         *bool
}
type playVariant struct {
	Resolution string
	Info       videoInfo `json:"video_info"`
	Normal     videoInfo `json:"normal_video_info"`
}

func quality(v playVariant) int64 {
	res := v.Resolution
	if res == "" {
		res = v.Info.Resolution
	}
	if v.Info.Height > 0 && v.Info.Width > 0 {
		return int64(v.Info.Height) * int64(v.Info.Width)
	}
	return map[string]int64{"4k": 3840 * 2160, "2k": 2560 * 1440, "super": 1920 * 1080, "high": 1280 * 720, "normal": 854 * 480, "low": 640 * 360}[strings.ToLower(res)]
}
func playable(s string) bool {
	if len(s) > 16384 || strings.ContainsAny(s, "\r\n\t \\") {
		return false
	}
	u, e := url.Parse(s)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || !strings.Contains(h, ".") || strings.HasSuffix(h, ".local") {
		return false
	}
	if ip, err := netip.ParseAddr(h); err == nil && (!ip.IsGlobalUnicast() || ip.IsPrivate()) {
		return false
	}
	return true
}
func (d *Drive) playback(ctx context.Context, id string) (string, error) {
	link, e := d.playbackLink(ctx, id, "auto")
	return link.URL, e
}
func (d *Drive) playbackLink(ctx context.Context, id, maxQuality string) (playLink, error) {
	data, _ := json.Marshal(map[string]string{"fid": id, "resolutions": "low,normal,high,super,2k,4k", "supports": "fmp4_av,m3u8,dolby_vision"})
	var resp struct {
		Videos []playVariant `json:"video_list"`
	}
	if _, err := d.call(ctx, "v2/play/project", url.Values{}, data, &resp); err != nil {
		return playLink{}, err
	}
	best := playLink{}
	rank := int64(-1)
	ceiling := int64(1 << 62)
	if maxQuality != "" && maxQuality != "auto" {
		ceiling = quality(playVariant{Resolution: maxQuality})
	}
	for _, v := range resp.Videos {
		// Prefer the muxed audio+video rendition over a possibly video-only track.
		for _, i := range []videoInfo{v.Normal, v.Info} {
			if (i.Success != nil && !*i.Success) || (i.Finish != nil && !*i.Finish) || !playable(i.URL) {
				continue
			}
			candidate := playVariant{Resolution: v.Resolution, Info: i}
			q := quality(candidate)
			// Known resolution labels are a better ceiling than dimensions of wide films.
			label := v.Resolution
			if label == "" {
				label = i.Resolution
			}
			level := quality(playVariant{Resolution: label})
			if maxQuality != "" && maxQuality != "auto" && ((level > 0 && level > ceiling) || (level == 0 && (q == 0 || q > ceiling))) {
				continue
			}
			if q > rank {
				label = strings.ToLower(label)
				if !validQuality(label) && label != "dolby_vision" && label != "dolby" && label != "dv" {
					label = "auto"
				}
				if label == "" {
					label = "auto"
				}
				best = playLink{URL: i.URL, Quality: label, HLS: strings.Contains(strings.ToLower(i.URL+" "+i.Format), "m3u8")}
				rank = q
			}
			break
		}
	}
	if best.URL == "" {
		return playLink{}, errors.New("夸克未提供可用的转码地址")
	}
	return best, nil
}

// Nobody may select an arbitrary fid, supply a redirect target, or request proxying.
func (l *Library) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if l.panel != nil && (r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/api/admin/")) {
		l.panel.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Method not allowed", 405)
		return
	}
	if r.URL.Path == "/health" {
		w.WriteHeader(204)
		return
	}
	token, ok := strings.CutPrefix(r.URL.Path, "/v/")
	l.mu.RLock()
	id, found := l.videos[token]
	trail, known := l.videoTrails[token]
	l.mu.RUnlock()
	if !ok || !found || !l.playbackPermitted(trail, known) || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	started := time.Now()
	quality, compat := l.playbackPrefs()
	dst, e := l.getPlayback(r.Context(), id, quality, false)
	if e != nil {
		l.recordPlayback("error", token, r.UserAgent(), "", started, e)
		p := describePlayback(e)
		w.Header().Set("X-QuarkMount-Error", p.Kind)
		if p.Code != 0 {
			w.Header().Set("X-QuarkMount-Code", strconv.Itoa(p.Code))
		}
		status := 502
		if errors.Is(e, playbackBusy) {
			status = 429
			w.Header().Set("Retry-After", "3")
		}
		http.Error(w, p.Message, status)
		return
	}
	client := playerName(r.UserAgent())
	if compat && dst.HLS && (client == "hills" || client == "yamby") {
		playlist, err := l.playlist(r.Context(), dst.URL)
		if err != nil {
			l.recordPlayback("error", token, r.UserAgent(), dst.Quality, started, err)
			http.Error(w, describePlayback(err).Message, 502)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(len(playlist)))
		w.WriteHeader(200)
		if r.Method != "HEAD" {
			_, _ = w.Write(playlist)
		}
		l.recordPlayback("playlist", token, r.UserAgent(), dst.Quality, started, nil)
		return
	}
	w.Header().Set("Location", dst.URL)
	w.WriteHeader(http.StatusFound)
	l.recordPlayback("redirect", token, r.UserAgent(), dst.Quality, started, nil)
}
func (l *Library) start(addr, dir string, trigger chan struct{}) (func(), error) {
	l.panel.trigger = trigger
	if e := l.restore(dir); e != nil {
		report("无法恢复播放索引，将等待重新扫描")
	}
	ln, e := net.Listen("tcp4", addr)
	if e != nil {
		return nil, e
	}
	server := &http.Server{Handler: l, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 35 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			report("播放服务异常退出")
		}
	}()
	go l.panel.schedule(ctx, dir)
	return func() { cancel(); server.Close() }, nil
}
