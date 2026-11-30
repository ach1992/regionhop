package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"psi-panel/quality"
	"strconv"
	"strings"
	"time"
)

// The origin and resource budgets are trusted host settings, never query
// parameters or values supplied by a browser or an external proxy client.
func throughputBudget() (quality.Budget, error) {
	b := quality.DefaultBudget()
	if v := os.Getenv("REGIONHOP_SPEED_ORIGIN"); v != "" {
		b.Origin = v
	}
	for _, field := range []struct {
		name  string
		value *int64
	}{
		{"REGIONHOP_SPEED_DOWNLOAD_BYTES", &b.DownloadBytes},
		{"REGIONHOP_SPEED_UPLOAD_BYTES", &b.UploadBytes},
	} {
		if v := os.Getenv(field.name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return b, fmt.Errorf("invalid %s", field.name)
			}
			*field.value = n
		}
	}
	if v := os.Getenv("REGIONHOP_SPEED_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return b, fmt.Errorf("invalid REGIONHOP_SPEED_TIMEOUT")
		}
		b.Timeout = d
	}
	if v := os.Getenv("REGIONHOP_SPEED_FLOWS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return b, fmt.Errorf("invalid REGIONHOP_SPEED_FLOWS")
		}
		b.AggregateFlows = n
	}
	return b, b.Validate()
}

type throughputResult struct {
	quality.Result
	Direction     quality.Direction `json:"direction"`
	ProxyProtocol string            `json:"proxyProtocol,omitempty"`
	CoreProtocol  string            `json:"coreProtocol,omitempty"`
	Region        string            `json:"region,omitempty"` // provider-reported, not IP geolocation
}

// A single active tunnel can be attributed only if its registration,
// protocol and region notices agree and remain unchanged. An aggregate
// pool, missing diagnostics or a failure/removal notice is ambiguous.
type measuredRoute struct {
	protocol, region, id, stamp string
}

func parseMeasuredRoute(out string) measuredRoute {
	var count, active, region psiphonNotice
	for _, line := range strings.Split(out, "\n") {
		n, ok := parseNoticeLine(line)
		if !ok || n.Timestamp == "" {
			continue
		}
		switch n.NoticeType {
		case "Tunnels":
			if n.Timestamp > count.Timestamp {
				count = n
			}
		case "ActiveTunnel":
			if n.Timestamp > active.Timestamp {
				active = n
			}
		case "ConnectedServerRegion":
			if n.Timestamp > region.Timestamp {
				region = n
			}
		}
	}
	if count.Data.Count != 1 || count.Timestamp == "" || active.Timestamp < count.Timestamp ||
		region.Timestamp < active.Timestamp || active.Data.Protocol == "" ||
		active.Data.DiagnosticID == "" || !validRegionCode(region.Data.Region) {
		return measuredRoute{}
	}
	return measuredRoute{active.Data.Protocol, region.Data.Region, active.Data.DiagnosticID, count.Timestamp + "|" + active.Timestamp + "|" + region.Timestamp}
}

func readMeasuredRoute(invocation string) measuredRoute {
	return parseMeasuredRoute(journalGrep(invocation, `"noticeType":"(Tunnels|ActiveTunnel|ConnectedServerRegion)"`))
}

func (a *app) measureLocation(ctx context.Context, mode quality.Mode, name string) throughputResult {
	r := throughputResult{Direction: mode.Direction}
	// Share a single heavy-test slot across browser, CLI, Telegram and
	// scheduled optimization. This never restricts user proxy traffic.
	if !a.throughputMu.TryLock() {
		r.Error = "another throughput diagnostic is running; retry after it completes"
		return r
	}
	defer a.throughputMu.Unlock()
	b, err := throughputBudget()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	e, err := a.diagnosticEndpoint(name)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	if !e.guard.expected.tunnelOnly {
		r.Error = "cannot verify a tunnel-only route for throughput diagnostics"
		return r
	}
	r.ProxyProtocol = e.kind()
	before := readMeasuredRoute(e.guard.expected.runtime.Invocation)
	r.Result = quality.Measure(ctx, b, mode, func(ctx context.Context, addr string) (net.Conn, error) {
		host, rawPort, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(rawPort)
		if err != nil {
			return nil, err
		}
		return proxyConnect(ctx, e, host, port)
	})
	after := readMeasuredRoute(e.guard.expected.runtime.Invocation)
	if !e.guard.valid() {
		r.OK, r.Mbps = false, nil
		r.Error = "location changed or proxy ownership was lost during diagnostics"
	} else if before == after && before.id != "" {
		r.CoreProtocol, r.Region = before.protocol, before.region
	}
	return r
}
