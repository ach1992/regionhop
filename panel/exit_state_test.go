package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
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
