package main

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"time"
)

// One transport per worker generation. Never carry a pooled connection
// across a handoff, even if a local port is reused.
type warpProbe struct {
	client   *http.Client
	baseline time.Duration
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
	if confirm {
		p.client.CloseIdleConnections()
	}
	start := time.Now()
	budget := p.budget()
	if confirm {
		budget = 4 * time.Second
	}
	ok := probeReachability(ctx, p.client, budget, budget/2)
	elapsed := time.Since(start)
	if !ok && ctx.Err() == nil {
		log.Printf("WARP reachability failed: confirm=%t elapsed=%s budget=%s", confirm, elapsed.Round(time.Millisecond), budget)
	}
	if ok {
		// Let slow samples raise the budget immediately; decay gradually.
		p.baseline = max(elapsed, p.baseline*7/8)
	}
	s.up = ok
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
