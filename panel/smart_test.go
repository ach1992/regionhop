package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"psi-panel/quality"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSmartLocationRoundTrip(t *testing.T) {
	form := url.Values{"name": {"fixture"}, "region": {"US"}, "network_access": {"local"}, "protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"18080"}, "smart_present": {"1"}, "smart_enabled": {"on"}, "smart_download": {"200.5"}, "smart_upload": {"0"}, "smart_interval": {"7"}}
	parse := func() (Tunnel, error) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return parseLocationForm(httptest.NewRecorder(), r, "")
	}
	loc, err := parse()
	if err != nil {
		t.Fatal(err)
	}
	want := quality.Settings{Enabled: true, DownloadMbps: 200.5, UploadMbps: 0, IntervalMinutes: 7}
	if loc.Smart == nil || *loc.Smart != want {
		t.Fatalf("smart: %+v", loc.Smart)
	}
	edited := loc
	edited.Smart = nil
	edited, err = normalizeLocation(edited, &loc)
	if err != nil || edited.Smart == nil || *edited.Smart != want {
		t.Fatal("omitted edit lost settings", err)
	}
	b := backupFile{FormatVersion: backupFormatVersion, Tunnels: []Tunnel{loc}, ExtraConfig: "{}"}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var restored backupFile
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if err = normalizeBackup(&restored); err != nil {
		t.Fatal(err)
	}
	if restored.Tunnels[0].Smart == nil || *restored.Tunnels[0].Smart != want {
		t.Fatal("backup lost settings")
	}
	for _, key := range []string{"REGIONHOP_SPEED_ORIGIN", "REGIONHOP_SPEED_DOWNLOAD_BYTES", "REGIONHOP_SPEED_UPLOAD_BYTES", "REGIONHOP_SPEED_TIMEOUT", "REGIONHOP_SPEED_FLOWS"} {
		t.Setenv(key, "")
	}
	creds := psiphonCreds{ConfigJSON: `{"regionhopsmartoptimization":{"enabled":true,"download_mbps":999},"RegionHopQualityBudget":{"Origin":"https://invalid.example"}}`}
	body, err := renderTunnelConfig(t.TempDir(), loc, creds)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		RegionHopSmartOptimization *quality.Settings
		RegionHopQualityBudget     *quality.Budget
	}
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.RegionHopSmartOptimization == nil || *config.RegionHopSmartOptimization != want || config.RegionHopQualityBudget == nil || config.RegionHopQualityBudget.Origin != quality.DefaultBudget().Origin {
		t.Fatal("global JSON overrode per-location policy")
	}
	loc.Smart = nil
	body, err = renderTunnelConfig(t.TempDir(), loc, creds)
	if err != nil {
		t.Fatal(err)
	}
	config.RegionHopSmartOptimization = nil
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.RegionHopSmartOptimization != nil && config.RegionHopSmartOptimization.Enabled {
		t.Fatal("legacy location silently enabled")
	}
	form.Set("smart_download", "NaN")
	if _, err = parse(); err == nil {
		t.Fatal("accepted nonfinite speed target")
	}
}

func TestQualityPeerOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quality.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := dialOwnedQuality(context.Background(), path, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c, err = dialOwnedQuality(context.Background(), path, os.Getpid()+1)
	if err == nil {
		c.Close()
		t.Fatal("accepted wrong process")
	}
}

// Exercise the real private HTTP exchange, peer verification and shared
// diagnostic slot, with an explicit fake systemd generation boundary.
func TestSmartLifecycleCancellation(t *testing.T) {
	for _, action := range []string{"cancel-only", "stop", "edit", "remove"} {
		t.Run(action, func(t *testing.T) {
			oldAvailable := portAvailable
			portAvailable = func(int) bool { return true }
			t.Cleanup(func() { portAvailable = oldAvailable })
			a, f, loc, state := diagnosticFixture(t, "socks5", 18080)
			loc.Smart = &quality.Settings{Enabled: true, DownloadMbps: 200, IntervalMinutes: 1}
			if err := saveRegistry(f.manager.registry, []Tunnel{loc}); err != nil {
				t.Fatal(err)
			}
			body, err := renderTunnelConfig(f.manager.data, loc, f.manager.creds)
			if err != nil {
				t.Fatal(err)
			}
			if err = installTunnelConfig(f.manager.configs, f.manager.data, loc, body); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.manager.data, loc.Name, "quality.sock")
			l, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan string, 1)
			idleSeen := make(chan struct{}, 1)
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			var canceled atomic.Bool
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/check":
					started <- r.Header.Get("X-RegionHop-Check-ID")
					<-release
					json.NewEncoder(w).Encode(map[string]string{"outcome": "check canceled; retained"})
				case "/cancel":
					canceled.Store(true)
					w.WriteHeader(204)
				case "/idle":
					select {
					case idleSeen <- struct{}{}:
					default:
					}
					select {
					case <-release:
						w.WriteHeader(204)
					default:
						w.WriteHeader(409)
					}
				default:
					http.NotFound(w, r)
				}
			})}
			go srv.Serve(l)
			defer func() { unblock(); srv.Close(); l.Close() }()
			mutate := func(string) error {
				if !canceled.Load() {
					return fmt.Errorf("lifecycle mutation before native cancel")
				}
				state.Active = "inactive"
				state.PID = 0
				state.Invocation = ""
				return nil
			}
			f.manager.pause = mutate
			f.manager.stop = mutate
			f.manager.resume = func(string) error {
				state.Active = "active"
				state.PID = os.Getpid()
				state.Invocation = "replacement"
				return nil
			}
			now := time.Now()
			a.smartTick(now)
			a.smartTick(now.Add(time.Minute))
			select {
			case id := <-started:
				if len(id) != 32 {
					t.Fatal("missing operation identity")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("native check not started")
			}
			if a.throughputMu.TryLock() {
				a.throughputMu.Unlock()
				t.Fatal("slot released during active check")
			}
			switch action {
			case "cancel-only":
				a.mu.Lock()
				a.cancelSmartLocked(loc.Name)
				a.mu.Unlock()
				select {
				case <-idleSeen:
				case <-time.After(3 * time.Second):
					t.Fatal("cleanup not reconciled")
				}
				if a.throughputMu.TryLock() {
					a.throughputMu.Unlock()
					t.Fatal("slot released before actual idle")
				}
				unblock()
			case "edit":
				loc.Region = "NL"
				if _, err := a.saveLocation(loc, loc.Name); err != nil {
					t.Fatal(err)
				}
			default:
				if err := a.locationAction(loc.Name, action); err != nil {
					t.Fatal(err)
				}
			}
			if !canceled.Load() {
				t.Fatal("cancel not sent")
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				if a.throughputMu.TryLock() {
					a.throughputMu.Unlock()
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("slot not released after cleanup or generation replacement")
				}
				time.Sleep(10 * time.Millisecond)
			}
			a.mu.Lock()
			if a.smartActive != nil {
				t.Error("stale operation ownership")
			}
			if action == "edit" && state.Invocation != "replacement" {
				t.Error("replacement generation not established")
			}
			a.mu.Unlock()
		})
	}
}
