package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type probeFixture func(*http.Request) (*http.Response, error)

func (f probeFixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func probeOK() *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(""))}
}
func TestProbeAlternateAndCancellation(t *testing.T) {
	stopped := make(chan struct{})
	client := &http.Client{Transport: probeFixture(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "example.com" {
			<-r.Context().Done()
			close(stopped)
			return nil, r.Context().Err()
		}
		return probeOK(), nil
	})}
	if !probeReachability(context.Background(), client, time.Second, 10*time.Millisecond, "example.com") {
		t.Fatal("alternate was starved")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("loser not cancelled")
	}
}
func TestProbeRecovery(t *testing.T) {
	var calls atomic.Int32
	p := newWarpProbe("127.0.0.1:1")
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) <= 2 {
			return nil, errors.New("transient")
		}
		return probeOK(), nil
	})
	var h warpHealth
	if h.update(p.check(context.Background(), nil, false, false), "SG", false) || h.update(p.check(context.Background(), nil, false, true), "SG", false) || h.misses != 0 {
		t.Fatal("false withdrawal")
	}
	for _, tc := range []struct{ delay, expected time.Duration }{{0, 2 * time.Second}, {time.Second, 3 * time.Second}, {5 * time.Second, 4 * time.Second}} {
		p.baseline = tc.delay
		if p.budget() != tc.expected {
			t.Fatal("probe budget")
		}
	}
}
func TestProbeExitAndTimeout(t *testing.T) {
	client := &http.Client{Transport: probeFixture(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}
	done := make(chan struct{})
	close(done)
	p := warpProbe{client: client}
	start := time.Now()
	if p.check(context.Background(), done, true, false).up || time.Since(start) > time.Second {
		t.Fatal("worker exit blocked")
	}
	if probeReachability(context.Background(), client, 100*time.Millisecond, 30*time.Millisecond, "example.com") || time.Since(start) > time.Second {
		t.Fatal("deadline not shared")
	}
}
func TestProbeSlowRoute(t *testing.T) {
	p := newWarpProbe("127.0.0.1:1")
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		select {
		case <-time.After(1600 * time.Millisecond):
			return probeOK(), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	if !p.check(context.Background(), nil, false, false).up || p.budget() != 4*time.Second {
		t.Fatal("slow healthy route")
	}
}

func TestProbeGeoOnlyDoesNotAttestWarp(t *testing.T) {
	p := newWarpProbe("127.0.0.1:1")
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.country.is" {
			res := probeOK()
			res.Body = io.NopCloser(strings.NewReader(`{"country":"SG","ip":"192.0.2.1"}`))
			return res, nil
		}
		if r.Method == http.MethodHead {
			return probeOK(), nil
		}
		return nil, errors.New("trace unavailable")
	})
	s := p.check(context.Background(), nil, true, false)
	if !s.up || s.verified || s.off || s.country != "SG" || s.ip != "192.0.2.1" {
		t.Fatal(s)
	}
}

// Exercises both production rounds on a totally silent route. A slow
// first attempt must not buy a third round or extend the outage deadline.
func TestProbeSilentRoute(t *testing.T) {
	var calls atomic.Int32
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	var h warpHealth
	start := time.Now()
	if h.update(p.check(context.Background(), nil, false, false), "FR", false) || h.misses != 1 {
		t.Fatal("missing initial miss")
	}
	time.Sleep(warpConfirmDelay)
	if !h.update(p.check(context.Background(), nil, false, true), "FR", false) || h.misses != 2 {
		t.Fatal("masked outage")
	}
	elapsed := time.Since(start)
	t.Logf("silent route elapsed=%v requests=%d", elapsed, calls.Load())
	if elapsed < 6*time.Second || elapsed > 8*time.Second || calls.Load() != 4 || p.pending != nil {
		t.Fatalf("outage timing %v calls %d", elapsed, calls.Load())
	}
}

func TestProbePendingCleanup(t *testing.T) {
	for _, scenario := range []string{"worker-exit", "handoff", "fresh-success", "both-failed"} {
		t.Run(scenario, func(t *testing.T) {
			p := newWarpProbe("127.0.0.1:1")
			defer p.close()
			started := make(chan struct{}, 4)
			stopped := make(chan struct{}, 4)
			p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
				started <- struct{}{}
				<-r.Context().Done()
				stopped <- struct{}{}
				return nil, r.Context().Err()
			})
			// Each test uses isolated transports. Do not mutate an in-flight one.
			old := p.client
			if p.first(context.Background(), nil, 150*time.Millisecond) || p.pending == nil {
				t.Fatal("not pending")
			}
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("request did not start")
			}
			switch scenario {
			case "worker-exit":
				done := make(chan struct{})
				go func() { time.Sleep(50 * time.Millisecond); close(done) }()
				start := time.Now()
				if p.check(context.Background(), done, false, true).up || time.Since(start) > time.Second {
					t.Fatal("did not stop after exit")
				}
			case "handoff":
				p.close()
			case "fresh-success":
				p.client = &http.Client{Transport: probeFixture(func(*http.Request) (*http.Response, error) { return probeOK(), nil })}
				if !p.confirm(context.Background(), time.Second) {
					t.Fatal("fresh result lost")
				}
			case "both-failed":
				if p.confirm(context.Background(), 100*time.Millisecond) {
					t.Fatal("invented success")
				}
			}
			old.CloseIdleConnections()
			if p.pending != nil || p.stopPending != nil {
				t.Fatal("pending result retained")
			}
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("request not canceled")
			}
		})
	}
}

func TestLateSuccessClosesConfirmHandshake(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p := newWarpProbe(l.Addr().String())
	defer p.close()
	late := make(chan bool, 1)
	p.pending = late
	p.pendingSince = time.Now()
	result := make(chan bool, 1)
	go func() { result <- p.confirm(context.Background(), 4*time.Second) }()
	l.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var greeting [3]byte
	if _, err := io.ReadFull(c, greeting[:]); err != nil {
		t.Fatal(err)
	}
	late <- true
	if !<-result {
		t.Fatal("late success ignored")
	}
	if _, err = c.Read(greeting[:]); err != io.EOF {
		t.Fatalf("confirmation SOCKS connection left open: %v", err)
	}
}
