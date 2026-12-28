package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const resourceSettingsFile = "resource-search.json"
const maxResourceResponse = 8 << 20

type resourceSettings struct{ URL, Token string }
type resourceItem struct{ Title, URL, Password, Source, Datetime string }
type panLink struct {
	URL, Password, Note, Title, Source, Channel, Datetime string
	WorkTitle                                             string `json:"work_title"`
}
type panResult struct {
	Title, Content, Channel, Source, Datetime string
	Links                                     []panLink
}
type panData struct {
	Merged  map[string][]panLink `json:"merged_by_type"`
	Results []panResult          `json:"results"`
}

var sharePath = regexp.MustCompile(`^/s/([a-zA-Z0-9]{1,128})/?$`)

func resourceBase(raw string) (string, error) {
	bad := errors.New("请填写 PanSou 的 HTTP/HTTPS 服务地址，不包含用户名、密码、查询参数或片段")
	if len(raw) > 2048 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", bad
	}
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", bad
	}
	// A configured local NAS service is supported. This is never populated from
	// a search result, and redirects cannot send the token to another service.
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/search")
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}
func validResourceToken(s string) bool {
	return len(s) <= 8192 && strings.IndexFunc(s, unicode.IsControl) < 0
}
func (p *panel) readResourceSettings() (resourceSettings, error) {
	b, e := os.ReadFile(p.authFolder + "/" + resourceSettingsFile)
	if errors.Is(e, os.ErrNotExist) {
		return resourceSettings{}, nil
	}
	var s resourceSettings
	if e != nil || len(b) > 16384 || json.Unmarshal(b, &s) != nil || !validResourceToken(s.Token) {
		return s, errors.New("搜索服务配置无法读取，请重新保存配置")
	}
	base, e := resourceBase(s.URL)
	if s.URL != "" && (e != nil || base != s.URL) {
		return resourceSettings{}, errors.New("搜索服务配置无效，请重新保存配置")
	}
	return s, nil
}
func resourceSummary(s resourceSettings) any {
	return map[string]any{"URL": s.URL, "HasToken": s.Token != "", "Configured": s.URL != ""}
}

