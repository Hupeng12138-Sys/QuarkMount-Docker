package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const api = "https://drive.quark.cn/1/clouddrive/file/"
const ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

var validID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")
var expired = errors.New("夸克拒绝访问，请检查 Cookie、账号权限和目录 ID")
var malformed = errors.New("夸克返回格式异常，可能需要更新应用")
var network = errors.New("无法连接夸克服务，请检查网络、DNS 和系统时间")

type Config struct {
	Mobile       *mobileAccount
	AuthFolder   string
	Video        VideoConfig
	Root, Cookie string
	UID, GID     uint32
	Shared       bool
}

func (c *Config) validate() error {
	c.Root = strings.TrimSpace(c.Root)
	if c.Root == "" {
		c.Root = "0"
	}
	if !validID.MatchString(c.Root) {
		return errors.New("请填夸克目录 ID，根目录填 0")
	}
	c.Cookie = strings.TrimSpace(c.Cookie)
	if strings.HasPrefix(strings.ToLower(c.Cookie), "cookie:") {
		c.Cookie = strings.TrimSpace(c.Cookie[7:])
	}
	if len(c.Cookie) > 32768 || strings.ContainsAny(c.Cookie, "\r\n\x00") || !strings.Contains(c.Cookie, "=") {
		return errors.New("请在 secrets/cookie.txt 中填写完整的单行夸克 Cookie")
	}
	return nil
}

type Entry struct {
	Category int    `json:"category"`
	Inline   string `json:"-"`
	ID       string `json:"fid"`
	Name     string `json:"file_name"`
	File     bool   `json:"file"`
	Size     int64  `json:"size"`
	Updated  int64  `json:"updated_at"`
}
type Drive struct {
	mobile     *mobileAccount
	video      *Library
	client     *http.Client
	lock       sync.RWMutex
	cookie     string
	saveCookie func(string) error
	allowed    func() bool
	useMu      sync.RWMutex
	lifecycle  context.Context
	revoke     context.CancelFunc
	slots      chan struct{}
}

func newDrive(cookie string) *Drive {
	return &Drive{cookie: cookie, slots: make(chan struct{}, 6), client: &http.Client{
		Timeout: 75 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil || len(via) == 0 || via[0].URL.Hostname() == "drive.quark.cn" || via[0].URL.Hostname() == "drive-m.quark.cn" {
				return http.ErrUseLastResponse
			}
			if !trusted(req.URL) {
				req.Header.Del("Cookie")
			}
			return nil
		},
	}}
}
func trusted(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") && (host == "quark.cn" || strings.HasSuffix(host, ".quark.cn"))
}
func (d *Drive) request(ctx context.Context, method, addr string, payload []byte, span string) (*http.Response, error) {
	d.useMu.RLock()
	defer d.useMu.RUnlock()
	if d.allowed != nil && !d.allowed() {
		return nil, accountInactive
	}
	if d.lifecycle != nil && d.lifecycle.Err() != nil {
		return nil, accountInactive
	}
	var release func()
	if d.lifecycle != nil {
		linked, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(d.lifecycle, cancel)
		ctx = linked
		release = func() { stop(); cancel() }
	}
	keep := false
	defer func() {
		if !keep && release != nil {
			release()
		}
	}()
	req, err := http.NewRequestWithContext(ctx, method, addr, bytes.NewReader(payload))
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Hostname() == "" {
		return nil, malformed
	}
	req.Header.Set("User-Agent", ua)
	if req.URL.Hostname() == "drive-m.quark.cn" {
		req.Header.Set("User-Agent", mobileUA)
	}
	req.Header.Set("Referer", "https://pan.quark.cn/")
	if trusted(req.URL) && d.mobile == nil {
		d.lock.RLock()
		req.Header.Set("Cookie", d.cookie)
		d.lock.RUnlock()
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if span != "" {
		req.Header.Set("Range", span)
		req.Header.Set("Accept-Encoding", "identity")
	}
	res, err := d.client.Do(req)
	if err != nil {
		return nil, network
	}
	if req.URL.Host == "drive.quark.cn" && trusted(res.Request.URL) && res.StatusCode >= 200 && res.StatusCode < 300 {
		d.lock.Lock()
		previous := d.cookie
		for _, ck := range res.Cookies() {
			if (ck.Name != "__puus" && ck.Name != "__pus") || ck.Value == "" {
				continue
			}
			parts := strings.Split(d.cookie, ";")
			found := false
			for i, s := range parts {
				if strings.HasPrefix(strings.TrimSpace(s), ck.Name+"=") {
					parts[i] = ck.Name + "=" + ck.Value
					found = true
				}
			}
			if !found {
				parts = append(parts, ck.Name+"="+ck.Value)
			}
			d.cookie = strings.Join(parts, ";")
		}
		if previous != d.cookie && d.saveCookie != nil {
			if e := d.saveCookie(d.cookie); e != nil {
				report("网页登录凭据刷新后保存失败，请检查 state 目录权限")
			}
		}
		d.lock.Unlock()
	}
	if res.StatusCode >= 300 || res.StatusCode < 200 {
		var details Reply
		_ = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&details)
		res.Body.Close()
		return nil, &providerError{Status: res.StatusCode, Code: details.Code}
	}
	if release != nil {
		res.Body = &accountResponseBody{ReadCloser: res.Body, release: release}
		keep = true
	}
	return res, nil
}

