package main

import (
	"net/http/httptest"
	"net/url"
	"slices"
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
	for _, code := range nativeRegions.current() {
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
	if !strings.Contains(w.Body.String(), `value="AE" selected>United Arab Emirates (AE)`) || !strings.Contains(w.Body.String(), "11111111-2222") {
		t.Fatal("unexpected edit form")
	}
}

func TestPsiphonCatalog(t *testing.T) {
	var c regionCatalog
	if !slices.Equal(c.current(), initialRegions) {
		t.Fatal("no initial catalog")
	}
	c.observe(`{"noticeType":"AvailableEgressRegions","timestamp":"2025-01-01T02:00:00.000Z","data":{"regions":["US","DE","US"]}}
{"noticeType":"AvailableEgressRegions","timestamp":"2025-01-01T01:00:00Z","data":{"regions":["JP"]}}
{"noticeType":"AvailableEgressRegions","timestamp":"2025-01-01T03:00:00Z","data":{"regions":["ZZ"]}}
{"noticeType":"AvailableEgressRegions","timestamp":"2025-01-01T04:00:00Z","data":{}}
{"noticeType":"AvailableEgressRegions","timestamp":"2999-01-01T04:00:00Z","data":{"regions":["GB"]}}`)
	if !slices.Equal(c.current(), []string{"DE", "US"}) {
		t.Fatal(c.current())
	}
	if got := nativeOptions(c.current(), "AE", true); len(got) != 3 || got[0].Code != "" {
		t.Fatal(got)
	}
	if got := nativeOptions(c.current(), "AE", false); len(got) != 4 {
		t.Fatal("saved preference lost", got)
	}
	c.observe(`{"noticeType":"AvailableEgressRegions","timestamp":"2025-01-02T02:00:00Z","data":{"regions":[]}}`)
	if len(c.current()) != 0 {
		t.Fatal("empty report ignored")
	}
}

func TestEngineRegionPicker(t *testing.T) {
	for _, tc := range []struct {
		engine, region, method string
		showAE                 bool
	}{
		{"", "", "", false}, {"psiphon", "DE", "", false}, {"psiphon", "AE", "", true},
		{warpEngine, "AE", "", true}, {warpEngine, "", "", false}, {warpEngine, "DE", "", false},
		{warpEngine, "", "direct", false}, {warpEngine, "", "xray", true}, {warpEngine, "", "wireguard", true},
	} {
		w := httptest.NewRecorder()
		(&app{}).renderLocationForm(w, httptest.NewRequest("GET", "/", nil), Tunnel{Engine: tc.engine, Region: tc.region, Warp: &WarpSettings{Bootstrap: Bootstrap{Method: tc.method}}}, tc.region != "", 200, "")
		_, rest, ok := strings.Cut(w.Body.String(), `<select id="location-region" name="region">`)
		choices, _, closed := strings.Cut(rest, "</select>")
		if !ok || !closed || !strings.Contains(choices, `value="DE"`) || strings.Contains(choices, `value="AE"`) != tc.showAE || !strings.Contains(choices, `value="`+tc.region+`" selected`) {
			t.Fatalf("incorrect choices for %+v", tc)
		}
	}
}
