package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"time"
)

// Both lookups describe the exact trace IP, even on dual-stack exits.
// Never use a second trace URL as an independent vote.
func checkCountry(ctx context.Context, c *http.Client, target string, s warpState) warpState {
	if target == "" || s.off {
		return s
	}
	if !s.verified || !s.traceCountry {
		s.country = ""
		s.uncertain = true
		return s
	}
	if s.country == target {
		return s
	}
	ip, err := netip.ParseAddr(s.ip)
	if err == nil && ip.IsGlobalUnicast() && !ip.Unmap().IsPrivate() && ip.Zone() == "" {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		votes := make(chan string, 2)
		for _, endpoint := range []string{"https://api.country.is/", "https://api.iplocation.net/?ip="} {
			go func() { votes <- lookupCountry(ctx, c, endpoint, ip) }()
		}
		a, b := <-votes, <-votes
		if a == s.country || b == s.country {
			return s
		}
		if a != "" && a == b {
			s.country = a
			return s
		}
	}
	s.country = ""
	s.uncertain = true
	return s
}

func lookupCountry(ctx context.Context, c *http.Client, endpoint string, ip netip.Addr) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+ip.String(), nil)
	if err != nil {
		return ""
	}
	res, err := c.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ""
	}
	var r struct {
		IP      string
		Country string
		Code    string `json:"country_code2"`
		Status  string `json:"response_code"`
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 8193))
	if err != nil || len(body) > 8192 || json.Unmarshal(body, &r) != nil {
		return ""
	}
	got, err := netip.ParseAddr(r.IP)
	if err != nil || got.Unmap() != ip.Unmap() {
		return ""
	}
	if req.URL.Host == "api.iplocation.net" {
		if r.Status != "200" {
			return ""
		}
		r.Country = r.Code
	}
	if countryNames[r.Country] == "" {
		return ""
	}
	return r.Country
}

// Respect longer configured intervals and avoid multiplying unbounded durations.
func correctionDelay(base time.Duration, failures int) time.Duration {
	if failures <= 1 {
		return base
	}
	steps := [...]time.Duration{5, 15, 30, 60}
	return max(base, steps[min(failures-2, len(steps)-1)]*time.Minute)
}
