package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExitCountryConsensus(t *testing.T) {
	for _, tc := range []struct {
		name, cf, a, b, want string
		extra                int32
	}{
		{"normal", "AE", "", "", "AE", 0},
		{"override", "FR", "AE", "AE", "AE", 2},
		{"confirmed", "FR", "FR", "AE", "FR", 2},
		{"second confirms", "FR", "DE", "FR", "FR", 2},
		{"different majority", "FR", "DE", "DE", "DE", 2},
		{"no majority", "FR", "DE", "AE", "", 2},
		{"no data", "FR", "", "", "", 2},
		{"one corroboration", "FR", "", "FR", "FR", 2},
		{"wrong IP", "FR", "AE", "other", "", 2},
		{"invalid codes", "FR", "ZZ", "ZZ", "", 2},
		{"missing trace country", "XX", "AE", "AE", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ip = "2606:4700:4700::1111"
			var calls atomic.Int32
			p := newWarpProbe("127.0.0.1:1")
			defer p.close()
			p.target = "AE"
			p.client.Transport = exitTransport(func(r *http.Request) (*http.Response, error) {
				body := "warp=on\nloc=" + tc.cf + "\nip=" + ip
				switch r.URL.Host {
				case "www.cloudflare.com", "1.1.1.1":
				case "api.country.is":
					if r.URL.Path == "/" {
						body = `{"country":"AE"}`
						break
					}
					calls.Add(1)
					if r.URL.Path != "/"+ip {
						t.Error("wrong lookup IP")
					}
					body = fmt.Sprintf(`{"ip":%q,"country":%q}`, ip, tc.a)
				case "api.iplocation.net":
					calls.Add(1)
					if r.URL.Query().Get("ip") != ip {
						t.Error("wrong lookup IP")
					}
					if tc.b == "" {
						return nil, context.DeadlineExceeded
					}
					body = fmt.Sprintf(`{"ip":%q,"country_code2":%q,"response_code":"200"}`, ip, tc.b)
					if tc.b == "other" {
						body = `{"ip":"8.8.8.8","country_code2":"AE","response_code":"200"}`
					}
				default:
					t.Error("unexpected host")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			s := p.check(context.Background(), nil, true, false)
			if !s.up || !s.verified || s.country != tc.want || s.uncertain != (tc.want == "") || calls.Load() != tc.extra {
				t.Fatal(s, calls.Load())
			}
			var h warpHealth
			h.update(s, "AE", true)
			if h.update(s, "AE", true) != (tc.want != "" && tc.want != "AE") {
				t.Fatal("incorrect drift")
			}
			if promote(&warpProcess{}, warpState{up: true}, s, "AE") != (tc.want == "AE") {
				t.Fatal("incorrect cutover")
			}
			var d WarpDetails
			d.activated(s, time.Now())
			if d.CountryUncertain != s.uncertain || d.Region != s.country {
				t.Fatal(d)
			}
			d.withdrawn("test")
			if d.CountryUncertain {
				t.Fatal("stale warning")
			}
		})
	}
}

func TestCorrectionDelay(t *testing.T) {
	for i, m := range []time.Duration{1, 5, 15, 30, 60, 60, 60} {
		if correctionDelay(time.Minute, i+1) != m*time.Minute {
			t.Fatal(i)
		}
	}
	if correctionDelay(2*time.Hour, 4) != 2*time.Hour || correctionDelay(30*time.Second, 1) != 30*time.Second {
		t.Fatal("custom retry")
	}
}

func TestExitVoteCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c := &http.Client{Transport: exitTransport(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })}
	s := checkCountry(ctx, c, "AE", warpState{traceCountry: true, verified: true, up: true, country: "FR", ip: "8.8.8.8"})
	if !s.up || !s.uncertain || s.country != "" || ctx.Err() == nil {
		t.Fatal(s)
	}
}
