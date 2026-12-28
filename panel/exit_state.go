package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// The caller supplies the location-only SOCKS transport. Only Cloudflare
// trace can attest WARP. A geographic lookup cannot authorize a cutover.
func exitState(ctx context.Context, c *http.Client) warpState {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	// Reserve a share of the total deadline for the third source.
	client := *c
	if client.Timeout <= 0 || client.Timeout > 2*time.Second {
		client.Timeout = 2 * time.Second
	}
	var state warpState
	for _, url := range []string{"https://www.cloudflare.com/cdn-cgi/trace", "https://1.1.1.1/cdn-cgi/trace", "https://api.country.is/"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		res, e := client.Do(req)
		if e != nil {
			continue
		}
		b, e := io.ReadAll(io.LimitReader(res.Body, 8193))
		res.Body.Close()
		if e != nil || len(b) > 8192 || res.StatusCode != 200 {
			continue
		}
		var country, ip, warp string
		if req.URL.Host == "api.country.is" {
			var r struct{ Country, IP string }
			if json.Unmarshal(b, &r) != nil {
				continue
			}
			country, ip = r.Country, r.IP
		} else {
			for _, l := range strings.Split(string(b), "\n") {
				k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
				switch k {
				case "loc":
					country = v
				case "ip":
					ip = v
				case "warp":
					warp = v
				}
			}
		}
		if warp == "off" || warp == "on" || warp == "plus" {
			state = warpState{off: warp == "off", verified: warp != "off", up: warp != "off"}
		}
		if net.ParseIP(ip) != nil {
			state.ip = ip
		}
		if validRegionCode(country) && country != "XX" && country != "T1" {
			state.country = country
		}
		if state.country != "" && (state.verified || state.off) {
			break
		}
	}
	return state
}
