package quality

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func poolFixture(t *testing.T, handlers ...http.HandlerFunc) ([]destination, Dial, *tls.Config) {
	t.Helper()
	var pool []destination
	roots := x509.NewCertPool()
	allowed := map[string]bool{}
	for _, h := range handlers {
		s := httptest.NewTLSServer(h)
		t.Cleanup(s.Close)
		roots.AddCert(s.Certificate())
		allowed[s.Listener.Addr().String()] = true
		pool = append(pool, destination{origin: s.URL})
	}
	return pool, func(ctx context.Context, addr string) (net.Conn, error) {
		if !allowed[addr] {
			t.Errorf("untrusted dial %s", addr)
			return nil, context.Canceled
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}, &tls.Config{RootCAs: roots}
}

func TestAutoOrigins(t *testing.T) {
	var attempts, uploads atomic.Int64
	reject := func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.ContentLength > 0 {
			t.Error("spent payload on denied POST")
		}
		w.WriteHeader(403)
	}
	pool, d, c := poolFixture(t, reject, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/backend/garbage.php":
			n, _ := strconv.ParseInt(r.URL.Query().Get("ckSize"), 10, 64)
			if n < 1 || n > 3 {
				t.Errorf("bad size %d", n)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			io.CopyN(w, zeros{}, n<<20)
		case "/backend/empty.php":
			if r.Method != "POST" {
				t.Error("expected POST")
			}
			n, _ := io.Copy(io.Discard, r.Body)
			uploads.Add(n)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	pool[2].libre = true
	b := DefaultBudget()
	for _, mode := range []Mode{{Download, false}, {Download, true}, {Upload, true}} {
		r := measurePool(context.Background(), b, mode, nil, d, pool, c)
		if !r.OK || r.Origin != pool[2].origin || r.Bytes != r.ExpectedBytes || r.Mbps == nil {
			t.Fatal(r)
		}
		if mode.Direction == Upload && (r.Confirmation != "http" || uploads.Load() != b.UploadBytes) {
			t.Fatal(r)
		}
	}
	if attempts.Load() < 3 {
		t.Fatal("missing primary")
	}
	o := WindowOptions{1, 3, 2 << 20}
	r := measurePool(context.Background(), b, Mode{Download, false}, &o, d, pool, c)
	if r.Origin != pool[2].origin || r.Bytes != o.Limit || r.OK || r.Mbps != nil {
		t.Fatal("short window", r)
	}
}
func TestOriginsFailClosed(t *testing.T) {
	var next atomic.Int64
	pool, d, c := poolFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			io.Copy(io.Discard, r.Body)
			return
		}
		w.WriteHeader(429)
	}, func(w http.ResponseWriter, r *http.Request) { next.Add(1); w.WriteHeader(403) })
	b := DefaultBudget()
	run := func(ctx context.Context, m Direction) Result {
		return measurePool(ctx, b, Mode{m, false}, nil, d, pool, c)
	}
	r := run(context.Background(), Upload)
	if r.OK || r.AttemptedBytes != b.UploadBytes || next.Load() != 0 || r.Error != "upload receipt does not match requested bytes" {
		t.Fatal(r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r = run(ctx, Download); r.OK || next.Load() != 0 {
		t.Fatal(r)
	}
	r = run(context.Background(), Download)
	if r.OK || r.Mbps != nil || r.Error != "speed test origin HTTP 403" || next.Load() != 1 {
		t.Fatal(r)
	}
	pool[1].libre = true
	b.DownloadBytes++
	if r = run(context.Background(), Download); r.Origin != pool[0].origin || next.Load() != 1 {
		t.Fatal(r)
	}
	b.Timeout = time.Nanosecond
	if r = run(context.Background(), Download); r.OK || next.Load() != 1 {
		t.Fatal(r)
	}
}

func TestCapacityUploadFallback(t *testing.T) {
	var received atomic.Int64
	pool, d, c := poolFixture(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		received.Add(n)
		if n > 0 {
			time.Sleep(350 * time.Millisecond)
		}
		w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
	})
	opts := WindowOptions{1, 3, 32 << 20}
	r := measurePool(context.Background(), DefaultBudget(), Mode{Upload, false}, &opts, d, pool, c)
	if !r.OK || r.Window == nil || r.Origin != pool[1].origin || r.Confirmation != "receipt" || r.Bytes != received.Load() || r.AttemptedBytes > opts.Limit {
		t.Fatal(r)
	}
}

func TestUploadPreflightRefusal(t *testing.T) {
	for _, code := range []int{405, 411} {
		var first atomic.Int64
		handler := func(w http.ResponseWriter, r *http.Request) {
			n, _ := io.Copy(io.Discard, r.Body)
			w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
			w.WriteHeader(204)
		}
		pool, d, c := poolFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength == 0 {
				w.WriteHeader(code)
				return
			}
			first.Add(r.ContentLength)
			handler(w, r)
		}, handler)
		b := DefaultBudget()
		r := measurePool(context.Background(), b, Mode{Upload, false}, nil, d, pool, c)
		if !r.OK || (code == 405 && (first.Load() != 0 || r.Origin != pool[1].origin)) || (code == 411 && first.Load() != b.UploadBytes) {
			t.Fatal(code, first.Load(), r)
		}
	}
}
