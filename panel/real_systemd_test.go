package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Runs only with REGIONHOP_REAL_SYSTEMD=1 (CI, as root, on a machine with
// systemd): starts a transient psi-tunnel@citest unit that logs a
// Psiphon-style connect notice followed by 300 noise lines -- enough to push
// it out of the 200-line window -- and checks the real systemctl/journalctl
// paths still report it as active in the right region.
func TestRealSystemd(t *testing.T) {
	if os.Getenv("REGIONHOP_REAL_SYSTEMD") != "1" {
		t.Skip("REGIONHOP_REAL_SYSTEMD not set")
	}
	unit := "psi-tunnel@citest.service"
	script := `echo '{"data":{"count":1},"noticeType":"Tunnels","timestamp":"2026-01-01T00:00:00.000Z"}'
echo '{"data":{"serverRegion":"US"},"noticeType":"ConnectedServerRegion","timestamp":"2026-01-01T00:00:00.001Z"}'
i=0; while [ $i -lt 300 ]; do echo '{"data":{"message":"noise"},"noticeType":"Info","timestamp":"2026-01-01T00:00:01.000Z"}'; i=$((i+1)); done
sleep 120`
	if out, err := exec.Command("systemd-run", "--unit="+unit, "sh", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("systemd-run: %v\n%s", err, out)
	}
	defer exec.Command("systemctl", "stop", unit).Run()
	time.Sleep(3 * time.Second)

	states := loadUnitStates([]string{"citest", "nonexistent"})
	st := states["citest"]
	if st.Active != "active" || st.InvocationID == "" {
		t.Fatalf("citest state = %+v (all: %+v)", st, states)
	}
	if ne, ok := states["nonexistent"]; !ok || ne.Active != "inactive" {
		t.Fatalf("nonexistent state = %+v ok=%v (all: %+v)", ne, ok, states)
	}

	out, _ := tunnelLogs("citest", 200)
	if _, _, found := scanNotices(out); found {
		t.Fatal("expected the connect notice to be outside the 200-line window")
	}
	state, region := tunnelRunInfo("citest", st.InvocationID)
	if state != "active" || region != "US" {
		t.Fatalf("tunnelRunInfo = (%q, %q), want (active, US)", state, region)
	}
	info := tunnelStatusInfo("citest", st)
	if info.State != "active" || info.Region != "US" {
		t.Fatalf("tunnelStatusInfo = %+v", info)
	}
}

// The transient service owns a real loopback listener and reports the
// same readiness notice as ConsoleClient. It never makes an external
// connection. Only a systemd test invocation sets the fixture environment.
func TestSystemdProxyFixtureProcess(t *testing.T) {
	portText := os.Getenv("REGIONHOP_SYSTEMD_FIXTURE_PORT")
	if portText == "" {
		t.Skip("not a transient listener fixture")
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fmt.Printf("{\"noticeType\":\"ListeningSocksProxyPort\",\"data\":{\"port\":%d}}\n", port)
	for {
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		go func() { defer c.Close(); io.Copy(io.Discard, c) }()
	}
}

// Real systemd test: use a temporary registry and actual listening services,
// not sleep processes or the installed panel's /opt registry. Verify the
// auto-restart scope and the current unit/accepted socket ownership path.
func TestRealSystemdAutoRestart(t *testing.T) {
	if os.Getenv("REGIONHOP_REAL_SYSTEMD") != "1" {
		t.Skip("REGIONHOP_REAL_SYSTEMD not set")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	m := (&app{}).locations()
	m.registry = filepath.Join(dir, "registry.json")
	m.configs = filepath.Join(dir, "configs")
	m.data = filepath.Join(dir, "data")
	m.refresh = func() error { return nil }
	if err := os.MkdirAll(m.configs, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(m.data, 0700); err != nil {
		t.Fatal(err)
	}
	a := &app{locationStore: &m}
	suffix := strconv.Itoa(os.Getpid())
	names := []string{"arrun1-" + suffix, "arrun2-" + suffix, "arstopped-" + suffix, "arremoved-" + suffix}
	var list []Tunnel
	for i, name := range names {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		l.Close()
		item := Tunnel{Name: name, Protocols: []string{"socks5"}, SocksPort: port, Access: accessLocal}
		if i != 3 {
			list = append(list, item)
		}
		body, err := renderTunnelConfig(m.data, item, psiphonCreds{})
		if err != nil {
			t.Fatal(err)
		}
		if err := installTunnelConfig(m.configs, m.data, item, body); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			continue
		}
		unit := unitName(name)
		if out, err := exec.Command("systemd-run", "--unit="+unit, "--setenv=REGIONHOP_SYSTEMD_FIXTURE_PORT="+strconv.Itoa(port), exe, "-test.run", "^TestSystemdProxyFixtureProcess$", "-test.timeout=0").CombinedOutput(); err != nil {
			t.Fatalf("start fixture unit: %v %s", err, out)
		}
		t.Cleanup(func() { exec.Command("systemctl", "stop", unit).Run() })
		if err := waitLocationListener(item); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveRegistry(m.registry, list); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]unitState {
		unitStatesMu.Lock()
		unitStatesAt = time.Time{}
		unitStatesMu.Unlock()
		return loadUnitStates(names)
	}
	before := read()
	e, err := a.diagnosticEndpoint(names[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	c, err := dialProxyEndpoint(ctx, e)
	cancel()
	if err != nil {
		t.Fatal("real service socket ownership failed", err)
	}
	c.Close()
	a.restartAllRunning(autoRestartSettings{Only: []string{names[0], names[2]}})
	after1 := read()
	if after1[names[0]].Active != "active" || after1[names[0]].InvocationID == before[names[0]].InvocationID {
		t.Fatal("selected service was not restarted")
	}
	if after1[names[1]].InvocationID != before[names[1]].InvocationID {
		t.Fatal("unselected service restarted")
	}
	if e.guard.valid() {
		t.Fatal("old diagnostic incarnation remained valid after restart")
	}
	a.restartAllRunning(autoRestartSettings{})
	after2 := read()
	for _, name := range names[:2] {
		if after2[name].Active != "active" || after2[name].InvocationID == after1[name].InvocationID {
			t.Fatal("all-locations restart failed", name)
		}
	}
	for _, after := range []map[string]unitState{after1, after2} {
		if after[names[3]].InvocationID != before[names[3]].InvocationID {
			t.Fatal("unregistered service restarted")
		}
		if after[names[2]].Active == "active" {
			t.Fatal("stopped service started")
		}
	}
}
