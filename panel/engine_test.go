package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestEngineSelection(t *testing.T) {
	old := Tunnel{Name: "nl", Region: "NL", SocksPort: 19001, Protocols: []string{"socks5"}}
	old, err := normalizeLocation(old, nil)
	if err != nil {
		t.Fatal(err)
	}
	if old.Engine != "" || old.Warp != nil {
		t.Fatal("old record changed")
	}
	defaults := old.warpSettings()
	if defaults != (WarpSettings{HealthSeconds: 5, RegionSeconds: 60, Confirmations: 2, RetrySeconds: 60}) {
		t.Fatal(defaults)
	}
	switched := old
	switched.Engine = "warp"
	switched.Warp = &WarpSettings{HealthSeconds: 8, Fallback: true}
	switched, err = normalizeLocation(switched, &old)
	if err != nil {
		t.Fatal(err)
	}
	if switched.Warp == nil || !switched.Warp.Fallback || switched.Warp.RegionSeconds != 60 {
		t.Fatal("settings")
	}
	for _, e := range []string{"", "psiphon", "invalid"} {
		edit := old
		edit.Engine = e
		out, err := normalizeLocation(edit, &switched)
		if e == "invalid" {
			if err == nil {
				t.Fatal("invalid engine")
			}
			continue
		}
		if err != nil || (out.Engine == "warp") != (e == "") || out.Warp == nil || out.Warp.HealthSeconds != 8 {
			t.Fatal("edit", e, out, err)
		}
	}
	for _, l := range []Tunnel{old, switched} {
		payload, err := renderTunnelConfig(t.TempDir(), l, psiphonCreds{ConfigJSON: `{"rEgionHopEngine":"warp","REGIONHOPWARP":{"fallback":true}}`})
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err = json.Unmarshal(payload, &cfg); err != nil {
			t.Fatal(err)
		}
		if (cfg["RegionHopEngine"] == "warp") != (l.Engine == "warp") || strings.Contains(string(payload), "REGIONHOPWARP") || strings.Contains(string(payload), "rEgionHopEngine") {
			t.Fatal("unsafe override")
		}
	}
}

func TestEngineForm(t *testing.T) {
	values := url.Values{"engine": {"warp"}, "name": {"nl"}, "protocol": {"socks5", "http"}, "socks_port_mode": {"auto"}, "http_port_mode": {"auto"}, "network_access": {"local"}, "health_seconds": {"7"}, "region_seconds": {"65"}, "confirmations": {"3"}, "retry_seconds": {"70"}}
	for _, lang := range supportedLangs {
		for _, bad := range []bool{false, true} {
			values.Set("health_seconds", "7")
			if bad {
				values.Set("health_seconds", "0")
				values.Set("warp_fallback", "on")
			} else {
				values.Del("warp_fallback")
			}
			req := httptest.NewRequest(http.MethodPost, "/tunnels/add?lang="+lang.Code, strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			l, err := parseLocationForm(w, req, "")
			if bad {
				if err == nil || !strings.Contains(err.Error(), translations[lang.Code]["engine.positive"]) {
					t.Fatal(err)
				}
				(&app{}).renderLocationForm(w, req, l, false, 400, err.Error())
				for _, part := range []string{`name="engine" value="warp" checked`, `name="health_seconds" value="0"`, `name="warp_fallback" aria-describedby="fallback-help" checked`, `</script>`} {
					if !strings.Contains(w.Body.String(), part) {
						t.Fatalf("missing %s in %s", part, lang.Code)
					}
				}
			} else if err != nil || l.Engine != "warp" || l.Warp == nil || *l.Warp != (WarpSettings{HealthSeconds: 7, RegionSeconds: 65, Confirmations: 3, RetrySeconds: 70}) || !l.httpEnabled() || !l.socksEnabled() {
				t.Fatal(err, l)
			}
		}
	}
}

func TestEngineDashboard(t *testing.T) {
	r := row{Name: "nl", Region: "NL"}
	for _, s := range []string{"connected", "correcting", "reconnecting", "fallback", "failed", "starting"} {
		r.setWarp(WarpDetails{State: s, Region: "NL", Error: "</script><script>alert(1)</script>"})
		if r.StatusClass == "inactive" || r.Status == "" || r.ExitRegion == "" {
			t.Fatal(s)
		}
		out := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/?lang=fa", nil)
		if err := tmpl.ExecuteTemplate(out, "dashboard.html", withLang(req, map[string]any{"Form": locationFormFor(Tunnel{}, false), "Tunnels": []row{r}})); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Body.String(), "<script>alert(1)") || !strings.Contains(out.Body.String(), `data-role="warp"`) {
			t.Fatal("dashboard details rendering")
		}
	}
}

