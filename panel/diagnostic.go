package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"psi-panel/quality"
	"strconv"
	"strings"
	"time"
)

var errUnownedProxy = errors.New("proxy socket is not owned by the current location service")
var errChangedProxy = errors.New("proxy service is stopped or changed")

func socketOwnersMatch(line string, pid int) bool {
	want := "pid=" + strconv.Itoa(pid) + ","
	return strings.Contains(line, want) && !strings.Contains(strings.ReplaceAll(line, want, ""), "pid=")
}

func listenerOwned(ctx context.Context, pid, port int) bool {
	return checkListenerOwner(ctx, pid, port) == nil
}

func checkListenerOwner(ctx context.Context, pid, port int) error {
	if pid <= 0 || port <= 0 {
		return errUnownedProxy
	}
	out, err := exec.CommandContext(ctx, "ss", "-H", "-ltnp", fmt.Sprintf("sport = :%d", port)).Output()
	// A failed transfer cancels sibling dials. An interrupted inspection
	// must stop this dial without marking the shared proxy as replaced.
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return errUnownedProxy
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if !socketOwnersMatch(line, pid) {
			return errUnownedProxy
		}
	}
	return nil
}

// The TCP connect itself carries no proxy credentials. Verify the exact
// accepted server socket (reverse local/remote tuple) belongs to MainPID,
// not merely that a listener exists. Once proven, an unrelated process
// rebinding the port cannot receive bytes on this established connection.
func acceptedSocketOwned(ctx context.Context, conn net.Conn, pid int) (bool, error) {
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return false, fmt.Errorf("invalid diagnostic socket")
	}
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return false, fmt.Errorf("invalid diagnostic peer")
	}
	wantLocal, wantRemote := remote.AddrPort(), local.AddrPort()
	match := func(raw string, want netip.AddrPort) bool {
		p, err := netip.ParseAddrPort(raw)
		return err == nil && p.Port() == want.Port() && p.Addr().Unmap().WithZone("") == want.Addr().Unmap().WithZone("")
	}
	out, err := exec.CommandContext(ctx, "ss", "-H", "-tnp", "state", "established",
		fmt.Sprintf("( sport = :%d and dport = :%d )", remote.Port, local.Port)).Output()
	if err != nil {
		return false, fmt.Errorf("cannot inspect diagnostic socket ownership: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		for i := 0; i+1 < len(fields); i++ {
			if !match(fields[i], wantLocal) || !match(fields[i+1], wantRemote) {
				continue
			}
			owners := strings.Join(fields[i+2:], " ")
			// All reported holders of the accepted socket must be the
			// intended PID; a missing owner is not positive evidence.
			return socketOwnersMatch(owners, pid), nil
		}
	}
	return false, nil
}

