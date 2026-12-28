package main

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Fetch only Quark CDN manifests. No cookies, client credentials or redirects.
func quarkCDN(raw string) bool {
	if !playable(raw) {
		return false
	}
	u, e := url.Parse(raw)
	if e != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	for _, suffix := range []string{".quark.cn", ".uc.cn", ".quarkcloud.com"} {
		if strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

var playlistURI = regexp.MustCompile(`\bURI="([^"]+)"`)

func absolutePlaylist(body []byte, base string) ([]byte, error) {
	text := strings.TrimPrefix(string(body), "\ufeff")
	if !strings.HasPrefix(strings.TrimSpace(text), "#EXTM3U") {
		return nil, malformed
	}
	u, e := url.Parse(base)
	if e != nil || !quarkCDN(base) {
		return nil, malformed
	}
	absolute := func(raw string) string {
		ref, err := url.Parse(raw)
		if err != nil {
			e = malformed
			return ""
		}
		dst := u.ResolveReference(ref).String()
		if !quarkCDN(dst) {
			e = malformed
			return ""
		}
		return dst
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			line = playlistURI.ReplaceAllStringFunc(line, func(attr string) string {
				m := playlistURI.FindStringSubmatch(attr)
				return `URI="` + absolute(m[1]) + `"`
			})
		} else if line != "" {
			line = absolute(line)
		}
		lines[i] = line
	}
	if e != nil {
		return nil, e
	}
	return []byte(strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"), nil
}
func (l *Library) playlist(ctx context.Context, addr string) ([]byte, error) {
	if !quarkCDN(addr) {
		return nil, malformed
	}
	req, e := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if e != nil {
		return nil, malformed
	}
	req.Header.Set("User-Agent", ua)
	client := http.Client{Transport: l.drive.client.Transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, network
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, &providerError{Status: res.StatusCode}
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if e != nil {
		return nil, network
	}
	if len(b) > 2<<20 {
		return nil, malformed
	}
	return absolutePlaylist(b, addr)
}