func TestEngineSwitchRollbackAndBackup(t *testing.T) {
	old := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = old })
	f := newLocationFixture(t)
	l := fixtureLocation()
	if _, err := f.manager.save(l, ""); err != nil {
		t.Fatal(err)
	}
	before := f.get(t, l.Name)
	l.Engine = warpEngine
	l.Warp = &WarpSettings{Fallback: true}
	l.SocksPassword = ""
	f.manager.verifySwitch = func(Tunnel) error { return errors.New("unreachable exit") }
	if _, err := f.manager.save(l, l.Name); err == nil || !reflect.DeepEqual(f.get(t, l.Name), before) || f.states[l.Name] != "active" {
		t.Fatal("failed switch lost old service")
	}
	f.manager.verifySwitch = func(Tunnel) error { return nil }
	if _, err := f.manager.save(l, l.Name); err != nil {
		t.Fatal(err)
	}
	current := f.get(t, l.Name)
	if current.SocksPassword != before.SocksPassword || current.HTTPPort != before.HTTPPort || current.SocksPort != before.SocksPort || !reflect.DeepEqual(current.AllowedCIDRs, before.AllowedCIDRs) {
		t.Fatal("credentials, ports, or policy changed")
	}
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	b, _, err := a.buildBackup()
	if err != nil {
		t.Fatal(err)
	}
	var backup backupFile
	if json.Unmarshal(b, &backup) != nil || len(backup.Tunnels) != 1 || !reflect.DeepEqual(current, backup.Tunnels[0]) {
		t.Fatal("backup lost settings")
	}
	fresh := newLocationFixture(t)
	if _, err = fresh.manager.save(backup.Tunnels[0], ""); err != nil || !reflect.DeepEqual(current, fresh.get(t, l.Name)) {
		t.Fatal("restore", err)
	}
}

func TestBootstrapProviderForm(t *testing.T) {
	for _, region := range []string{"AE", "TR", ""} {
		values := url.Values{"engine": {"warp"}, "name": {"fixture"}, "protocol": {"socks5"}, "network_access": {"local"}, "socks_port_mode": {"auto"}, "region": {"custom"}, "custom_region": {region}, "warp_provider": {"hola"}}
		if region == "" {
			values.Set("region", "")
		}
		req := httptest.NewRequest(http.MethodPost, "/tunnels/add?lang=fa", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		out := httptest.NewRecorder()
		l, err := parseLocationForm(out, req, "")
		if err != nil {
			t.Fatal(err)
		}
		want := "hola"
		if region == "" {
			want = ""
		}
		if l.Region != region || l.warpSettings().Provider != want || l.warpSettings().Fallback {
			t.Fatalf("wrong provider or fallback: %#v", l)
		}
		if region != "" {
			f := submittedLocationForm(locationForm{}, req)
			if f.Provider != "hola" || locationFormFor(l, true).Provider != "hola" {
				t.Fatal("selection lost")
			}
			(&app{}).renderLocationForm(out, req, l, false, 400, "test")
			if !strings.Contains(out.Body.String(), `value="hola" selected`) {
				t.Fatal("provider draft not retained")
			}
		}
	}
	for _, provider := range []string{"", "psiphon", "hola", "invalid"} {
		l := Tunnel{Engine: warpEngine, Region: "TR", Warp: &WarpSettings{Provider: provider}}
		err := l.normalizeEngine(nil)
		if (err != nil) != (provider == "invalid") {
			t.Fatal(provider, err)
		}
		if err == nil && (l.warpSettings().Provider == "hola") != (provider == "hola") {
			t.Fatal(provider, l.Warp)
		}
	}
}
