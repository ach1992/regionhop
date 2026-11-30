package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"psi-panel/quality"
	"syscall"
	"time"
)

// Use the existing scheduler tick. No extra systemd timer or user traffic
// listener. Fairly take the earliest due enabled location, and share the
// heavy diagnostic slot with manual checks. Stopped locations stay stopped.
type smartDue struct {
	settings quality.Settings
	at       time.Time
}

func (a *app) smartTick(now time.Time) {
	if !a.throughputMu.TryLock() {
		return
	}
	a.mu.Lock()
	list, err := loadRegistry(a.locations().registry)
	if err != nil {
		a.mu.Unlock()
		a.throughputMu.Unlock()
		log.Printf("smart optimization: cannot read registry")
		return
	}
	if a.smartSchedule == nil {
		a.smartSchedule = map[string]smartDue{}
	}
	seen := map[string]bool{}
	var name string
	var earliest time.Time
	for _, t := range list {
		if t.Smart == nil || !t.Smart.Enabled || t.Smart.Validate() != nil {
			continue
		}
		seen[t.Name] = true
		entry, ok := a.smartSchedule[t.Name]
		if !ok || entry.settings != *t.Smart {
			// Arm rather than probe immediately when enabling or editing.
			entry = smartDue{*t.Smart, now.Add(t.Smart.Interval())}
			a.smartSchedule[t.Name] = entry
		}
		if !entry.at.After(now) && (name == "" || entry.at.Before(earliest) || (entry.at.Equal(earliest) && t.Name < name)) {
			name, earliest = t.Name, entry.at
		}
	}
	for id := range a.smartSchedule {
		if !seen[id] {
			delete(a.smartSchedule, id)
		}
	}
	if name == "" {
		a.mu.Unlock()
		a.throughputMu.Unlock()
		return
	}
	entry := a.smartSchedule[name]
	entry.at = now.Add(entry.settings.Interval())
	a.smartSchedule[name] = entry
	e, err := a.diagnosticEndpointLocked(name)
	path := filepath.Join(a.locations().data, name, "quality.sock")
	a.mu.Unlock()
	if err != nil {
		a.throughputMu.Unlock()
		return
	}
	if !e.guard.expected.tunnelOnly {
		a.throughputMu.Unlock()
		log.Printf("smart optimization %s: native tunnel-only route not verified", name)
		return
	}
	go func() {
		defer a.throughputMu.Unlock()
		// The core handles candidate search and all transfer deadlines.
		// The client deadline also bounds abandoned/unresponsive checks;
		// derive it from the trusted measurement budget without overflow.
		b, err := throughputBudget()
		if err != nil {
			log.Printf("smart optimization %s: invalid diagnostic budget", name)
			return
		}
		timeout := smartRequestTimeout(b.Timeout)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		report, err := a.requestSmartCheck(ctx, path, e.guard)
		if err != nil {
			log.Printf("smart optimization %s: %v", name, err)
			return
		}
		if !e.guard.valid() {
			log.Printf("smart optimization %s: location changed during check", name)
			return
		}
		// A bounded report without credentials, IPs, origin URLs or server
		// identifiers. Current/candidate measurements include validity.
		log.Printf("smart optimization %s: %s", name, report)
	}()
}

func smartRequestTimeout(perTransfer time.Duration) time.Duration {
	const overhead = 5 * time.Minute // native establishment and control overhead
	const max = time.Duration(1<<63 - 1)
	// Four pairs of three requests, no concurrent measurement storms.
	if perTransfer > (max-overhead)/12 {
		return max
	}
	return 12*perTransfer + overhead
}

// A stale/replaced socket must not receive an optimization request.
// As with SOCKS/HTTP diagnostics, verify the actual connected peer PID
// and the same managed service incarnation before transmitting.
func dialOwnedQuality(ctx context.Context, path string, pid int) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("native quality control unavailable")
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	u, okType := c.(*net.UnixConn)
	if !okType {
		return nil, fmt.Errorf("invalid quality control socket")
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return nil, fmt.Errorf("cannot inspect quality control peer")
	}
	var cred *syscall.Ucred
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		cred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil || sockErr != nil || cred == nil || int(cred.Pid) != pid || pid <= 0 {
		return nil, fmt.Errorf("quality control peer is not the location service")
	}
	ok = true
	return c, nil
}

func (a *app) requestSmartCheck(ctx context.Context, path string, g *diagnosticGuard) (string, error) {
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if !g.currentLocked() {
			return nil, errChangedProxy
		}
		c, err := dialOwnedQuality(ctx, path, g.expected.runtime.PID)
		if err != nil {
			return nil, err
		}
		if !g.currentLocked() {
			c.Close()
			return nil, errChangedProxy
		}
		return c, nil
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://regionhop-local/check", nil)
	if err != nil {
		return "", err
	}
	cl := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cl.Do(req)
	if err != nil {
		return "", fmt.Errorf("native quality check failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("native quality check HTTP %d", resp.StatusCode)
	}
	// Native fixed-size report; avoid retaining arbitrary local responses.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || len(body) == 64<<10 || !json.Valid(body) {
		return "", fmt.Errorf("invalid native quality report")
	}
	var report struct {
		Outcome            string `json:"outcome"`
		Current, Candidate *quality.Pair
		Protocol           string
		CandidateProtocol  string `json:"candidate_protocol"`
	}
	if json.Unmarshal(body, &report) != nil || report.Outcome == "" {
		return "", fmt.Errorf("invalid native quality report")
	}
	safe, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	return string(safe), nil
}
