package main

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	SetupPending                     bool `json:",omitempty"`
	CountryUncertain                 bool
	State, IP, Region, Reason, Error string
	BootstrapWarning                 string
	Since, Checked, Recovered        int64
	PID                              int
}

// Queue admission and bootstrap are transient. Never carry this marker
// into a retry delay or a verified connection.
func (d WarpDetails) pending() WarpDetails {
	d.SetupPending = true
	return d
}

func (d WarpDetails) settingUp(pid int) bool {
	return pid > 0 && d.PID == pid && (d.SetupPending || d.State == "queued" || d.State == "starting")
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

func readWarpIdentity(name string) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() == 0 {
		return nil, errors.New("missing or insecure WARP identity")
	}
	b, err := os.ReadFile(name)
	if err != nil || len(b) == 0 {
		return nil, errors.New("cannot read WARP identity")
	}
	return b, nil
}

// Never publish a private candidate identity before the handoff, country
// and original-route checks have all passed. Refuse conflicting local edits.
func (p *warpProcess) commitIdentity(path string) error {
	current, err := readWarpIdentity(path)
	if err != nil {
		return err
	}
	if sha256.Sum256(current) != p.identityBase {
		return errors.New("WARP identity changed during handoff")
	}
	next, err := readWarpIdentity(filepath.Join(p.cleanup, "masque.toml"))
	if err != nil {
		return err
	}
	if bytes.Equal(current, next) {
		return nil
	}
	return writePrivateFile(path, next)
}

