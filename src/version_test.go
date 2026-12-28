package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestServedDashboardNavigationAndIdentity(t *testing.T) {
	p, _ := webFixture(t)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusOK {
		t.Fatal("dashboard unavailable", w.Code)
	}
	body := w.Body.String()
	for _, tc := range []struct {
		id, attr string
		want     []string
	}{
		{"nav", "data-tab", []string{"8", "9", "1", "3"}},
		{"settingsMenu", "data-setting", []string{"3", "5", "6", "4", "10", "11", "0", "2"}},
	} {
		// Check the HTTP document itself, before JavaScript or account APIs run.
		re := regexp.MustCompile(`<nav\b[^>]*\bid="` + tc.id + `"[^>]*>([\s\S]*?)</nav>`)
		m := re.FindStringSubmatch(body)
		if len(m) != 2 {
			t.Fatal("missing served navigation", tc.id)
		}
		entries := regexp.MustCompile(tc.attr+`="([0-9]+)"`).FindAllStringSubmatch(m[1], -1)
		if len(entries) != len(tc.want) {
			t.Fatalf("%s has %d entries, want %d", tc.id, len(entries), len(tc.want))
		}
		for i, v := range entries {
			if v[1] != tc.want[i] {
				t.Fatalf("%s route %d: %s", tc.id, i, v[1])
			}
		}
	}
	digest := w.Header().Get("X-Yunqiao-UI")
	if w.Header().Get("X-Yunqiao-Version") != appVersion || len(digest) != 64 || digest != dashboardDigest() {
		t.Fatal("incorrect runtime identity")
	}
	if !strings.Contains(body, `<meta name="yunqiao-ui" content="`+digest+`">`) ||
		!strings.Contains(body, `<meta name="yunqiao-version" content="`+appVersion+`">`) ||
		!strings.Contains(body, "tab=8,") || !strings.Contains(body, `id="brandHome"`) ||
		strings.Contains(body, "__UI_DIGEST__") || strings.Contains(body, "__NONCE__") {
		t.Fatal("runtime page does not match expected release")
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("dashboard must not be cached")
	}
}
