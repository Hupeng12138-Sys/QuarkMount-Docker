package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestQRLoginLifecycle(t *testing.T) {
	p, c := webFixture(t)
	stage := 0
	p.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case "/cas/ajax/getTokenForQrcodeLogin":
			return reply(200, `{"status":2000000,"data":{"members":{"token":"fixture-qr"}}}`)
		case "/cas/ajax/getServiceTicketByQrcodeToken":
			if stage == 0 {
				return reply(200, `{"status":50004001}`)
			}
			return reply(200, `{"status":2000000,"data":{"members":{"service_ticket":"fixture-ticket"}}}`)
		case "/account/info":
			res := reply(200, `{"data":{}}`)
			res.Header.Add("Set-Cookie", "__pus=fixture-pus; Path=/; Secure")
			return res
		case "/1/clouddrive/config":
			if !strings.Contains(r.Header.Get("Cookie"), "__pus=fixture-pus") {
				t.Error("login cookie missing")
			}
			res := reply(200, `{"code":0,"data":{}}`)
			res.Header.Add("Set-Cookie", "__puus=fixture-puus; Path=/; Secure")
			return res
		case "/1/clouddrive/file/sort":
			if !strings.Contains(r.Header.Get("Cookie"), "__puus=fixture-puus") {
				t.Error("drive cookie missing")
			}
			return reply(200, `{"code":0,"data":{"list":[]}}`)
		}
		t.Error("unexpected endpoint", r.URL.Path)
		return reply(500, `{}`)
	})
	do := webClient(t, p)
	do("POST", adminPath+"account/qr", "{}", 401)
	do("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	start := do("POST", adminPath+"account/qr", "{}", 200)
	if !strings.Contains(start, "data:image/png;base64,") || strings.Contains(start, "fixture-qr") {
		t.Fatal("QR response")
	}
	do("POST", adminPath+"account/qr", "{}", 429)
	// A different administrator cannot poll another session's challenge.
	other := webClient(t, p)
	other("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	if !strings.Contains(other("POST", adminPath+"account/poll", "{}", 200), "expired") {
		t.Fatal("challenge not isolated")
	}
	p.qr.last = time.Now().Add(-3 * time.Second)
	if !strings.Contains(do("POST", adminPath+"account/poll", "{}", 200), "waiting") {
		t.Fatal("waiting state")
	}
	stage = 1
	p.qr.last = time.Now().Add(-3 * time.Second)
	out := do("POST", adminPath+"account/poll", "{}", 200)
	if !strings.Contains(out, "success") || strings.Contains(out, "fixture-") {
		t.Fatal("credential exposed")
	}
	b, e := os.ReadFile(p.folder + "/account.cookie")
	if e != nil || !strings.Contains(string(b), "__puus=fixture-puus") {
		t.Fatal("credential not saved", e)
	}
	do("POST", adminPath+"account/cancel", "{}", 204)
	if !strings.Contains(do("POST", adminPath+"account/poll", "{}", 200), "expired") {
		t.Fatal("cancel")
	}
}

func TestQRRejectedAccountPreservesCredentials(t *testing.T) {
	p, c := webFixture(t)
	p.writeState("account.cookie", []byte("old=credential"))
	p.qr.token = "test"
	p.qr.expires = time.Now().Add(time.Minute)
	p.qr.cookies = map[string]string{}
	p.l.drive.client.Transport = transport(func(r *http.Request) *http.Response {
		if strings.Contains(r.URL.Path, "getServiceTicket") {
			return reply(200, `{"status":2000000,"data":{"members":{"service_ticket":"ticket"}}}`)
		}
		if strings.Contains(r.URL.Path, "sort") {
			return reply(401, `{}`)
		}
		return reply(200, `{}`)
	})
	do := webClient(t, p)
	do("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	for id := range p.sessions {
		p.qr.owner = id
	}
	do("POST", adminPath+"account/poll", "{}", 502)
	b, _ := os.ReadFile(p.folder + "/account.cookie")
	if string(b) != "old=credential" {
		t.Fatal("working credential replaced")
	}
}

func TestRuntimeConfig(t *testing.T) {
	p, c := webFixture(t)
	do := webClient(t, p)
	do("POST", adminPath+"runtime", `{}`, 401)
	do("POST", adminPath+"login", `{"Key":"`+c.AdminKey+`"}`, 204)
	for _, base := range []string{"https://192.168.1.7:9868", "http://example.com:9868", "http://127.0.0.1:9868", "http://u:p@192.168.1.7:9868", "http://192.168.1.7:9868/x"} {
		b, _ := json.Marshal(runtimeSettings{Root: "0", Base: base})
		do("POST", adminPath+"runtime", string(b), 400)
	}
	do("POST", adminPath+"runtime", `{"Root":"folder","Base":"http://192.168.1.7:9868"}`, 204)
	c.Video = p.l.conf
	if e := applyRuntime(&c, p.folder); e != nil || c.Root != "folder" || c.Video.Base != "http://192.168.1.7:9868" {
		t.Fatal("settings lost", e)
	}
	do("GET", adminPath+"folders?id=../bad", "", 400)
	do("GET", adminPath+"folders?id=0", "", 200)
}
