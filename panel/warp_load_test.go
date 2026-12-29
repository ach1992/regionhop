package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// A controlled FIFO shared by bulk TCP downloads and HTTPS replies.
// The server can answer immediately only once earlier queued bytes drain.
func TestWarpLoadedExit(t *testing.T) {
	for _, flows := range []int{0, 1, 8, 15, 24} {
		t.Run(strconv.Itoa(flows), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			stopped := make(chan struct{})
			defer close(stopped)
			worker := &warpProcess{done: stopped}
			var delivered atomic.Int64
			q := make(chan func(), 100*flows+8)
			var send []func()
			for i := 0; i < flows; i++ {
				a, c := relayPair(t)
				b, z := relayPair(t)
				a.SetDeadline(time.Time{})
				b.SetDeadline(time.Time{})
				c.SetDeadline(time.Time{})
				z.SetDeadline(time.Time{})
				go worker.relayWarp(c, c, b)
				go func() {
					buf := make([]byte, 32768)
					for {
						n, e := a.Read(buf)
						delivered.Add(int64(n))
						if e != nil {
							return
						}
					}
				}()
				payload := make([]byte, 16384)
				send = append(send, func() { z.Write(payload) })
			}
			for j := 0; j < 100; j++ {
				for _, write := range send {
					q <- write
				}
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ready := make(chan struct{})
				select {
				case q <- func() { close(ready) }:
				case <-r.Context().Done():
					return
				}
				select {
				case <-ready:
					w.WriteHeader(204)
				case <-r.Context().Done():
				}
			}))
			defer srv.Close()
			go func() {
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-tick.C:
						select {
						case job := <-q:
							job()
						case <-ctx.Done():
							return
						}
					}
				}
			}()
			p := newWarpProbe("127.0.0.1:1")
			defer p.close()
			p.worker = worker
			p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
				local, _ := http.NewRequestWithContext(r.Context(), r.Method, srv.URL, nil)
				return srv.Client().Do(local)
			})
			var h warpHealth
			start := time.Now()
			state := p.check(ctx, stopped, false, false)
			h.update(state, "GB", false)
			first := delivered.Load()
			if !state.up {
				time.Sleep(warpConfirmDelay)
				state = p.check(ctx, stopped, false, true)
				h.update(state, "GB", false)
			}
			t.Logf("flows=%d firstBytes=%d finalBytes=%d elapsed=%v misses=%d", flows, first, delivered.Load(), time.Since(start), h.misses)
			if flows == 24 {
				if state.up || state.verified || !state.forwarding || h.misses != 0 {
					t.Fatal("must keep serving without claiming HTTPS success", state, h)
				}
				if p.pending != nil {
					t.Fatal("request outlived deadline")
				}
				// The same worker can answer again when the queue clears.
				time.Sleep(5 * time.Second)
				if !p.check(ctx, stopped, false, false).up {
					time.Sleep(warpConfirmDelay)
					if !p.check(ctx, stopped, false, true).up {
						t.Fatal("no recovery on original engine")
					}
				}
				return
			}
			if !state.up || h.misses != 0 {
				t.Error("working exit withdrawn")
			}
			if flows >= 8 && (first == 0 || delivered.Load() <= first) {
				t.Error("missing relay progress")
			}
		})
	}
}

// Even continuous writes into a black hole must not count as internet access.
func TestWarpGraceBound(t *testing.T) {
	t.Parallel()
	worker := &warpProcess{}
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = worker
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-tick.C:
				worker.sent.Add(warpProgressBytes)
			}
		}
	})
	start := time.Now()
	if p.confirm(context.Background(), 250*time.Millisecond) {
		t.Fatal("traffic fabricated health")
	}
	elapsed := time.Since(start)
	t.Log("black hole", elapsed)
	if elapsed < warpLoadGrace || elapsed > warpLoadGrace+2*time.Second {
		t.Fatal(elapsed)
	}
}

