package main

import (
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWarpSetupEvidenceWindow(t *testing.T) {
	w := &warpProcess{}
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = w
	p.client.Transport = probeFixture(failingProbe)
	// A successful connection from before the current failed probe cycle
	// cannot cancel fresh evidence of repeated partial failure.
	w.opened.Add(1)
	for cycle := 1; cycle <= 2; cycle++ {
		p.check(context.Background(), nil, false, false)
		w.received.Add(4096)
		w.failed.Add(3)
		s := p.check(context.Background(), nil, false, true)
		if !s.forwarding || s.partial != (cycle == 2) {
			t.Fatalf("cycle %d state %+v", cycle, s)
		}
	}
}
func TestWarpFailuresBetweenChecks(t *testing.T) {
	w := &warpProcess{}
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = w
	p.client.Transport = probeFixture(failingProbe)
	for i, tc := range []struct {
		opened, failed uint64
		partial        bool
	}{
		{0, 1, false}, {0, 0, false}, {0, 1, false}, {1, 0, false}, {0, 1, false}, {0, 1, true},
	} {
		// Exercise the setup signal independently of sustained HTTPS failures.
		p.badCycles = 0
		w.failed.Add(tc.failed)
		w.opened.Add(tc.opened)
		p.check(context.Background(), nil, false, false)
		w.received.Add(1024)
		s := p.check(context.Background(), nil, false, true)
		if !s.forwarding || s.partial != tc.partial {
			t.Fatalf("cycle %d: %+v", i, s)
		}
	}
}

func failingProbe(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded }

func TestWarpConfirmationNeverCountsAsGeo(t *testing.T) {
	h := warpHealth{drift: 1, confirmations: 2}
	h.update(warpState{}, "GB", false)
	h.update(warpState{up: true}, "GB", true)
	if h.drift != 1 {
		t.Fatalf("confirmation erased geography history: %+v", h)
	}
}
func TestWarpRefusalIsNotEngineFailure(t *testing.T) {
	w := &warpProcess{}
	b, z := relayPair(t)
	defer b.Close()
	go func() { readN(z, 10); z.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0}) }()
	_, reply, err := w.requestTCP(context.Background(), b, []byte{5, 1, 0, 1, 192, 0, 2, 1, 0, 80})
	if err != nil || reply[1] != 5 || w.failed.Load() != 0 || w.opened.Load() != 0 {
		t.Fatalf("target refusal counted as outage: reply=%v failed=%d", reply, w.failed.Load())
	}
}

func TestWarpIndependentRetryDeadlines(t *testing.T) {
	now := time.Now()
	var r warpRetries
	for i := 0; i < 5; i++ {
		r.failed(now, time.Minute, false, false)
	}
	if r.partial.After(now) || r.failures != 5 || r.correction != now.Add(time.Hour) {
		t.Fatal(r)
	}
	r.failed(now, time.Minute, true, false)
	if r.delay(2*time.Hour, time.Time{}, now) != time.Minute || r.due(now.Add(time.Minute)) || !r.partial.IsZero() || r.failures != 5 {
		t.Fatal(r)
	}
	if !r.due(now.Add(time.Hour)) || !r.correction.IsZero() {
		t.Fatal("retry must refresh country exactly once", r)
	}
	r = warpRetries{}
	r.failed(now, time.Minute, false, true)
	if r.due(now.Add(time.Minute)) || r.failures != 0 {
		t.Fatal("fallback used geography backoff")
	}
}

