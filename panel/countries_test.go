package main

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestCountryPreferences(t *testing.T) {
	f := locationFormFor(Tunnel{}, false)
	if len(f.Regions) != 250 || f.Regions[0].Code != "" || f.Region != "" {
		t.Fatal("expected Any followed by 249 ISO entries")
	}
	seen := map[string]bool{}
	for _, o := range f.Regions[1:] {
		if !validRegionCode(o.Code) || seen[o.Code] || countryNames[o.Code] == "" {
			t.Fatal(o)
		}
		seen[o.Code] = true
	}
	for _, code := range telegramRegionCodes {
		if !seen[code] {
			t.Fatal(code)
		}
	}
	custom := locationFormFor(Tunnel{Region: "XA"}, true)
	if custom.Region != "custom" || custom.CustomRegion != "XA" {
		t.Fatal("lost custom code")
	}
}

func TestUAEWarpForm(t *testing.T) {
	v := url.Values{"name": {"uae"}, "engine": {"warp"}, "region": {"AE"}, "protocol": {"socks5"}, "socks_port_mode": {"auto"}, "network_access": {"local"}, "bootstrap": {"xray"}, "bootstrap_config": {"vless://11111111-2222-3333-4444-555555555555@example.org:443?type=tcp&security=tls"}}
	r := httptest.NewRequest("POST", "/tunnels/add", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	l, err := parseLocationForm(httptest.NewRecorder(), r, "")
	if err != nil {
		t.Fatal(err)
	}
	f := locationFormFor(l, true)
	if f.Region != "AE" || f.Method != "xray" || !f.HasConfig || f.Fallback || regionLabel(l.Region) != "AE - United Arab Emirates" || exitRegionLabel("AE") != regionLabel(l.Region) {
		t.Fatal("UAE preference or Xray settings lost")
	}
	w := httptest.NewRecorder()
	(&app{}).renderLocationForm(w, httptest.NewRequest("GET", "/", nil), l, true, 200, "")
	if !strings.Contains(w.Body.String(), `value="AE" selected>United Arab Emirates (AE)`) || strings.Contains(w.Body.String(), "11111111-2222") {
		t.Fatal("unexpected edit form")
	}
}
