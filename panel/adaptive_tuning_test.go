package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"psi-panel/quality"
	"reflect"
	"strings"
	"testing"
)

func TestNativeTuningLocationLifecycle(t *testing.T) {
	a, f := backupFixture(t)
	a.creds.ConfigJSON = `{"sshchannelwindowsize":6,"tunnelpoolsize":3,"regionhopadaptivetuning":{"adaptive_window":true},"SponsorId":"fixture"}`
	base := fixtureLocation()
	base.Name = "inherit"
	if _, err := a.saveLocation(base, ""); err != nil {
		t.Fatal(err)
	}
	loc := fixtureLocation()
	loc.SocksPort, loc.HTTPPort = 17803, 17804
	window, pool := 8, 2
	loc.SSHChannelWindowSize = &window
	loc.TunnelPoolSize = &pool
	loc.Tuning = &quality.Tuning{AdaptiveWindow: true, QualityAwarePool: true}
	if _, err := a.saveLocation(loc, ""); err != nil {
		t.Fatal(err)
	}
	config := func(f *locationFixture, name string) ([]byte, map[string]any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(f.manager.configs, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatal(err)
		}
		return b, cfg
	}
	value := func(cfg map[string]any, name string) any {
		t.Helper()
		var v any
		n := 0
		for k, x := range cfg {
			if strings.EqualFold(k, name) {
				v = x
				n++
			}
		}
		if n > 1 {
			t.Fatal("duplicate config aliases", name)
		}
		return v
	}
	check := func(f *locationFixture, name string, window, pool int, tuning *quality.Tuning) {
		t.Helper()
		_, cfg := config(f, name)
		if value(cfg, "SSHChannelWindowSize") != float64(window) || value(cfg, "TunnelPoolSize") != float64(pool) {
			t.Fatal("native manual values changed", name)
		}
		raw := value(cfg, "RegionHopAdaptiveTuning")
		if tuning == nil || !tuning.Enabled() {
			if raw != nil {
				t.Fatal("implicit enable", raw)
			}
			return
		}
		b, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var got quality.Tuning
		if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, *tuning) {
			t.Fatal("native tuning lost", got, err)
		}
	}
	check(f, "inherit", 6, 3, nil)
	check(f, loc.Name, 8, 2, loc.Tuning)
	w := httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("GET", "/locations/"+loc.Name, nil))
	var view locationControlInput
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil ||
		!reflect.DeepEqual(view.Location.Tuning, loc.Tuning) ||
		!reflect.DeepEqual(view.Location.TunnelPoolSize, loc.TunnelPoolSize) ||
		strings.Contains(w.Body.String(), loc.SocksPassword) {
		t.Fatal("CLI settings missing or credential disclosure")
	}
	edit := func(input locationControlInput, want int) {
		t.Helper()
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		a.locationControl(w, httptest.NewRequest("POST", "/locations/"+loc.Name+"/edit", bytes.NewReader(b)))
		if w.Code != want {
			t.Fatalf("code %d want %d: %s", w.Code, want, w.Body.String())
		}
	}
	// A form/older client unaware of both new settings must retain them.
	view.Location.Tuning = nil
	view.Location.TunnelPoolSize = nil
	view.Location.Region = "CH"
	edit(view, 200)
	check(f, loc.Name, 8, 2, loc.Tuning)
	before, _ := config(f, loc.Name)
	stored := f.get(t, loc.Name)
	for _, invalid := range []int{-1, maxTunnelPoolSize + 1} {
		view.Location.TunnelPoolSize = &invalid
		f.calls = nil
		edit(view, 400)
		after, _ := config(f, loc.Name)
		if !bytes.Equal(before, after) || !reflect.DeepEqual(stored, f.get(t, loc.Name)) || len(f.calls) != 0 {
			t.Fatal("invalid pool mutated state")
		}
	}
	// The existing portable backup must retain both options and manual values.
	body, _, err := a.buildBackup()
	if err != nil {
		t.Fatal(err)
	}
	var backup backupFile
	if err := json.Unmarshal(body, &backup); err != nil {
		t.Fatal(err)
	}
	restore := newLocationFixture(t)
	restoreApp := &app{creds: a.creds, locationStore: &restore.manager}
	w = httptest.NewRecorder()
	restoreApp.handleBackupImport(w, backupRequest(t, backup, false, ""))
	if w.Code != 200 {
		t.Fatal("restore failed", w.Code)
	}
	check(restore, "inherit", 6, 3, nil)
	check(restore, loc.Name, 8, 2, loc.Tuning)
	// Explicit off and inherit preserve a usable manual configuration;
	// a failed edit must not leave only half of the settings applied.
	zero := 0
	view.Location.TunnelPoolSize = &zero
	view.Location.Tuning = &quality.Tuning{}
	f.fail = "ready"
	edit(view, 500)
	after, _ := config(f, loc.Name)
	if !bytes.Equal(before, after) || !reflect.DeepEqual(stored, f.get(t, loc.Name)) || f.states[loc.Name] != "active" {
		t.Fatal("failed edit did not restore prior configuration")
	}
	edit(view, 200)
	check(f, loc.Name, 8, 3, nil)
	check(f, "inherit", 6, 3, nil)
}
