package quality

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T, h http.HandlerFunc) (Budget, Dial, *tls.Config, *atomic.Int64) {
	t.Helper()
	s := httptest.NewTLSServer(h)
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	b := Budget{s.URL, 64 << 10, 32 << 10, 3 * time.Second, 3}
	var dials atomic.Int64
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		dials.Add(1)
		if addr != s.Listener.Addr().String() {
			return nil, fmt.Errorf("unexpected destination")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	return b, dial, &tls.Config{RootCAs: roots}, &dials
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestMeasureSingleAndAggregate(t *testing.T) {
	var received atomic.Int64
	b, dial, tlsConfig, dials := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__down" {
			n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
			w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
			io.CopyN(w, zeros{}, n)
			return
		}
		if r.URL.Path != "/__up" || r.Method != http.MethodPost {
			t.Error("unexpected endpoint")
			w.WriteHeader(404)
			return
		}
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		received.Add(n)
		w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
		w.WriteHeader(204)
	})
	for _, mode := range []Mode{{Download, false}, {Upload, false}, {Download, true}, {Upload, true}} {
		got := measure(context.Background(), b, mode, dial, tlsConfig)
		want := b.DownloadBytes
		if mode.Direction == Upload {
			want = b.UploadBytes
		}
		flows := 1
		if mode.Aggregate {
			flows = b.AggregateFlows
		}
		if !got.OK || got.Mbps == nil || *got.Mbps <= 0 || got.Bytes != want || got.ExpectedBytes != want || got.Completed != flows || got.Flows != flows || got.DurationMs <= 0 {
			t.Fatalf("bad result for %+v: %+v", mode, got)
		}
		if mode.Direction == Upload && got.Confirmation != "receipt" {
			t.Fatal(got)
		}
	}
	if received.Load() != 2*b.UploadBytes || dials.Load() != 2+int64(2*b.AggregateFlows) {
		t.Fatalf("bad budget or flow count: received=%d dials=%d", received.Load(), dials.Load())
	}
}

func TestInvalidTransfersNeverBecomeSpeed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    Mode
		handler http.HandlerFunc
	}{
		{"forbidden", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }},
		{"redirect", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "https://untrusted.invalid/", 302) }},
		{"partial", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", r.URL.Query().Get("bytes"))
			w.Write([]byte("short"))
		}},
		{"wrong-length", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("short")) }},
		{"oversized", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) {
			n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
			w.Header().Set("Transfer-Encoding", "chunked")
			io.CopyN(w, zeros{}, n+1)
		}},
		{"compression", Mode{Download, false}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Write([]byte("fake"))
		}},
		{"missing-receipt", Mode{Upload, false}, func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); w.WriteHeader(200) }},
		{"wrong-receipt", Mode{Upload, false}, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("X-RegionHop-Received-Bytes", "1")
			w.WriteHeader(200)
		}},
		{"timeout", Mode{Download, true}, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, dial, tlsConfig, dials := fixture(t, tc.handler)
			if tc.name == "timeout" {
				b.Timeout = 100 * time.Millisecond
			}
			r := measure(context.Background(), b, tc.mode, dial, tlsConfig)
			if r.OK || r.Mbps != nil || r.Error == "" {
				t.Fatalf("invalid sample accepted: %+v", r)
			}
			if tc.mode.Direction == Upload && (r.Bytes != 0 || r.Confirmation != "") {
				t.Fatalf("failed upload presented as delivered: %+v", r)
			}
			if tc.name == "redirect" && dials.Load() != 1 {
				t.Fatal("redirect followed")
			}
		})
	}
}

func TestBudgetValidation(t *testing.T) {
	for _, origin := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/private", "https://example.com/?url=x", "https://example.com#x", "https://example.com:99999"} {
		b := DefaultBudget()
		b.Origin = origin
		if b.Validate() == nil {
			t.Fatalf("accepted %q", origin)
		}
	}
	b := DefaultBudget()
	b.AggregateFlows = 0
	if b.Validate() == nil {
		t.Fatal("zero flows accepted")
	}
}

type delayedTraceTransport struct{ fail bool }

func (tr delayedTraceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	n, err := io.Copy(io.Discard, req.Body)
	req.Body.Close()
	if err != nil {
		return nil, err
	}
	trace := httptrace.ContextClientTrace(req.Context())
	// Simulate a completed receipt before the asynchronous write callback.
	go func() {
		time.Sleep(5 * time.Millisecond)
		var writeErr error
		if tr.fail {
			writeErr = fmt.Errorf("simulated write failure")
		}
		trace.WroteRequest(httptrace.WroteRequestInfo{Err: writeErr})
	}()
	return &http.Response{StatusCode: 204, Header: http.Header{"X-Regionhop-Received-Bytes": {strconv.FormatInt(n, 10)}}, Body: http.NoBody, Request: req}, nil
}

func TestUploadWaitsForWriteConfirmation(t *testing.T) {
	u, err := url.Parse("https://controlled.example")
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		got := transfer(ctx, &http.Client{Transport: delayedTraceTransport{fail}}, u, Upload, 32768, true)
		cancel()
		if got.n != 32768 || (got.err != nil) != fail {
			t.Fatalf("fail=%v sample=%+v", fail, got)
		}
	}
}

func TestCanceledMeasurementWaitsForDialCleanup(t *testing.T) {
	b := DefaultBudget()
	b.Timeout = 5 * time.Second
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Result, 1)
	go func() {
		done <- Measure(ctx, b, Mode{Direction: Download}, func(ctx context.Context, _ string) (net.Conn, error) {
			close(entered)
			<-ctx.Done()
			<-release // native open cannot always be interrupted immediately
			return nil, ctx.Err()
		})
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("dial not entered")
	}
	cancel()
	select {
	case <-done:
		t.Fatal("measurement returned before actual dial cleanup")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case got := <-done:
		if got.OK || got.Mbps != nil {
			t.Fatal(got)
		}
	case <-time.After(time.Second):
		t.Fatal("cleanup not acknowledged")
	}
}

func TestUploadRejectedAndPartialAccounting(t *testing.T) {
	for _, code := range []int{http.StatusForbidden, http.StatusOK} {
		b, dial, tlsConfig, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			// Reject or prematurely acknowledge without an exact receipt.
			_, _ = io.CopyN(io.Discard, r.Body, 1024)
			w.WriteHeader(code)
		})
		got := measure(context.Background(), b, Mode{Direction: Upload}, dial, tlsConfig)
		if got.OK || got.Mbps != nil || got.Bytes != 0 || got.Confirmation != "" || got.AttemptedBytes <= 0 || got.AttemptedBytes > b.UploadBytes {
			t.Fatalf("unconfirmed upload %+v", got)
		}
	}
}
