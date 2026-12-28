package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"time"
)

const (
	warpConfirmBudget = 4 * time.Second
	warpConfirmDelay  = 250 * time.Millisecond
)

// One reusable transport per worker generation. Never carry a pooled connection
// across a handoff, even if a local port is reused.
type warpProbe struct {
	client       *http.Client
	baseline     time.Duration
	pending      <-chan bool
	stopPending  context.CancelFunc
	pendingSince time.Time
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
	var s warpState
	if geo {
		s = exitState(ctx, p.client)
		if s.off || s.verified {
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
		log.Printf("WARP reachability miss: confirm=%t elapsed=%s budget=%s", confirm, elapsed.Round(time.Millisecond), budget)
	}
	if ok && ctx.Err() == nil {
		// Let slow samples raise the budget immediately; decay gradually.
		p.baseline = max(elapsed, p.baseline*7/8)
	}
	s.up = ok && ctx.Err() == nil
	return s
}

// Stagger independent destinations under one deadline. A healthy primary
// normally costs one HEAD. A slow or unavailable one cannot starve the other.
func probeReachability(parent context.Context, client *http.Client, budget, hedge time.Duration) bool {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	results := make(chan bool, 2)
	request := func(host string) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+host+"/", nil)
		res, err := client.Do(req)
		if err == nil {
			res.Body.Close()
		}
		results <- err == nil
	}
	go request("example.com")
	timer := time.NewTimer(hedge)
	defer timer.Stop()
	remaining := 2
	select {
	case <-ctx.Done():
		return false
	case ok := <-results:
		if ok {
			return true
		}
		remaining--
	case <-timer.C:
	}
	go request("www.cloudflare.com")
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

func (p *warpProbe) first(parent context.Context, done <-chan struct{}, budget time.Duration) bool {
	p.clearPending()
	start := time.Now()
	ctx, cancel := context.WithCancel(parent)
	results := make(chan bool, 1)
	client := p.client
	go func() {
		results <- probeReachability(ctx, client, budget+warpConfirmDelay+warpConfirmBudget, budget/2)
	}()
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case ok := <-results:
		cancel()
		return ok
	case <-done:
		cancel()
	case <-ctx.Done():
		cancel()
	case <-timer.C:
		p.pending, p.stopPending, p.pendingSince = results, cancel, start
	}
	return false
}

func (p *warpProbe) confirm(parent context.Context, budget time.Duration) bool {
	defer p.clearPending()
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	// The old transport may still have live requests. Use an independent
	// pool so a late response cannot supply the confirmation connection.
	p.client.CloseIdleConnections()
	client := *p.client
	if tr, ok := client.Transport.(*http.Transport); ok {
		client.Transport = tr.Clone()
		defer client.CloseIdleConnections()
	}
	fresh := make(chan bool, 1)
	go func() { fresh <- probeReachability(ctx, &client, budget, budget/2) }()
	late := p.pending
	for late != nil || fresh != nil {
		select {
		case <-ctx.Done():
			return false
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
