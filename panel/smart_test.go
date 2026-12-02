package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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
	form := url.Values{"name": {"fixture"}, "region": {"US"}, "network_access": {"local"}, "protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"18080"}, "smart_present": {"1"}, "smart_enabled": {"on"}, "smart_download": {"200.5"}, "smart_upload": {"0"}, "smart_interval": {"7"}, "tunnel_pool_size": {"2"}, "tuning_present": {"1"}, "adaptive_window": {"on"}, "quality_aware_pool": {"on"}}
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
	if loc.Smart == nil || *loc.Smart != want || loc.TunnelPoolSize == nil || *loc.TunnelPoolSize != 2 || loc.Tuning == nil || !loc.Tuning.AdaptiveWindow || !loc.Tuning.QualityAwarePool {
		t.Fatalf("smart: %+v", loc.Smart)
	}
	edited := loc
	edited.Smart = nil
	edited.TunnelPoolSize = nil
	edited.Tuning = nil
	edited, err = normalizeLocation(edited, &loc)
	if err != nil || edited.Smart == nil || *edited.Smart != want || edited.TunnelPoolSize == nil || *edited.TunnelPoolSize != 2 || edited.Tuning == nil || *edited.Tuning != *loc.Tuning {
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
	if restored.Tunnels[0].Smart == nil || *restored.Tunnels[0].Smart != want || restored.Tunnels[0].TunnelPoolSize == nil || *restored.Tunnels[0].TunnelPoolSize != 2 || restored.Tunnels[0].Tuning == nil || *restored.Tunnels[0].Tuning != *loc.Tuning {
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
		TunnelPoolSize             int
		RegionHopAdaptiveTuning    *quality.Tuning
	}
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.RegionHopSmartOptimization == nil || *config.RegionHopSmartOptimization != want || config.RegionHopQualityBudget == nil || config.RegionHopQualityBudget.Origin != quality.DefaultBudget().Origin || config.TunnelPoolSize != 2 || config.RegionHopAdaptiveTuning == nil || *config.RegionHopAdaptiveTuning != *loc.Tuning {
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
			cleanupDone := make(chan struct{})
			other := filepath.Join(f.manager.data, "healthy")
			if err := os.Mkdir(other, 0700); err != nil {
				t.Fatal(err)
			}
			assertBusy := func(dir string, want error) {
				t.Helper()
				lease, err := quality.TryDiagnosticLease(dir)
				lease.Close()
				if !errors.Is(err, want) {
					t.Fatalf("diagnostic ownership %s: %v, want %v", dir, err, want)
				}
			}
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			var canceled atomic.Bool
			srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/check":
					lease, err := quality.TryDiagnosticLease(filepath.Dir(path))
					if err != nil {
						http.Error(w, err.Error(), 409)
						return
					}
					started <- r.Header.Get("X-RegionHop-Check-ID")
					<-release
					lease.Close()
					close(cleanupDone)
					json.NewEncoder(w).Encode(map[string]string{"outcome": "check canceled; retained"})
				case "/cancel":
					canceled.Store(true)
					w.WriteHeader(204)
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
				unblock()
				<-cleanupDone // simulated service exit releases native leases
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
			assertBusy(filepath.Dir(path), quality.ErrDiagnosticLocation)
			assertBusy(other, quality.ErrDiagnosticCapacity)
			if result := a.measureLocation(context.Background(), quality.Mode{Direction: quality.Download}, loc.Name); result.OK || result.Error != quality.ErrDiagnosticLocation.Error() {
				t.Fatalf("manual check bypassed native ownership: %+v", result)
			}
			switch action {
			case "cancel-only":
				a.mu.Lock()
				a.cancelSmartLocked(loc.Name)
				a.mu.Unlock()
				// HTTP cancellation does not release leases owned by native work.
				assertBusy(filepath.Dir(path), quality.ErrDiagnosticLocation)
				assertBusy(other, quality.ErrDiagnosticCapacity)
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
			select {
			case <-cleanupDone:
			case <-time.After(3 * time.Second):
				t.Fatal("native cleanup not completed")
			}
			lease, err := quality.TryDiagnosticLease(other)
			if err != nil {
				t.Fatal("slot not released:", err)
			}
			lease.Close()
			deadline := time.Now().Add(5 * time.Second)
			for {
				a.mu.Lock()
				active := a.smartActive[loc.Name] != nil
				a.mu.Unlock()
				if !active {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("stale panel operation")
				}
				time.Sleep(10 * time.Millisecond)
			}
			a.mu.Lock()
			if action == "edit" && state.Invocation != "replacement" {
				t.Error("replacement generation not established")
			}
			a.mu.Unlock()
		})
	}
}

