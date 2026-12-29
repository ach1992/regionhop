package main

import (
	"context"
	"fmt"
	"log"
	"time"
)

// Quality gates for auto restart: after restarting a location, check that it
// came back good, and if not restart it again -- up to a limit, because a
// gate that can never be met (every exit is slow, Gemini blocks the whole
// region) must not turn into an endless restart loop.

const (
	defaultMaxTries  = 5
	maxMaxTries      = 20
	minGateLatencyMs = 20
	maxGateLatencyMs = 10000
	reconnectTimeout = 120 * time.Second
)

// Tries is how many restarts a location gets before the schedule gives up on it.
func (s autoRestartSettings) Tries() int {
	if s.MaxTries > 0 {
		return s.MaxTries
	}
	return defaultMaxTries
}

func (s autoRestartSettings) hasGates() bool {
	return s.MaxLatencyMs > 0 || s.NewIP || s.Gemini
}

func validateGates(s autoRestartSettings) error {
	if s.MaxLatencyMs != 0 && (s.MaxLatencyMs < minGateLatencyMs || s.MaxLatencyMs > maxGateLatencyMs) {
		return fmt.Errorf("the maximum real delay must be between %d and %d ms", minGateLatencyMs, maxGateLatencyMs)
	}
	if s.MaxTries < 0 || s.MaxTries > maxMaxTries {
		return fmt.Errorf("tries per location must be between 1 and %d", maxMaxTries)
	}
	return nil
}

// gateDeps is everything restartUntilGood needs from the outside world, so
// the retry logic can be tested without a tunnel.
type gateDeps struct {
	fixedRegion  func() bool
	pendingSetup func() bool
	restart      func() bool        // false: the location was stopped or removed
	connected    func() bool        // waits until the location carries traffic again
	latency      func() probeResult // real-delay probe, best of two
	exitIP       func() string
	gemini       func() geminiResult
	valid        func() bool
}

// restartUntilGood restarts one location and, when gates are configured,
// keeps restarting it until it passes them or the tries run out. It returns
// how many restarts were done and why it stopped (empty = all good).
func restartUntilGood(s autoRestartSettings, d gateDeps) (restarts int, verdict string) {
	before := ""
	if s.NewIP {
		before = d.exitIP() // the address to differ from: read before the first restart
	}
	for try := 1; try <= s.Tries(); try++ {
		if !d.restart() {
			return restarts, "stopped, removed or changed meanwhile"
		}
		restarts++
		if !s.hasGates() {
			return restarts, ""
		}
		if !d.connected() {
			if d.pendingSetup != nil && d.pendingSetup() {
				return restarts, "WARP setup still pending, keeping its queue position"
			}
			verdict = "did not reconnect in time"
			continue
		}
		ok, why, final := checkGates(s, before, d)
		if d.valid != nil && !d.valid() {
			return restarts, "location changed during diagnostics"
		}
		if ok {
			return restarts, ""
		}
		if final {
			// No new IP can fix this, so don't burn the remaining tries.
			return restarts, "stopped: " + why
		}
		verdict = why
	}
	return restarts, fmt.Sprintf("gave up after %d tries: %s", s.Tries(), verdict)
}

// checkGates runs the ticked checks, cheapest first.
// final is true when restarting again cannot help (the region itself is refused).
func checkGates(s autoRestartSettings, before string, d gateDeps) (ok bool, why string, final bool) {
	ip := ""
	if s.MaxLatencyMs > 0 {
		r := d.latency()
		if !r.OK {
			return false, "the real-delay test failed: " + r.Error, false
		}
		if r.LatencyMs > s.MaxLatencyMs {
			return false, fmt.Sprintf("real delay %d ms is over %d ms", r.LatencyMs, s.MaxLatencyMs), false
		}
		ip = r.IP
	}
	// Without a known "before" address there is nothing to compare with, and
	// if the lookup service is down now, restarting again would not help --
	// in both cases the check is skipped rather than looping on it.
	if s.NewIP && before != "" {
		if ip == "" {
			ip = d.exitIP()
		}
		if ip != "" && ip == before {
			return false, "the exit IP did not change (" + ip + ")", false
		}
	}
	if s.Gemini {
		if g := d.gemini(); !g.OK {
			if !g.Reached && g.Kind == "" {
				return false, "Gemini diagnostic failed: " + g.Reason, false
			}
			if g.Kind == "geo" && d.fixedRegion != nil && d.fixedRegion() {
				return false, "this region does not offer Gemini (" + g.Reason + "): choose another region, restarting won't help", true
			}
			return false, "Gemini is blocked: " + g.Reason, false
		}
	}
	return true, "", false
}

func (a *app) realGateDeps(name string, endpoint proxyEndpoint, s autoRestartSettings) gateDeps {
	return gateDeps{
		pendingSetup: func() bool {
			g := endpoint.guard
			if g == nil || !g.expected.warp || !g.valid() {
				return false
			}
			d := warpDetails(name)
			return d.PID == g.expected.runtime.PID && (d.State == "queued" || d.State == "starting")
		},
		fixedRegion: func() bool {
			a.mu.Lock()
			registry := a.locations().registry
			a.mu.Unlock()
			t, ok := locationInfoAt(registry, name)
			if !ok || t.Region == "" {
				return false
			}
			// WARP prioritizes service availability and may have a different exit.
			if t.Engine == warpEngine {
				d := warpDetails(name)
				return endpoint.guard != nil && d.PID == endpoint.guard.expected.runtime.PID && d.Region == t.Region
			}
			return true
		},
		restart: func() bool {
			next, ok := a.restartIfRunning(name, endpoint)
			if ok {
				endpoint = next
			}
			return ok
		},
		valid:     func() bool { return endpoint.guard != nil && endpoint.guard.valid() },
		connected: func() bool { return waitSocksUp(endpoint, reconnectTimeout) },
		latency:   func() probeResult { return bestRealDelay(endpoint, s.MaxLatencyMs) },
		exitIP:    func() string { return fetchExitIP(endpoint) },
		gemini:    func() geminiResult { return checkGemini(endpoint) },
	}
}

// waitSocksUp polls until a connection through the location's proxy works.
func waitSocksUp(endpoint proxyEndpoint, max time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), max)
	defer cancel()
	for ctx.Err() == nil {
		for _, host := range []string{probeTargetHost, alternateProbeHost} {
			if ctx.Err() != nil || (endpoint.guard != nil && !endpoint.guard.valid()) {
				return false
			}
			if probeTCPTo(ctx, endpoint, host).OK {
				return ctx.Err() == nil
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(3 * time.Second):
		}
	}
	return false
}

// bestRealDelay measures the real delay (with the exit IP), and measures once
// more if the first sample failed or was over the limit, keeping the better
// one: a single slow sample right after a reconnect shouldn't cost a restart.
func bestRealDelay(endpoint proxyEndpoint, maxMs int) probeResult {
	r := runProbe("real", endpoint)
	if r.OK && r.LatencyMs <= maxMs {
		return r
	}
	if r2 := runProbe("real", endpoint); r2.OK && (!r.OK || r2.LatencyMs < r.LatencyMs) {
		return r2
	}
	return r
}

func logGateOutcome(name string, restarts int, verdict string) {
	switch {
	case restarts == 0:
	case verdict != "":
		log.Printf("auto-restart: %s: %d restart(s), %s", name, restarts, verdict)
	case restarts > 1:
		log.Printf("auto-restart: %s: good after %d restarts", name, restarts)
	}
}
