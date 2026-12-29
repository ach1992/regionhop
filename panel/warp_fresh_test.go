package main

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"
)

func TestWarpFreshCycles(t *testing.T) {
	w := &warpProcess{}
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.worker = w
	for i, delay := range []time.Duration{6, 7, 1, 6, 7, 8, 2} {
		w.opened.Add(1)
		w.received.Add(1000)
		p.replyDelay = delay * time.Second
		s := warpState{up: true}
		p.recordCycle(&s)
		if s.silent || s.partial != (i == 5) || s.degraded != s.partial || s.forwarding != s.partial {
			t.Fatalf("sample %d: %+v", i, s)
		}
		if s.degraded {
			w.opened.Add(1)
			if p.resumed(s) {
				t.Fatal("SOCKS alone masked degradation")
			}
			if promote(w, s, warpState{up: true, verified: true, country: "US"}, "SE") {
				t.Fatal("wrong country")
			}
		}
	}
	if p.badCycles != 0 {
		t.Fatal("fresh success did not reset evidence")
	}
}

func TestWarpFreshComparison(t *testing.T) {
	client := func(ok bool) *http.Client {
		return &http.Client{Transport: probeFixture(func(r *http.Request) (*http.Response, error) {
			if ok {
				return probeOK(), nil
			}
			return failingProbe(r)
		})}
	}
	for _, tc := range []struct{ old, next, swap, failed bool }{
		{true, true, false, false}, {true, false, false, false}, {false, true, true, false}, {false, false, false, true},
	} {
		swap, err := compareWarpRoutes(context.Background(), client(tc.old), client(tc.next))
		if swap != tc.swap || (err != nil) != tc.failed {
			t.Fatalf("%+v got %v %v", tc, swap, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if swap, err := compareWarpRoutes(ctx, client(false), client(true)); swap || err == nil {
		t.Fatal("cancelled handoff")
	}
}

func TestWarpFreshCutoverLiveTCP(t *testing.T) {
	old, next := &warpProcess{done: make(chan struct{})}, &warpProcess{}
	f := &warpFront{}
	f.switchWorker(old)
	pinned := f.acquire()
	a, c := relayPair(t)
	b, z := relayPair(t)
	finished := make(chan struct{})
	go func() { defer close(finished); defer f.release(pinned); pinned.relayWarp(c, c, b) }()
	exchange := func(msg string) {
		t.Helper()
		if _, err := a.Write([]byte(msg)); err != nil || string(readN(z, len(msg))) != msg {
			t.Fatal("upstream interrupted")
		}
		if _, err := z.Write([]byte(msg)); err != nil || string(readN(a, len(msg))) != msg {
			t.Fatal("downstream interrupted")
		}
	}
	exchange("before")
	if f.switchWorker(next) != old || f.acquire() != next {
		t.Fatal("new admission")
	}
	f.release(next)
	exchange("after")
	select {
	case <-old.drained:
		t.Fatal("premature retirement")
	default:
	}
	a.Close()
	z.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("session leak")
	}
	select {
	case <-old.drained:
	default:
		t.Fatal("worker retained after close")
	}
}

func TestWarpFreshTimeoutStage(t *testing.T) {
	var out bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&out)
	p := newWarpProbe("127.0.0.1:1")
	defer p.close()
	p.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
		httptrace.ContextClientTrace(r.Context()).TLSHandshakeStart()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if p.confirm(context.Background(), 100*time.Millisecond) || !strings.Contains(out.String(), "stage=tls") || strings.Contains(out.String(), freshProbeHost) {
		t.Fatal("missing or unsafe confirmation diagnostic", out.String())
	}
}