// A fallback already occupying the Psiphon data store can also carry
// the next handshake. Never stop it before a verified WARP replacement.
func (o warpOptions) startCandidate(ctx context.Context, old *warpProcess, repair bool) (*warpProcess, string, error) {
	if err := o.ensureIdentity(ctx, false); err != nil {
		return nil, "", err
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
	p, e := o.candidate(ctx, acquire, repair)
	if e != nil {
		if errors.Is(e, errBootstrap) {
			return nil, "", e
		}
		if errors.Is(e, context.DeadlineExceeded) {
			return nil, "", errors.New("WARP handoff timed out; check bootstrap and direct UDP connectivity")
		}
		return nil, "", e
	}
	return p, warning, nil
}

// A withdrawn route cannot veto recovery. For a live route, recheck the
// original reason after bootstrap and verify the new exit last. A nil result
// without an error means the handoff is no longer justified.
func (o warpOptions) prepare(ctx context.Context, old *warpProcess, probe *warpProbe, current warpState, repair bool) (*warpProcess, warpState, error) {
	// Keep offline identity repair available after repeated real loss.
	// It only touches the candidate copy, never the serving key.
	candidate, warning, err := o.startCandidate(ctx, old, repair && (old == nil || old.fallback || current.silent))
	if err != nil {
		return nil, warpState{}, err
	}
	accepted := false
	defer func() {
		if !accepted {
			candidate.stop()
		}
	}()
	if !current.partial && old != nil && !old.fallback && old.ownsListener() && !probe.stillNeedsReplacement(ctx, current) {
		return nil, warpState{}, nil
	}
	next := verifyHandoff(ctx, candidate.addr, o.location.Region)
	next.bootstrapWarning = warning
	if ctx.Err() != nil || !next.verified || !candidate.ownsListener() {
		return nil, warpState{}, errors.New("WARP verification failed after handoff")
	}
	if !promote(old, current, next, o.location.Region) {
		return nil, warpState{}, errors.New("replacement did not match requested country")
	}
	if old != nil && !old.fallback && old.ownsListener() && probe.resumed(current) {
		return nil, warpState{}, nil
	}
	if current.partial && old.ownsListener() {
		original, replacement := newWarpProbe(old.addr), newWarpProbe(candidate.addr)
		defer original.close()
		defer replacement.close()
		swap, err := compareWarpRoutes(ctx, original.client, replacement.client)
		if err != nil || !swap || probe.resumed(current) {
			return nil, warpState{}, err
		}
		if ctx.Err() != nil || !candidate.ownsListener() {
			return nil, warpState{}, errors.New("candidate unavailable after fresh comparison")
		}
	}
	if err := candidate.commitIdentity(o.identity); err != nil {
		return nil, warpState{}, err
	}
	accepted = true
	return candidate, next, nil
}

const (
	warpAttemptBudget  = 85 * time.Second
	warpFallbackBudget = 20 * time.Second
)

func warpPrimaryBudget(recheck bool) time.Duration {
	// Reserve a second for cleanup as well as the entire fallback and
	// original-route recheck windows within the same outer deadline.
	budget := warpAttemptBudget - warpFallbackBudget - time.Second
	if recheck {
		// A canceled bootstrap can stop both the candidate and its helper.
		budget -= warpConfirmBudget + 2*warpStopBudget
	}
	return budget
}

func (p *warpProcess) readyForFallback(ctx context.Context) bool {
	return ctx.Err() == nil && p.fallback && p.ownsListener()
}

func (o warpOptions) fallback(ctx context.Context) (*warpProcess, warpState, error) {
	ctx, cancel := context.WithTimeout(ctx, warpFallbackBudget)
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

// Geography backoff must never delay recovery of new connections, or
// vice versa. Fallback and country correction are mutually exclusive.
type warpRetries struct {
	correction, partial, outage time.Time
	failures                    int
}

func (r *warpRetries) failed(now time.Time, interval time.Duration, partial, fallback bool) {
	if partial {
		r.partial = now.Add(interval)
		return
	}
	if !fallback {
		r.failures++
		interval = correctionDelay(interval, r.failures)
	}
	r.correction = now.Add(interval)
}

func (r *warpRetries) delay(interval time.Duration, geo, now time.Time) time.Duration {
	return nextWarpDelay(interval, now, geo, r.correction, r.partial, r.outage)
}

func (r *warpRetries) due(now time.Time) (recheckCountry bool) {
	if !now.Before(r.outage) {
		r.outage = time.Time{}
	}
	if !now.Before(r.partial) {
		r.partial = time.Time{}
	}
	if !r.correction.IsZero() && !now.Before(r.correction) {
		r.correction = time.Time{}
		return r.failures > 0
	}
	return false
}

// A queue position belongs to an eligible attempt. One type of recovery
// can become unnecessary while the other is still in backoff.
func (r warpRetries) allow(ticket *groupTicket, now time.Time, needed bool, state warpState) bool {
	deadline := r.correction
	if state.silent {
		deadline = r.outage
	} else if state.partial {
		deadline = r.partial
	}
	if !needed || now.Before(deadline) {
		ticket.close()
		return false
	}
	return true
}

// Publish transient queue status without overwriting the live exit's
// own reason, error or last successful check.
func (d WarpDetails) groupWait(group string, offline bool, err error) WarpDetails {
	if err != nil {
		d.Error = err.Error()
		if offline {
			d.State = "failed"
		}
	} else {
		d = d.pending()
		d.Reason = "Waiting for " + group
		if offline {
			d.State = "queued"
		}
	}
	return d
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
	var nextGeo time.Time
	var retries warpRetries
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
	save := func(d WarpDetails) {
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
	save(d)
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
		ticket.close()
		closeProbe()
		f.switchWorker(nil)
		warpNotice("Tunnels", "count", 0)
		d.withdrawn(why)
		save(d)
		retire(p, drain)
		p = nil
		retries = warpRetries{}
		health = warpHealth{confirmations: cfg.Confirmations}
	}
	var woke bool
	for ctx.Err() == nil {
		if p != nil && health.misses == 0 {
			delay = retries.delay(delay, nextGeo, time.Now())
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
			now := time.Now()
			if health.misses == 0 && retries.due(now) {
				nextGeo = now
			}
			geo := health.misses == 0 && !now.Before(nextGeo)
			if !p.ownsListener() {
				withdraw("listener lost", false)
				delay = 0
				continue
			}
			state = probe.check(ctx, p.done, geo, health.misses > 0)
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
			if state.up || state.forwarding {
				retries.outage = time.Time{}
				backoff = 0
				if !p.fallback {
					repair = false
				}
			}
			if state.up {
				if d.State == "reconnecting" {
					d.Recovered = time.Now().Unix()
					d.Error, d.Reason = "", ""
				}
				if probe.badCycles == 0 {
					retries.partial = time.Time{}
				}
				d.Checked = time.Now().Unix()
				if geo {
					nextGeo = time.Now().Add(geoInterval)
					if state.uncertain && !state.verified && !d.CountryUncertain {
						// HTTPS can recover between a missed trace and a successful HEAD.
						// Give the first such miss an early retry, then use normal cadence.
						nextGeo = time.Now().Add(min(interval, geoInterval))
					}
					p.resetDNS(state)
					d.CountryUncertain = state.uncertain
					if !p.fallback && state.country != "" && state.country == f.location.Region {
						retries.failures = 0
						retries.correction = time.Time{}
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
			} else if !state.up {
				if !needs {
					if geo {
						nextGeo = time.Now().Add(interval)
					}
					delay = warpConfirmDelay
					continue
				}
				if state.silent {
					// Probe silence is not proof of engine death. Keep the front pinned
					// until a verified candidate can replace it in one critical section.
					health.misses = 0
					probe.nextFresh = time.Time{}
					d.State, d.Reason = "reconnecting", "reachability unconfirmed"
					log.Print("WARP: silent probes, retaining admission during recovery")
				} else {
					withdraw("connectivity lost", true)
				}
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
			}
			// Never publish an intermediate, non-pending status while the
			// previous queue ticket is still held. Settle eligibility first.
			if p != nil && !retries.allow(&ticket, time.Now(), needs, state) {
				if !state.forwarding || cfg.Group != "" {
					save(d)
				}
				continue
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
				ready, err = ticket.try(cfg.Group, p == nil || state.silent, policy)
			}
			if !ready {
				delay = time.Second
				if err != nil {
					ticket.close()
					delay = 5 * time.Second
				}
				save(d.groupWait(cfg.Group, p == nil, err))
				continue
			}
			if p == nil {
				d.State = "starting"
				d.Error = ""
			}
		}
		save(d.pending())
		attempt, cancel := context.WithTimeout(ctx, warpAttemptBudget)
		primary := attempt
		finish := func() {}
		offline := p == nil || p.fallback || state.silent
		if offline {
			primary, finish = context.WithTimeout(attempt, warpPrimaryBudget(state.silent && cfg.Fallback))
		}
		candidate, next, e := o.prepare(primary, p, probe, state, repair)
		finish()
		ticket.close()
		repair = e != nil && offline && !errors.Is(e, errBootstrap)

		if ctx.Err() != nil {
			cancel()
			if candidate != nil {
				candidate.stop()
			}
			return nil
		}
		if e == nil && candidate == nil {
			cancel()
			save(d)
			probe.badCycles, probe.setupFailed = 0, false
			if state.up {
				health.drift = 0
				nextGeo = time.Time{}
			}
			delay = 0
			continue
		}
		if e != nil {
			if !state.partial {
				d.Error = e.Error()
			}
			log.Print("WARP: ", e)
			if cfg.Fallback && (p == nil || (state.silent && !probe.resumed(state))) {
				candidate, next, e = o.fallback(attempt)
				if e == nil && state.silent && p.ownsListener() && !probe.stillNeedsReplacement(attempt, state) {
					candidate.stop()
					cancel()
					d.Error = ""
					save(d)
					delay = 0
					continue
				}
				if e == nil && !candidate.readyForFallback(attempt) {
					candidate.stop()
					candidate = nil
					e = errors.New("fallback lost its listener or exceeded the handoff deadline")
				}
				if e != nil {
					d.Error += "; " + e.Error()
				}
			}
		}
		cancel()
		if candidate == nil {
			if p == nil || state.silent {
				if p == nil {
					d.State = "failed"
					warpNotice("Tunnels", "count", 0)
				}
				if backoff == 0 {
					backoff = 2 * time.Second
				} else if backoff < time.Minute {
					backoff = min(backoff*2, time.Minute)
				}
				delay = min(backoff, retryInterval)
				if cfg.Method != "" {
					delay = backoff
				}
				if state.silent {
					retries.outage = time.Now().Add(delay)
					delay = min(delay, interval)
				}
			} else {
				retries.failed(time.Now(), retryInterval, state.partial, p.fallback)
			}
			save(d)
			continue
		}
		closeProbe()
		probe = newWarpProbe(candidate.addr)
		probe.worker = candidate
		retries = warpRetries{}
		if !candidate.fallback {
			probe.target = f.location.Region
		}
		candidate.resetDNS(next)
		old := f.switchWorker(candidate)
		if state.partial {
			log.Printf("WARP partial recovery: switched new sessions degraded=%t", state.degraded)
		}
		p = candidate
		now := time.Now()
		d.activated(next, now)
		if candidate.fallback {
			d.State = "fallback"
			retries.correction = now.Add(retryInterval)
		}
		if next.country != "" {
			warpNotice("ConnectedServerRegion", "serverRegion", next.country)
		}
		warpNotice("Tunnels", "count", 1)
		save(d)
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

func nextWarpDelay(health time.Duration, now time.Time, deadlines ...time.Time) time.Duration {
	for _, deadline := range deadlines {
		if !deadline.IsZero() {
			health = min(health, max(time.Duration(0), deadline.Sub(now)))
		}
	}
	return health
}
