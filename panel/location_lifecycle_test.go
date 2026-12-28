package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type locationFixture struct {
	manager   locationManager
	states    map[string]string
	enabled   map[string]string
	fail      string
	failAfter string
	calls     []string
}

func newLocationFixture(t *testing.T) *locationFixture {
	t.Helper()
	dir := t.TempDir()
	f := &locationFixture{states: map[string]string{}, enabled: map[string]string{}}
	for _, sub := range []string{"configs", "data"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	step := func(action, id string) error {
		f.calls = append(f.calls, action+":"+id)
		if f.fail == action {
			f.fail = ""
			return errors.New("injected " + action + " failure")
		}
		if action == "start" {
			f.enabled[id] = "enabled"
		} else if action == "stop" {
			f.enabled[id] = "disabled"
		}
		switch action {
		case "start", "resume", "restart":
			f.states[id] = "active"
		case "stop", "pause":
			f.states[id] = "inactive"
		}
		if f.failAfter == action {
			f.failAfter = ""
			return errors.New("injected failure after " + action)
		}
		return nil
	}
	f.manager = locationManager{registry: filepath.Join(dir, "data", "tunnels.json"), configs: filepath.Join(dir, "configs"), data: filepath.Join(dir, "data"),
		creds: psiphonCreds{ConfigJSON: `{"SponsorId":"fixture"}`},

		runtime: func(id string) (serviceRuntime, error) {
			state := f.states[id]
			if state == "" {
				state = "inactive"
			}
			enablement := f.enabled[id]
			if enablement == "" {
				enablement = "disabled"
			}
			return serviceRuntime{Active: state, Enablement: enablement, Invocation: "fixture-invocation", PID: 123}, nil
		},
		restore: func(id string, before serviceRuntime, restart bool) error {
			f.calls = append(f.calls, "restore:"+id)
			read := func() (serviceRuntime, error) { return f.manager.runtime(id) }
			mutate := func(args ...string) error {
				switch args[0] {
				case "enable":
					f.enabled[id] = "enabled"
					if len(args) > 1 && args[1] == "--runtime" {
						f.enabled[id] = "enabled-runtime"
					}
				case "disable":
					f.enabled[id] = "disabled"
				case "stop":
					f.states[id] = "inactive"
				case "start", "restart":
					f.states[id] = "active"
				default:
					return fmt.Errorf("unexpected restore operation")
				}
				return nil
			}
			return reconcileServiceRuntime(before, restart, read, mutate)
		},
		refresh: func() error { return step("refresh", "") },
		start:   func(id string) error { return step("start", id) }, stop: func(id string) error { return step("stop", id) },
		pause: func(id string) error { return step("pause", id) }, resume: func(id string) error { return step("resume", id) },
		restart: func(id string) error { return step("restart", id) },
		ready:   func(t Tunnel) error { return step("ready", t.Name) }}
	return f
}
func (f *locationFixture) get(t *testing.T, id string) Tunnel {
	t.Helper()
	list, err := loadRegistry(f.manager.registry)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range list {
		if item.Name == id {
			return item
		}
	}
	t.Fatal("location not found")
	return Tunnel{}
}
func fixtureLocation() Tunnel {
	return Tunnel{Name: "fixture", Region: "DE", Protocols: []string{"socks5", "http"}, SocksPort: 17801, HTTPPort: 17802,
		Access: accessAllowlist, AllowedCIDRs: []string{"192.0.2.5"}, AuthRequired: true, SocksUsername: "fixture-user", SocksPassword: "fixture-private-password"}
}
func TestLocationLifecycle(t *testing.T) {
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	f := newLocationFixture(t)
	input := fixtureLocation()
	if code, err := f.manager.save(input, ""); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	old := f.get(t, input.Name)
	config := filepath.Join(f.manager.configs, input.Name+".json")
	before, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	stateFile := filepath.Join(f.manager.data, input.Name, "existing-state")
	if err = os.WriteFile(stateFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	// A manual HTTP port cannot collide with another location's SOCKS port.
	if code, err := f.manager.save(Tunnel{Name: "other", Protocols: []string{"http"}, HTTPPort: input.SocksPort}, ""); code != 409 || err == nil {
		t.Fatal("collision not rejected")
	}
	changed := input
	changed.DisplayName = "renamed"
	changed.Region = "XA"
	changed.SocksPort = 0
	changed.HTTPPort = 0
	changed.SocksPassword = ""
	for _, failure := range []string{"pause", "refresh", "resume", "ready"} {
		f.fail = failure
		if code, err := f.manager.save(changed, input.Name); code == 0 || err == nil {
			t.Fatalf("failure %s accepted", failure)
		}
		if got := f.get(t, input.Name); !reflect.DeepEqual(got, old) {
			t.Fatalf("%s: registry rollback mismatch", failure)
		}
		after, err := os.ReadFile(config)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("%s: config rollback mismatch", failure)
		}
		if f.states[input.Name] != "active" {
			t.Fatalf("%s: previous service not restored", failure)
		}
	}
	if _, err = f.manager.save(changed, input.Name); err != nil {
		t.Fatal(err)
	}
	got := f.get(t, input.Name)
	if got.label() != "renamed" || got.Name != input.Name || got.SocksPort != input.SocksPort || got.HTTPPort != input.HTTPPort || got.SocksPassword != input.SocksPassword || got.Region != "XA" {
		t.Fatal("edit failed to preserve stable identity and credentials")
	}
	if b, err := os.ReadFile(stateFile); err != nil || string(b) != "keep" {
		t.Fatal("location data lost")
	}
	// Stopped location stays stopped on edit.
	if err = f.manager.action(input.Name, "stop"); err != nil {
		t.Fatal(err)
	}
	changed.Protocols = []string{"http"}
	changed.HTTPPort = 0
	if _, err = f.manager.save(changed, input.Name); err != nil {
		t.Fatal(err)
	}
	got = f.get(t, input.Name)
	e, err := got.endpoint()
	if err != nil || e.kind() != "http" || got.SocksPort != 0 || got.HTTPPort != input.HTTPPort || f.states[input.Name] != "inactive" {
		t.Fatal("HTTP-only stopped edit failed", err)
	}
	f.fail = "stop"
	if err = f.manager.action(input.Name, "remove"); err == nil {
		t.Fatal("stop failure accepted")
	}
	_ = f.get(t, input.Name)
	if _, err = os.Stat(stateFile); err != nil {
		t.Fatal("data removed before successful stop")
	}
	f.fail = "refresh"
	if err = f.manager.action(input.Name, "remove"); err == nil {
		t.Fatal("firewall failure accepted")
	}
	_ = f.get(t, input.Name)
	if err = f.manager.action(input.Name, "remove"); err != nil {
		t.Fatal(err)
	}
	list, err := loadRegistry(f.manager.registry)
	if err != nil || len(list) != 0 {
		t.Fatal("registry removal failed")
	}
	if _, err = os.Stat(stateFile); !os.IsNotExist(err) {
		t.Fatal("location data not removed")
	}
}
func TestCreateRollbackAndPortRace(t *testing.T) {
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	for _, failure := range []string{"refresh", "start", "ready"} {
		t.Run(failure, func(t *testing.T) {
			f := newLocationFixture(t)
			f.fail = failure
			if code, err := f.manager.save(fixtureLocation(), ""); code == 0 || err == nil {
				t.Fatal("failure accepted")
			}
			list, err := loadRegistry(f.manager.registry)
			if err != nil || len(list) != 0 {
				t.Fatal("partial create")
			}
			if _, err = os.Stat(filepath.Join(f.manager.configs, "fixture.json")); !os.IsNotExist(err) {
				t.Fatal("partial config")
			}
		})
	}
	f := newLocationFixture(t)
	input := fixtureLocation()
	input.SocksPort = 0
	input.HTTPPort = portBase
	if _, err := f.manager.save(input, ""); err != nil {
		t.Fatal(err)
	}
	got := f.get(t, input.Name)
	if got.SocksPort == got.HTTPPort || got.HTTPPort != portBase {
		t.Fatal("automatic allocation stole explicit port")
	}
}
func TestRegistryPlan(t *testing.T) {
	f := newLocationFixture(t)
	input := fixtureLocation()
	if err := saveRegistry(f.manager.registry, []Tunnel{input, {Name: "legacy", SocksPort: 17003}}); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := writeRegistryPlan(f.manager.registry, &b); err != nil {
		t.Fatal(err)
	}
	want := "fixture 17801 allowlist 192.0.2.5/32\nfixture 17802 allowlist 192.0.2.5/32\nlegacy 17003 local \n"
	if b.String() != want {
		t.Fatalf("unexpected typed firewall plan %q", b.String())
	}
	for _, bad := range []Tunnel{
		{Name: "unsafe name", SocksPort: 1}, {Name: "duplicate", SocksPort: 17801},
		{Name: "unsafe", SocksPort: 5, Access: accessAllowlist, AllowedCIDRs: []string{"192.0.2.1\nCOMMIT"}},
	} {
		if err := saveRegistry(f.manager.registry, []Tunnel{input, bad}); err != nil {
			t.Fatal(err)
		}
		b.Reset()
		if err := writeRegistryPlan(f.manager.registry, &b); err == nil || b.Len() != 0 {
			t.Fatal("invalid plan partially emitted")
		}
	}
}
func TestLocationFormAndCLI(testingT *testing.T) {
	t := testingT
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	f := newLocationFixture(t)
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	values := url.Values{"name": {"fixture"}, "region": {"custom"}, "custom_region": {"xa"}, "protocol": {"socks5", "http"},
		"socks_port_mode": {"manual"}, "socks_port": {"17801"}, "http_port_mode": {"manual"}, "http_port": {"17802"},
		"network_access": {"allowlist"}, "interface_mode": {"all"}, "allowed_cidrs": {"192.0.2.1,2001:db8::/64"},
		"require_auth": {"on"}, "username": {"fixture-user"}, "password": {"fixture-private-password"}}
	request := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	w := httptest.NewRecorder()
	a.handleAdd(w, request("/tunnels/add"))
	if w.Code != 303 {
		t.Fatalf("form add failed: %d %s", w.Code, w.Body.String())
	}
	got := f.get(t, "fixture")
	if got.Region != "XA" || got.HTTPPort != 17802 || got.ListenInterface != "any" || !got.AuthRequired {
		t.Fatal("form values lost")
	}
	for _, lang := range supportedLangs {
		w = httptest.NewRecorder()
		a.handleEdit(w, httptest.NewRequest("GET", "/tunnels/fixture/edit?lang="+lang.Code, nil), "fixture")
		if w.Code != 200 || !strings.Contains(w.Body.String(), "location-password") || strings.Contains(w.Body.String(), "fixture-private-password") || strings.Contains(w.Body.String(), "ZgotmplZ") {
			t.Fatalf("%s edit rendering failed", lang.Code)
		}
		if !strings.Contains(w.Body.String(), translations[lang.Code]["location.save"]) {
			t.Fatalf("%s localized save missing", lang.Code)
		}
	}
	values.Set("name", "updated")
	values.Del("password")
	w = httptest.NewRecorder()
	a.handleEdit(w, request("/tunnels/fixture/edit"), "fixture")
	if w.Code != 303 || f.get(t, "fixture").SocksPassword != "fixture-private-password" {
		t.Fatal("edit password retention failed")
	}
	values.Set("network_access", "public")
	values.Del("require_auth")
	w = httptest.NewRecorder()
	a.handleEdit(w, request("/tunnels/fixture/edit"), "fixture")
	if w.Code != 400 {
		t.Fatal("public confirmation bypass")
	}
	w = httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("GET", "/locations/fixture", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "fixture-private-password") {
		t.Fatal("CLI secret disclosure")
	}
	var edit locationControlInput
	if err := json.Unmarshal(w.Body.Bytes(), &edit); err != nil {
		t.Fatal(err)
	}
	edit.Location.Region = "NL"
	b, _ := json.Marshal(edit)
	w = httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("POST", "/locations/fixture/edit", bytes.NewReader(b)))
	if w.Code != 200 || f.get(t, "fixture").Region != "NL" || f.get(t, "fixture").SocksPassword != "fixture-private-password" {
		t.Fatal("CLI edit did not use shared lifecycle", w.Code)
	}
	w = httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("POST", "/locations/add", strings.NewReader(`{"location":{"name":"public","network_access":"public"}}`)))
	if w.Code != 400 {
		t.Fatal("CLI public confirmation bypass")
	}
}

