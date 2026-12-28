package main

import (
	"context"
	"errors"
	"io"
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
	if !probeReachability(context.Background(), client, time.Second, 10*time.Millisecond) {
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
	if probeReachability(context.Background(), client, 100*time.Millisecond, 30*time.Millisecond) || time.Since(start) > time.Second {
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
