package main

import (
	"bytes"
	"context"
	dns "golang.org/x/net/dns/dnsmessage"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheIsolation(t *testing.T) {
	for _, n := range []string{"127.0.0.1", "a..b", "a.K", "a.İ", "localhost", "a\x00.b"} {
		if cacheHost(n) != "" {
			t.Fatal(n)
		}
	}
	if cacheHost("Test.Example.") != "test.example" {
		t.Fatal("canonical name")
	}
	p := &warpProcess{}
	p.resetDNS(warpState{country: "NL", ip: "1.1.1.1"})
	defer p.closeDNS()
	c := p.dns.Load()
	var calls atomic.Int32
	ip := netip.MustParseAddr("192.0.2.1")
	c.lookup = func(context.Context, string) (netip.Addr, time.Duration) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return ip, time.Minute
	}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.get(context.Background(), "one.example") != ip {
				t.Error("lookup failed")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("not coalesced")
	}
	p.resetDNS(warpState{country: "NL", ip: "1.1.1.2"})
	if c.ctx.Err() == nil || p.dns.Load() == c || len(p.dns.Load().entries) != 0 {
		t.Fatal("IP changed")
	}
	q := &warpProcess{}
	q.resetDNS(warpState{country: "NL", ip: "1.1.1.2"})
	defer q.closeDNS()
	if q.dns.Load() == p.dns.Load() {
		t.Fatal("shared cache")
	}
	q.closeDNS()
	q.fallback = true
	q.resetDNS(warpState{})
	if q.dns.Load() != nil {
		t.Fatal("fallback")
	}
}

func TestCacheTTL(t *testing.T) {
	a := dns.MustNewName("a.example.")
	b := dns.MustNewName("b.example.")
	q := dns.Message{Questions: []dns.Question{{Name: a, Type: dns.TypeA, Class: dns.ClassINET}}}
	r := q
	r.Response = true
	r.Answers = []dns.Resource{
		{Header: dns.ResourceHeader{Name: b, Class: dns.ClassINET, TTL: 90}, Body: &dns.AResource{A: [4]byte{192, 0, 2, 1}}},
		{Header: dns.ResourceHeader{Name: a, Class: dns.ClassINET, TTL: 20}, Body: &dns.CNAMEResource{CNAME: b}},
	}
	if ip, ttl := answerA(q, r); ttl != 20*time.Second || ip.String() != "192.0.2.1" {
		t.Fatal(ip, ttl)
	}
	r.ID++
	if ip, _ := answerA(q, r); ip.IsValid() {
		t.Fatal("bad id")
	}
	r.ID--
	r.Truncated = true
	if ip, _ := answerA(q, r); ip.IsValid() {
		t.Fatal("truncated")
	}
}

func TestCacheRefresh(t *testing.T) {
	p := &warpProcess{}
	p.resetDNS(warpState{})
	defer p.closeDNS()
	c := p.dns.Load()
	ip := netip.MustParseAddr("192.0.2.1")
	end := time.Now().Add(time.Minute)
	c.entries["a.example"] = dnsEntry{ip, end, time.Now().Add(-time.Second)}
	var calls atomic.Int32
	c.lookup = func(ctx context.Context, s string) (netip.Addr, time.Duration) {
		calls.Add(1)
		<-ctx.Done()
		return netip.Addr{}, 0
	}
	if got := c.get(context.Background(), "a.example"); got != ip {
		t.Fatal(got)
	}
	c.mu.Lock()
	wait := c.pending["a.example"]
	c.mu.Unlock()
	if wait != nil {
		<-wait
	}
	if c.get(context.Background(), "a.example") != ip || !c.entries["a.example"].refresh.Equal(end) || calls.Load() != 1 {
		t.Fatal("refresh storm")
	}
	c.entries["a.example"] = dnsEntry{ip, time.Now().Add(-time.Second), end}
	c.lookup = func(context.Context, string) (netip.Addr, time.Duration) { return ip, 0 }
	if c.get(context.Background(), "a.example").IsValid() {
		t.Fatal("expired or zero TTL")
	}
}

func TestCacheFallback(t *testing.T) {
	if _, e := exec.LookPath("ss"); e != nil {
		t.Skip("requires ss")
	}
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	self, _ := os.FindProcess(os.Getpid())
	p := &warpProcess{cmd: &exec.Cmd{Process: self}, addr: l.Addr().String(), done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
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
	done := make(chan bool, 1)
	go func() {
		for j, want := range [][]byte{{5, 1, 0, 1, 192, 0, 2, 1, 1, 187}, req} {
			conn, e := l.Accept()
			if e != nil {
				done <- false
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(4 * time.Second))
			readN(conn, 3)
			conn.Write([]byte{5, 0})
			if !bytes.Equal(readN(conn, len(want)), want) {
				done <- false
				return
			}
			conn.Write([]byte{5, byte(1 - j), 0, 1, 0, 0, 0, 0, 0, 0})
		}
		done <- true
	}()
	b, e := p.connectLocal(ctx)
	if e != nil {
		t.Fatal(e)
	}
	up, reply, e := p.requestTCP(ctx, b, req)
	if e != nil {
		t.Fatal(e)
	}
	defer up.Close()
	if reply[1] != 0 || !<-done || len(c.entries) != 0 {
		t.Fatal("failed domain retry")
	}
}
