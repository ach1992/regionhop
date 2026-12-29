package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

// Keep the public listener in the service MainPID. Aether speaks anonymous
// SOCKS on loopback only. Never forward the caller's credentials to it.
type warpFront struct {
	location Tunnel
	mu       sync.Mutex
	active   *warpProcess
	stalled  chan *warpProcess
}

// Select and pin in one critical section. Once switched out, an engine
// cannot gain new sessions. Never hold the lock during network operations.
func (f *warpFront) acquire() *warpProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.active != nil {
		f.active.sessions++
	}
	return f.active
}

func (f *warpFront) release(p *warpProcess) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p.sessions--
	if p.sessions == 0 && p.drained != nil {
		close(p.drained)
	}
}

// The manager is the only writer. Callers may wait for old sessions
// independently of replacement startup.
func (f *warpFront) switchWorker(next *warpProcess) *warpProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.active
	f.active = next
	if old != nil && old.sessions > 0 {
		old.drained = make(chan struct{})
	}
	return old
}

func (f *warpFront) allowed(remote, local netip.Addr) bool {
	remote = remote.Unmap()
	if remote.IsLoopback() || f.location.Access == accessPublic {
		return true
	}
	if f.location.Access != accessAllowlist {
		return false
	}
	if remote == local.Unmap() {
		return true
	}
	for _, s := range f.location.AllowedCIDRs {
		if p, err := netip.ParsePrefix(s); err == nil && p.Contains(remote) {
			return true
		}
	}
	return false
}

func readN(r io.Reader, n int) []byte {
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil
	}
	return b
}
func socksField(r io.Reader) []byte {
	n := readN(r, 1)
	if n == nil || n[0] == 0 {
		return nil
	}
	return readN(r, int(n[0]))
}
func (f *warpFront) authenticate(c net.Conn) bool {
	h := readN(c, 2)
	if h == nil || h[0] != 5 {
		return false
	}
	method := byte(0)
	if f.location.AuthRequired {
		method = 2
	}
	if !bytes.Contains(readN(c, int(h[1])), []byte{method}) {
		c.Write([]byte{5, 255})
		return false
	}
	if _, err := c.Write([]byte{5, method}); err != nil {
		return false
	}
	if method == 0 {
		return true
	}
	if !bytes.Equal(readN(c, 1), []byte{1}) {
		return false
	}
	user, pass := socksField(c), socksField(c)
	if subtle.ConstantTimeCompare(user, []byte(f.location.SocksUsername))&subtle.ConstantTimeCompare(pass, []byte(f.location.SocksPassword)) != 1 {
		c.Write([]byte{1, 1})
		return false
	}
	_, err := c.Write([]byte{1, 0})
	return err == nil
}

func (f *warpFront) handle(c *net.TCPConn) {
	defer c.Close()
	if !f.allowed(c.RemoteAddr().(*net.TCPAddr).AddrPort().Addr(), c.LocalAddr().(*net.TCPAddr).AddrPort().Addr()) {
		return
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	if !f.authenticate(c) {
		return
	}
	p := f.acquire()
	if p == nil {
		return
	}
	defer f.release(p)
	b, err := p.connectLocal(context.Background())
	if err != nil {
		p.failed.Add(1)
		// Coalesce concurrent failures. A stale generation cannot trigger a restart.
		select {
		case f.stalled <- p:
		default:
		}
		return
	}
	defer b.Close()
	b.SetDeadline(time.Now().Add(10 * time.Second))
	h := readN(c, 4)
	if h == nil || h[0] != 5 || h[2] != 0 {
		return
	}
	switch h[1] {
	case 1:
		req := socksAddress(c, h[3])
		if req == nil {
			return
		}
		up, reply, err := p.requestTCP(context.Background(), b, append(h, req...))
		if err != nil {
			return
		}
		if up != b {
			defer up.Close()
			b = up
		}
		c.SetWriteDeadline(time.Now().Add(3 * time.Second))
		if _, err = c.Write(reply); err != nil || reply[1] != 0 {
			return
		}
		c.SetDeadline(time.Time{})
		b.SetDeadline(time.Time{})
		p.relayWarp(c, c, b)
	case 3:
		p.warpUDP(c, b, h[3])
	default:
		c.Write([]byte{5, 7, 0, 1, 0, 0, 0, 0, 0, 0})
	}
}

// One association per authenticated control connection. The external UDP
// peer is pinned to its TCP IP and the first accepted UDP source port.
func (p *warpProcess) warpUDP(c, b *net.TCPConn, atyp byte) {
	hint := socksAddress(c, atyp)
	if hint == nil {
		return
	}
	peer := c.RemoteAddr().(*net.TCPAddr).IP
	var portHint int
	if atyp != 3 {
		ip := net.IP(hint[:len(hint)-2])
		if ip.IsUnspecified() || ip.Equal(peer) {
			portHint = int(binary.BigEndian.Uint16(hint[len(hint)-2:]))
		}
	}
	if _, err := b.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	reply := readN(b, 10)
	if reply == nil || !bytes.Equal(reply[:4], []byte{5, 0, 0, 1}) {
		return
	}
	backend, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(binary.BigEndian.Uint16(reply[8:]))})
	if err != nil {
		return
	}
	defer backend.Close()
	ip := c.LocalAddr().(*net.TCPAddr).IP
	client, err := net.ListenUDP("udp", &net.UDPAddr{IP: ip})
	if err != nil {
		return
	}
	defer client.Close()
	family := byte(4)
	if v := ip.To4(); v != nil {
		ip = v
		family = 1
	}
	addr := append([]byte{5, 0, 0, family}, ip...)
	if _, err = c.Write(binary.BigEndian.AppendUint16(addr, uint16(client.LocalAddr().(*net.UDPAddr).Port))); err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	b.SetDeadline(time.Time{})

	done := make(chan struct{}, 4)
	for _, control := range []*net.TCPConn{c, b} {
		go func(conn net.Conn) { readN(conn, 1); done <- struct{}{} }(control)
	}
	go func() {
		defer func() { done <- struct{}{} }()
		buf := make([]byte, 65535)
		var src *net.UDPAddr
		for {
			n, from, err := client.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if !peer.Equal(from.IP) || (portHint != 0 && portHint != from.Port) || !validDatagram(buf[:n]) {
				continue
			}
			if src == nil {
				src = from
				go func(to *net.UDPAddr) {
					defer func() { done <- struct{}{} }()
					buf := make([]byte, 65535)
					for {
						n, err := backend.Read(buf)
						if err != nil {
							return
						}
						if _, err = client.WriteToUDP(buf[:n], to); err != nil {
							return
						}
						p.received.Add(uint64(n))
					}
				}(src)
			}
			if from.Port == src.Port {
				if _, err = backend.Write(buf[:n]); err != nil {
					return
				}
				p.sent.Add(uint64(n))
			}
		}
	}()
	select {
	case <-done:
	case <-p.done:
	}
}

