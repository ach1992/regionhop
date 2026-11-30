package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLegacyHTTPAndDeploymentEdit(t *testing.T) {
	f := newLocationFixture(t)
	m := f.manager
	m.creds.ConfigJSON = `{"SponsorId":"old","disableLocalHTTPProxy":false,"localHttpProxyPort":17812}`
	available := portAvailable
	portAvailable = func(p int) bool { return f.states["legacy"] != "active" || (p != 17811 && p != 17812) }
	t.Cleanup(func() { portAvailable = available })
	legacy := Tunnel{Name: "legacy", Region: "DE", SocksPort: 17811}
	if _, err := m.save(legacy, ""); err != nil {
		t.Fatal(err)
	}
	saved := f.get(t, legacy.Name)
	view := m.editableLocation(saved)
	if !view.httpEnabled() || view.HTTPPort != 17812 || !view.socksEnabled() {
		t.Fatal("installed legacy HTTP not represented in edit")
	}
	path := filepath.Join(m.configs, "legacy.json")
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// New global config does not silently disable a legacy HTTP listener.
	m.creds.ConfigJSON = `{"SponsorId":"new","DisableLocalHTTPProxy":true}`
	if _, err = m.save(saved, legacy.Name); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(old, updated) || !strings.Contains(string(updated), "\"SponsorId\": \"new\"") {
		t.Fatal("unchanged location save did not apply new deployment config")
	}
	if enabled, port := legacyHTTPConfig(m.configs, saved); !enabled || port != 17812 {
		t.Fatal("legacy HTTP settings lost")
	}
	// A legacy stopped location still owns its configured HTTP port.
	if err := m.action(legacy.Name, "stop"); err != nil {
		t.Fatal(err)
	}
	if code, err := m.save(Tunnel{Name: "other", Protocols: []string{"http"}, HTTPPort: 17812}, ""); code != 409 || err == nil {
		t.Fatal("stopped legacy port collision allowed")
	}
	if err := m.action(legacy.Name, "start"); err != nil {
		t.Fatal(err)
	}
	view = m.editableLocation(f.get(t, legacy.Name))
	view.HTTPPort = 0 // Auto on edit retains existing configured port.
	if _, err = m.save(view, legacy.Name); err != nil {
		t.Fatal(err)
	}
	saved = f.get(t, legacy.Name)
	if !saved.httpEnabled() || saved.HTTPPort != 17812 || saved.SocksPort != 17811 {
		t.Fatal("managed conversion did not preserve ports")
	}
	var cfg map[string]any
	body, _ := os.ReadFile(path)
	json.Unmarshal(body, &cfg)
	if cfg["RegionHopHTTPManaged"] != true || cfg["DisableLocalHTTPProxy"] != false {
		t.Fatal("HTTP is not managed after explicit protocol selection")
	}
}

func TestLocationPreflightBeforePause(t *testing.T) {
	f := newLocationFixture(t)
	old := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = old })
	input := fixtureLocation()
	if _, err := f.manager.save(input, ""); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	m := f.manager
	m.creds.ConfigJSON = "not-json"
	input.Region = "NL"
	if _, err := m.save(input, input.Name); err == nil {
		t.Fatal("invalid deployment config accepted")
	}
	if len(f.calls) != 0 {
		t.Fatal("service changed before config validation", f.calls)
	}
}

func backupFixture(t *testing.T) (*app, *locationFixture) {
	t.Helper()
	f := newLocationFixture(t)
	d := t.TempDir()
	oldExtra, oldSchedule, oldUpstream := extraConfigPath, autoRestartPath, upstreamSettingsPath
	extraConfigPath = filepath.Join(d, "extra.json")
	autoRestartPath = filepath.Join(d, "schedule.json")
	upstreamSettingsPath = filepath.Join(d, "upstream.json")
	oldAvailable := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() {
		extraConfigPath, autoRestartPath, upstreamSettingsPath = oldExtra, oldSchedule, oldUpstream
		portAvailable = oldAvailable
	})
	a := &app{creds: f.manager.creds, locationStore: &f.manager}
	if err := saveExtraConfigJSON(a.creds.ConfigJSON); err != nil {
		t.Fatal(err)
	}
	if err := saveAutoRestart(defaultAutoRestart()); err != nil {
		t.Fatal(err)
	}
	return a, f
}

