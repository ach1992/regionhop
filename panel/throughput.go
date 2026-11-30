package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"psi-panel/quality"
	"strconv"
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
	Aggregate     bool              `json:"aggregate"`
}

// These requests have their own configured diagnostic budget. The shared
// HTTP server's ordinary write deadline must not truncate a legitimate slow
// measurement. Only the authenticated diagnostic handler changes its
// deadline, and the final response receives a fresh bounded write window.
func (a *app) respondProbe(w http.ResponseWriter, r *http.Request, mode, name string) {
	writeProbeResult(w, mode, func() probeResult { return a.probeLocationContext(r.Context(), mode, name) })
}
func writeProbeResult(w http.ResponseWriter, mode string, probe func() probeResult) {
	if _, speed := quality.ParseMode(mode); speed {
		controller := http.NewResponseController(w)
		if err := controller.SetWriteDeadline(time.Time{}); err != nil {
			http.Error(w, "cannot set diagnostic response deadline", http.StatusInternalServerError)
			return
		}
		result := probe()
		_ = controller.SetWriteDeadline(time.Now().Add(30 * time.Second))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(probe())
}

func (a *app) measureLocation(ctx context.Context, mode quality.Mode, name string) throughputResult {
	r := throughputResult{Direction: mode.Direction, Aggregate: mode.Aggregate}
	b, err := throughputBudget()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	// Acquire the same kernel-owned slot used by native optimization.
	// Snapshot and acquisition serialize with the managed location lifecycle.
	a.mu.Lock()
	e, err := a.diagnosticEndpointLocked(name)
	if err != nil {
		a.mu.Unlock()
		r.Error = err.Error()
		return r
	}
	if !e.guard.expected.tunnelOnly {
		a.mu.Unlock()
		r.Error = "cannot verify a tunnel-only route for throughput diagnostics"
		return r
	}
	if e.guard.expected.leaseDir == "" {
		a.mu.Unlock()
		r.Error = "cannot verify location diagnostic ownership directory"
		return r
	}
	lease, err := quality.TryDiagnosticLease(e.guard.expected.leaseDir)
	a.mu.Unlock()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	defer lease.Close()
	r.ProxyProtocol = e.kind()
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
	if !e.guard.valid() {
		r.OK, r.Mbps = false, nil
		r.Error = "location changed or proxy ownership was lost during diagnostics"
	}
	// A proxy connection carries no authoritative native generation metadata.
	// Never infer the route of the measured bytes from asynchronous notices.
	return r
}
