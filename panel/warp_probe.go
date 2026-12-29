package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	warpProgressBytes = 64 << 10
	warpLoadGrace     = 10 * time.Second
	warpConfirmBudget = 4 * time.Second
	warpConfirmDelay  = 250 * time.Millisecond
)

// One reusable transport per worker generation. Never carry a pooled connection
// across a handoff, even if a local port is reused.
type warpProbe struct {
	worker       *warpProcess
	last         warpSample
	setupFailed  bool
	target       string
	client       *http.Client
	baseline     time.Duration
	nextFresh    time.Time
	pending      <-chan bool
	stopPending  context.CancelFunc
	pendingSince time.Time
}

// Per-generation snapshots. Uploads can fill local buffers on a dead route.
// Only return traffic can contradict a failed probe. Do not let one old
// download hide persistent failures of actual new client connections.
type warpSample struct{ received, opened, failed, sent uint64 }

func (p *warpProbe) sample() warpSample {
	w := p.worker
	if w == nil {
		return warpSample{}
	}
	return warpSample{w.received.Load(), w.opened.Load(), w.failed.Load(), w.sent.Load()}
}

func (p *warpProbe) traffic() (forwarding, partial bool) {
	now := p.sample()
	previous := p.last
	p.last = now
	failed := now.failed != previous.failed && now.opened == previous.opened
	repeated := failed && p.setupFailed
	p.setupFailed = failed
	// Aggregate by generation only. No destinations, client identities or payload.
	log.Printf("WARP missed cycle: sent_bytes=%d received_bytes=%d", now.sent-previous.sent, now.received-previous.received)
	forwarding = now.received != previous.received
	return forwarding, forwarding && repeated
}

func newWarpProbe(addr string) *warpProbe {
	proxy := &url.URL{Scheme: "socks5", Host: addr}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), MaxIdleConns: 2, IdleConnTimeout: 30 * time.Second}
	return &warpProbe{client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (p *warpProbe) budget() time.Duration {
	return min(4*time.Second, max(2*time.Second, 3*p.baseline))
}
func (p *warpProbe) check(parent context.Context, done <-chan struct{}, geo, confirm bool) warpState {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	if !confirm {
		// Only count downstream progress during the current probe. Carry
		// setup failures between polls once, unless a setup also succeeded.
		now := p.sample()
		if now.opened != p.last.opened {
			p.setupFailed = false
			p.last = now
		} else {
			p.last.received, p.last.sent = now.received, now.sent
		}
	}
	// Periodically exercise new connections even when a pooled socket works.
	if !confirm && !time.Now().Before(p.nextFresh) {
		p.client.CloseIdleConnections()
		p.nextFresh = time.Now().Add(30 * time.Second)
	}
	var s warpState
	if geo && !confirm {
		s = checkCountry(ctx, p.client, p.target, exitState(ctx, p.client))
		if s.off || s.verified {
			p.setupFailed = false
			p.last = p.sample()
			return s
		}
	}
	start := time.Now()
	budget := p.budget()
	var ok bool
	if confirm {
		budget = warpConfirmBudget
		ok = p.confirm(ctx, budget)
	} else {
		ok = p.first(parent, done, budget)
	}
	elapsed := time.Since(start)
	if !ok && ctx.Err() == nil {
		log.Printf("WARP reachability miss: confirm=%t elapsed=%s initial_budget=%s", confirm, elapsed.Round(time.Millisecond), budget)
	}
	if ok && ctx.Err() == nil {
		// Let slow samples raise the budget immediately; decay gradually.
		p.baseline = max(elapsed, p.baseline*7/8)
	}
	s.up = ok && ctx.Err() == nil
	if s.up {
		p.setupFailed = false
		p.last = p.sample()
	} else if confirm && ctx.Err() == nil && p.worker != nil && !p.worker.fallback {
		s.forwarding, s.partial = p.traffic()
		s.silent = !s.forwarding
		if s.partial {
			log.Print("WARP: repeated new connection failures despite downstream activity, checking replacement")
		} else if s.forwarding {
			log.Print("WARP: HTTPS unconfirmed, downstream activity observed, retaining current worker")
		}
	}
	return s
}

// Stagger independent destinations under one deadline. A healthy primary
// normally costs one HEAD. A slow or unavailable one cannot starve the other.
func probeReachability(parent context.Context, client *http.Client, budget, hedge time.Duration, primary string) bool {
	ctx, cancel := context.WithTimeout(parent, budget)
	// net/http may detach a pending SOCKS dial from the request context.
	// Cancel both requests and let their waiters leave before closing the
	// transport's orphaned dials. Keep the ordinary single success pooled.
	var wg sync.WaitGroup
	pooled := false
	defer func() {
		cancel()
		wg.Wait()
		if !pooled {
			client.CloseIdleConnections()
		}
	}()
	results := make(chan bool, 2)
	request := func(host string) {
		defer wg.Done()
		req, _ := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+host+"/", nil)
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
		}
		results <- err == nil
	}
	wg.Add(1)
	go request(primary)
	timer := time.NewTimer(hedge)
	defer timer.Stop()
	remaining := 2
	select {
	case <-ctx.Done():
		return false
	case ok := <-results:
		if ok {
			pooled = true
			return true
		}
		remaining--
	case <-timer.C:
	}
	wg.Add(1)
	go request(alternateProbeHost)
	for ; remaining > 0; remaining-- {
		select {
		case <-ctx.Done():
			return false
		case ok := <-results:
			if ok {
				return true
			}
		}
	}
	return false
}

