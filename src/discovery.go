package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const discoveryPageSize = 18
const maxPosterBytes = 2 << 20
const posterCacheBudget = 32 << 20

type discoveryBoard struct{ Collection, Kind, Tag, Name string }

var discoveryBoards = map[string]discoveryBoard{
	"realtime_hot":  {"subject_real_time_hotest", "tv", "热门", "实时热门"},
	"movie_hot":     {"movie_hot_gaia", "movie", "热门", "热门电影"},
	"movie_showing": {"movie_showing", "movie", "最新", "正在上映"},
	"tv_hot":        {"tv_hot", "tv", "热门", "热门剧集"},
	"tv_cn":         {"tv_domestic", "tv", "国产剧", "国产剧"},
	"tv_us":         {"tv_american", "tv", "美剧", "美剧"},
	"tv_kr":         {"tv_korean", "tv", "韩剧", "韩剧"},
	"tv_jp":         {"tv_japanese", "tv", "日剧", "日剧"},
	"anime":         {"tv_animation", "tv", "动画", "动漫"},
	"variety":       {"tv_variety_show", "tv", "综艺", "综艺"},
}
var doubanID = regexp.MustCompile(`^[0-9]{1,16}$`)
var posterHost = regexp.MustCompile(`^img[0-9]*\.doubanio\.com$`)
var metadataYear = regexp.MustCompile(`(?:19|20|21)[0-9]{2}`)
var metadataUnavailable = errors.New("无法读取豆瓣榜单，请检查 NAS 网络或稍后重试")

type discoveryItem struct {
	ID, Title, Year, Poster, URL, Kind, Overview string
	Rating                                       float64
}
type discoveryPage struct {
	Items               []discoveryItem
	Board               string
	Page, Year          int
	More, Cached, Stale bool
	Updated             int64
	Message             string
}
type discoveryCache struct {
	Data discoveryPage
	At   time.Time
}
type discoveryFlight struct {
	Done chan struct{}
	Data discoveryPage
	Err  error
}
type posterReference struct {
	URL string
	At  time.Time
}
type posterImage struct {
	Bytes []byte
	Type  string
	At    time.Time
}
type posterFlight struct {
	Done  chan struct{}
	Image posterImage
	Err   error
}
type discoveryState struct {
	mu                        sync.Mutex
	pages                     map[string]discoveryCache
	flights                   map[string]*discoveryFlight
	posters                   map[string]posterReference
	images                    map[string]posterImage
	imageFlights              map[string]*posterFlight
	imageBytes                int
	metadataSlots, imageSlots chan struct{}
	transport                 http.RoundTripper
}

