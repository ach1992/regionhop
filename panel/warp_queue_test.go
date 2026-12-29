package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"psi-panel/quality"
	"strconv"

	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A closed loopback SOCKS + TLS network. Charge each real POST body to a
// common FIFO at 720 KiB/s. A HEAD waits for the bytes ahead of it only.
// Run with REGIONHOP_QUEUE_LAB=1 go test -v -run TestWarpQueueLab .
func TestWarpQueueLab(t *testing.T) {
	if os.Getenv("REGIONHOP_QUEUE_LAB") != "1" {
		t.Skip("opt-in real-time queue test")
	}
	for _, flows := range []int{0, 1, 4, 8} {
		t.Run(fmt.Sprint(flows), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			size := 1 << 20

			var mu sync.Mutex
			var tail time.Time
			var uploaded atomic.Int64
			var heads atomic.Int32
			enqueued := make(chan struct{}, flows)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var n int64
				if r.Method == http.MethodPost {
					var err error
					n, err = io.Copy(io.Discard, r.Body)
					if err != nil || n <= 0 || n > int64(size) {
						w.WriteHeader(400)
						return
					}
					uploaded.Add(n)
				} else {
					heads.Add(1)
				}
				mu.Lock()
				if now := time.Now(); now.After(tail) {
					tail = now
				}
				tail = tail.Add(time.Duration(n) * time.Second / (720 << 10))
				wait := time.Until(tail)
				mu.Unlock()
				if n > 0 {
					select {
					case enqueued <- struct{}{}:
					default:
					}
				}
				select {
				case <-ctx.Done():
				case <-r.Context().Done():
				case <-time.After(wait):
					w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
					w.WriteHeader(204)
				}
			}))
			defer server.Close()
			defer cancel()
			target := server.Listener.Addr().String()
			addr := fakeSocks(t, map[string]string{"example.com:443": target, "api.country.is:443": target, "www.cloudflare.com:443": target, "upload.test:443": target})
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			client := func() *warpProbe {
				p := newWarpProbe(addr)
				p.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"}
				t.Cleanup(p.close)
				return p
			}
			p := client()
			uploads := client()
			var wg sync.WaitGroup
			if flows == 8 {
				// Use an isolated trust store so the production TLS client can
				// validate the loopback fixture without replacing global roots.
				path := filepath.Join(t.TempDir(), "ca.pem")
				if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
					t.Fatal(err)
				}
				child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestQueueCapacityClient$", "-test.v")
				child.Env = append(os.Environ(), "SSL_CERT_FILE="+path, "RH_QUEUE_ADDR="+addr)
				finished := make(chan error, 1)
				go func() {
					out, err := child.CombinedOutput()
					if err != nil {
						err = fmt.Errorf("%w: %s", err, out)
					}
					finished <- err
				}()
				defer func() {
					if err := <-finished; err != nil {
						t.Error(err)
					}
				}()
			} else {
				for range flows {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for ctx.Err() == nil {
							req, _ := http.NewRequestWithContext(ctx, "POST", "https://upload.test/", bytes.NewReader(make([]byte, size)))
							resp, err := uploads.client.Do(req)
							if err != nil {
								return
							}
							resp.Body.Close()
							if resp.StatusCode != 204 {
								return
							}
						}
					}()
				}
				defer func() { cancel(); wg.Wait() }()
			}
			for range flows {
				select {
				case <-enqueued:
				case <-ctx.Done():
					t.Fatal("no upload")
				}
			}
			start := time.Now()
			var h warpHealth
			s := p.check(ctx, nil, false, false)
			h.update(s, "FR", false)
			if !s.up {
				time.Sleep(warpConfirmDelay)
				s = p.check(ctx, nil, false, true)
				h.update(s, "FR", false)
			}
			t.Logf("flows=%d queued_bytes=%d heads=%d elapsed=%v up=%t misses=%d", flows, uploaded.Load(), heads.Load(), time.Since(start).Round(time.Millisecond), s.up, h.misses)
			if flows == 4 && (heads.Load() < 3 || uploaded.Load() < 5<<20) {
				t.Fatal("missing confirmation or sustained load")
			}
			if !s.up || h.misses != 0 {
				t.Fatal("withdrew reachable exit")
			}
		})
	}
}

func TestQueueCapacityClient(t *testing.T) {
	addr := os.Getenv("RH_QUEUE_ADDR")
	if addr == "" {
		t.Skip("queue subprocess")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("expected loopback")
	}
	b := quality.DefaultBudget()
	b.Origin = "https://example.com"
	r := quality.MeasureWindow(context.Background(), b, quality.Upload, quality.WindowOptions{Flows: 8, Seconds: 5, Limit: 128 << 20}, func(ctx context.Context, _ string) (net.Conn, error) {
		return socks5Connect(ctx, proxyEndpoint{Address: addr}, "upload.test", 443)
	})
	if !r.OK || r.Completed != 8 || r.Confirmation != "receipt" {
		t.Fatalf("%+v", r)
	}
	t.Log(r.Bytes)
}
