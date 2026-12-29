package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"sync"
	"syscall"
	"time"
)

type WarpDetails struct {
	CountryUncertain                 bool
	State, IP, Region, Reason, Error string
	BootstrapWarning                 string
	Since, Checked, Recovered        int64
	PID                              int
}

// A live worker can recover its target country without a replacement.
// Do not carry failed correction attempts into a healthy status.
func (d *WarpDetails) connected() {
	if d.State == "correcting" {
		d.Reason = ""
		d.Error = ""
	}
	d.State = "connected"
}

func (d *WarpDetails) activated(next warpState, now time.Time) {
	if d.Reason != "" || d.Error != "" {
		d.Recovered = now.Unix()
		if d.Reason == "" {
			d.Reason = "connection retry"
		}
	}
	d.CountryUncertain = next.uncertain
	d.BootstrapWarning = next.bootstrapWarning
	d.Region = next.country
	d.IP = next.ip
	d.Since = now.Unix()
	d.Checked = d.Since
	d.connected()
}

func (d *WarpDetails) withdrawn(why string) {
	d.State = "reconnecting"
	d.Reason = why
	d.Since = 0
	d.Region = ""
	d.IP = ""
	d.CountryUncertain = false
	d.BootstrapWarning = ""
}

func warpDetails(name string) WarpDetails {
	var d WarpDetails
	if !validName(name) {
		return d
	}
	b, err := os.ReadFile(filepath.Join(dataDir, name, "warp-status.json"))
	if err != nil || json.Unmarshal(b, &d) != nil {
		return WarpDetails{}
	}
	return d
}

func runLocation(path, core string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg struct{ RegionHopEngine, DataRootDirectory string }
	if json.Unmarshal(b, &cfg) != nil || !filepath.IsAbs(core) {
		return errors.New("invalid location service configuration")
	}
	// Older generated files could contain arbitrary deployment extensions.
	// Only a registered selection may opt an installed location into WARP.
	if filepath.Dir(path) == configsDir {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		registered, ok := locationInfo(name)
		if !ok {
			return errors.New("missing registered location")
		}
		if registered.Engine == "" {
			cfg.RegionHopEngine = ""
		} else if registered.Engine != cfg.RegionHopEngine {
			return errors.New("location engine configuration mismatch")
		}
	}
	switch cfg.RegionHopEngine {
	case "", "psiphon":
		exe := filepath.Join(core, "ConsoleClient")
		return syscall.Exec(exe, []string{exe, "-config", path}, os.Environ())
	case warpEngine:
		return runWarp(path, filepath.Join(cfg.DataRootDirectory, "warp.toml"), core)
	default:
		return errors.New("unknown location engine")
	}
}

