package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	dns "golang.org/x/net/dns/dnsmessage"
)

type dnsEntry struct {
	ip               netip.Addr
	expires, refresh time.Time
}
type exitDNS struct {
	mu          sync.Mutex
	entries     map[string]dnsEntry
	pending     map[string]chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	lookup      func(context.Context, string) (netip.Addr, time.Duration)
	country, ip string
}

func (p *warpProcess) resetDNS(s warpState) {
	if p.fallback {
		return
	}
	old := p.dns.Load()
	if old != nil && (s.country == "" || s.country == old.country) && (s.ip == "" || s.ip == old.ip) {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &exitDNS{ctx: ctx, cancel: cancel, entries: make(map[string]dnsEntry), pending: make(map[string]chan struct{}), lookup: p.resolveAddress, country: s.country, ip: s.ip}
	if prev := p.dns.Swap(c); prev != nil {
		prev.cancel()
	}
}
func (p *warpProcess) closeDNS() {
	if c := p.dns.Swap(nil); c != nil {
		c.cancel()
	}
}

func cacheHost(host string) string {
	for i := 0; i < len(host); i++ {
		if host[i] >= 128 {
			return ""
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if len(host) > 253 || !strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return ""
	}
	for _, l := range strings.Split(host, ".") {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return ""
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return ""
			}
		}
	}
	return host
}

func (c *exitDNS) get(ctx context.Context, name string) netip.Addr {
	if c == nil || name == "" || c.ctx.Err() != nil || ctx.Err() != nil {
		return netip.Addr{}
	}
	c.mu.Lock()
	now := time.Now()
	e := c.entries[name]
	hit := now.Before(e.expires)
	wait := c.pending[name]
	if wait == nil && len(c.pending) < 32 && (!hit || !now.Before(e.refresh)) {
		wait = make(chan struct{})
		c.pending[name] = wait
		go c.fill(name, wait)
	}
	c.mu.Unlock()
	if hit {
		return e.ip
	}
	if wait == nil {
		return netip.Addr{}
	}
	select {
	case <-ctx.Done():
		return netip.Addr{}
	case <-c.ctx.Done():
		return netip.Addr{}
	case <-wait:
		c.mu.Lock()
		defer c.mu.Unlock()
		e = c.entries[name]
		if c.ctx.Err() == nil && time.Now().Before(e.expires) {
			return e.ip
		}
		return netip.Addr{}
	}
}

func (c *exitDNS) fill(name string, wait chan struct{}) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(c.ctx, 1500*time.Millisecond)
	defer cancel()
	ip, ttl := c.lookup(ctx, name)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(wait)
	delete(c.pending, name)
	if c.ctx.Err() != nil {
		return
	}
	ttl = min(ttl, time.Hour)
	end := start.Add(ttl)
	if ctx.Err() != nil || (!ip.Is4() && !validProbeIPv6(name, ip)) || !ip.IsGlobalUnicast() || ip.IsPrivate() || !time.Now().Before(end) {
		if e, ok := c.entries[name]; ok {
			e.refresh = e.expires
			c.entries[name] = e
		}
		return
	}
	if _, replacing := c.entries[name]; !replacing && len(c.entries) >= 1024 {
		for key, v := range c.entries {
			if !time.Now().Before(v.expires) {
				delete(c.entries, key)
			}
		}
		if len(c.entries) >= 1024 {
			for key := range c.entries {
				delete(c.entries, key)
				break
			}
		}
	}
	c.entries[name] = dnsEntry{ip, end, end.Add(-min(ttl/5, 30*time.Second))}
}

// This connectivity-check hostname has a working IPv6 service on WARP
// exits where IPv4 returns a challenge. Keep other destinations IPv4-first.
const connectivityHost = "cp.cloudflare.com"

func validProbeIPv6(name string, ip netip.Addr) bool {
	return name == connectivityHost && ip.Is6() && !ip.Is4In6() && ip.IsGlobalUnicast() && !ip.IsPrivate()
}