type accountResponseBody struct {
	io.ReadCloser
	release func()
}

func (b *accountResponseBody) Close() error { e := b.ReadCloser.Close(); b.release(); return e }

type Reply struct {
	Code     int
	Status   int
	Data     json.RawMessage
	Metadata struct {
		Total *int `json:"_total"`
	}
}

func (d *Drive) call(ctx context.Context, action string, q url.Values, b []byte, dst any) (*int, error) {
	return d.cloudCall(ctx, "file/"+action, q, b, dst)
}
func (d *Drive) cloudCall(ctx context.Context, route string, q url.Values, b []byte, dst any) (*int, error) {
	q.Set("pr", "ucpro")
	q.Set("fr", "pc")
	endpoint := strings.TrimSuffix(api, "file/")
	if d.mobile != nil {
		endpoint = strings.TrimSuffix(mobileAPI, "file/")
		for k, v := range d.mobile.Params {
			q[k] = append([]string(nil), v...)
		}
	}
	method := "GET"
	if b != nil {
		method = "POST"
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	r, err := d.request(ctx, method, endpoint+route+"?"+q.Encode(), b, "")
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	var resp Reply
	if json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&resp) != nil {
		return nil, malformed
	}
	if resp.Code != 0 || resp.Status >= 400 {
		return nil, &providerError{Status: resp.Status, Code: resp.Code}
	}
	if json.Unmarshal(resp.Data, dst) != nil {
		return nil, malformed
	}
	return resp.Metadata.Total, nil
}
func (d *Drive) list(ctx context.Context, id string, probe bool) ([]Entry, error) {
	q := url.Values{"pdir_fid": {id}, "_fetch_total": {"1"}, "_size": {"100"}, "_sort": {"file_type:asc,file_name:asc"}}
	entries := []Entry{}
	seen := map[string]bool{}
	for page := 1; page <= 10000; page++ {
		q.Set("_page", strconv.Itoa(page))
		var obj struct{ List []Entry }
		total, err := d.call(ctx, "sort", q, nil, &obj)
		if err != nil {
			return nil, err
		}
		if obj.List == nil {
			return nil, malformed
		}
		old := len(entries)
		for _, f := range obj.List {
			if seen[f.ID] {
				continue
			}
			if !validID.MatchString(f.ID) || f.Size < 0 {
				return nil, malformed
			}
			seen[f.ID] = true
			f.Name = html.UnescapeString(f.Name)
			f.Name = strings.NewReplacer("/", "／", "\x00", "_").Replace(f.Name)
			if f.Name == "." || f.Name == ".." || f.Name == "" {
				f.Name = "_" + f.Name
			}
			entries = append(entries, f)
		}
		if probe || len(obj.List) == 0 || (total != nil && len(entries) >= *total) || (total == nil && len(obj.List) < 100) {
			if !probe && total != nil && len(entries) < *total {
				return nil, malformed
			}
			break
		}
		if old == len(entries) || page == 10000 {
			return nil, malformed
		}
	}
	names := map[string]bool{}
	for i := range entries {
		n := entries[i].Name
		for len(n) > 255 {
			_, size := utf8.DecodeLastRuneInString(n)
			n = n[:len(n)-size]
		}
		base := n
		for k := 2; names[n]; k++ {
			suffix := fmt.Sprintf(" (%d)", k)
			for len(base)+len(suffix) > 255 {
				_, size := utf8.DecodeLastRuneInString(base)
				base = base[:len(base)-size]
			}
			n = base + suffix
		}
		names[n] = true
		entries[i].Name = n
	}
	return entries, nil
}
func (d *Drive) link(ctx context.Context, id string) (string, error) {
	b, _ := json.Marshal(map[string][]string{"fids": {id}})
	var a []struct {
		Link string `json:"download_url"`
	}
	_, err := d.call(ctx, "download", url.Values{}, b, &a)
	if err != nil {
		return "", err
	}
	if len(a) == 0 || a[0].Link == "" {
		return "", expired
	}
	return a[0].Link, nil
}