// Use the current service incarnation, then pin the actual accepted peer
// and re-read systemd. No process-name or reachable-port heuristic.
func dialOwnedService(ctx context.Context, unit string, expected serviceRuntime, address string, read func(string) (serviceRuntime, error)) (net.Conn, error) {
	current, err := read(unit)
	if err != nil || !current.live() || current != expected {
		return nil, errChangedProxy
	}
	_, rawPort, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		return nil, errUnownedProxy
	}
	if err := checkListenerOwner(ctx, expected.PID, port); err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	// accept() can be scheduled just after connect completes. Give it a
	// short bounded opportunity; never transmit a handshake to make it accept.
	deadline := time.Now().Add(time.Second)
	for {
		owned, e := acceptedSocketOwned(ctx, c, expected.PID)
		if e != nil {
			c.Close()
			return nil, e
		}
		if owned {
			after, e := read(unit)
			if e == nil && after == expected {
				return c, nil
			}
			break
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			c.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	c.Close()
	return nil, errUnownedProxy
}

type diagnosticSnapshot struct {
	spec       [32]byte
	runtime    serviceRuntime
	warp       bool
	tunnelOnly bool
	budget     quality.Budget
	leaseDir   string
}

type diagnosticGuard struct {
	app      *app
	name     string
	expected diagnosticSnapshot
	invalid  bool // protected by app.mu
}

// Read the registry and installed config under the same mutex as all
// managed lifecycle changes. Config bytes are hashed, never logged.
func (a *app) diagnosticSnapshotLocked(name string) (proxyEndpoint, diagnosticSnapshot, error) {
	var empty diagnosticSnapshot
	m := a.locations()
	list, err := loadRegistry(m.registry)
	if err != nil {
		return proxyEndpoint{}, empty, err
	}
	var t Tunnel
	for _, item := range list {
		if item.Name == name {
			t = item
			break
		}
	}
	if !validName(t.Name) {
		return proxyEndpoint{}, empty, fmt.Errorf("location not found")
	}
	e, err := t.endpoint()
	if err != nil {
		return e, empty, err
	}
	body, err := os.ReadFile(filepath.Join(m.configs, name+".json"))
	if err != nil {
		return e, empty, fmt.Errorf("cannot read installed location configuration")
	}
	// A registry/config mismatch must never turn the stored password
	// into a probe of some other protocol or endpoint.
	var cfg struct {
		EgressRegion, DataRootDirectory                                                  string
		RegionHopQualityBudget                                                           *quality.Budget
		SplitTunnelOwnRegion, EnableLightProxyFallback, EnableLightProxy, DisableTunnels bool
		SplitTunnelRegions                                                               []string
		LocalSocksProxyPort, LocalHttpProxyPort                                          int
		DisableLocalSocksProxy, DisableLocalHTTPProxy, RegionHopHTTPManaged              bool
		RegionHopSocksUsername, RegionHopSocksPassword                                   string
	}
	if json.Unmarshal(body, &cfg) != nil || cfg.EgressRegion != t.Region ||
		(cfg.RegionHopSocksUsername != e.Username || cfg.RegionHopSocksPassword != e.Password) ||
		(e.kind() == "socks" && (cfg.DisableLocalSocksProxy || cfg.LocalSocksProxyPort != t.SocksPort)) ||
		(e.kind() == "http" && (cfg.DisableLocalHTTPProxy || !cfg.RegionHopHTTPManaged || cfg.LocalHttpProxyPort != t.HTTPPort)) {
		return e, empty, fmt.Errorf("installed location configuration does not match the registry; inspect or save the location")
	}
	record, err := json.Marshal(t)
	if err != nil {
		return e, empty, err
	}
	digest := sha256.Sum256(bytes.Join([][]byte{record, body, []byte(e.Address)}, []byte{0}))
	state, err := m.runtime(name)
	if err != nil {
		return e, empty, err
	}
	if !state.live() {
		return e, empty, fmt.Errorf("location service is not running")
	}
	budget := quality.DefaultBudget()
	if cfg.RegionHopQualityBudget != nil {
		budget = *cfg.RegionHopQualityBudget
	}
	leaseDir := ""
	if filepath.Clean(cfg.DataRootDirectory) == filepath.Join(m.data, name) {
		leaseDir = filepath.Join(m.data, name)
	}
	return e, diagnosticSnapshot{warp: t.Engine == warpEngine, spec: digest, runtime: state, budget: budget, leaseDir: leaseDir, tunnelOnly: !cfg.SplitTunnelOwnRegion && len(cfg.SplitTunnelRegions) == 0 && !cfg.EnableLightProxyFallback && !cfg.EnableLightProxy && !cfg.DisableTunnels}, nil
}
func (a *app) diagnosticEndpoint(name string) (proxyEndpoint, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.diagnosticEndpointLocked(name)
}
func (a *app) diagnosticEndpointLocked(name string) (proxyEndpoint, error) {
	e, s, err := a.diagnosticSnapshotLocked(name)
	if err != nil {
		return proxyEndpoint{}, err
	}
	e.guard = &diagnosticGuard{app: a, name: name, expected: s}
	return e, nil
}

func (g *diagnosticGuard) currentLocked() bool {
	_, s, err := g.app.diagnosticSnapshotLocked(g.name)
	return !g.invalid && err == nil && s == g.expected
}
func (g *diagnosticGuard) valid() bool {
	g.app.mu.Lock()
	defer g.app.mu.Unlock()
	return g.currentLocked()
}
func (g *diagnosticGuard) dial(ctx context.Context, address string) (net.Conn, error) {
	g.app.mu.Lock()
	defer g.app.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !g.currentLocked() {
		g.invalid = true
		return nil, errChangedProxy
	}
	// Do not serialize unrelated locations behind ss or the accept wait.
	// No credentials are sent until the pinned socket and snapshot both pass.
	runtime := g.app.locations().runtime
	g.app.mu.Unlock()
	conn, err := dialOwnedService(ctx, unitName(g.name), g.expected.runtime, address, func(string) (serviceRuntime, error) { return runtime(g.name) })
	g.app.mu.Lock()
	if err == nil {
		if !g.currentLocked() {
			conn.Close()
			g.invalid = true
			return nil, errChangedProxy
		}
		if ctx.Err() != nil {
			conn.Close()
			return nil, ctx.Err()
		}
	}
	if errors.Is(err, errUnownedProxy) || errors.Is(err, errChangedProxy) {
		g.invalid = true
	}
	return conn, err
}

func (a *app) probeLocation(mode, name string) probeResult {
	return a.probeLocationContext(context.Background(), mode, name)
}
func (a *app) probeLocationContext(ctx context.Context, mode, name string) probeResult {
	if m, ok := quality.ParseMode(mode); ok {
		s := a.measureLocation(ctx, m, name)
		return probeResult{OK: s.OK, Error: s.Error, Speed: &s}
	}
	e, err := a.diagnosticEndpoint(name)
	if err != nil {
		return probeResult{Error: err.Error()}
	}
	return runProbe(mode, e)
}