func (p *panel) discoveryData() *discoveryState {
	p.discoveryMu.Lock()
	defer p.discoveryMu.Unlock()
	if p.discovery == nil {
		p.discovery = &discoveryState{pages: map[string]discoveryCache{}, flights: map[string]*discoveryFlight{}, posters: map[string]posterReference{}, images: map[string]posterImage{}, imageFlights: map[string]*posterFlight{}, metadataSlots: make(chan struct{}, 2), imageSlots: make(chan struct{}, 4)}
	}
	return p.discovery
}
func (p *panel) discoverOperation(w http.ResponseWriter, r *http.Request, op string) bool {
	if op != "GET discover/list" && op != "GET discover/poster" {
		return false
	}
	s := p.discoveryData()
	if op == "GET discover/poster" {
		id := r.URL.Query().Get("id")
		if len(id) != 64 || !validID.MatchString(id) {
			http.Error(w, "海报标识无效", 400)
			return true
		}
		img, e := s.poster(r.Context(), id)
		if e != nil {
			http.Error(w, "海报暂不可用", 404)
			return true
		}
		w.Header().Set("Content-Type", img.Type)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Write(img.Bytes)
		return true
	}
	q := r.URL.Query()
	board := q.Get("board")
	if board == "" {
		board = "realtime_hot"
	}
	page, e := strconv.Atoi(firstText(q.Get("page"), "1"))
	year, ey := strconv.Atoi(firstText(q.Get("year"), "0"))
	if _, ok := discoveryBoards[board]; !ok || e != nil || ey != nil || page < 1 || page > 100 || year != 0 && (year < 1900 || year > time.Now().Year()+1) {
		http.Error(w, "影片分类、年份或页码无效", 400)
		return true
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(35 * time.Second))
	data, e := s.board(r.Context(), board, year, page, q.Get("refresh") == "true")
	if e != nil {
		http.Error(w, "影视发现暂不可用，请检查 NAS 到豆瓣的网络，或稍后重试", 502)
		return true
	}
	sendJSON(w, 200, data)
	return true
}
func (s *discoveryState) request(ctx context.Context, addr string, limit int) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if e != nil {
		return nil, metadataUnavailable
	}
	req.Header.Set("User-Agent", ua)
	referer := "https://movie.douban.com/"
	if req.URL.Hostname() == "m.douban.com" {
		referer = "https://m.douban.com/"
	}
	req.Header.Set("Referer", referer)
	client := &http.Client{Timeout: 10 * time.Second, Transport: s.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, metadataUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, metadataUnavailable
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if e != nil || len(b) > limit {
		return nil, metadataUnavailable
	}
	return b, nil
}
func (s *discoveryState) board(ctx context.Context, board string, year, page int, refresh bool) (discoveryPage, error) {
	key := board + ":" + strconv.Itoa(year) + ":" + strconv.Itoa(page)
	s.mu.Lock()
	old, haveOld := s.pages[key]
	if haveOld && (time.Since(old.At) < 10*time.Minute && !refresh || time.Since(old.At) < 30*time.Second) {
		data := old.Data
		data.Cached = true
		s.mu.Unlock()
		return data, nil
	}
	f := s.flights[key]
	if f == nil {
		if len(s.flights) >= 8 {
			s.mu.Unlock()
			return discoveryPage{}, metadataUnavailable
		}
		f = &discoveryFlight{Done: make(chan struct{})}
		s.flights[key] = f
		go func() {
			work, cancel := context.WithTimeout(context.Background(), 24*time.Second)
			defer cancel()
			var data discoveryPage
			var e error
			select {
			case s.metadataSlots <- struct{}{}:
				data, e = s.fetchBoard(work, board, year, page)
				<-s.metadataSlots
			case <-work.Done():
				e = work.Err()
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if e == nil {
				for i := range data.Items {
					v := &data.Items[i]
					if v.Poster != "" {
						id := digest([]byte(v.Poster))
						s.posters[id] = posterReference{URL: v.Poster, At: time.Now()}
						v.Poster = adminPath + "discover/poster?id=" + id
					}
				}
				if len(s.pages) >= 32 {
					var oldest string
					var at time.Time
					for k, v := range s.pages {
						if oldest == "" || v.At.Before(at) {
							oldest, at = k, v.At
						}
					}
					delete(s.pages, oldest)
				}
				s.pages[key] = discoveryCache{Data: data, At: time.Now()}
				for len(s.posters) > 2048 {
					var oldest string
					var at time.Time
					for k, v := range s.posters {
						if oldest == "" || v.At.Before(at) {
							oldest, at = k, v.At
						}
					}
					delete(s.posters, oldest)
				}
			} else if haveOld && time.Since(old.At) < 24*time.Hour {
				data = old.Data
				data.Stale = true
				data.Cached = true
				data.Message = "榜单更新失败，正在显示此前缓存；数据可能已变化"
				e = nil
			}
			f.Data, f.Err = data, e
			close(f.Done)
			delete(s.flights, key)
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return discoveryPage{}, ctx.Err()
	case <-f.Done:
		return f.Data, f.Err
	}
}

type doubanSubject struct {
	ID, Year, Rating, Rate, Cover json.RawMessage
	Title, Type                   string
	Subtitle                      string `json:"card_subtitle"`
	Info                          string
	Episodes                      string `json:"episodes_info"`
	Pic                           struct{ Large, Normal string }
}

func rawMetadataText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	if string(raw) == "null" {
		return ""
	}
	return string(raw)
}
func safePoster(raw string) string {
	if len(raw) > 2048 {
		return ""
	}
	u, e := url.Parse(raw)
	if e != nil || (u.Scheme != "https" && u.Scheme != "http") || !posterHost.MatchString(strings.ToLower(u.Host)) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.HasPrefix(u.Path, "/view/photo/") {
		return ""
	}
	u.Scheme = "https"
	u.Host = strings.ToLower(u.Host)
	return u.String()
}
func normalizeSubjects(raw []doubanSubject, kind string, year int) []discoveryItem {
	out := []discoveryItem{}
	seen := map[string]bool{}
	for _, v := range raw {
		id := rawMetadataText(v.ID)
		if !doubanID.MatchString(id) {
			continue
		}
		title := resourceText(v.Title, 200)
		if title == "" {
			continue
		}
		typ := kind
		if v.Type == "movie" || v.Type == "tv" {
			typ = v.Type
		} else if v.Type != "" {
			continue
		}
		key := typ + "_" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		y := metadataYear.FindString(firstText(rawMetadataText(v.Year), v.Subtitle))
		if year != 0 && y != strconv.Itoa(year) {
			continue
		}
		var rating struct{ Value json.RawMessage }
		_ = json.Unmarshal(v.Rating, &rating)
		score, _ := strconv.ParseFloat(firstText(rawMetadataText(rating.Value), rawMetadataText(v.Rate)), 64)
		if !(score > 0 && score <= 10) {
			score = 0
		}
		var cover struct{ URL string }
		_ = json.Unmarshal(v.Cover, &cover)
		poster := firstText(v.Pic.Large, v.Pic.Normal, cover.URL)
		if poster == "" {
			var text string
			if json.Unmarshal(v.Cover, &text) == nil {
				poster = text
			}
		}
		out = append(out, discoveryItem{ID: key, Title: title, Year: y, Rating: score, Poster: safePoster(poster), Kind: typ, URL: "https://movie.douban.com/subject/" + id + "/", Overview: resourceText(firstText(v.Subtitle, v.Info, v.Episodes), 1200)})
		if len(out) >= discoveryPageSize {
			break
		}
	}
	return out
}
func (s *discoveryState) fetchBoard(ctx context.Context, key string, year, page int) (discoveryPage, error) {
	board := discoveryBoards[key]
	start := (page - 1) * discoveryPageSize
	q := url.Values{"start": {strconv.Itoa(start)}, "count": {strconv.Itoa(discoveryPageSize)}, "items_only": {"1"}, "for_mobile": {"1"}}
	addr := "https://m.douban.com/rexxar/api/v2/subject_collection/" + board.Collection + "/items"
	if year != 0 {
		addr = "https://m.douban.com/rexxar/api/v2/" + board.Kind + "/recommend"
		tag := board.Tag
		if tag == "热门" || tag == "最新" {
			tag = ""
		}
		q.Set("tags", strings.TrimRight(strconv.Itoa(year)+","+tag, ","))
		q.Set("sort", "T")
		q.Set("selected_categories", "{}")
		q.Set("uncollect", "false")
	}
	b, e := s.request(ctx, addr+"?"+q.Encode(), 4<<20)
	var data struct {
		Subjects []doubanSubject `json:"subject_collection_items"`
		Items    []doubanSubject
		Total    *int
	}
	if e == nil {
		if json.Unmarshal(b, &data) != nil {
			e = metadataUnavailable
		} else if year != 0 && data.Items == nil || year == 0 && data.Subjects == nil {
			e = metadataUnavailable
		}
	}
	legacy := false
	if e != nil && year == 0 {
		q = url.Values{"type": {board.Kind}, "tag": {board.Tag}, "sort": {"recommend"}, "page_limit": {strconv.Itoa(discoveryPageSize)}, "page_start": {strconv.Itoa(start)}}
		b, e = s.request(ctx, "https://movie.douban.com/j/search_subjects?"+q.Encode(), 4<<20)
		var old struct{ Subjects []doubanSubject }
		if e == nil {
			if json.Unmarshal(b, &old) != nil || old.Subjects == nil {
				e = metadataUnavailable
			} else {
				data.Subjects = old.Subjects
				legacy = true
			}
		}
	}
	if e != nil {
		return discoveryPage{}, e
	}
	raw := data.Subjects
	if year != 0 {
		raw = data.Items
	}
	more := len(raw) >= discoveryPageSize
	if data.Total != nil && *data.Total >= 0 {
		more = start+len(raw) < *data.Total
	}
	out := discoveryPage{Items: normalizeSubjects(raw, board.Kind, year), Board: board.Name, Page: page, Year: year, More: more, Updated: time.Now().UnixMilli()}
	if legacy {
		out.Message = "当前使用豆瓣备用榜单，分类热度可能不同"
	}
	return out, nil
}
func (s *discoveryState) poster(ctx context.Context, id string) (posterImage, error) {
	s.mu.Lock()
	if img, ok := s.images[id]; ok && time.Since(img.At) < time.Hour {
		s.mu.Unlock()
		return img, nil
	}
	ref, ok := s.posters[id]
	if !ok || time.Since(ref.At) > 24*time.Hour || safePoster(ref.URL) == "" {
		s.mu.Unlock()
		return posterImage{}, metadataUnavailable
	}
	f := s.imageFlights[id]
	if f == nil {
		if len(s.imageFlights) >= 64 {
			s.mu.Unlock()
			return posterImage{}, metadataUnavailable
		}
		f = &posterFlight{Done: make(chan struct{})}
		s.imageFlights[id] = f
		go func() {
			work, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			var b []byte
			var e error
			select {
			case s.imageSlots <- struct{}{}:
				b, e = s.request(work, ref.URL, maxPosterBytes)
				<-s.imageSlots
			case <-work.Done():
				e = work.Err()
			}
			typ := http.DetectContentType(b)
			if typ != "image/jpeg" && typ != "image/png" && typ != "image/webp" {
				e = metadataUnavailable
			}
			img := posterImage{Bytes: b, Type: typ, At: time.Now()}
			s.mu.Lock()
			defer s.mu.Unlock()
			if e == nil {
				if previous, ok := s.images[id]; ok {
					s.imageBytes -= len(previous.Bytes)
					delete(s.images, id)
				}
				for s.imageBytes+len(b) > posterCacheBudget {
					var oldest string
					var at time.Time
					for k, v := range s.images {
						if oldest == "" || v.At.Before(at) {
							oldest, at = k, v.At
						}
					}
					s.imageBytes -= len(s.images[oldest].Bytes)
					delete(s.images, oldest)
				}
				s.images[id] = img
				s.imageBytes += len(b)
			}
			f.Image, f.Err = img, e
			close(f.Done)
			delete(s.imageFlights, id)
		}()
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return posterImage{}, ctx.Err()
	case <-f.Done:
		return f.Image, f.Err
	}
}
