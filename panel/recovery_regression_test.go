package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyHTTPBackupCLIAndLifecycle(t *testing.T) {
	realPortAvailable := portAvailable
	a, f := backupFixture(t)
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	m := f.manager
	m.creds.ConfigJSON = fmt.Sprintf(`{"SponsorId":"legacy","DisableLocalHTTPProxy":false,"LocalHttpProxyPort":%d}`, port)
	socks := 17811
	if port == socks {
		socks++
	}
	legacy := Tunnel{Name: "legacy", SocksPort: socks, Region: "DE"}
	if _, err := m.save(legacy, ""); err != nil {
		t.Fatal(err)
	}
	// Model a genuinely pre-fork registry: no legacy metadata, but the
	// installed config contains the actual HTTP settings.
	if err := saveRegistry(m.registry, []Tunnel{legacy}); err != nil {
		t.Fatal(err)
	}
	a.creds.ConfigJSON = `{"SponsorId":"new-default","DisableLocalHTTPProxy":true}`
	if err := saveExtraConfigJSON(a.creds.ConfigJSON); err != nil {
		t.Fatal(err)
	}
	body, _, err := a.buildBackup()
	if err != nil {
		t.Fatal(err)
	}
	var backup backupFile
	if err := json.Unmarshal(body, &backup); err != nil {
		t.Fatal(err)
	}
	got := backup.Tunnels[0]
	if backup.FormatVersion != backupFormatVersion || got.Protocols != nil || got.LegacyHTTP == nil || !got.LegacyHTTP.Enabled || got.LegacyHTTP.Port != port {
		t.Fatal("backup did not capture effective legacy HTTP")
	}
	w := httptest.NewRecorder()
	a.locationControl(w, httptest.NewRequest("GET", "/locations/legacy", nil))
	var view locationControlInput
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || view.Location.Protocols != nil || view.Location.LegacyHTTP == nil || *view.Location.LegacyHTTP != *got.LegacyHTTP {
		t.Fatal("CLI effective settings disagree with backup")
	}
	restoreFixture := newLocationFixture(t)
	restoreApp := &app{creds: a.creds, locationStore: &restoreFixture.manager}
	w = httptest.NewRecorder()
	restoreApp.handleBackupImport(w, backupRequest(t, backup, false, ""))
	if w.Code != 200 {
		t.Fatalf("backup restore failed: %d", w.Code)
	}
	restored := restoreFixture.get(t, "legacy")
	if restored.Protocols != nil || restored.LegacyHTTP == nil || *restored.LegacyHTTP != *got.LegacyHTTP || restored.SocksPort != socks {
		t.Fatal("legacy restore changed identity or mode")
	}
	var cfg map[string]any
	cfgPath := filepath.Join(restoreFixture.manager.configs, "legacy.json")
	config, _ := os.ReadFile(cfgPath)
	if json.Unmarshal(config, &cfg) != nil || cfg["RegionHopHTTPManaged"] != false || cfg["DisableLocalHTTPProxy"] != false || cfg["LocalHttpProxyPort"] != float64(port) || cfg["ListenInterface"] != "lo" {
		t.Fatal("legacy local HTTP semantics lost in restore")
	}
	// Unrelated web form edit also retains unmanaged local HTTP.
	input := restoreFixture.manager.editableLocation(restored)
	input.DisplayName = "renamed"
	if _, err := restoreApp.saveLocationForm(input, "legacy"); err != nil {
		t.Fatal(err)
	}
	edited := restoreFixture.get(t, "legacy")
	if edited.Protocols != nil || edited.LegacyHTTP == nil || edited.LegacyHTTP.Port != port {
		t.Fatal("unrelated form edit converted legacy behavior")
	}
	// A competing real listener on the configured legacy HTTP port must
	// block start/restart before changing systemd state.
	if err := restoreFixture.manager.action("legacy", "stop"); err != nil {
		t.Fatal(err)
	}
	l, err = net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	portAvailable = realPortAvailable
	for _, action := range []string{"start", "restart"} {
		restoreFixture.calls = nil
		if err := restoreFixture.manager.action("legacy", action); err == nil || len(restoreFixture.calls) != 0 {
			t.Fatal("competing legacy port accepted", action)
		}
	}
	restoreFixture.states["legacy"] = "active"
	restoreFixture.calls = nil
	if err := restoreFixture.manager.action("legacy", "restart"); err == nil || len(restoreFixture.calls) != 0 {
		t.Fatal("active service conflict not detected")
	}
}