func backupRequest(t *testing.T, b backupFile, confirm bool, suffix string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	f, err := w.CreateFormFile("backup_file", "fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(f).Encode(b); err != nil {
		t.Fatal(err)
	}
	io.WriteString(f, suffix)
	if confirm {
		w.WriteField("confirm_public", "on")
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/backup/import", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func TestBackupRestoreAndGlobalPreflight(t *testing.T) {
	a, f := backupFixture(t)
	existing := Tunnel{Name: "existing", Region: "US", SocksPort: 17803, Protocols: []string{"socks5"}}
	if _, err := f.manager.save(existing, ""); err != nil {
		t.Fatal(err)
	}
	oldCfg, _ := os.ReadFile(filepath.Join(f.manager.configs, "existing.json"))
	oldExtra, _ := os.ReadFile(extraConfigPath)
	oldSchedule, _ := os.ReadFile(autoRestartPath)
	invalid := backupFile{FormatVersion: 2, ExtraConfig: `{"SponsorId":"new"}`, AutoRestart: &autoRestartSettings{Every: 0, Unit: "days"}, Tunnels: []Tunnel{fixtureLocation()}}
	for _, suffix := range []string{"", "{}"} {
		w := httptest.NewRecorder()
		a.handleBackupImport(w, backupRequest(t, invalid, false, suffix))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "backup:") {
			t.Fatalf("invalid backup not reported, code %d", w.Code)
		}
		newExtra, _ := os.ReadFile(extraConfigPath)
		newSchedule, _ := os.ReadFile(autoRestartPath)
		if !bytes.Equal(oldExtra, newExtra) || !bytes.Equal(oldSchedule, newSchedule) || a.creds.ConfigJSON != string(oldExtra) {
			t.Fatal("invalid backup mutated global settings")
		}
	}
	duplicate := existing
	duplicate.Region = "NL"
	public := Tunnel{Name: "public", Protocols: []string{"http"}, HTTPPort: 17804, Access: accessPublic}
	collision := Tunnel{Name: "collision", Protocols: []string{"http"}, HTTPPort: 17803}
	newLocation := fixtureLocation()
	valid := backupFile{FormatVersion: 2, ExtraConfig: `{"SponsorId":"new"}`, Upstream: &upstreamSettings{Mode: upstreamNone}, AutoRestart: &autoRestartSettings{Every: 2, Unit: "hours", Enabled: true}, Tunnels: []Tunnel{duplicate, newLocation, public, collision}}
	w := httptest.NewRecorder()
	a.handleBackupImport(w, backupRequest(t, valid, false, ""))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Added 1 location(s).") || !strings.Contains(w.Body.String(), "Skipped 3:") {
		t.Fatalf("unexpected backup result: %d", w.Code)
	}
	got := f.get(t, newLocation.Name)
	if got.SocksPassword != newLocation.SocksPassword || !got.httpEnabled() || got.Access != accessAllowlist {
		t.Fatal("restore lost proxy settings")
	}
	body, _ := os.ReadFile(filepath.Join(f.manager.configs, "existing.json"))
	if !bytes.Equal(body, oldCfg) || f.get(t, existing.Name).Region != "US" {
		t.Fatal("existing location overwritten")
	}
	list, err := loadRegistry(f.manager.registry)
	if err != nil || len(list) != 2 {
		t.Fatal("unexpected restored registry")
	}
	w = httptest.NewRecorder()
	a.handleBackupExport(w, httptest.NewRequest("GET", "/backup/export", nil))
	var exported backupFile
	if err := json.Unmarshal(w.Body.Bytes(), &exported); err != nil || w.Header().Get("Cache-Control") != "no-store" || exported.FormatVersion != backupFormatVersion || len(exported.Tunnels) != 2 {
		t.Fatal("backup export failed", err)
	}
	if exported.Tunnels[1].SocksPassword != newLocation.SocksPassword || !exported.AutoRestart.Enabled {
		t.Fatal("backup export lost state")
	}
	// Old backups remain importable; only the explicitly selected new
	// public endpoint needs confirmation.
	v1 := backupFile{FormatVersion: 1, ExtraConfig: valid.ExtraConfig, Tunnels: []Tunnel{{Name: "old-format", SocksPort: 17805}}}
	w = httptest.NewRecorder()
	a.handleBackupImport(w, backupRequest(t, v1, false, ""))
	if w.Code != 200 || f.get(t, "old-format").SocksPort != 17805 {
		t.Fatal("v1 restore failed")
	}
}

