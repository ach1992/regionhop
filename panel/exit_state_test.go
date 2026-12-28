package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type exitTransport func(*http.Request) (*http.Response, error)

func (f exitTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestExitTrust(t *testing.T) {
	for _, tc := range []struct {
		bodies        []string
		loc           string
		verified, off bool
	}{
		{[]string{"warp=on\nloc=NL"}, "NL", true, false},
		{[]string{"", "warp=plus\nloc=TR"}, "TR", true, false},
		{[]string{"warp=on\nloc=XX", "", "{\"country\":\"AE\"}"}, "AE", true, false},
		{[]string{"", "", "{\"country\":\"TR\"}"}, "TR", false, false},
		{[]string{"warp=off\nloc=US"}, "US", false, true},
	} {
		i := 0
		c := &http.Client{Transport: exitTransport(func(r *http.Request) (*http.Response, error) {
			if i >= len(tc.bodies) {
				t.Fatal("unnecessary lookup")
			}
			b := tc.bodies[i]
			i++
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
		})}
		got := exitState(context.Background(), c)
		if got.country != tc.loc || got.verified != tc.verified || got.off != tc.off {
			t.Fatal(got)
		}
	}
}
func TestShareLinksFlat(t *testing.T) {
	for _, s := range sampleLinks() {
		o, e := parseV2RayOutbound(s)
		if e != nil {
			t.Fatal(e)
		}
		m := o["settings"].(map[string]any)
		if m["address"] == nil || m["port"] == nil || m["vnext"] != nil || m["servers"] != nil {
			t.Fatal(m)
		}
	}
}

func TestDelayedTrace(t *testing.T) {
	c := &http.Client{Transport: exitTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "www.cloudflare.com" {
			return nil, context.DeadlineExceeded
		}
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(2200 * time.Millisecond):
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("warp=on\nloc=SE"))}, nil
		}
	})}
	if exitState(context.Background(), c).verified {
		t.Fatal("routine probe exceeded deadline")
	}
	if s := readExitState(context.Background(), c, 6*time.Second); !s.verified || s.country != "SE" {
		t.Fatal(s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if readExitState(ctx, c, 6*time.Second).verified || ctx.Err() == nil {
		t.Fatal("outer deadline ignored")
	}
}