// Handled by the authenticated primary panel before account routing. External
// resource search is shared and never uses Quark account credentials.
func (p *panel) resourceOperation(w http.ResponseWriter, r *http.Request, op string) bool {
	switch op {
	case "GET resources/settings":
		p.resourceMu.Lock()
		s, e := p.readResourceSettings()
		p.resourceMu.Unlock()
		if e != nil {
			http.Error(w, e.Error(), 500)
		} else {
			sendJSON(w, 200, resourceSummary(s))
		}
	case "POST resources/settings":
		var req struct {
			URL   string
			Token *string
		}
		if !readJSON(w, r, &req) {
			http.Error(w, "搜索配置格式无效", 400)
			return true
		}
		var base string
		var e error
		if strings.TrimSpace(req.URL) != "" {
			base, e = resourceBase(req.URL)
		}
		if e != nil || req.Token != nil && !validResourceToken(*req.Token) {
			http.Error(w, "服务地址或令牌格式无效", 400)
			return true
		}
		p.resourceMu.Lock()
		defer p.resourceMu.Unlock()
		old, oldErr := p.readResourceSettings()
		s := resourceSettings{URL: base}
		if req.Token != nil {
			s.Token = strings.TrimSpace(*req.Token)
		} else if oldErr == nil && old.URL == base {
			s.Token = old.Token
		}
		if base == "" {
			s.Token = ""
		}
		dir, err := os.OpenRoot(p.authFolder)
		if err == nil {
			b, _ := json.Marshal(s)
			err = atomicWrite(dir, resourceSettingsFile, b, 0600)
			dir.Close()
		}
		if err != nil {
			http.Error(w, "无法保存搜索服务配置，请检查 state 权限", 500)
		} else {
			sendJSON(w, 200, resourceSummary(s))
		}
	case "POST resources/search":
		p.searchResources(w, r)
	default:
		return false
	}
	return true
}
func (p *panel) searchResources(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keyword string
		Refresh bool
	}
	if !readJSON(w, r, &req) {
		http.Error(w, "搜索请求无效", 400)
		return
	}
	req.Keyword = strings.TrimSpace(req.Keyword)
	if !utf8.ValidString(req.Keyword) || utf8.RuneCountInString(req.Keyword) < 1 || utf8.RuneCountInString(req.Keyword) > 100 || strings.IndexFunc(req.Keyword, unicode.IsControl) >= 0 {
		http.Error(w, "请输入 1–100 个字符的搜索关键词", 400)
		return
	}
	p.resourceMu.Lock()
	if p.resourceBusy {
		p.resourceMu.Unlock()
		http.Error(w, "已有资源搜索正在进行，请稍后再试", 429)
		return
	}
	s, e := p.readResourceSettings()
	if e != nil || s.URL == "" {
		p.resourceMu.Unlock()
		http.Error(w, "请先配置 PanSou 搜索服务", 400)
		return
	}
	p.resourceBusy = true
	p.resourceMu.Unlock()
	defer func() { p.resourceMu.Lock(); p.resourceBusy = false; p.resourceMu.Unlock() }()
	// The normal media/admin server has a shorter write timeout. Allow this
	// authenticated request to finish its bounded external search first.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(50 * time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	items, truncated, e := fetchResources(ctx, s, req.Keyword, req.Refresh, p.resourceTransport)
	if e != nil {
		http.Error(w, e.Error(), 502)
		return
	}
	sendJSON(w, 200, map[string]any{"Items": items, "Total": len(items), "Truncated": truncated})
}
func fetchResources(ctx context.Context, s resourceSettings, keyword string, refresh bool, transport http.RoundTripper) ([]resourceItem, bool, error) {
	q := url.Values{"kw": {keyword}, "res": {"merge"}, "cloud_types": {"quark"}}
	if refresh {
		q.Set("refresh", "true")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", s.URL+"/api/search?"+q.Encode(), nil)
	if e != nil {
		return nil, false, errors.New("搜索服务地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}
	client := &http.Client{Timeout: 45 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, false, errors.New("搜索服务连接失败或超时，请检查 NAS 到 PanSou 的网络及服务地址")
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return nil, false, errors.New("搜索服务拒绝认证，请更新 PanSou 令牌")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, false, errors.New("搜索服务返回失败状态，请检查服务配置和运行情况；重定向地址需要填写最终服务地址")
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, maxResourceResponse+1))
	if e != nil || len(b) > maxResourceResponse {
		return nil, false, errors.New("搜索结果读取失败或超过 8 MiB，请缩小关键词范围")
	}
	return decodeResources(b, keyword)
}
func decodeResources(b []byte, keyword string) ([]resourceItem, bool, error) {
	var envelope struct {
		Code           int
		Data           json.RawMessage
		Error, Message string
	}
	bad := errors.New("搜索服务响应格式不兼容，请使用 PanSou /api/search 接口")
	if json.Unmarshal(b, &envelope) != nil || envelope.Code != 0 && envelope.Code != 200 || envelope.Error != "" {
		return nil, false, bad
	}
	raw := b
	if len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		raw = envelope.Data
	}
	var data panData
	if json.Unmarshal(raw, &data) != nil || data.Merged == nil && data.Results == nil {
		return nil, false, bad
	}
	links := append([]panLink(nil), data.Merged["quark"]...)
	for _, result := range data.Results {
		for _, link := range result.Links {
			if link.Note == "" {
				link.Note = firstText(link.WorkTitle, result.Title, result.Content)
			}
			if link.Source == "" {
				link.Source = firstText(result.Channel, result.Source)
			}
			if link.Datetime == "" {
				link.Datetime = result.Datetime
			}
			links = append(links, link)
		}
	}
	out := []resourceItem{}
	seen := map[string]bool{}
	for _, link := range links {
		u, e := url.Parse(strings.TrimSpace(link.URL))
		if e != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host != "pan.quark.cn" || u.User != nil {
			continue
		}
		match := sharePath.FindStringSubmatch(u.Path)
		if match == nil {
			continue
		}
		addr := "https://pan.quark.cn/s/" + match[1]
		if seen[addr] {
			continue
		}
		seen[addr] = true
		password := firstText(link.Password, u.Query().Get("pwd"), u.Query().Get("passcode"))
		if len(out) == 500 {
			return out, true, nil
		}
		out = append(out, resourceItem{Title: resourceText(firstText(link.Note, link.WorkTitle, link.Title, keyword), 500), URL: addr, Password: resourceText(password, 64), Source: resourceText(firstText(link.Source, link.Channel, "PanSou"), 120), Datetime: resourceText(link.Datetime, 64)})
	}
	return out, false, nil
}
func firstText(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
func resourceText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	r := []rune(s)
	if len(r) > n {
		s = string(r[:n])
	}
	return strings.TrimSpace(s)
}