func TestBackupSettingsRollbackOnUpstreamConflict(t *testing.T) {
	a, f := backupFixture(t)
	if _, err := f.manager.save(Tunnel{Name: "reserved", Protocols: []string{"http"}, HTTPPort: upstreamXrayPort}, ""); err != nil {
		t.Fatal(err)
	}
	oldCfg, _ := os.ReadFile(extraConfigPath)
	oldSchedule, _ := os.ReadFile(autoRestartPath)
	b := backupFile{FormatVersion: 2, ExtraConfig: `{"SponsorId":"replacement"}`, AutoRestart: &autoRestartSettings{Every: 2, Unit: "days"}, Upstream: &upstreamSettings{Mode: upstreamV2Ray, V2Ray: sampleLinks()[0]}}
	w := httptest.NewRecorder()
	a.handleBackupImport(w, backupRequest(t, b, false, ""))
	if w.Code != 500 || !strings.Contains(w.Body.String(), "conflicts with location reserved") {
		t.Fatalf("upstream conflict not reported %d", w.Code)
	}
	cfg, _ := os.ReadFile(extraConfigPath)
	schedule, _ := os.ReadFile(autoRestartPath)
	if !bytes.Equal(oldCfg, cfg) || !bytes.Equal(oldSchedule, schedule) || a.creds.ConfigJSON != string(oldCfg) {
		t.Fatal("settings rollback failed")
	}
}

func TestUpstreamChangePreservesLocationAndRollsBack(t *testing.T) {
	f := newLocationFixture(t)
	old := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = old })
	m := f.manager
	m.creds.ConfigJSON = `{"SponsorId":"legacy","DisableLocalHTTPProxy":false,"LocalHttpProxyPort":17812}`
	if _, err := m.save(Tunnel{Name: "legacy", SocksPort: 17811}, ""); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.configs, "legacy.json")
	before, _ := os.ReadFile(path)
	m.creds.ConfigJSON = `{"SponsorId":"new","DisableLocalHTTPProxy":true}`
	previous := upstreamSettings{Mode: upstreamNone}
	next := upstreamSettings{Mode: upstreamProxy, ProxyURL: "socks5://127.0.0.1:17815"}
	service := previous
	persisted := previous
	restore := func() error { service = previous; return nil }
	apply := func(s upstreamSettings) (bool, error) { service = s; return true, nil }
	persist := func(s upstreamSettings) error { persisted = s; return nil }
	for _, failure := range []string{"restart", "ready", "persist"} {
		var save = persist
		if failure == "persist" {
			save = func(upstreamSettings) error { return errors.New("injected persist failure") }
		} else {
			f.fail = failure
		}
		if err := m.applyUpstreamChange(next, previous, apply, restore, save); err == nil {
			t.Fatal("failure accepted", failure)
		}
		got, _ := os.ReadFile(path)
		if !bytes.Equal(before, got) || service != previous || persisted != previous || f.states["legacy"] != "active" {
			t.Fatal("rollback did not restore original upstream/location", failure)
		}
	}
	if err := m.applyUpstreamChange(next, previous, apply, restore, persist); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	got, _ := os.ReadFile(path)
	json.Unmarshal(got, &cfg)
	if cfg["SponsorId"] != "legacy" || cfg["DisableLocalHTTPProxy"] != false || cfg["LocalHttpProxyPort"] != float64(17812) || cfg["UpstreamProxyUrl"] != next.ProxyURL {
		t.Fatal("upstream changed unrelated config")
	}
	if service != next || persisted != next {
		t.Fatal("upstream not applied")
	}
	// A failed validation must not start or restart anything.
	f.calls = nil
	if err := m.applyUpstreamChange(previous, next, func(upstreamSettings) (bool, error) { return false, fmt.Errorf("invalid Xray config") }, restore, persist); err == nil || len(f.calls) != 0 {
		t.Fatal("validation failure restarted existing services")
	}
}
