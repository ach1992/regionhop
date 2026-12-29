package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWarpRecovery(t *testing.T) {
	var h warpHealth
	wrong := warpState{up: true, verified: true, country: "FR"}
	right := warpState{up: true, verified: true, country: "NL"}
	unknown := warpState{up: true, verified: true}
	if h.update(wrong, "NL", true) || h.update(unknown, "NL", true) || h.update(wrong, "NL", true) || !h.update(wrong, "NL", true) {
		t.Fatal("drift confirmation")
	}
	if h.update(right, "NL", true) || h.update(warpState{}, "NL", false) || !h.update(warpState{}, "NL", false) {
		t.Fatal("loss confirmation")
	}
	p := &warpProcess{}
	if promote(p, wrong, wrong, "NL") || promote(p, wrong, unknown, "NL") || !promote(p, wrong, right, "NL") || !promote(p, warpState{}, unknown, "NL") || promote(nil, warpState{}, warpState{up: true}, "NL") {
		t.Fatal("connectivity-first switch")
	}
}
func TestWarpJournal(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	defer log.SetOutput(old)
	log.SetOutput(&out)
	warpNotice("ListeningSocksProxyPort", "port", 19001)
	if n, ok := parseNoticeLine(out.String()); !ok || n.Data.Port != 19001 {
		t.Fatal(out.String())
	}
	warpNotice("Tunnels", "count", 0)
	warpNotice("ConnectedServerRegion", "serverRegion", "NL")
	warpNotice("Tunnels", "count", 1)
	if s, r, ok := scanNotices(out.String()); !ok || s != "active" || r != "NL" {
		t.Fatal(out.String())
	}
}
func TestWarpConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nl.json")
	l := Tunnel{Name: "nl", Region: "NL", SocksPort: 19001, Access: accessAllowlist, AllowedCIDRs: []string{"192.0.2.0/24"}, AuthRequired: true, SocksUsername: "u", SocksPassword: "p", Protocols: []string{"socks5"}}
	body, err := renderTunnelConfig(dir, l, psiphonCreds{})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	o, err := readWarpOptions(path, filepath.Join(dir, "key"), dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &warpFront{location: o.location}
	local := netip.MustParseAddr("127.0.0.1")
	if !f.allowed(netip.MustParseAddr("192.0.2.10"), local) || f.allowed(netip.MustParseAddr("198.51.100.1"), local) || !o.location.AuthRequired {
		t.Fatal("access")
	}
	if _, err = o.candidate(context.Background(), func(context.Context) (string, func(), error) {
		t.Fatal("bootstrap without identity")
		return "", nil, nil
	}, false); err == nil {
		t.Fatal("missing identity")
	}
}
func TestWarpDatagram(t *testing.T) {
	for _, bad := range [][]byte{nil, {0, 0, 1, 1, 1, 1, 1, 1, 0, 53}, {0, 0, 0, 1, 1, 1, 1}, {0, 0, 0, 3, 255, 1, 2}} {
		if validDatagram(bad) {
			t.Fatal("invalid datagram")
		}
	}
	if !validDatagram([]byte{0, 0, 0, 1, 1, 1, 1, 1, 0, 53, 1}) {
		t.Fatal("DNS")
	}
	if socksAddress(strings.NewReader(""), 3) != nil {
		t.Fatal("truncated")
	}
}
func TestWarpFront(t *testing.T) {
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("Linux ss required")
	}
	listen := func() *net.TCPListener {
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	front, back := listen(), listen()
	f := &warpFront{location: Tunnel{Access: accessLocal, AuthRequired: true, SocksUsername: "test", SocksPassword: "secret"}}
	self, _ := os.FindProcess(os.Getpid())
	p := &warpProcess{cmd: &exec.Cmd{Process: self}, addr: back.Addr().String(), done: make(chan struct{})}
	if !p.pinListener(context.Background()) {
		t.Fatal("listener pin")
	}
	f.switchWorker(p)
	go func() {
		for {
			c, e := front.AcceptTCP()
			if e != nil {
				return
			}
			go f.handle(c)
		}
	}()
	go func() {
		c, err := back.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if !bytes.Equal(readN(c, 3), []byte{5, 1, 0}) {
			return
		}
		c.Write([]byte{5, 0})
		h := readN(c, 4)
		if h == nil || h[1] != 1 || socksAddress(c, h[3]) == nil {
			return
		}
		c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
		io.Copy(c, c)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, pass := range []string{"", "wrong", "secret"} {
		e := proxyEndpoint{Address: front.Addr().String()}
		if pass != "" {
			e.Username = "test"
			e.Password = pass
		}
		c, err := socks5Connect(ctx, e, "example.org", 80)
		if pass != "secret" {
			if err == nil {
				c.Close()
				t.Fatal("auth bypass")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte("test"))
		if string(readN(c, 4)) != "test" {
			t.Fatal("relay")
		}
		// Simulate a timed-out confirmation while this SOCKS flow is live.
		probe := newWarpProbe(p.addr)
		defer probe.close()
		probe.worker = p
		probe.client.Transport = probeFixture(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		if probe.confirm(ctx, 100*time.Millisecond) {
			t.Fatal("false health")
		}
		old := f.switchWorker(nil)
		if old != p || old.drained == nil || f.acquire() != nil {
			t.Fatal("withdrawal lost session or admitted new work")
		}
		finished := make(chan struct{})
		go func() { old.waitSessions(ctx); close(finished) }()
		next := &warpProcess{}
		f.switchWorker(next)
		if f.acquire() != next {
			t.Fatal("new session used retired engine")
		}
		f.release(next)
		c.Write([]byte("live"))
		if string(readN(c, 4)) != "live" {
			t.Fatal("old flow interrupted")
		}
		select {
		case <-finished:
			t.Fatal("engine retired early")
		default:
		}
		c.Close()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Fatal("engine retained after last flow")
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
	}
}

func TestWarpStalledWorker(t *testing.T) {
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("Linux ss required")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	self, _ := os.FindProcess(os.Getpid())
	p := &warpProcess{cmd: &exec.Cmd{Process: self}, addr: l.Addr().String(), done: make(chan struct{})}
	if !p.pinListener(context.Background()) {
		t.Fatal("listener pin")
	}
	// TCP connects, but a frozen engine never completes method selection.
	start := time.Now()
	if c, e := p.connectLocal(context.Background()); e == nil {
		c.Close()
		t.Fatal("accepted stalled worker")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("local negotiation waited for WAN timeout")
	}
}

func TestWarpDrainShutdown(t *testing.T) {
	for _, exit := range []bool{false, true} {
		f := &warpFront{}
		p := &warpProcess{done: make(chan struct{})}
		f.switchWorker(p)
		a, b := f.acquire(), f.acquire()
		f.switchWorker(nil)
		f.release(a)
		select {
		case <-p.drained:
			t.Fatal("second session dropped")
		default:
		}
		ctx, cancel := context.WithCancel(context.Background())
		finished := make(chan struct{})
		go func() { p.waitSessions(ctx); close(finished) }()
		if exit {
			close(p.done)
		} else {
			cancel()
		}
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Error("shutdown blocked")
		}
		cancel()
		f.release(b)
	}
}
