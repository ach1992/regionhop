package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	a.mu.Lock()
	list, err := loadRegistry(a.locations().registry)
	if err != nil {
		a.mu.Unlock()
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
		if t.Engine == warpEngine || t.Smart == nil || !t.Smart.Enabled || t.Smart.Validate() != nil {
			continue
		}
		seen[t.Name] = true
		entry, ok := a.smartSchedule[t.Name]
		if !ok || entry.settings != *t.Smart {
			// Arm rather than probe immediately when enabling or editing.
			entry = smartDue{*t.Smart, now.Add(t.Smart.Interval())}
			a.smartSchedule[t.Name] = entry
		}
		if a.smartActive[t.Name] == nil && !entry.at.After(now) && (name == "" || entry.at.Before(earliest) || (entry.at.Equal(earliest) && t.Name < name)) {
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
		return
	}
	entry := a.smartSchedule[name]
	due := entry
	entry.at = now.Add(entry.settings.Interval())
	a.smartSchedule[name] = entry
	e, err := a.diagnosticEndpointLocked(name)
	path := filepath.Join(a.locations().data, name, "quality.sock")
	if err != nil || !e.guard.expected.tunnelOnly || e.guard.expected.leaseDir == "" {
		a.mu.Unlock()
		if err == nil {
			log.Printf("smart optimization %s: native tunnel-only route or diagnostic ownership directory not verified", name)
		}
		return
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		a.mu.Unlock()
		log.Printf("smart optimization %s: cannot generate check identity", name)
		return
	}
	budget := e.guard.expected.budget
	if err := budget.Validate(); err != nil {
		a.mu.Unlock()
		log.Printf("smart optimization %s: invalid installed diagnostic budget", name)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget.CheckTimeout())
	op := &smartOperation{id: hex.EncodeToString(nonce[:]), name: name, path: path, guard: e.guard, ctx: ctx, cancel: cancel}
	if a.smartActive == nil {
		a.smartActive = map[string]*smartOperation{}
	}
	a.smartActive[name] = op
	a.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			a.mu.Lock()
			if a.smartActive[name] == op {
				delete(a.smartActive, name)
			}
			a.mu.Unlock()
		}()
		report, err := a.requestSmartCheck(op)
		if errors.Is(err, quality.ErrDiagnosticCapacity) {
			// Keep a due location due when native capacity is occupied.
			// The ordinary scheduler tick retries, without an idle polling loop.
			a.mu.Lock()
			if a.smartSchedule[name] == entry {
				a.smartSchedule[name] = due
			}
			a.mu.Unlock()
			return
		}
		if err != nil {
			log.Printf("smart optimization %s: %v", name, err)
			return
		}
		if !op.guard.valid() {
			log.Printf("smart optimization %s: location changed during check", name)
			return
		}
		log.Printf("smart optimization %s: %s", name, report)
	}()
}

