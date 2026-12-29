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
	for _, flows := range []int{0, 1, 8, 15} {
		t.Run(strconv.Itoa(flows), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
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
				worker.relayed.Add(warpProgressBytes)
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
			p.worker.relayed.Store(100 * warpProgressBytes)
			other := &warpProcess{}
			var once atomic.Bool
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
				if once.CompareAndSwap(false, true) {
					switch tc {
					case "small":
						p.worker.relayed.Add(warpProgressBytes - 1)
					case "other":
						other.relayed.Add(warpProgressBytes)
					case "exit":
						p.worker.relayed.Add(warpProgressBytes)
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
