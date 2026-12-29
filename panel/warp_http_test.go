package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Fake the engine at its SOCKS boundary. The test domain never resolves
// locally, and no request can reach an external host during these tests.
func TestWarpHTTPWire(t *testing.T) {
	if _, err := exec.LookPath("ss"); err != nil {
		t.Skip("Linux ss required")
	}
	listen := func() net.Listener {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	front, back := listen(), listen()
	self, _ := os.FindProcess(os.Getpid())
	p := &warpProcess{cmd: &exec.Cmd{Process: self}, addr: back.Addr().String(), done: make(chan struct{})}
	if !p.pinListener(context.Background()) {
		t.Fatal("listener pin")
	}
	f := &warpFront{location: Tunnel{Access: accessLocal, AuthRequired: true, SocksUsername: "alice", SocksPassword: "p:ss"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.serveHTTP(ctx, front) }()
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:p:ss"))
	request := func(line, cred string, status int, early string) {
		t.Helper()
		c, err := net.DialTimeout("tcp4", front.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprintf(c, "%s HTTP/1.1\r\nHost: fixture\r\nProxy-Authorization: %s\r\nConnection: close\r\n\r\n%s", line, cred, early)
		reader := bufio.NewReader(c)
		r, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		if r.StatusCode != status {
			t.Fatalf("%s gave %d, expected %d", line, r.StatusCode, status)
		}
		if status == 407 && r.Header.Get("Proxy-Authenticate") == "" {
			t.Fatal("no challenge")
		}
		if status == 200 {
			if early != "" {
				if string(readN(reader, len(early))) != early {
					t.Fatal("lost buffered data")
				}
			} else {
				b, e := io.ReadAll(r.Body)
				if e != nil || string(b) != "ok" {
					t.Fatalf("forward body: %q %v", b, e)
				}
			}
		}
	}
	request("CONNECT test.invalid:443", "", 407, "")
	request("GET http://test.invalid/", "Basic YTpi", 407, "")
	request("GET /direct/http://test.invalid", auth, 400, "")
	request("GET http://user@test.invalid/", auth, 400, "")
	request("GET https://test.invalid/", auth, 400, "")
	request("GET http://test.invalid/", auth, 502, "")
	request("CONNECT test.invalid:443", auth, 502, "")
	f.switchWorker(p)
	served := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			c, err := back.Accept()
			if err != nil {
				served <- err
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(4 * time.Second))
			if string(readN(c, 3)) != "\x05\x01\x00" {
				served <- fmt.Errorf("expected anonymous local SOCKS")
				return
			}
			c.Write([]byte{5, 0})
			if string(readN(c, 4)) != "\x05\x01\x00\x03" || string(socksField(c)) != "test.invalid" {
				served <- fmt.Errorf("bad target or local DNS resolution")
				return
			}
			port := string(readN(c, 2))
			c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
			switch port {
			case "\x00\x50":
				r, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					served <- err
					return
				}
				defer r.Body.Close()
				if r.Host != "test.invalid" || r.RequestURI != "/path?q=x" || r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Forwarded-For") != "" {
					served <- fmt.Errorf("request leak or invalid URL")
					return
				}
				fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
			case "\x01\xbb":
				e := readN(c, 4)
				if !strings.EqualFold(string(e), "ping") {
					served <- fmt.Errorf("lost early data")
					return
				}
				c.Write(e)
			default:
				served <- fmt.Errorf("unexpected destination port")
				return
			}
			served <- nil
		}()
	}
	request("GET http://test.invalid/path?q=x", auth, 200, "")
	request("CONNECT test.invalid:443", auth, 200, "ping")
	for i := 0; i < 2; i++ {
		if e := <-served; e != nil {
			t.Fatal(e)
		}
	}
	if p.opened.Load() != 2 {
		t.Fatal("expected one successful setup per request")
	}
	f.switchWorker(nil)
	drained := make(chan struct{})
	go func() { p.waitSessions(ctx); close(drained) }()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP session leaked")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown blocked")
	}
}