// Optional disposable HTTP fixture for the real Chromium UI check. Only
// loopback, temp state and fake service operations; never the host registry.
func TestLocationBrowserFixture(t *testing.T) {
	if os.Getenv("REGIONHOP_BROWSER_FIXTURE") != "1" {
		t.Skip("browser fixture not requested")
	}
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = oldAvailable })
	f := newLocationFixture(t)
	a := &app{locationStore: &f.manager, creds: f.manager.creds}
	mux := http.NewServeMux()
	mux.Handle("/static/", http.FileServer(http.FS(staticFS)))
	mux.HandleFunc("/tunnels/add", a.handleAdd)
	// Test-only fault injection for the disposable browser fixture.
	mux.HandleFunc("/__fixture/fail-ready", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		a.mu.Lock()
		f.fail = "ready"
		a.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/tunnels/fixture/edit", func(w http.ResponseWriter, r *http.Request) { a.handleEdit(w, r, "fixture") })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		setLangCookie(w, r)
		list, err := loadRegistry(f.manager.registry)
		if err != nil {
			http.Error(w, "fixture error", 500)
			return
		}
		var rows []row
		for _, item := range list {
			rows = append(rows, row{Name: item.Name, DisplayName: item.label(), Binding: item.bindingLabel(), Region: item.Region, Status: "active", StatusClass: "active"})
			if item.Engine == warpEngine {
				rows[len(rows)-1].setWarp(WarpDetails{State: "connected", Region: item.Region, IP: "192.0.2.10"})
			}
		}
		if err := tmpl.ExecuteTemplate(w, "dashboard.html", withLang(r, map[string]any{"Form": locationFormFor(Tunnel{}, false), "Tunnels": rows})); err != nil {
			t.Log(err)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	fmt.Println("BROWSER_FIXTURE_URL=" + srv.URL)
	time.Sleep(4 * time.Minute)
}