// Only the manager accesses pending. A soft miss still schedules a fresh
// confirmation. Keep the original requests' queue positions until then,
// bounded by the existing two-round recovery deadline.
func (p *warpProbe) clearPending() {
	if p.stopPending != nil {
		p.stopPending()
	}
	p.pending, p.stopPending = nil, nil
	p.pendingSince = time.Time{}
}
func (p *warpProbe) close() {
	p.clearPending()
	p.client.CloseIdleConnections()
}

// stop waits for transport cleanup even when the other round wins.
func startProbeRound(parent context.Context, client *http.Client, limit, hedge time.Duration, primary string) (<-chan bool, func()) {
	ctx, cancel := context.WithCancel(parent)
	results := make(chan bool, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		results <- probeReachability(ctx, client, limit, hedge, primary)
	}()
	return results, func() { cancel(); <-finished }
}

func (p *warpProbe) first(parent context.Context, done <-chan struct{}, budget time.Duration) bool {
	p.clearPending()
	start := time.Now()
	results, cancel := startProbeRound(parent, p.client, budget+warpConfirmDelay+warpConfirmBudget+warpLoadGrace, budget/2, probeTargetHost)
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case ok := <-results:
		cancel()
		return ok
	case <-done:
		cancel()
	case <-parent.Done():
		cancel()
	case <-timer.C:
		p.pending, p.stopPending, p.pendingSince = results, cancel, start
	}
	return false
}

func (p *warpProbe) confirm(parent context.Context, budget time.Duration) bool {
	defer p.clearPending()
	// Progress allows one bounded extension, never a successful health result.
	var start uint64
	if p.worker != nil {
		start = p.worker.sent.Load() + p.worker.received.Load()
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	ctx, cancel := context.WithTimeout(parent, budget+warpLoadGrace)
	defer cancel()
	// The old transport may still have live requests. Use an independent
	// pool so a late response cannot supply the confirmation connection.
	p.client.CloseIdleConnections()
	client := *p.client
	if tr, ok := client.Transport.(*http.Transport); ok {
		client.Transport = tr.Clone()
		defer client.CloseIdleConnections()
	}
	// Diversify the fresh request without adding requests or extending deadlines.
	fresh, stop := startProbeRound(ctx, &client, budget+warpLoadGrace, budget/2, "api.country.is")
	defer stop()
	late := p.pending
	for late != nil || fresh != nil {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			if p.worker == nil || (p.worker.sent.Load()+p.worker.received.Load())-start < warpProgressBytes {
				return false
			}
			log.Print("WARP reachability: relay progress during confirmation, allowing up to ", warpLoadGrace, " for HTTPS")
		case ok := <-late:
			if ok {
				elapsed := time.Since(p.pendingSince)
				p.baseline = max(p.baseline, elapsed)
				log.Printf("WARP reachability recovered: delayed response during confirmation elapsed=%s", elapsed.Round(time.Millisecond))
				return true
			}
			late = nil
		case ok := <-fresh:
			if ok {
				return true
			}
			fresh = nil
		}
	}
	return false
}

// A stalled new connection and a silent route require different evidence.
// A successful CONNECT does not show that TLS payload made it through.
// Uploads may be queued locally, so never veto silent recovery on writes.
func (p *warpProbe) resumed(current warpState) bool {
	return current.silent && p.worker.received.Load() != p.last.received ||
		current.partial && p.worker.opened.Load() != p.last.opened
}

// A country correction requires fresh positive evidence. Losing a country
// lookup while the original engine is working is not permission to switch.
func (p *warpProbe) stillNeedsReplacement(ctx context.Context, current warpState) bool {
	if current.partial || current.silent {
		if p.resumed(current) {
			return false
		}
		// The candidate has already booted. Use just one fresh, bounded
		// check of the original before making the final handoff decision.
		check, cancel := context.WithTimeout(ctx, warpConfirmBudget)
		defer cancel()
		return !p.confirm(check, warpConfirmBudget) && !p.resumed(current)
	}
	p.client.CloseIdleConnections()
	original := checkCountry(ctx, p.client, p.target, exitState(ctx, p.client))
	return original.off || (original.verified && original.country != "" && original.country != p.target)
}
