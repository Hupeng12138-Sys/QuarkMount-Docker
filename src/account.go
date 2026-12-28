package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

// A challenge belongs to one authenticated administrator session. Tickets and
// cookies never leave the backend. A new challenge invalidates the old one.
type qrLogin struct {
	mu            sync.Mutex
	owner, token  string
	expires, last time.Time
	cookies       map[string]string
}
type runtimeSettings struct{ Root, Base string }

func (p *panel) writeState(name string, data []byte) error {
	dir, e := os.OpenRoot(p.folder)
	if e != nil {
		return e
	}
	defer dir.Close()
	return atomicWrite(dir, name, data, 0600)
}
func (q *qrLogin) get(ctx context.Context, client *http.Client, addr string, dst any) error {
	req, e := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if e != nil {
		return malformed
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Referer", "https://pan.quark.cn/")
	for n, v := range q.cookies {
		req.AddCookie(&http.Cookie{Name: n, Value: v})
	}
	res, e := client.Do(req)
	if e != nil {
		return network
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return network
	}
	for _, c := range res.Cookies() {
		if c.Value != "" {
			q.cookies[c.Name] = c.Value
		}
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(dst) != nil {
		return malformed
	}
	return nil
}
func (p *panel) account(w http.ResponseWriter, r *http.Request, op, owner string) {
	q := &p.qr
	q.mu.Lock()
	defer q.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	fail := func(e error) { http.Error(w, friendly(e), 502) }
	if op == "POST account/qr" {
		if time.Since(q.last) < 2*time.Second {
			http.Error(w, "请稍后再刷新二维码", 429)
			return
		}
		q.token = ""
		q.last = time.Now()
		q.cookies = map[string]string{}
		var v struct {
			Status int
			Data   struct {
				Members struct {
					Token string `json:"token"`
				}
			}
		}
		if e := q.get(ctx, p.l.drive.client, "https://uop.quark.cn/cas/ajax/getTokenForQrcodeLogin?client_id=532&v=1.2&request_id="+randomHex(), &v); e != nil {
			fail(e)
			return
		}
		if v.Status != 2000000 || v.Data.Members.Token == "" {
			fail(malformed)
			return
		}
		link := "https://su.quark.cn/4_eMHBJ?client_id=532&ssb=weblogin&uc_param_str=&uc_biz_str=S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400&token=" + url.QueryEscape(v.Data.Members.Token)
		png, e := qrcode.Encode(link, qrcode.Medium, 320)
		if e != nil {
			fail(malformed)
			return
		}
		q.token = v.Data.Members.Token
		q.owner = owner
		q.expires = time.Now().Add(2 * time.Minute)
		sendJSON(w, 200, map[string]any{"Image": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), "Expires": q.expires.UnixMilli()})
		return
	}
	if op == "POST account/cancel" {
		if q.owner == owner {
			q.token = ""
			q.cookies = nil
		}
		w.WriteHeader(204)
		return
	}
	if q.owner != owner || q.token == "" || time.Now().After(q.expires) {
		sendJSON(w, 200, map[string]string{"State": "expired"})
		return
	}
	if time.Since(q.last) < 1500*time.Millisecond {
		sendJSON(w, 200, map[string]string{"State": "waiting"})
		return
	}
	q.last = time.Now()
	var v struct {
		Status int
		Data   struct {
			Members struct {
				Ticket string `json:"service_ticket"`
			}
		}
	}
	if e := q.get(ctx, p.l.drive.client, "https://uop.quark.cn/cas/ajax/getServiceTicketByQrcodeToken?client_id=532&v=1.2&request_id="+randomHex()+"&token="+url.QueryEscape(q.token), &v); e != nil {
		fail(e)
		return
	}
	if v.Status == 50004001 {
		sendJSON(w, 200, map[string]string{"State": "waiting"})
		return
	}
	if v.Status != 2000000 || v.Data.Members.Ticket == "" {
		q.token = ""
		sendJSON(w, 200, map[string]string{"State": "expired"})
		return
	}
	q.token = ""
	var info json.RawMessage
	if e := q.get(ctx, p.l.drive.client, "https://pan.quark.cn/account/info?lw=scan&st="+url.QueryEscape(v.Data.Members.Ticket), &info); e != nil {
		fail(e)
		return
	}
	if e := q.get(ctx, p.l.drive.client, "https://drive-pc.quark.cn/1/clouddrive/config?pr=ucpro&fr=pc&uc_param_str=", &info); e != nil {
		fail(e)
		return
	}
	names := []string{}
	for n := range q.cookies {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := []string{}
	for _, n := range names {
		parts = append(parts, n+"="+q.cookies[n])
	}
	secret := strings.Join(parts, "; ")
	// Verify through the same API used for browsing before replacing a working account.
	d := newDrive(secret)
	d.client = p.l.drive.client
	if _, e := d.list(ctx, "0", true); e != nil {
		q.cookies = nil
		fail(e)
		return
	}
	d.lock.RLock()
	secret = d.cookie
	d.lock.RUnlock()
	if e := p.replaceAccountState("account.cookie", []byte(secret)); e != nil {
		http.Error(w, "无法保存登录凭据，请检查 state 权限", 500)
		return
	}
	q.cookies = nil
	sendJSON(w, 200, map[string]string{"State": "success"})
	p.restartSoon()
}

// Change the account generation before replacing credentials. A failed second
// write can force a rescan, but can never restore routes from another account.
func (p *panel) replaceAccountState(name string, b []byte) error {
	p.accountMu.Lock()
	defer p.accountMu.Unlock()
	if e := p.writeState("account.epoch", []byte(randomHex())); e != nil {
		return e
	}
	return p.writeState(name, b)
}
func (p *panel) runtime(w http.ResponseWriter, r *http.Request) {
	var s runtimeSettings
	if !readJSON(w, r, &s) || !validID.MatchString(s.Root) {
		http.Error(w, "请填写正确的目录 ID，全部文件填 0", 400)
		return
	}
	u, e := url.Parse(s.Base)
	if e != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.Scheme != "http" {
		http.Error(w, "播放地址格式应为 http://NAS局域网IP:端口，不带路径", 400)
		return
	}
	v, e := videoConfig(u.Hostname(), u.Port(), "60", "strm", make([]byte, 32))
	if e != nil || v.Base != s.Base {
		http.Error(w, "请填写包含端口的 NAS 私有 IPv4 HTTP 地址", 400)
		return
	}
	canVerify := p.l.drive.mobile != nil
	p.l.drive.lock.RLock()
	canVerify = canVerify || !strings.Contains(p.l.drive.cookie, "unconfigured=1")
	p.l.drive.lock.RUnlock()
	if p.manager != nil {
		if e := p.manager.get(p.accountID); e != nil && !e.meta.Enabled {
			canVerify = false
		}
	}
	if s.Root != p.l.root && canVerify {
		if _, e = p.l.drive.list(r.Context(), s.Root, true); e != nil {
			http.Error(w, "无法访问此目录，请先登录夸克并核对目录 ID", 400)
			return
		}
	}
	b, _ := json.Marshal(s)
	if p.writeState("runtime.json", b) != nil {
		http.Error(w, "无法保存配置", 500)
		return
	}
	w.WriteHeader(204)
	p.restartSoon()
}
func (p *panel) restartSoon() {
	if p.restart != nil {
		time.AfterFunc(600*time.Millisecond, p.restart)
	}
}
func applyRuntime(c *Config, folder string) error {
	b, e := os.ReadFile(folder + "/runtime.json")
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return errors.New("读取网页运行配置失败")
	}
	var s runtimeSettings
	if json.Unmarshal(b, &s) != nil || !validID.MatchString(s.Root) {
		return errors.New("网页运行配置无效")
	}
	u, e := url.Parse(s.Base)
	if e != nil {
		return malformed
	}
	v, e := videoConfig(u.Hostname(), u.Port(), "60", "strm", c.Video.Key)
	if e != nil || v.Base != s.Base {
		return errors.New("网页播放地址无效")
	}
	c.Root = s.Root
	c.Video.Base = s.Base
	return nil
}
