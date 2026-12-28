package main

import (
	"bytes"
	"context"
	"fmt"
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
	if ip, ttl := answerAddress(q, r); ttl != 20*time.Second || ip.String() != "192.0.2.1" {
		t.Fatal(ip, ttl)
	}
	r.ID++
	if ip, _ := answerAddress(q, r); ip.IsValid() {
		t.Fatal("bad id")
	}
	r.ID--
	r.Truncated = true
	if ip, _ := answerAddress(q, r); ip.IsValid() {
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

func TestConnectivityAAAA(t *testing.T) {
	name := dns.MustNewName(connectivityHost + ".")
	ip := netip.MustParseAddr("2001:db8::42")
	query := dns.Message{Questions: []dns.Question{{Name: name, Class: dns.ClassINET, Type: dns.TypeAAAA}}}
	ans := query
	ans.Response = true
	header := dns.ResourceHeader{Name: name, Class: dns.ClassINET, TTL: 30}
	ans.Answers = []dns.Resource{{Header: header, Body: &dns.AResource{A: [4]byte{1, 2, 3, 4}}}, {Header: header, Body: &dns.AAAAResource{AAAA: ip.As16()}}}
	if got, ttl := answerAddress(query, ans); got != ip || ttl != 30*time.Second {
		t.Fatal(got, ttl)
	}
	ans.Answers = ans.Answers[:1]
	if got, _ := answerAddress(query, ans); got.IsValid() {
		t.Fatal("accepted wrong family")
	}
	for _, s := range []string{"::ffff:192.0.2.1", "::1", "fe80::1", "fc00::1", "ff02::1", "::"} {
		if validProbeIPv6(connectivityHost, netip.MustParseAddr(s)) {
			t.Fatal(s)
		}
	}
	if validProbeIPv6("other.example", ip) || validProbeIPv6("evil."+connectivityHost, ip) {
		t.Fatal("scope")
	}
}

func TestConnectivityPacket(t *testing.T) {
	p := &warpProcess{}
	p.resetDNS(warpState{})
	defer p.closeDNS()
	ip := netip.MustParseAddr("2001:db8::42")
	c := p.dns.Load()
	c.lookup = func(context.Context, string) (netip.Addr, time.Duration) { return ip, time.Minute }
	if c.get(context.Background(), "other.example").IsValid() {
		t.Fatal("unexpected IPv6 cache")
	}
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b, err := net.DialTCP("tcp4", nil, l.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	server, err := l.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	got := make(chan []byte, 1)
	go func() {
		server.SetDeadline(time.Now().Add(2 * time.Second))
		got <- readN(server, 22)
		server.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	}()
	req := append([]byte{5, 1, 0, 3, byte(len(connectivityHost))}, connectivityHost...)
	_, reply, err := p.requestTCP(ctx, b, append(req, 1, 187))
	if err != nil || reply[1] != 0 {
		t.Fatal(err)
	}
	want := append([]byte{5, 1, 0, 4}, ip.AsSlice()...)
	if !bytes.Equal(<-got, append(want, 1, 187)) {
		t.Fatal("bad IPv6 CONNECT")
	}
}

func TestFullCacheRefresh(t *testing.T) {
	p := &warpProcess{}
	p.resetDNS(warpState{})
	defer p.closeDNS()
	c := p.dns.Load()
	ip := netip.MustParseAddr("192.0.2.1")
	c.lookup = func(context.Context, string) (netip.Addr, time.Duration) { return ip, time.Minute }
	for i := 0; i < 1024; i++ {
		c.entries[fmt.Sprint(i)] = dnsEntry{ip, time.Now().Add(time.Minute), time.Now()}
	}
	for _, name := range []string{"0", "1", "2", "new"} {
		c.pending[name] = make(chan struct{})
		c.fill(name, c.pending[name])
		if len(c.entries) != 1024 || c.entries[name].ip != ip {
			t.Fatal(name, len(c.entries))
		}
	}
}