func (p *warpProcess) resolveAddress(ctx context.Context, name string) (netip.Addr, time.Duration) {
	if name == connectivityHost {
		v6, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
		ip, ttl := p.resolveRecord(v6, name, dns.TypeAAAA)
		cancel()
		if validProbeIPv6(name, ip) && ttl > 0 {
			return ip, ttl
		}
	}
	return p.resolveRecord(ctx, name, dns.TypeA)
}

// Resolve only through this generation's owned SOCKS UDP association.
// A failure leaves normal Aether resolution in charge, never the host resolver.
func (p *warpProcess) resolveRecord(ctx context.Context, name string, typ dns.Type) (netip.Addr, time.Duration) {
	var zero netip.Addr
	var id [2]byte
	if _, e := rand.Read(id[:]); e != nil {
		return zero, 0
	}
	qn, e := dns.NewName(name + ".")
	if e != nil {
		return zero, 0
	}
	q := dns.Question{Name: qn, Type: typ, Class: dns.ClassINET}
	msg := dns.Message{Header: dns.Header{ID: binary.BigEndian.Uint16(id[:]), RecursionDesired: true}, Questions: []dns.Question{q}}
	wire, e := msg.Pack()
	if e != nil {
		return zero, 0
	}
	b, e := p.connectLocal(ctx)
	if e != nil {
		return zero, 0
	}
	defer b.Close()
	stop := context.AfterFunc(ctx, func() { b.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	b.SetDeadline(deadline)
	if _, e = b.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); e != nil {
		return zero, 0
	}
	rep := readN(b, 10)
	if rep == nil || !bytes.Equal(rep[:4], []byte{5, 0, 0, 1}) {
		return zero, 0
	}
	u, e := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(rep[8:]))})
	if e != nil {
		return zero, 0
	}
	defer u.Close()
	stopUDP := context.AfterFunc(ctx, func() { u.Close() })
	defer stopUDP()
	u.SetDeadline(deadline)
	hdr := []byte{0, 0, 0, 1, 1, 1, 1, 1, 0, 53}
	if _, e = u.Write(append(hdr, wire...)); e != nil {
		return zero, 0
	}
	buf := make([]byte, 4096)
	n, e := u.Read(buf)
	if e != nil || n <= 10 || n == len(buf) || !bytes.Equal(buf[:10], hdr) {
		return zero, 0
	}
	var ans dns.Message
	if ans.Unpack(buf[10:n]) != nil {
		return zero, 0
	}
	return answerAddress(msg, ans)
}

func answerAddress(query, ans dns.Message) (netip.Addr, time.Duration) {
	var zero netip.Addr
	if len(query.Questions) != 1 || !ans.Response || ans.ID != query.ID || ans.OpCode != 0 || ans.Truncated || ans.RCode != dns.RCodeSuccess || len(ans.Questions) != 1 || ans.Questions[0] != query.Questions[0] {
		return zero, 0
	}
	owner := query.Questions[0].Name.String()
	ttl := uint32(3600)
	for depth := 0; depth < 16; depth++ {
		next := ""
		for _, rr := range ans.Answers {
			if rr.Header.Class != dns.ClassINET || !strings.EqualFold(rr.Header.Name.String(), owner) {
				continue
			}
			switch v := rr.Body.(type) {
			case *dns.CNAMEResource:
				next = v.CNAME.String()
				ttl = min(ttl, rr.Header.TTL)
			case *dns.AResource:
				if query.Questions[0].Type == dns.TypeA {
					return netip.AddrFrom4(v.A), time.Duration(min(ttl, rr.Header.TTL)) * time.Second
				}
			case *dns.AAAAResource:
				if query.Questions[0].Type == dns.TypeAAAA {
					return netip.AddrFrom16(v.AAAA), time.Duration(min(ttl, rr.Header.TTL)) * time.Second
				}
			}
		}
		if next == "" {
			break
		}
		owner = next
	}
	return zero, 0
}