func socksAddress(r io.Reader, atyp byte) []byte {
	switch atyp {
	case 1:
		return readN(r, 6)
	case 4:
		return readN(r, 18)
	case 3:
		n := readN(r, 1)
		if n == nil || n[0] == 0 {
			return nil
		}
		v := readN(r, int(n[0])+2)
		if v != nil {
			return append(n, v...)
		}
	}
	return nil
}
func validDatagram(b []byte) bool {
	if len(b) < 7 || b[0] != 0 || b[1] != 0 || b[2] != 0 {
		return false
	}
	var n int
	switch b[3] {
	case 1:
		n = 10
	case 4:
		n = 22
	case 3:
		if b[4] == 0 {
			return false
		}
		n = 7 + int(b[4])
	default:
		return false
	}
	return len(b) >= n && binary.BigEndian.Uint16(b[n-2:n]) != 0
}

// The anonymous method negotiation runs entirely on loopback. No WAN
// request or geographic lookup is involved in detecting a stuck worker.
func (p *warpProcess) connectLocal(parent context.Context) (*net.TCPConn, error) {
	ctx, cancel := context.WithTimeout(parent, 750*time.Millisecond)
	defer cancel()
	b, err := p.dial(ctx)
	if err != nil {
		return nil, err
	}
	if err = negotiateSocks(ctx, b, proxyEndpoint{}); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}

// Forward buffered CONNECT bytes before reading from the socket. Preserve
// half-closes, but bound the drain after the upstream finishes.
func (p *warpProcess) relayWarp(client *net.TCPConn, input io.Reader, upstream *net.TCPConn) {
	stopped := p.done
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer upstream.CloseWrite()
		// Drain the hijacked reader once before reading from the client socket.
		if buffered, ok := input.(*bufio.Reader); ok {
			n, err := io.CopyN(upstream, buffered, int64(buffered.Buffered()))
			p.sent.Add(uint64(n))
			if err != nil {
				return
			}
			input = client
		}
		copyRelay(upstream, input, &p.sent)
	}()
	received := make(chan struct{})
	go func() { copyRelay(client, upstream, &p.received); client.CloseWrite(); close(received) }()
	select {
	case <-stopped:
		client.Close()
		upstream.Close()
		<-received
		<-done
		return
	case <-received:
	}
	select {
	case <-done:
		return
	case <-time.After(15 * time.Second):
	case <-stopped:
	}
	client.Close()
	upstream.Close()
	<-done
}

// Publish every write, including sparse traffic on long-lived connections.
// Keep small buffers for idle sessions and grow only on sustained transfers.
func copyRelay(dst *net.TCPConn, src io.Reader, counter *atomic.Uint64) {
	buf := make([]byte, 4096)
	tcp, _ := src.(*net.TCPConn)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			written, e := dst.Write(buf[:n])
			counter.Add(uint64(written))
			if e != nil || written != n {
				return
			}
			if n == len(buf) {
				if len(buf) < 64<<10 {
					buf = make([]byte, len(buf)*2)
				} else if tcp != nil && err == nil {
					if spliceRelay(dst, tcp, counter) {
						return
					}
					tcp = nil // No pipe or no kernel support. Keep relaying.
				}
			}
		}
		if err != nil {
			return
		}
	}
}