// Each open file keeps one bounded read-ahead window for sequential and random reads.
type Reader struct {
	scopeAllowed func() bool
	mu           sync.Mutex
	d            *Drive
	f            Entry
	link         string
	start        int64
	buf          []byte
}

func (r *Reader) read(ctx context.Context, dst []byte, off int64) (int, error) {
	if r.scopeAllowed != nil && !r.scopeAllowed() {
		return 0, accountInactive
	}
	if r.d != nil && r.d.allowed != nil && !r.d.allowed() {
		return 0, accountInactive
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if off < 0 {
		return 0, malformed
	}
	if off >= r.f.Size || len(dst) == 0 {
		return 0, nil
	}
	if r.f.Inline != "" {
		return copy(dst, r.f.Inline[off:]), nil
	}
	size := min(int64(len(dst)), r.f.Size-off)
	if off >= r.start && off+size <= r.start+int64(len(r.buf)) {
		return copy(dst[:size], r.buf[off-r.start:]), nil
	}
	select {
	case r.d.slots <- struct{}{}:
		defer func() { <-r.d.slots }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	length := min(max(size, 2<<20), r.f.Size-off)
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if r.link == "" {
			r.link, err = r.d.link(ctx, r.f.ID)
			if err != nil {
				return 0, err
			}
		}
		var res *http.Response
		res, err = r.d.request(ctx, "GET", r.link, nil, fmt.Sprintf("bytes=%d-%d", off, off+length-1))
		if err != nil {
			r.link = ""
			if !errors.Is(err, expired) {
				return 0, err
			}
			continue
		}
		defer res.Body.Close()
		if res.StatusCode == 206 {
			want := fmt.Sprintf("bytes %d-%d/%d", off, off+length-1, r.f.Size)
			if res.Header.Get("Content-Range") != want {
				return 0, malformed
			}
		} else if res.StatusCode != 200 || off != 0 || res.ContentLength != r.f.Size {
			return 0, errors.New("服务器不支持分段读取")
		}
		buf := make([]byte, length)
		if _, err = io.ReadFull(res.Body, buf); err != nil {
			return 0, errors.New("下载中断")
		}
		r.buf = buf
		r.start = off
		return copy(dst[:size], buf), nil
	}
	return 0, err
}