// Only retry before any application bytes or reply have been forwarded.
func (p *warpProcess) requestTCP(ctx context.Context, b *net.TCPConn, req []byte) (conn *net.TCPConn, response []byte, err error) {
	// Count the final client outcome, never a losing cached-IP attempt.
	defer func() {
		if ctx.Err() != nil {
			return
		}
		if err == nil && len(response) > 1 {
			switch response[1] {
			case 0:
				p.opened.Add(1)
				return
			case 2, 5, 7, 8:
				// Destination policy, connection refused or unsupported request.
				// Propagate the original reply without blaming the whole route.
				return
			}
		}
		p.failed.Add(1)
	}()
	var name string
	c := p.dns.Load()
	if c != nil && req[3] == 3 {
		name = cacheHost(string(req[5 : len(req)-2]))
	}
	ip := c.get(ctx, name)
	if ip.IsValid() && p.dns.Load() == c {
		atyp := byte(1)
		if ip.Is6() {
			atyp = 4
		}
		packet := append([]byte{5, 1, 0, atyp}, ip.AsSlice()...)
		packet = append(packet, req[len(req)-2:]...)
		return p.cachedConnect(ctx, c, name, ip, b, packet, req)
	}
	reply := exchangeTCP(ctx, b, req, 10*time.Second)
	if reply == nil {
		b.Close()
		return nil, nil, errors.New("tunnel CONNECT failed")
	}
	return b, reply, nil
}

// Retain a slow cached CONNECT while the normal hostname retry runs.
// Only SOCKS setup is concurrent. No client bytes go to the losing socket.
func (p *warpProcess) cachedConnect(ctx context.Context, c *exitDNS, name string, ip netip.Addr, b *net.TCPConn, packet, req []byte) (*net.TCPConn, []byte, error) {
	type result struct {
		conn  *net.TCPConn
		reply []byte
		err   error
	}
	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, 2)
	go func() { results <- result{b, exchangeTCP(attempt, b, packet, 10*time.Second), nil} }()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	trigger := timer.C
	pending := 1
	var host result
	for {
		select {
		case r := <-results:
			pending--
			if ctx.Err() == nil && r.reply != nil && r.reply[1] == 0 {
				// exchangeTCP has detached this socket from the attempt context.
				cancel()
				if pending != 0 {
					if other := (<-results).conn; other != nil {
						other.Close()
					}
				}
				if host.conn != nil {
					host.conn.Close()
				}
				return r.conn, r.reply, nil
			}
			if r.conn == b {
				b.Close()
				if ctx.Err() == nil {
					c.mu.Lock()
					if c.entries[name].ip == ip {
						delete(c.entries, name)
					}
					c.mu.Unlock()
				}
			} else {
				host = r
			}
		case <-trigger:
		}
		if trigger != nil && ctx.Err() == nil {
			timer.Stop()
			trigger = nil
			pending++
			go func() {
				conn, err := p.connectLocal(attempt)
				var reply []byte
				if err == nil {
					reply = exchangeTCP(attempt, conn, req, 10*time.Second)
				}
				results <- result{conn, reply, err}
			}()
		}
		if pending == 0 {
			break
		}
	}
	if host.reply != nil && ctx.Err() == nil {
		return host.conn, host.reply, nil
	}
	if host.conn != nil {
		host.conn.Close()
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if host.err != nil {
		return nil, nil, host.err
	}
	return nil, nil, errors.New("tunnel CONNECT failed")
}

func exchangeTCP(ctx context.Context, b *net.TCPConn, req []byte, timeout time.Duration) []byte {
	stop := context.AfterFunc(ctx, func() { b.Close() })
	defer stop()
	b.SetDeadline(time.Now().Add(timeout))
	if _, err := b.Write(req); err != nil {
		return nil
	}
	h := readN(b, 4)
	if h == nil || h[0] != 5 || h[2] != 0 {
		return nil
	}
	addr := socksAddress(b, h[3])
	if addr == nil {
		return nil
	}
	return append(h, addr...)
}