// Registration is separate from the temporary provider. Never copy secret
// diagnostic output into the journal or replace an identity on a timeout.
func (o warpOptions) ensureIdentity(ctx context.Context, repair bool) error {
	exe := filepath.Join(o.core, "aether")
	if info, e := os.Stat(exe); e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("Aether unavailable; repair the RegionHop installation")
	}
	info, e := os.Lstat(o.identity)
	if e == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() == 0 {
			return errors.New("insecure or empty WARP identity")
		}
		if !repair {
			return nil
		}
	}
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	dir, e := os.MkdirTemp("", ".enroll-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "identity.toml")
	var existing []byte
	if info != nil {
		existing, e = os.ReadFile(o.identity)
		if e != nil {
			return e
		}
		if e = os.WriteFile(tmp, existing, 0600); e != nil {
			return e
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--register", "masque", "--masque-config", tmp)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "AETHER_REPROVISION=0"}
	// v2.5.0 loads the supplied identity first and will reprovision only
	// on an explicit provider refusal. An ordinary network error never
	// clears the original file. Child logs may include device identifiers.
	if info != nil {
		cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "AETHER_REPROVISION=1"}
	}
	if cmd.Run() != nil {
		return errors.New("WARP identity registration failed; check API connectivity")
	}
	b, e := os.ReadFile(tmp)
	if e != nil || len(b) == 0 {
		return errors.New("WARP registration returned no identity")
	}
	if bytes.Equal(existing, b) {
		return nil
	}
	return writePrivateFile(o.identity, b)
}

// A fallback already occupying the Psiphon data store can also carry
// the next handshake. Never stop it before a verified WARP replacement.
func (o warpOptions) start(ctx context.Context, old *warpProcess, repair bool) (*warpProcess, warpState, error) {
	if err := o.ensureIdentity(ctx, repair); err != nil {
		return nil, warpState{}, err
	}
	var warning string
	acquire := func(ctx context.Context) (string, func(), error) {
		if o.location.warpSettings().Method != "" {
			helper, observed, err := o.customHelper(ctx, observe)
			if err != nil {
				return "", nil, fmt.Errorf("%w: %w", errBootstrap, err)
			}
			warning = observed
			return "socks5://" + helper.addr, helper.stop, nil
		}
		if old != nil && old.fallback && old.ownsListener() {
			return "socks5://" + old.addr, func() {}, nil
		}
		p, e := o.helper(ctx)
		if e != nil {
			return "", nil, fmt.Errorf("Psiphon bootstrap: %w", e)
		}
		return "socks5://" + p.addr, p.stop, nil
	}
	p, e := o.candidate(ctx, acquire)
	if e != nil {
		if errors.Is(e, errBootstrap) {
			return nil, warpState{}, e
		}
		if errors.Is(e, context.DeadlineExceeded) {
			return nil, warpState{}, errors.New("WARP handoff timed out; check bootstrap and direct UDP connectivity")
		}
		return nil, warpState{}, e
	}
	s := verifyHandoff(ctx, p.addr, o.location.Region)
	if !s.verified || !p.ownsListener() {
		p.stop()
		return nil, s, errors.New("WARP verification failed after handoff")
	}
	s.bootstrapWarning = warning
	return p, s, nil
}

func (o warpOptions) fallback(ctx context.Context) (*warpProcess, warpState, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	p, e := o.helper(ctx)
	if e != nil {
		return nil, warpState{}, e
	}
	for ctx.Err() == nil {
		s := observe(ctx, p.addr, true)
		if s.off && p.ownsListener() && (o.location.Region == "" || s.country == o.location.Region) {
			p.fallback = true
			s.off = false
			s.up = true
			return p, s, nil
		}
		select {
		case <-p.done:
			return nil, s, errors.New("Psiphon fallback stopped")
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	p.stop()
	return nil, warpState{}, errors.New("Psiphon fallback could not verify exit")
}

func (p *warpProcess) waitSessions(ctx context.Context) {
	if p.drained == nil {
		return
	}
	select {
	case <-p.drained:
	case <-p.done:
	case <-ctx.Done():
	}
}

func (f *warpFront) manage(ctx context.Context, o warpOptions) error {
	defer func() {
		if p := f.switchWorker(nil); p != nil {
			p.stop()
		}
	}()
	cfg := f.location.warpSettings()
	interval := time.Duration(cfg.HealthSeconds) * time.Second
	geoInterval := time.Duration(cfg.RegionSeconds) * time.Second
	retryInterval := time.Duration(cfg.RetrySeconds) * time.Second
	health := warpHealth{confirmations: cfg.Confirmations}
	var nextGeo, retry time.Time
	var correctionFailures int
	var delay, backoff time.Duration
	var probe *warpProbe
	closeProbe := func() {
		if probe != nil {
			probe.close()
			probe = nil
		}
	}
	defer closeProbe()
	var ticket groupTicket
	defer ticket.close()
	var repair bool
	d := WarpDetails{State: "starting", PID: os.Getpid()}
	statusPath := filepath.Join(o.dir, "warp-status.json")
	save := func() {
		b, _ := json.Marshal(d)
		// Ephemeral telemetry, no durability barrier on every health check.
		tmp, e := os.CreateTemp(o.dir, ".status-*")
		if e == nil {
			_, e = tmp.Write(b)
			ce := tmp.Close()
			if e == nil && ce == nil {
				e = os.Rename(tmp.Name(), statusPath)
			} else if e == nil {
				e = ce
			}
			os.Remove(tmp.Name())
		}
		if e != nil {
			log.Print("cannot update WARP status")
		}
	}
	save()
	var retiring sync.WaitGroup
	defer retiring.Wait()
	retire := func(p *warpProcess, drain bool) {
		if p.fallback {
			// Shared Psiphon data must be released before another bootstrap.
			p.stop()
			return
		}
		retiring.Add(1)
		go func() {
			defer retiring.Done()
			if drain {
				p.waitSessions(ctx)
			}
			p.stop()
		}()
	}
	var p *warpProcess
	withdraw := func(why string, drain bool) {
		closeProbe()
		f.switchWorker(nil)
		warpNotice("Tunnels", "count", 0)
		d.withdrawn(why)
		save()
		retire(p, drain)
		p = nil
		retry = time.Time{}
		health = warpHealth{confirmations: cfg.Confirmations}
	}
	var woke bool
	for ctx.Err() == nil {
		if p != nil {
			delay = nextWarpDelay(delay, nextGeo, retry, time.Now())
		}
		var done <-chan struct{}
		if p != nil {
			done = p.done
		}
		// A client-side local negotiation timeout is a wakeup, not proof
		// that an overloaded engine died. Never bypass normal confirmation.
		var wake <-chan *warpProcess
		if p != nil && health.misses == 0 && !woke {
			wake = f.stalled
		}
		select {
		case <-ctx.Done():
			return nil
		case failed := <-wake:
			if failed != p {
				delay = 0
				continue
			}
			woke = true
			probe.nextFresh = time.Time{}
		case <-done:
			withdraw("engine exited", false)
			delay = 0
			continue
		case <-time.After(delay):
			if health.misses == 0 {
				woke = false
			}
		}
		delay = interval
		var state warpState
		if p != nil {
			geo := !time.Now().Before(nextGeo)
			if !p.ownsListener() {
				withdraw("listener lost", false)
				delay = 0
				continue
			}
			state = probe.check(ctx, p.done, geo && health.misses == 0, health.misses > 0)
			if ctx.Err() != nil {
				return nil
			}
			if !p.ownsListener() {
				withdraw("engine exited during health check", false)
				delay = 0
				continue
			}
			if p.fallback && state.off {
				state.up = true
				state.off = false
			}
			if state.off {
				withdraw("WARP inactive", false)
				delay = 0
				continue
			}
			if state.up {
				d.Checked = time.Now().Unix()
				if geo && health.misses == 0 {
					nextGeo = time.Now().Add(geoInterval)
					p.resetDNS(state)
					d.CountryUncertain = state.uncertain
					if state.country != "" && state.country == f.location.Region {
						correctionFailures = 0
					}
					d.Region = state.country
					d.IP = state.ip
					if state.country != "" {
						warpNotice("ConnectedServerRegion", "serverRegion", state.country)
					}
					warpNotice("Tunnels", "count", 1)
				}
			}
			needs := health.update(state, f.location.Region, geo)
			if state.forwarding {
				// Leave last verified time, identity and routing unchanged.
				probe.nextFresh = time.Time{}
				if !needs || time.Now().Before(retry) {
					ticket.close()
					if !retry.After(time.Now()) {
						retry = time.Time{}
					}
					continue
				}
			} else if !state.up {
				if !needs {
					if geo {
						nextGeo = time.Now().Add(interval)
					}
					delay = warpConfirmDelay
					continue
				}
				withdraw("connectivity lost", true)
			} else {
				if p.fallback {
					d.State = "fallback"
					needs = true
				} else if needs {
					d.State = "correcting"
					d.Reason = "country mismatch"
				} else {
					d.connected()
				}
				save()
				if !needs {
					ticket.close()
					if correctionFailures == 0 || !time.Now().Before(retry) {
						retry = time.Time{}
					}
					continue
				}
				if time.Now().Before(retry) {
					continue
				}
			}
		}
		if cfg.Group != "" && o.location.usesBootstrap() {
			groups, err := loadGroups()
			policy, ok := groups[cfg.Group]
			ready := false
			if err == nil && !ok {
				err = errors.New("connection group unavailable")
			}
			if err == nil {
				ready, err = ticket.try(cfg.Group, p == nil, policy)
			}
			if !ready {
				retry = time.Time{}
				if err != nil {
					ticket.close()
					d.Error = err.Error()
					if p == nil {
						d.State = "failed"
					}
					delay = 5 * time.Second
				} else {
					if p == nil {
						d.State = "queued"
					}
					d.Reason = "Waiting for " + cfg.Group
					delay = time.Second
				}
				save()
				continue
			}
			d.Error = ""
			d.Reason = ""
			if p == nil {
				d.State = "starting"
				save()
			}
		}
		attempt, cancel := context.WithTimeout(ctx, 85*time.Second)
		primary, finish := context.WithTimeout(attempt, 64*time.Second)
		candidate, next, e := o.start(primary, p, repair && !state.partial)
		finish()
		ticket.close()
		repair = e != nil && !state.partial && !errors.Is(e, errBootstrap)

		if ctx.Err() != nil {
			cancel()
			if candidate != nil {
				candidate.stop()
			}
			return nil
		}
		if e == nil && !promote(p, state, next, f.location.Region) {
			candidate.stop()
			candidate = nil
			e = errors.New("replacement did not match requested country")
		}
		if candidate != nil && state.partial {
			// Keep admitting connections during setup. Never hand off to a
			// stale candidate or switch after the original route recovered.
			if (p.ownsListener() && probe.recovered(attempt)) || attempt.Err() != nil || !candidate.ownsListener() {
				candidate.stop()
				cancel()
				probe.setupFailed = false
				delay = 0
				continue
			}
		}
		if e != nil {
			if !state.partial {
				d.Error = e.Error()
			}
			log.Print("WARP: ", e)
			if p == nil && cfg.Fallback {
				candidate, next, e = o.fallback(attempt)
				if e != nil {
					d.Error += "; " + e.Error()
				}
			}
		}
		cancel()
		if candidate == nil {
			if p == nil {
				d.State = "failed"
				warpNotice("Tunnels", "count", 0)
				if backoff == 0 {
					backoff = 2 * time.Second
				} else if backoff < time.Minute {
					backoff = min(backoff*2, time.Minute)
				}
				delay = min(backoff, retryInterval)
				if cfg.Method != "" {
					delay = backoff
				}
			} else {
				wait := retryInterval
				if !p.fallback {
					correctionFailures++
					wait = correctionDelay(retryInterval, correctionFailures)
				}
				retry = time.Now().Add(wait)
			}
			save()
			continue
		}
		closeProbe()
		probe = newWarpProbe(candidate.addr)
		probe.worker = candidate
		correctionFailures = 0
		if !candidate.fallback {
			probe.target = f.location.Region
		}
		candidate.resetDNS(next)
		old := f.switchWorker(candidate)
		p = candidate
		now := time.Now()
		d.activated(next, now)
		retry = time.Time{}
		if candidate.fallback {
			d.State = "fallback"
			retry = now.Add(retryInterval)
		}
		if next.country != "" {
			warpNotice("ConnectedServerRegion", "serverRegion", next.country)
		}
		warpNotice("Tunnels", "count", 1)
		save()
		if old != nil {
			retire(old, true)
		}
		nextGeo = now.Add(geoInterval)
		health = warpHealth{confirmations: cfg.Confirmations}
		backoff = 0
	}
	return nil
}

// Activation is transactional. A bound listener alone cannot prove that
// a newly selected engine is serving traffic.
var errQueued = errors.New("connection group busy; previous settings restored, retry after the group interval")

func waitEngineExit(t Tunnel) error {
	started := time.Now()
	deadline := time.Now().Add(95 * time.Second)
	if t.Engine != warpEngine {
		deadline = time.Now().Add(45 * time.Second)
	}
	for time.Now().Before(deadline) {
		s, e := readServiceRuntime(unitName(t.Name))
		if e != nil {
			return e
		}
		if !s.live() {
			return errors.New("location stopped during engine change")
		}
		ready := false
		if t.Engine == warpEngine {
			d := warpDetails(t.Name)
			if d.PID == s.PID {
				switch d.State {
				case "queued":
					if t.warpSettings().Group != "" && time.Since(started) > 2*time.Second {
						return errQueued
					}
				case "failed":
					return fmt.Errorf("WARP activation: %s", d.Error)
				case "connected", "correcting":
					ready = true
				case "fallback":
					ready = t.warpSettings().Fallback
				}
			}
		} else {
			state, ok := currentRunTunnelsState(s.Invocation)
			ready = ok && state == "active"
		}
		if ready {
			after, e := readServiceRuntime(unitName(t.Name))
			if e == nil && after == s {
				return nil
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("timed out confirming connectivity after engine change")
}

func nextWarpDelay(health time.Duration, geo, retry, now time.Time) time.Duration {
	for _, deadline := range []time.Time{geo, retry} {
		if !deadline.IsZero() {
			health = min(health, max(time.Duration(0), deadline.Sub(now)))
		}
	}
	return health
}
