package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSSHChannelWindowLifecycle(t *testing.T) {
	a, f := backupFixture(t)
	a.creds.ConfigJSON = `{"sshChannelWindowSize":6,"SponsorId":"fixture"}`
	original := fixtureLocation()
	original.Name = "inherited"
	inherited := original
	if _, err := a.saveLocation(inherited, ""); err != nil {
		t.Fatal(err)
	}
	override := 8
	loc := fixtureLocation()
	loc.SocksPort, loc.HTTPPort = 17803, 17804
	loc.SSHChannelWindowSize = &override
	if _, err := a.saveLocation(loc, ""); err != nil {
		t.Fatal(err)
	}
	config := func(f *locationFixture, name string) ([]byte, map[string]any) {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(f.manager.configs, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatal(err)
		}
		return body, cfg
	}
	check := func(f *locationFixture, name string, wantOverride *int, wantEffective int) {
		t.Helper()
		got := f.get(t, name)
		if !reflect.DeepEqual(got.SSHChannelWindowSize, wantOverride) {
			t.Fatal("registry window mismatch", name, got.SSHChannelWindowSize)
		}
		_, cfg := config(f, name)
		count := 0
		for k, v := range cfg {
			if strings.EqualFold(k, "SSHChannelWindowSize") {
				count++
				if v != float64(wantEffective) {
					t.Fatalf("effective window for %s: %v", name, v)
				}
			}
		}
		if count != 1 {
			t.Fatal("wrong effective window key count", count)
		}
	}
	check(f, "inherited", nil, 6)
	check(f, loc.Name, &override, 8)
	// CLI returns the durable override without revealing the stored password.
	w := httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("GET", "/locations/fixture", nil))
	var view locationControlInput
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil ||
		view.Location.SSHChannelWindowSize == nil || *view.Location.SSHChannelWindowSize != 8 ||
		strings.Contains(w.Body.String(), loc.SocksPassword) {
		t.Fatal("CLI did not preserve window or leaked credentials")
	}
	// A client predating this setting can edit unrelated fields without losing it.
	view.Location.SSHChannelWindowSize = nil
	view.Location.Region = "CH"
	edit := func(input locationControlInput, wantCode int) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		a.locationControl(w, httptest.NewRequest("POST", "/locations/fixture/edit", bytes.NewReader(body)))
		if w.Code != wantCode {
			t.Fatalf("CLI edit code %d, expected %d: %s", w.Code, wantCode, w.Body.String())
		}
	}
	edit(view, 200)
	check(f, loc.Name, &override, 8)
	// Invalid values must not change registry, config, or service state.
	before, _ := config(f, loc.Name)
	stored := f.get(t, loc.Name)
	for _, invalid := range []int{-1, 129} {
		f.calls = nil
		view.Location.SSHChannelWindowSize = &invalid
		edit(view, 400)
		after, _ := config(f, loc.Name)
		if !bytes.Equal(before, after) || !reflect.DeepEqual(stored, f.get(t, loc.Name)) || len(f.calls) != 0 {
			t.Fatal("invalid override mutated state")
		}
	}
	// Backup and actual import use the same shared renderer and lifecycle.
	body, _, err := a.buildBackup()
	if err != nil {
		t.Fatal(err)
	}
	var backup backupFile
	if err = json.Unmarshal(body, &backup); err != nil {
		t.Fatal(err)
	}
	restore := newLocationFixture(t)
	restoreApp := &app{creds: a.creds, locationStore: &restore.manager}
	w = httptest.NewRecorder()
	restoreApp.handleBackupImport(w, backupRequest(t, backup, false, ""))
	if w.Code != 200 {
		t.Fatal("restore failed", w.Code)
	}
	check(restore, "inherited", nil, 6)
	check(restore, loc.Name, &override, 8)
	// Explicit zero clears an override and returns to the global JSON value.
	zero := 0
	view.Location.SSHChannelWindowSize = &zero
	f.fail = "ready"
	edit(view, 500)
	check(f, loc.Name, &override, 8)
	after, _ := config(f, loc.Name)
	if !bytes.Equal(before, after) || !reflect.DeepEqual(stored, f.get(t, loc.Name)) || f.states[loc.Name] != "active" {
		t.Fatal("failed edit did not roll back original window and service")
	}
	edit(view, 200)
	check(f, loc.Name, nil, 6)
	check(f, "inherited", nil, 6)
}

func TestSSHChannelWindowForm(t *testing.T) {
	values := url.Values{"name": {"fixture"}, "region": {"CH"}, "network_access": {"local"},
		"protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"17801"}}
	parse := func() (Tunnel, error) {
		t.Helper()
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return parseLocationForm(httptest.NewRecorder(), r, "")
	}
	loc, err := parse()
	if err != nil || loc.SSHChannelWindowSize != nil {
		t.Fatal("old form changed inheritance", err)
	}
	for _, raw := range []string{"1", "8", "128"} {
		values.Set("ssh_channel_window_size", raw)
		loc, err := parse()
		if err != nil || locationFormFor(loc, true).SSHChannelWindowValue != raw {
			t.Fatal("valid window lost", raw, err)
		}
	}
	for _, raw := range []string{"", "0"} {
		values.Set("ssh_channel_window_size", raw)
		loc, err := parse()
		if err != nil || loc.SSHChannelWindowSize == nil || *loc.SSHChannelWindowSize != 0 {
			t.Fatal("explicit reset lost", err)
		}
	}
	for _, raw := range []string{"-1", "129", "1.5", "not-a-number"} {
		values.Set("ssh_channel_window_size", raw)
		if _, err := parse(); err == nil {
			t.Fatal("invalid window accepted", raw)
		}
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_ = r.ParseForm()
		if submittedLocationForm(locationForm{}, r).SSHChannelWindowValue != raw {
			t.Fatal("submitted value lost")
		}
	}
	// No override and no global value leave the native default untouched.
	body, err := renderTunnelConfig(t.TempDir(), Tunnel{Name: "fixture", SocksPort: 17801}, psiphonCreds{})
	if err != nil || bytes.Contains(body, []byte("SSHChannelWindowSize")) {
		t.Fatal("native default overwritten", err)
	}
}
