package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestHTTPConnectProbe(t *testing.T) {
	for _, status := range []int{200, 407} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			done := make(chan error, 1)
			go func() {
				c, err := l.Accept()
				if err != nil {
					done <- err
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					done <- err
					return
				}
				if req.Method != "CONNECT" || req.Host != "fixture.invalid:443" || req.Header.Get("Proxy-Authorization") != "Basic dXNlcjpwYXNz" {
					done <- fmt.Errorf("unexpected CONNECT negotiation")
					return
				}
				// Payload coalesced with response headers must not be lost.
				_, err = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\n\r\nhello", status, http.StatusText(status))
				done <- err
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			conn, err := proxyConnect(ctx, proxyEndpoint{Protocol: "http", Address: l.Addr().String(), Username: "user", Password: "pass"}, "fixture.invalid", 443)
			if status == 200 {
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				b := make([]byte, 5)
				if _, err := io.ReadFull(conn, b); err != nil || string(b) != "hello" {
					t.Fatal("buffered CONNECT payload lost", err)
				}
			} else if err == nil {
				conn.Close()
				t.Fatal("HTTP auth rejection accepted")
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