type smartOperation struct {
	id, name, path string
	guard          *diagnosticGuard
	ctx            context.Context
	cancel         context.CancelFunc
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

// Send HTTP/1.1 on a pre-verified private socket. No transport-managed
// background dial or retry can outlive the ownership check.
func exchangeSmart(ctx context.Context, c net.Conn, id, method, action string) (int, []byte, error) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(deadline)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://regionhop-local/"+action, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Close = true
	req.Header.Set("X-RegionHop-Check-ID", id)
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	if err := req.Write(c); err != nil {
		return 0, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || len(body) == 64<<10 {
		return 0, nil, fmt.Errorf("invalid native quality response")
	}
	return resp.StatusCode, body, nil
}

// Both peers enforce the installed operation budget. The native service,
// not the panel HTTP wait, owns bulk and cleanup leases.
func (a *app) requestSmartCheck(op *smartOperation) (string, error) {
	a.mu.Lock()
	if op.ctx.Err() != nil || !op.guard.currentLocked() {
		a.mu.Unlock()
		return "", errChangedProxy
	}
	dialCtx, cancel := context.WithTimeout(op.ctx, 10*time.Second)
	c, err := dialOwnedQuality(dialCtx, op.path, op.guard.expected.runtime.PID)
	cancel()
	if err == nil && !op.guard.currentLocked() {
		c.Close()
		err = errChangedProxy
	}
	a.mu.Unlock()
	if err != nil {
		return "", err
	}
	status, body, err := exchangeSmart(op.ctx, c, op.id, http.MethodPost, "check")
	if err != nil || status != http.StatusOK || !json.Valid(body) {
		a.cancelSmartInstance(op)
		if err := op.ctx.Err(); err != nil {
			return "", fmt.Errorf("native quality check interrupted: %w", err)
		}
		return "", fmt.Errorf("native quality check failed (HTTP %d)", status)
	}
	var report struct {
		Outcome            string `json:"outcome"`
		MemberID           string `json:"member_id,omitempty"`
		CandidateID        string `json:"candidate_id,omitempty"`
		Current, Candidate *quality.Pair
		Protocol           string
		CandidateProtocol  string              `json:"candidate_protocol"`
		Repeated           bool                `json:"repeated,omitempty"`
		Unmet              []quality.Direction `json:"unmet_targets,omitempty"`
	}
	if json.Unmarshal(body, &report) != nil || report.Outcome == "" {
		a.cancelSmartInstance(op)
		return "", fmt.Errorf("invalid native quality report")
	}
	if report.Outcome == "diagnostic capacity busy" {
		return "", quality.ErrDiagnosticCapacity
	}
	safe, err := json.Marshal(report)
	return string(safe), err
}

// Called under the location mutex. An acknowledged native cancellation
// serializes with the promotion commit; then the normal service lifecycle
// may proceed without waiting on an uninterruptible SSH open.
func (a *app) cancelSmartLocked(name string) {
	op := a.smartActive[name]
	if op == nil {
		return
	}
	op.cancel()
	if same, known := a.smartInstanceLocked(op); !known || !same {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := a.dialSmartInstanceLocked(ctx, op)
	if err == nil {
		var status int
		status, _, err = exchangeSmart(ctx, c, op.id, http.MethodPost, "cancel")
		if err == nil && status != http.StatusNoContent {
			err = fmt.Errorf("cancel HTTP %d", status)
		}
	}
	if err != nil {
		log.Printf("smart optimization %s: native cancel not acknowledged; native service retains diagnostic ownership", name)
	}
}

// A config edit invalidates a diagnostic guard, but it is not by itself
// proof that the previous process has exited. Compare the service identity.
func (a *app) smartInstanceLocked(op *smartOperation) (same, known bool) {
	current, err := a.locations().runtime(op.name)
	if err != nil {
		return false, false
	}
	old := op.guard.expected.runtime
	return current.PID == old.PID && current.Invocation == old.Invocation, true
}

func (a *app) dialSmartInstanceLocked(ctx context.Context, op *smartOperation) (net.Conn, error) {
	c, err := dialOwnedQuality(ctx, op.path, op.guard.expected.runtime.PID)
	if err != nil {
		return nil, err
	}
	if same, known := a.smartInstanceLocked(op); !known || !same {
		c.Close()
		return nil, errChangedProxy
	}
	return c, nil
}

// An interrupted exchange warrants one bounded, identity-specific cancel.
// Native ownership is not inferred from an HTTP response or a panel restart.
func (a *app) cancelSmartInstance(op *smartOperation) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.mu.Lock()
	same, known := a.smartInstanceLocked(op)
	if !known || !same {
		a.mu.Unlock()
		return
	}
	c, err := a.dialSmartInstanceLocked(ctx, op)
	a.mu.Unlock()
	if err == nil {
		var status int
		status, _, err = exchangeSmart(ctx, c, op.id, http.MethodPost, "cancel")
		if err == nil && status != http.StatusNoContent {
			err = fmt.Errorf("cancel HTTP %d", status)
		}
	}
	if err != nil {
		log.Printf("smart optimization %s: cancellation not acknowledged; native service retains diagnostic ownership", op.name)
	}
}