func TestWarpGraceIsolation(t *testing.T) {
	for _, tc := range []string{"stale", "other", "small", "exit"} {
		t.Run(tc, func(t *testing.T) {
			p := newWarpProbe("127.0.0.1:1")
			defer p.close()
			p.worker = &warpProcess{}
			p.worker.sent.Store(100 * warpProgressBytes)
			other := &warpProcess{}
			var once atomic.Bool
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
				if once.CompareAndSwap(false, true) {
					switch tc {
					case "small":
						p.worker.sent.Add(warpProgressBytes - 1)
					case "other":
						other.sent.Add(warpProgressBytes)
					case "exit":
						p.worker.sent.Add(warpProgressBytes)
						time.AfterFunc(300*time.Millisecond, cancel)
					}
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			start := time.Now()
			if p.confirm(ctx, 150*time.Millisecond) || time.Since(start) > time.Second {
				t.Fatal("unbounded or false success")
			}
			if tc == "exit" && ctx.Err() == nil {
				t.Fatal("did not allow grace")
			}
		})
	}
}

// Fail all probe destinations immediately. Only client traffic from the
// current generation can contradict those failures, never attest WARP.
func TestWarpTrafficDecision(t *testing.T) {
	for _, scenario := range []string{"download", "mixed", "stale", "other", "idle", "upload", "partial", "recovered", "stopped", "fallback"} {
		t.Run(scenario, func(t *testing.T) {
			w := &warpProcess{fallback: scenario == "fallback"}
			p := newWarpProbe("127.0.0.1:1")
			defer p.close()
			p.worker = w
			p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
			var h warpHealth
			other := &warpProcess{}
			for cycle := 0; cycle < 3; cycle++ {
				if scenario == "stale" {
					w.received.Add(1 << 20)
				}
				if h.update(p.check(context.Background(), nil, false, false), "GB", false) {
					t.Fatal("premature withdrawal")
				}
				keep := true
				switch scenario {
				case "idle", "stale":
					keep = false
				case "other":
					other.received.Add(1 << 20)
					keep = false
				case "upload":
					w.sent.Add(1 << 20)
					keep = false
				case "partial":
					w.received.Add(1 << 20)
					w.failed.Add(5)
					keep = cycle == 0
				case "mixed":
					w.received.Add(1 << 20)
					w.opened.Add(1)
					w.failed.Add(5)
				case "recovered":
					w.received.Add(1 << 20)
					if cycle == 1 {
						w.opened.Add(1)
					} else {
						w.failed.Add(1)
					}
				case "stopped":
					if cycle == 0 {
						w.received.Add(1 << 20)
					} else {
						keep = false
					}
				case "fallback":
					w.received.Add(1 << 20)
					keep = false
				default:
					w.received.Add(1 << 20)
				}
				s := p.check(context.Background(), nil, false, true)
				replace := h.update(s, "GB", false)
				degraded := cycle == 2 && (scenario == "download" || scenario == "mixed" || scenario == "recovered")
				if degraded {
					keep = false
				}
				partial := degraded || (scenario == "partial" && cycle > 0)
				if s.degraded != degraded {
					t.Fatal("wrong sustained failure evidence", s)
				}
				if s.up || s.verified || s.partial != partial || s.forwarding != (keep || partial) || replace == keep {
					t.Fatalf("cycle=%d keep=%t state=%+v replace=%t", cycle, keep, s, replace)
				}
				if replace {
					break
				}
			}
		})
	}
}

func TestWarpIndependentConfirmation(t *testing.T) {
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.country.is" && r.Method == "HEAD" {
			return probeOK(), nil
		}
		return nil, context.DeadlineExceeded
	})
	if p.check(context.Background(), nil, false, false).up {
		t.Fatal("unexpected primary success")
	}
	s := p.check(context.Background(), nil, false, true)
	if !s.up || s.verified || s.country != "" {
		t.Fatalf("independent HTTPS result: %+v", s)
	}
}

func TestWarpPartialRecovery(t *testing.T) {
	w := &warpProcess{}
	old := warpState{forwarding: true, partial: true}
	next := warpState{up: true, verified: true, country: "US"}
	if promote(w, old, next, "GB") {
		t.Fatal("partial failure relaxed geography")
	}
	next.country = "GB"
	if !promote(w, old, next, "GB") {
		t.Fatal("verified replacement blocked")
	}
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = w
	p.client.Transport = probeFixture(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	if !p.stillNeedsReplacement(context.Background(), old) {
		t.Fatal("no new connections or HTTPS")
	}
	w.opened.Add(1)
	if p.stillNeedsReplacement(context.Background(), old) {
		t.Fatal("missed client recovery")
	}
	p.last = p.sample()
	p.client.Transport = probeFixture(func(*http.Request) (*http.Response, error) { return probeOK(), nil })
	if p.stillNeedsReplacement(context.Background(), old) {
		t.Fatal("missed HTTPS recovery")
	}
}

// Each client receives less than one progress threshold and stays open.
// Only aggregate downstream traffic can explain the two failed probes.
func TestWarpSmallConcurrentFlows(t *testing.T) {
	w := &warpProcess{done: make(chan struct{})}
	defer close(w.done)
	f := &warpFront{}
	f.switchWorker(w)
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = w
	p.client.Transport = probeFixture(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	var h warpHealth
	ctx := context.Background()
	if h.update(p.check(ctx, w.done, false, false), "GB", false) {
		t.Fatal("early withdrawal")
	}
	payload := make([]byte, 4096)
	for i := 0; i < 100; i++ {
		a, c := relayPair(t)
		b, z := relayPair(t)
		current := f.acquire()
		go func() { defer f.release(current); current.relayWarp(c, c, b) }()
		if _, err := z.Write(payload); err != nil || readN(a, len(payload)) == nil {
			t.Fatal("relay failed", i)
		}
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	for w.received.Load() < 100*4096 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	s := p.check(ctx, w.done, false, true)
	if h.update(s, "GB", false) || s.up || !s.forwarding || w.received.Load() != 100*4096 || w.sent.Load() != 0 {
		t.Fatalf("received=%d state=%+v", w.received.Load(), s)
	}
	if next := f.acquire(); next != w {
		t.Fatal("lost admission")
	} else {
		f.release(next)
	}
}
