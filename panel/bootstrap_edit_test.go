package main

import (
	"html"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBootstrapEditVisibility(t *testing.T) {
	const secret = "test-key&value\n</textarea><script>alert(1)</script>"
	for _, method := range []string{"xray", "wireguard", "socks5", "http", "direct", ""} {
		loc := Tunnel{Name: "se", Engine: warpEngine, Warp: &WarpSettings{Bootstrap: Bootstrap{Method: method, Config: secret}}}
		for _, tc := range []struct {
			verb string
			edit bool
			code int
		}{{"GET", true, 200}, {"GET", false, 200}, {"POST", true, 400}} {
			w := httptest.NewRecorder()
			(&app{}).renderLocationForm(w, httptest.NewRequest(tc.verb, "/", nil), loc, tc.edit, tc.code, "")
			body := w.Body.String()
			want := tc.edit && tc.verb == "GET" && method != "" && method != "direct"
			field := "name=\"bootstrap_config\">" + html.EscapeString(secret) + "</textarea>"
			if strings.Contains(body, field) != want || strings.Contains(body, secret) || strings.Contains(body, "test-key") != want {
				t.Errorf("method=%q case=%v unexpected bootstrap visibility", method, tc)
			}
		}
	}
}
