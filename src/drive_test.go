package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

type transport func(*http.Request) *http.Response

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) {
	res := f(r)
	res.Request = r
	return res, nil
}
func reply(code int, s string) *http.Response {
	return &http.Response{Header: http.Header{}, StatusCode: code, Body: io.NopCloser(strings.NewReader(s)), ContentLength: int64(len(s))}
}
func mock(fn transport) *Drive {
	d := newDrive("session=private; __puus=old")
	d.client.Transport = fn
	return d
}
func TestInput(t *testing.T) {
	c := Config{Cookie: "Cookie: session=t"}
	if c.validate() != nil || c.Root != "0" || c.Cookie != "session=t" {
		t.Fatal("valid config rejected")
	}
	c.Cookie = "session=t\r\nX: header"
	if c.validate() == nil {
		t.Fatal("multiline")
	}
	c.Cookie = "a=1"
	c.Root = "a/b"
	if c.validate() == nil {
		t.Fatal("invalid root")
	}
}
func TestPages(t *testing.T) {
	calls := 0
	d := mock(func(r *http.Request) *http.Response {
		calls++
		if r.Method != "GET" || r.URL.Query().Get("pdir_fid") != "abc" || r.URL.Host != "drive.quark.cn" {
			t.Fatal("invalid directory request")
		}
		if r.URL.Query().Get("_page") == "1" {
			res := reply(200, `{"metadata":{"_total":3},"data":{"list":[{"fid":"1","file_name":"电影 &amp; 音乐","file":false},{"fid":"2","file_name":"..","file":true}]}}`)
			res.Header.Add("Set-Cookie", "__puus=new; Path=/")
			return res
		}
		if !strings.Contains(r.Header.Get("Cookie"), "__puus=new") {
			t.Fatal("cookie renewal")
		}
		return reply(200, `{"metadata":{"_total":3},"data":{"list":[{"fid":"3","file_name":"电影 &amp; 音乐","file":true,"size":9000000000}]}}`)
	})
	a, e := d.list(t.Context(), "abc", false)
	if e != nil || calls != 2 || len(a) != 3 || a[0].File || a[0].Name != "电影 & 音乐" || a[1].Name == ".." || a[2].Name == a[0].Name || a[2].Size != 9000000000 {
		t.Fatal(a, e)
	}
}
func TestNames(t *testing.T) {
	d := mock(func(*http.Request) *http.Response {
		return reply(200, "{\"data\":{\"list\":[{\"fid\":\"1\",\"file_name\":\"/"+strings.Repeat("文", 100)+"\"}]}}")
	})
	a, e := d.list(t.Context(), "0", false)
	if e != nil || len(a[0].Name) > 255 || strings.Contains(a[0].Name, "/") || !utf8.ValidString(a[0].Name) {
		t.Fatal("unsafe filename", e)
	}
}
func TestExpiredAndMalformed(t *testing.T) {
	for _, s := range []string{"{\"code\":401,\"message\":\"private\"}", "{}", "<html>private", "{\"data\":{\"list\":null}}"} {
		d := mock(func(*http.Request) *http.Response { return reply(200, s) })
		if _, err := d.list(t.Context(), "0", false); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("invalid response or leaked data")
		}
	}
}
func TestEmpty(t *testing.T) {
	d := mock(func(*http.Request) *http.Response { return reply(200, "{\"data\":{\"list\":[]}}") })
	a, e := d.list(t.Context(), "0", false)
	if e != nil || len(a) != 0 {
		t.Fatal(e)
	}
}
func TestReadSeekRefreshAndEOF(t *testing.T) {
	links, reads := 0, 0
	d := mock(func(r *http.Request) *http.Response {
		if r.URL.Host == "drive.quark.cn" {
			links++
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || string(b) != "{\"fids\":[\"a\"]}" {
				t.Fatal("bad download request")
			}
			return reply(200, "{\"data\":[{\"download_url\":\"https://cdn.quark.cn/file\"}]}")
		}
		reads++
		if r.Header.Get("Cookie") == "" || r.Header.Get("Range") != "bytes=4-9" {
			t.Fatal("missing range or cookie")
		}
		if reads == 1 {
			return reply(403, "")
		}
		res := reply(206, "456789")
		res.Header.Set("Content-Range", "bytes 4-9/10")
		return res
	})
	r := Reader{d: d, f: Entry{ID: "a", Size: 10}}
	for _, tc := range []struct {
		offset int64
		want   string
	}{{4, "456"}, {8, "89"}, {7, "789"}, {10, ""}} {
		b := make([]byte, 3)
		n, e := r.read(t.Context(), b, tc.offset)
		if e != nil || string(b[:n]) != tc.want {
			t.Fatal(n, e)
		}
	}
	if links != 2 || reads != 2 {
		t.Fatal("cache or refresh")
	}
}
func TestBrokenRanges(t *testing.T) {
	for _, status := range []int{200, 206, 404} {
		d := mock(func(r *http.Request) *http.Response {
			if r.Header.Get("Cookie") != "" {
				t.Fatal("cookie leaked to non-quark CDN")
			}
			res := reply(status, "wrong")
			res.Header.Set("Content-Range", "bytes 0-4/10")
			return res
		})
		r := Reader{d: d, link: "https://quark.cn.other.example/file", f: Entry{Size: 10}}
		if n, e := r.read(t.Context(), make([]byte, 5), 5); e == nil || n != 0 {
			t.Fatal("invalid seek accepted")
		}
	}
}
func TestTruncation(t *testing.T) {
	d := mock(func(*http.Request) *http.Response {
		res := reply(206, "12")
		res.Header.Set("Content-Range", "bytes 0-5/6")
		return res
	})
	r := Reader{d: d, link: "https://cdn.quark.cn/a", f: Entry{Size: 6}}
	if _, e := r.read(t.Context(), make([]byte, 6), 0); e == nil {
		t.Fatal("short read")
	}
}
func TestRedirect(t *testing.T) {
	d := mock(func(r *http.Request) *http.Response {
		if r.URL.Host == "cdn.quark.cn" {
			res := reply(302, "")
			res.Header.Set("Location", "https://outside.example/file")
			return res
		}
		if r.Header.Get("Cookie") != "" {
			t.Fatal("cookie leaked on redirect")
		}
		return reply(200, "ok")
	})
	res, err := d.request(t.Context(), "GET", "https://cdn.quark.cn/file", nil, "bytes=0-1")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, err = d.request(t.Context(), "GET", "http://drive.quark.cn/file", nil, ""); !errors.Is(err, malformed) {
		t.Fatal("cleartext")
	}
}
func TestCanceled(t *testing.T) {
	d := newDrive("a=b")
	d.slots = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := Reader{d: d, f: Entry{Size: 1}}
	if _, err := r.read(ctx, []byte{0}, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
