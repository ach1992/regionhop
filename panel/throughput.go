package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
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
	Aggregate     bool              `json:"aggregate"`
}

// These requests have their own configured diagnostic budget. The shared
// HTTP server's ordinary write deadline must not truncate a legitimate slow
// measurement. Only the authenticated diagnostic handler changes its
// deadline, and the final response receives a fresh bounded write window.
func (a *app) respondProbe(w http.ResponseWriter, r *http.Request, mode, name string) {
	writeProbeResult(w, mode, func() probeResult {
		q := r.URL.Query()
		if !q.Has("flows") && !q.Has("seconds") && !q.Has("origin") {
			return a.probeLocationContext(r.Context(), mode, name)
		}
		m, ok := quality.ParseMode(mode)
		if !ok || m.Aggregate || r.Method != http.MethodPost {
			return probeResult{Error: "invalid capacity mode"}
		}
		speed := a.measureWithOptions(r.Context(), m, name, q)
		return probeResult{OK: speed.OK, Error: speed.Error, Speed: &speed}
	})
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
	return a.measureWithOptions(ctx, mode, name, nil)
}

type capacitySettings struct {
	Origins []string
	MiB     int64
	Error   string
}

func panelCapacity() capacitySettings {
	b, err := throughputBudget()
	if err != nil {
		return capacitySettings{Error: err.Error()}
	}
	cfg := capacitySettings{MiB: 128}
	if v := os.Getenv("REGIONHOP_SPEED_CAP_MIB"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 || n > (1<<43)-1 {
			return capacitySettings{Error: "invalid REGIONHOP_SPEED_CAP_MIB"}
		}
		cfg.MiB = n
	}
	cfg.Origins, cfg.Error = speedOrigins(b)
	return cfg
}
func speedOrigins(b quality.Budget) ([]string, string) {
	origins := []string{b.Origin}

	for _, raw := range strings.Split(os.Getenv("REGIONHOP_SPEED_ORIGINS"), ",") {
		b.Origin = strings.TrimSpace(raw)
		if b.Origin == "" {
			continue
		}
		if b.Validate() != nil {
			return nil, "invalid REGIONHOP_SPEED_ORIGINS"
		}
		origins = append(origins, b.Origin)
	}
	return origins, ""
}

// Keep the original index space for pinned requests from existing pages.
func alternatives(origins []string) []string {
	seen := make(map[string]bool)
	var extra []string
	for i, origin := range origins {
		key := strings.ToLower(strings.TrimSuffix(origin, "/"))
		if i > 0 && !seen[key] {
			extra = append(extra, origin)
		}
		seen[key] = true
	}
	return extra
}
func (a *app) measureWithOptions(ctx context.Context, mode quality.Mode, name string, q url.Values) throughputResult {
	r := throughputResult{Direction: mode.Direction, Aggregate: mode.Aggregate}
	b, err := throughputBudget()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	var origins []string
	public := os.Getenv("REGIONHOP_SPEED_ORIGIN") == "" && strings.TrimSpace(os.Getenv("REGIONHOP_SPEED_ORIGINS")) == ""
	var opts *quality.WindowOptions
	if q != nil {
		cfg := panelCapacity()
		if cfg.Error != "" {
			r.Error = cfg.Error
			return r
		}
		origins = cfg.Origins
		if q.Get("origin") != "auto" {
			index, err := strconv.Atoi(q.Get("origin"))
			if err != nil || index < 0 || index >= len(cfg.Origins) {
				r.Error = "invalid diagnostic destination"
				return r
			}
			b.Origin = cfg.Origins[index]
			origins = cfg.Origins[index : index+1]
			public = false
		}
		opts = &quality.WindowOptions{}
		opts.Flows, _ = strconv.Atoi(q.Get("flows"))
		opts.Seconds, _ = strconv.Atoi(q.Get("seconds"))
		opts.Limit = cfg.MiB << 20
		r.Aggregate = opts.Flows > 1
	} else {
		origins, r.Error = speedOrigins(b)
		if r.Error != "" {
			return r
		}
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
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		host, rawPort, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		port, err := strconv.Atoi(rawPort)
		if err != nil {
			return nil, err
		}
		return proxyConnect(ctx, e, host, port)
	}
	r.Result = quality.MeasureOrigins(ctx, b, mode, opts, dial, alternatives(origins), public)
	if !e.guard.valid() {
		r.OK, r.Mbps, r.Window = false, nil, nil
		r.Error = "location changed or proxy ownership was lost during diagnostics"
	}
	// A proxy connection carries no authoritative native generation metadata.
	// Never infer the route of the measured bytes from asynchronous notices.
	return r
}
