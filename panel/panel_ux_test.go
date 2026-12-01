package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLocationFormRetainsInputOnEarlyValidation(t *testing.T) {
	f := newLocationFixture(t)
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	values := url.Values{
		"name": {"fixture"}, "region": {"custom"}, "custom_region": {"xa"},
		"protocol": {"socks5", "http"}, "socks_port_mode": {"manual"},
		"socks_port": {"17801"}, "http_port_mode": {"manual"}, "http_port": {"17802"},
		"network_access": {"allowlist"}, "interface_mode": {"all"},
		"allowed_cidrs": {"192.0.2.1,2001:db8::/64"}, "require_auth": {"on"},
		"username": {"fixture-user"}, "password": {"fixture-private-password"},
		"smart_present": {"1"}, "smart_enabled": {"on"}, "smart_download": {"42.5"},
		"smart_upload": {"7"}, "smart_interval": {"invalid"},
		"ssh_channel_window_size": {"8"},
	}
	request := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	check := func(w *httptest.ResponseRecorder, name, path string) {
		t.Helper()
		if w.Code != 400 {
			t.Fatalf("expected invalid form: %d", w.Code)
		}
		body := w.Body.String()
		for _, want := range []string{
			"action=\"" + urlFor(path) + "\"", "value=\"" + name + "\"",
			"value=\"custom\" selected", "value=\"xa\"", "value=\"17801\"", "value=\"17802\"",
			"value=\"allowlist\" selected", "value=\"all\" selected", "192.0.2.1,2001:db8::/64",
			"value=\"fixture-user\"", "value=\"42.5\"", "value=\"7\"", "value=\"invalid\"",
			"name=\"smart_enabled\" checked", "class=\"smart-options more\" open",
			"class=\"window-options more\" open",
			"name=\"ssh_channel_window_size\" type=\"number\" min=\"0\" max=\"128\" step=\"1\" value=\"8\"",
			"value=\"socks5\" checked", "value=\"http\" checked",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("form missing %q", want)
			}
		}
		if strings.Contains(body, "fixture-private-password") {
			t.Fatal("password rendered in response")
		}
	}
	w := httptest.NewRecorder()
	a.handleAdd(w, request("/tunnels/add"))
	check(w, "fixture", "/tunnels/add")
	// Create with the same fields and a valid interval, then fail an edit early.
	values.Set("smart_interval", "1440")
	w = httptest.NewRecorder()
	a.handleAdd(w, request("/tunnels/add"))
	if w.Code != 303 {
		t.Fatalf("valid create: %d %s", w.Code, w.Body.String())
	}
	values.Set("name", "renamed")
	values.Set("smart_interval", "invalid")
	w = httptest.NewRecorder()
	a.handleEdit(w, request("/tunnels/fixture/edit"), "fixture")
	check(w, "renamed", "/tunnels/fixture/edit")
	got := f.get(t, "fixture")
	if got.label() != "fixture" || got.Smart.IntervalMinutes != 1440 || got.SSHChannelWindowSize == nil || *got.SSHChannelWindowSize != 8 {
		t.Fatal("invalid edit changed stored location")
	}
}
