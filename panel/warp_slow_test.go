package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlowCacheConnect(t *testing.T) {
	for _, scenario := range []string{"late-ip", "fast-host", "cancel", "host-refused", "both-fail"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			self, _ := os.FindProcess(os.Getpid())
			p := &warpProcess{cmd: &exec.Cmd{Process: self}, addr: l.Addr().String(), done: make(chan struct{})}
			ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
			if !p.pinListener(ctx) {
				t.Fatal("pin")
			}
			p.resetDNS(warpState{})
			defer p.closeDNS()
			c := p.dns.Load()
			end := time.Now().Add(time.Minute)
			c.entries["a.example"] = dnsEntry{netip.MustParseAddr("192.0.2.1"), end, end}
			req := append([]byte{5, 1, 0, 3, 9}, []byte("a.example")...)
			req = append(req, 1, 187)
			var wg sync.WaitGroup
			defer func() { cancel(); l.Close(); wg.Wait() }()
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					conn, e := l.Accept()
					if e != nil {
						return
					}
					wg.Add(1)
					go func() {
						defer wg.Done()
						defer conn.Close()
						conn.SetDeadline(time.Now().Add(8 * time.Second))
						if readN(conn, 3) == nil {
							return
						}
						conn.Write([]byte{5, 0})
						h := readN(conn, 4)
						if h == nil || socksAddress(conn, h[3]) == nil {
							return
						}
						delay := 3600 * time.Millisecond
						code := byte(0)
						if h[3] == 3 {
							if scenario == "fast-host" {
								delay = 0
							}
							if scenario == "host-refused" || scenario == "both-fail" {
								delay = 0
								code = 5
							}
						}
						if scenario == "both-fail" && h[3] == 1 {
							code = 4
						}
						select {
						case <-ctx.Done():
							return
						case <-time.After(delay):
						}
						conn.Write([]byte{5, code, 0, 1, 127, 0, 0, 1, 0, 80, h[3]})
					}()
				}
			}()
			b, e := p.connectLocal(ctx)
			if e != nil {
				t.Fatal(e)
			}
			start := time.Now()
			if scenario == "cancel" {
				timer := time.AfterFunc(3200*time.Millisecond, cancel)
				defer timer.Stop()
			}
			up, r, e := p.requestTCP(ctx, b, req)
			if scenario == "cancel" {
				if e != context.Canceled || up != nil || len(c.entries) != 1 {
					t.Fatal(e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			defer up.Close()
			elapsed := time.Since(start)
			t.Log("elapsed", elapsed)
			if scenario == "both-fail" {
				if r[1] != 5 || len(c.entries) != 0 {
					t.Fatal("expected hostname refusal and eviction")
				}
				return
			}
			want := "\x01"
			if scenario == "fast-host" {
				want = "\x03"
			}
			if r[1] != 0 || string(readN(up, 1)) != want || elapsed > 5*time.Second || len(c.entries) != 1 {
				t.Fatal("discarded viable cached CONNECT")
			}
		})
	}
}
func TestFreshDespiteWorkingPool(t *testing.T) {
	var count atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"}, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		if count.Add(1) > 1 {
			return nil, net.ErrClosed
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	p := &warpProbe{client: &http.Client{Transport: tr}}
	defer p.close()
	ctx := context.Background()
	if !probeReachability(ctx, p.client, time.Second, time.Second, "example.com") {
		t.Fatal("setup")
	}
	p.nextFresh = time.Now().Add(time.Minute)
	if !p.check(ctx, nil, false, false).up || count.Load() != 1 {
		t.Fatal("discarded healthy pooled connection early")
	}
	p.nextFresh = time.Now().Add(-time.Second)
	if p.check(ctx, nil, false, false).up {
		t.Fatal("pooled success masked broken fresh connections")
	}
}
