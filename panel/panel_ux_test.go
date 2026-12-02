package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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

func TestTuningLocationFormLifecycle(t *testing.T) {
	f := newLocationFixture(t)
	f.manager.creds.ConfigJSON = "{\"SSHChannelWindowSize\":6,\"TunnelPoolSize\":3}"
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	values := url.Values{
		"name": {"fixture"}, "region": {"CH"}, "network_access": {"local"},
		"protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"17801"},
		"ssh_channel_window_size": {"8"}, "tunnel_pool_size": {"2"}, "tuning_present": {"1"},
		"adaptive_window": {"on"}, "smart_present": {"1"}, "smart_enabled": {"on"},
		"smart_download": {"42.5"}, "smart_interval": {"1440"},
	}
	submit := func(edit bool, lang string, want int) string {
		t.Helper()
		path := "/tunnels/add?lang=" + lang
		if edit {
			path = "/tunnels/fixture/edit?lang=" + lang
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		if edit {
			a.handleEdit(w, r, "fixture")
		} else {
			a.handleAdd(w, r)
		}
		if w.Code != want {
			t.Fatalf("HTTP %d, want %d: %s", w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	check := func(window, pool int, adaptive, aware bool) Tunnel {
		t.Helper()
		got := f.get(t, "fixture")
		view := locationFormFor(got, true)
		wantValue := func(v int) string {
			if v == 0 {
				return ""
			}
			return strconv.Itoa(v)
		}
		if view.SSHChannelWindowValue != wantValue(window) || view.TunnelPoolValue != wantValue(pool) ||
			view.Tuning.AdaptiveWindow != adaptive || view.Tuning.QualityAwarePool != aware ||
			!view.Smart.Enabled || view.SmartDownloadValue != "42.5" || view.SmartIntervalValue != "1440" {
			t.Fatalf("unexpected stored view: %+v", view)
		}
		return got
	}
	submit(false, "en", 303)
	check(8, 2, true, false)
	values.Del("adaptive_window")
	values.Set("quality_aware_pool", "on")
	values.Set("tunnel_pool_size", "32")
	submit(true, "en", 303)
	stored := check(8, 32, false, true)
	// The previous form knows about the window but not the native toggles or pool.
	for _, key := range []string{"tuning_present", "quality_aware_pool", "tunnel_pool_size", "smart_present", "smart_enabled", "smart_download", "smart_interval"} {
		values.Del(key)
	}
	values.Set("region", "NL")
	submit(true, "en", 303)
	stored = check(8, 32, false, true)
	path := filepath.Join(f.manager.configs, "fixture.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values.Set("tuning_present", "1")
	values.Set("adaptive_window", "on")
	// Pool validation must not apply either toggle or mutate services.
	for _, raw := range []string{"-1", "33", "2.5", "bad"} {
		values.Set("tunnel_pool_size", raw)
		f.calls = nil
		body := submit(true, "fa", 400)
		if !strings.Contains(body, fmt.Sprintf(translations["fa"]["location.pool_invalid"], maxTunnelPoolSize)) ||
			!strings.Contains(body, "value=\""+raw+"\"") ||
			!strings.Contains(body, "class=\"pool-options more\" open") ||
			!strings.Contains(body, "name=\"adaptive_window\" aria-describedby=\"adaptive-window-help\" checked") ||
			len(f.calls) != 0 || !reflect.DeepEqual(stored, f.get(t, "fixture")) {
			t.Fatal("invalid pool did not preserve input and stored state", raw)
		}
	}
	values.Set("tunnel_pool_size", "1")
	values.Set("ssh_channel_window_size", "invalid")
	body := submit(true, "en", 400)
	if !strings.Contains(body, "name=\"tunnel_pool_size\" type=\"number\" min=\"0\" max=\"32\" step=\"1\" value=\"1\"") ||
		!strings.Contains(body, "name=\"adaptive_window\" aria-describedby=\"adaptive-window-help\" checked") {
		t.Fatal("early window error lost tuning input")
	}
	// A legacy failed edit also retains the stored tuning in the error view.
	for _, key := range []string{"tuning_present", "adaptive_window", "tunnel_pool_size"} {
		values.Del(key)
	}
	body = submit(true, "en", 400)
	if !strings.Contains(body, "name=\"tunnel_pool_size\" type=\"number\" min=\"0\" max=\"32\" step=\"1\" value=\"32\"") ||
		!strings.Contains(body, "name=\"quality_aware_pool\" aria-describedby=\"quality-pool-help\" checked") {
		t.Fatal("legacy error lost stored settings")
	}
	values.Set("ssh_channel_window_size", "0")
	values.Set("tunnel_pool_size", "")
	values.Set("tuning_present", "1")
	f.fail = "ready"
	body = submit(true, "en", 500)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(stored, f.get(t, "fixture")) || f.states["fixture"] != "active" ||
		!strings.Contains(body, "name=\"tunnel_pool_size\" type=\"number\" min=\"0\" max=\"32\" step=\"1\" value=\"\"") ||
		strings.Contains(body, "name=\"quality_aware_pool\" aria-describedby=\"quality-pool-help\" checked") {
		t.Fatal("failed save did not preserve pending form and roll back registry/config/service", err)
	}
	submit(true, "en", 303)
	check(0, 0, false, false)
	cfg, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var native map[string]any
	if err := json.Unmarshal(cfg, &native); err != nil {
		t.Fatal(err)
	}
	if native["SSHChannelWindowSize"] != float64(6) || native["TunnelPoolSize"] != float64(3) || native["RegionHopAdaptiveTuning"] != nil {
		t.Fatal("explicit inheritance/off did not restore native configuration")
	}
	// Both can be enabled even with inherited manual values.
	values.Set("adaptive_window", "on")
	values.Set("quality_aware_pool", "on")
	submit(true, "en", 303)
	check(0, 0, true, true)
	for _, lang := range supportedLangs {
		w := httptest.NewRecorder()
		a.handleEdit(w, httptest.NewRequest("GET", "/tunnels/fixture/edit?lang="+lang.Code, nil), "fixture")
		body := w.Body.String()
		for _, key := range []string{"location.adaptive_window", "location.adaptive_window_help", "location.pool", "location.pool_label", "location.pool_help", "location.quality_pool", "location.quality_pool_help", "location.tuning_on", "location.tuning_off", "location.tuning_invalid", "location.pool_requested", "location.window_invalid", "location.pool_invalid"} {
			msg, ok := translations[lang.Code][key]
			if !ok || msg == "" {
				t.Fatalf("missing %s: %s", lang.Code, key)
			}
			if key == "location.pool_help" {
				msg = fmt.Sprintf(msg, maxTunnelPoolSize)
			}
			// Error messages and script strings are not direct HTML text.
			if key == "location.window_invalid" || key == "location.pool_invalid" || key == "location.pool_requested" || key == "location.tuning_on" || key == "location.tuning_off" || key == "location.tuning_invalid" {
				continue
			}
			if !strings.Contains(body, msg) {
				t.Fatalf("%s not rendered: %s", lang.Code, key)
			}
		}
		dir := "ltr"
		if lang.RTL {
			dir = "rtl"
		}
		if w.Code != 200 || !strings.Contains(body, "lang=\""+lang.Code+"\" dir=\""+dir+"\"") ||
			!strings.Contains(body, "class=\"pool-options more\" open") || !strings.Contains(body, "class=\"window-options more\" open") ||
			strings.Contains(body, "ZgotmplZ") {
			t.Fatalf("rendering failed for %s", lang.Code)
		}
	}
}

func TestTuningDisabledFormDoesNotRestart(t *testing.T) {
	f := newLocationFixture(t)
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	values := url.Values{
		"name": {"fixture"}, "region": {"CH"}, "network_access": {"local"},
		"protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"17801"},
		"smart_present": {"1"}, "ssh_channel_window_size": {""},
	}
	submit := func(edit bool) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		if edit {
			a.handleEdit(w, r, "fixture")
		} else {
			a.handleAdd(w, r)
		}
		if w.Code != 303 {
			t.Fatalf("save: %d %s", w.Code, w.Body.String())
		}
	}
	submit(false) // pre-feature form, already has the existing Smart state.
	before := f.get(t, "fixture")
	if before.Tuning != nil {
		t.Fatal("pre-feature fixture tuning")
	}
	path := filepath.Join(f.manager.configs, "fixture.json")
	config, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	values.Set("tuning_present", "1")
	values.Set("tunnel_pool_size", "")
	f.calls = nil
	submit(true)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(config, after) || !reflect.DeepEqual(before, f.get(t, "fixture")) || len(f.calls) != 0 || f.states["fixture"] != "active" {
		t.Fatalf("disabled no-op mutated location: calls=%v err=%v", f.calls, err)
	}
	values.Set("adaptive_window", "on")
	submit(true)
	if !f.get(t, "fixture").Tuning.WindowEnabled() {
		t.Fatal("explicit on lost")
	}
	values.Del("tuning_present")
	values.Del("adaptive_window")
	submit(true)
	if !f.get(t, "fixture").Tuning.WindowEnabled() {
		t.Fatal("legacy edit cleared enabled state")
	}
	values.Set("tuning_present", "1")
	submit(true)
	if f.get(t, "fixture").Tuning != nil {
		t.Fatal("explicit off is not canonical")
	}
	f.calls = nil
	submit(true)
	if len(f.calls) != 0 {
		t.Fatalf("second disabled save mutated service: %v", f.calls)
	}
}
