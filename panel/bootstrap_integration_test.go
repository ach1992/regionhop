package main

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Exercise the actual bundled Xray on both ends, with throwaway credentials.
func localPeer(t *testing.T, method, bin, redirect string) Bootstrap {
	t.Helper()
	addr, e := loopAddress()
	if e != nil {
		t.Fatal(e)
	}
	_, raw, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(raw)
	settings := map[string]any{}
	in := map[string]any{"listen": "127.0.0.1", "port": port, "settings": settings}
	b := Bootstrap{Method: method}
	switch method {
	case "wireguard":
		key := func() (string, string) {
			k, e := ecdh.X25519().GenerateKey(rand.Reader)
			if e != nil {
				t.Fatal(e)
			}
			return base64.StdEncoding.EncodeToString(k.Bytes()), base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
		}
		secret, pub := key()
		client, peer := key()
		in["protocol"] = "wireguard"
		settings["secretKey"] = secret
		settings["noKernelTun"] = true
		settings["address"] = []string{"10.7.0.1/32"}
		settings["peers"] = []any{map[string]any{"publicKey": peer, "allowedIPs": []string{"10.7.0.2/32"}}}
		b.Config = fmt.Sprintf("[Interface]\nPrivateKey=%s\nAddress=10.7.0.2/32\nDNS=1.1.1.1\n[Peer]\nPublicKey=%s\nAllowedIPs=0.0.0.0/0\nEndpoint=%s", client, pub, addr)
	case "xray":
		in["protocol"] = "vless"
		const id = "a5730a3f-f99d-4516-9e4e-d81b94b75cea"
		settings["decryption"] = "none"
		settings["clients"] = []any{map[string]string{"id": id}}
		b.Config = "vless://" + id + "@" + addr + "?encryption=none&type=tcp"
	default:
		in["protocol"] = "http"
		if method == "socks5" {
			in["protocol"] = "socks"
			settings["auth"] = "password"
		}
		settings["accounts"] = []any{map[string]string{"user": "local", "pass": "test"}}
		b.Config = method + "://local:test@" + addr
	}
	dir := t.TempDir()
	out := map[string]any{"protocol": "freedom"}
	if redirect != "" {
		_, s, _ := net.SplitHostPort(redirect)
		p, _ := strconv.Atoi(s)
		out = map[string]any{"protocol": "http", "settings": map[string]any{"servers": []any{map[string]any{"address": "127.0.0.1", "port": p}}}}
	}
	cfg, _ := json.Marshal(map[string]any{"inbounds": []any{in}, "outbounds": []any{out}})
	if e := os.WriteFile(filepath.Join(dir, "server.json"), cfg, 0600); e != nil {
		t.Fatal(e)
	}
	server, e := runChild(dir, addr, bin, "run", "-config", "server.json")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(server.stop)
	select {
	case <-server.done:
		t.Fatal("local peer failed")
	case <-time.After(250 * time.Millisecond):
	}
	return b
}

func TestBootstrapTransport(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("requires XRAY_BIN")
	}
	root := t.TempDir()
	if e := os.Symlink(bin, filepath.Join(root, "xray")); e != nil {
		t.Fatal(e)
	}
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" {
			http.Error(w, "expected CONNECT", 400)
			return
		}
		conn, buf, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		if _, e := http.ReadRequest(buf.Reader); e == nil {
			io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		}
	}))
	defer dst.Close()
	for _, m := range []string{"socks5", "http", "xray", "wireguard"} {
		t.Run(m, func(t *testing.T) {
			b := localPeer(t, m, bin, dst.Listener.Addr().String())
			o := warpOptions{core: root, location: Tunnel{Engine: warpEngine, Warp: &WarpSettings{Bootstrap: b}}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			o.location.Region = "AE"
			helper, warning, e := o.customHelper(ctx, func(context.Context, string, bool) warpState {
				return warpState{country: "FR", off: true}
			})
			if e != nil {
				t.Fatal(e)
			}
			defer helper.stop()
			if warning != "FR" {
				t.Fatal("missing advisory")
			}
			u, _ := url.Parse("socks5://" + helper.addr)
			c := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}, Timeout: 6 * time.Second}
			res, e := c.Get("http://192.0.2.1/")
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if string(body) != "ok" {
				t.Fatal("response mismatch")
			}
			helper.stop()
			if conn, e := net.DialTimeout("tcp", u.Host, time.Second); e == nil {
				conn.Close()
				t.Fatal("helper still active")
			}
		})
	}
}

func TestCustomBootstrapCountryChecks(t *testing.T) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		t.Skip("requires XRAY_BIN")
	}
	dir := t.TempDir()
	if err := os.Symlink(bin, filepath.Join(dir, "xray")); err != nil {
		t.Fatal(err)
	}
	b := localPeer(t, "xray", bin, "127.0.0.1:1")
	for _, tc := range []struct {
		name, target string
		state        warpState
		want         string
		fail         bool
	}{
		{"any", "", warpState{}, "", false},
		{"match", "AE", warpState{country: "AE", off: true}, "", false},
		{"unknown", "AE", warpState{up: true}, "?", false},
		{"unreachable", "AE", warpState{}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := warpOptions{core: dir, location: Tunnel{Region: tc.target, Engine: warpEngine, Warp: &WarpSettings{Bootstrap: b}}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			p, warn, err := o.customHelper(ctx, func(context.Context, string, bool) warpState {
				if tc.target == "" {
					t.Fatal("unexpected country probe")
				}
				return tc.state
			})
			if p != nil {
				defer p.stop()
			}
			if (err != nil) != tc.fail || warn != tc.want || (p == nil) != tc.fail {
				t.Fatalf("warning %q, err %v", warn, err)
			}
		})
	}
}