// A control endpoint that accepts the request but never replies must not
// own the bulk slot or monopolize scheduling for other locations.
func TestSmartNonresponsiveControl(t *testing.T) {
	t.Setenv("REGIONHOP_SPEED_TIMEOUT", "17s")
	a, f, first, _ := diagnosticFixture(t, "socks5", 18080)
	first.Smart = &quality.Settings{Enabled: true, DownloadMbps: 200, IntervalMinutes: 1}
	second := first
	second.Name, second.SocksPort = "healthy", 18081
	for _, loc := range []Tunnel{first, second} {
		body, err := renderTunnelConfig(f.manager.data, loc, f.manager.creds)
		if err != nil {
			t.Fatal(err)
		}
		if err = installTunnelConfig(f.manager.configs, f.manager.data, loc, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveRegistry(f.manager.registry, []Tunnel{first, second}); err != nil {
		t.Fatal(err)
	}
	// The native budget is the installed one, not current panel env.
	t.Setenv("REGIONHOP_SPEED_TIMEOUT", "2h")
	started, healthy := make(chan struct{}), make(chan struct{})
	var cancelCount atomic.Int32
	serve := func(name string, handler http.HandlerFunc) {
		t.Helper()
		l, err := net.Listen("unix", filepath.Join(f.manager.data, name, "quality.sock"))
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: handler}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close(); l.Close() })
	}
	serve(first.Name, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/check" {
			close(started)
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/cancel" {
			cancelCount.Add(1)
			<-r.Context().Done()
			return
		}
		t.Error("unexpected control polling:", r.URL.Path)
	})
	serve(second.Name, func(w http.ResponseWriter, r *http.Request) {
		lease, err := quality.TryDiagnosticLease(filepath.Join(f.manager.data, second.Name))
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		defer lease.Close()
		close(healthy)
		json.NewEncoder(w).Encode(map[string]string{"outcome": "targets met"})
	})
	now := time.Now()
	a.smartTick(now)
	a.smartTick(now.Add(time.Minute))
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("check did not start")
	}
	a.mu.Lock()
	op := a.smartActive[first.Name]
	deadline, ok := op.ctx.Deadline()
	a.mu.Unlock()
	want := quality.DefaultBudget()
	want.Timeout = 17 * time.Second
	if !ok || time.Until(deadline) > want.CheckTimeout() || time.Until(deadline) < want.CheckTimeout()-5*time.Second {
		t.Fatal("deadline not derived from installed budget")
	}
	// The other due location need not wait for the first control exchange.
	a.smartTick(now.Add(time.Minute))
	select {
	case <-healthy:
	case <-time.After(3 * time.Second):
		t.Fatal("healthy location scheduler blocked")
	}
	op.cancel()
	// Exercise a genuine deadline independently of the multi-minute native
	// budget overhead without waiting for a production-length operation.
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	c1, c2 := net.Pipe()
	defer c2.Close()
	go func() { _, _ = http.ReadRequest(bufio.NewReader(c2)) }()
	if _, _, err := exchangeSmart(ctx, c1, op.id, http.MethodPost, "check"); err == nil {
		t.Fatal("nonresponding exchange returned success")
	}
	until := time.Now().Add(7 * time.Second)
	for {
		a.mu.Lock()
		active := a.smartActive[first.Name] != nil
		a.mu.Unlock()
		if !active {
			break
		}
		if time.Now().After(until) {
			t.Fatal("panel waited for idle indefinitely")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cancelCount.Load() != 1 {
		t.Fatalf("cancel count=%d", cancelCount.Load())
	}
}