func TestLocationRollbackRestoresBootAndRuntime(t *testing.T) {
	old := portAvailable
	portAvailable = func(int) bool { return true }
	t.Cleanup(func() { portAvailable = old })
	for _, active := range []string{"inactive", "active"} {
		for _, boot := range []string{"disabled", "enabled", "enabled-runtime"} {
			t.Run(active+"/"+boot, func(t *testing.T) {
				f := newLocationFixture(t)
				input := fixtureLocation()
				if _, err := f.manager.save(input, ""); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(f.manager.configs, input.Name+".json")
				before, _ := os.ReadFile(path)
				f.states[input.Name], f.enabled[input.Name] = active, boot
				check := func() {
					t.Helper()
					if f.states[input.Name] != active || f.enabled[input.Name] != boot {
						t.Fatalf("wrong recovered state: %s/%s", f.states[input.Name], f.enabled[input.Name])
					}
					cfg, _ := os.ReadFile(path)
					if !bytes.Equal(cfg, before) {
						t.Fatal("configuration changed during rollback")
					}
					_ = f.get(t, input.Name)
				}
				f.fail = "refresh"
				if err := f.manager.action(input.Name, "remove"); err == nil {
					t.Fatal("firewall failure accepted")
				}
				check()
				f.failAfter = "stop"
				if err := f.manager.action(input.Name, "remove"); err == nil {
					t.Fatal("partial stop failure accepted")
				}
				check()
				f.failAfter = "start"
				if err := f.manager.action(input.Name, "start"); err == nil {
					t.Fatal("partial start failure accepted")
				}
				check()
				f.fail = "ready"
				if err := f.manager.action(input.Name, "restart"); err == nil {
					t.Fatal("restart readiness failure accepted")
				}
				check()
				if active == "active" {
					f.failAfter = "pause"
					changed := input
					changed.Region = "NL"
					if _, err := f.manager.save(changed, input.Name); err == nil {
						t.Fatal("partial pause failure accepted")
					}
					check()
				}
			})
		}
	}
}

func TestUpstreamRestoreExactRuntimeAndConfiguration(t *testing.T) {
	for _, active := range []string{"inactive", "active"} {
		for _, boot := range []string{"disabled", "enabled", "enabled-runtime"} {
			t.Run(active+"/"+boot, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "upstream.json")
				old := []byte("original upstream config")
				if err := writePrivateFile(path, old); err != nil {
					t.Fatal(err)
				}
				snapshot, err := captureBackupSetting(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := writePrivateFile(path, []byte("candidate config")); err != nil {
					t.Fatal(err)
				}
				before := serviceRuntime{Active: active, Enablement: boot}
				current := serviceRuntime{Active: "active", Enablement: "enabled"}
				read := func() (serviceRuntime, error) { return current, nil }
				mutate := func(args ...string) error {
					switch args[0] {
					case "stop":
						current.Active = "inactive"
					case "start", "restart":
						b, _ := os.ReadFile(path)
						if !bytes.Equal(b, old) {
							return errors.New("started before exact config restoration")
						}
						current.Active = "active"
					case "disable":
						current.Enablement = "disabled"
					case "enable":
						current.Enablement = "enabled"
						if len(args) > 1 && args[1] == "--runtime" {
							current.Enablement = "enabled-runtime"
						}
					default:
						return errors.New("unexpected systemctl operation")
					}
					return nil
				}
				readyCalls := 0
				if err := restoreUpstreamRuntime(before, snapshot, read, mutate, func() error { readyCalls++; return nil }); err != nil {
					t.Fatal(err)
				}
				if current != before {
					t.Fatal("runtime or boot state not restored")
				}
				b, _ := os.ReadFile(path)
				if !bytes.Equal(b, old) {
					t.Fatal("exact config not restored")
				}
				if (readyCalls == 1) != (active == "active") {
					t.Fatal("incorrect prior runtime readiness")
				}
			})
		}
	}
}