func TestWarpCorrectionRechecksOriginal(t *testing.T) {
	for _, tc := range []struct {
		country string
		replace bool
	}{{"GB", false}, {"", false}, {"FR", true}} {
		p := newWarpProbe("127.0.0.1:1")
		p.target = "GB"
		p.client.Transport = exitTransport(func(r *http.Request) (*http.Response, error) {
			body := "warp=on\nloc=" + tc.country + "\nip=1.1.1.1"
			if r.URL.Host == "api.country.is" {
				body = `{"ip":"1.1.1.1","country":"FR"}`
			}
			if r.URL.Host == "api.iplocation.net" {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		if p.stillNeedsReplacement(context.Background(), warpState{up: true, country: "FR"}) != tc.replace {
			t.Fatal(tc)
		}
		p.close()
	}
}

func TestWarpIdentityPromotion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "warp.toml")
	initial := []byte("original")
	write := func(path string, data []byte) {
		t.Helper()
		if err := writePrivateFile(path, data); err != nil {
			t.Fatal(err)
		}
	}
	write(path, initial)
	exe := filepath.Join(dir, "aether")
	// Successful repair followed by a failed engine startup.
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nif [ \"$1\" = --register ]; then printf repaired > \"$4\"; exit 0; fi\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	o := warpOptions{core: dir, identity: path}
	if _, _, e := o.prepare(context.Background(), nil, nil, warpState{}, true); e == nil {
		t.Fatal("handoff should fail")
	}
	check := func(want string) {
		t.Helper()
		b, e := readWarpIdentity(path)
		if e != nil || string(b) != want {
			t.Fatal("identity changed unexpectedly")
		}
	}
	check("original")
	p := &warpProcess{cleanup: t.TempDir(), identityBase: sha256.Sum256(initial)}
	staged := filepath.Join(p.cleanup, "masque.toml")
	write(staged, []byte("verified"))
	write(path, []byte("concurrent"))
	if p.commitIdentity(path) == nil {
		t.Fatal("overwrote concurrent identity")
	}
	check("concurrent")
	write(path, initial)
	if err := p.commitIdentity(path); err != nil {
		t.Fatal(err)
	}
	check("verified")
}

func TestWarpPartialQueueCancellation(t *testing.T) {
	testGroupRoot(t)
	var busy, first, second groupTicket
	defer busy.close()
	defer first.close()
	defer second.close()
	try := func(q *groupTicket, want bool) {
		t.Helper()
		if got, err := q.try("shared", false, groupPolicy{1, 0}); err != nil || got != want {
			t.Fatalf("admitted=%v want=%v err=%v", got, want, err)
		}
	}
	try(&busy, true)
	now := time.Now()
	retries := warpRetries{correction: now.Add(time.Hour), failures: 5}
	health := warpHealth{drift: 2, confirmations: 2}
	partial := warpState{forwarding: true, partial: true}
	if !retries.allow(&first, now, health.update(partial, "GB", false), partial) {
		t.Fatal("country backoff blocked partial recovery")
	}
	try(&first, false)
	try(&second, false)
	details := WarpDetails{State: "connected", Region: "FR", Since: 35, Checked: 41}
	if wait := details.groupWait("shared", false, nil); wait.Reason != "Waiting for shared" || wait.State != "connected" {
		t.Fatal(wait)
	}
	if failure := details.groupWait("shared", false, context.DeadlineExceeded); failure.Error == "" {
		t.Fatal(failure)
	}
	// HTTPS has recovered while the independent country mismatch remains.
	needed := health.update(warpState{up: true}, "GB", false)
	if !needed || retries.allow(&first, now, needed, warpState{up: true}) {
		t.Fatal("unexpected country attempt")
	}
	busy.close()
	try(&second, true)
	if details.Reason != "" || details.Error != "" || details.Checked != 41 || first.file != nil {
		t.Fatal("stale queue state", details)
	}
}

func TestWarpSilentHandoffEvidence(t *testing.T) {
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	w := &warpProcess{}
	p.worker = w
	p.client.Transport = probeFixture(failingProbe)
	w.received.Add(1000)
	p.check(context.Background(), w.done, false, false)
	w.sent.Add(1000)
	silent := p.check(context.Background(), w.done, false, true)
	if !silent.silent || silent.forwarding || silent.up {
		t.Fatal(silent)
	}
	ctx := context.Background()
	// No downstream reply since confirmation. Neither queued bytes nor
	// locally completed CONNECTs can mask a silent data path.
	w.opened.Add(1)
	w.sent.Add(1 << 20)
	if !p.stillNeedsReplacement(ctx, silent) {
		t.Fatal("missed silent route")
	}
	w.received.Add(1)
	if p.stillNeedsReplacement(ctx, silent) {
		t.Fatal("ignored reply during bootstrap")
	}
	p.last = p.sample()
	p.client.Transport = probeFixture(func(*http.Request) (*http.Response, error) {
		w.received.Add(1)
		return nil, context.DeadlineExceeded
	})
	if p.stillNeedsReplacement(ctx, silent) {
		t.Fatal("ignored reply during final probe")
	}
	p.last = p.sample()
	p.client.Transport = probeFixture(func(*http.Request) (*http.Response, error) { return probeOK(), nil })
	if p.stillNeedsReplacement(ctx, silent) {
		t.Fatal("ignored HTTPS recovery")
	}
}

func TestWarpSilenceDoesNotInheritCorrectionDelay(t *testing.T) {
	now := time.Now()
	var ticket groupTicket
	r := warpRetries{correction: now.Add(time.Hour), partial: now.Add(time.Minute)}
	s := warpState{silent: true}
	if !r.allow(&ticket, now, true, s) {
		t.Fatal("stale backoff")
	}
	r.outage = now.Add(2 * time.Second)
	if r.allow(&ticket, now, true, s) || r.delay(time.Minute, time.Time{}, now) != 2*time.Second {
		t.Fatal("unbounded retry")
	}
	if r.due(now.Add(2*time.Second)) || !r.outage.IsZero() || r.correction.IsZero() || r.partial.IsZero() {
		t.Fatal(r)
	}
}

func TestWarpSilentSetupMarker(t *testing.T) {
	d := WarpDetails{State: "reconnecting", PID: 42, Since: 10, Checked: 20}
	for _, s := range []WarpDetails{d.groupWait("shared", false, nil), d.pending()} {
		if s.State != "reconnecting" || !s.settingUp(42) || s.settingUp(43) || s.Checked != 20 {
			t.Fatal(s)
		}
		deps := (&fake{neverUp: true}).deps()
		deps.pendingSetup = func() bool { return s.settingUp(42) }
		attempts, _ := restartUntilGood(autoRestartSettings{Gemini: true, MaxTries: 5}, deps)
		if attempts != 1 {
			t.Fatal(attempts)
		}
	}
	if d.settingUp(42) || d.groupWait("shared", false, context.DeadlineExceeded).settingUp(42) {
		t.Fatal("retry delay suppressed scheduled restart")
	}
}

func TestWarpFallbackRecheckDeadline(t *testing.T) {
	if warpPrimaryBudget(false) != 64*time.Second || warpPrimaryBudget(true)+warpFallbackBudget+warpConfirmBudget+2*warpStopBudget >= warpAttemptBudget {
		t.Fatal("fallback leaves no budget to recheck original")
	}
	p := &warpProcess{fallback: true, done: make(chan struct{}), listenerPath: filepath.Join(t.TempDir(), "socket"), listenerID: "test-inode"}
	if err := os.Symlink(p.listenerID, p.listenerPath); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if !p.readyForFallback(ctx) {
		cancel()
		t.Fatal("live fallback rejected")
	}
	cancel()
	if p.readyForFallback(ctx) {
		t.Fatal("expired fallback admitted")
	}
	close(p.done)
	if p.readyForFallback(context.Background()) {
		t.Fatal("exited fallback admitted")
	}
}
