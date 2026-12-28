package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func diagnosticFixture(t *testing.T, protocol string, port int) (*app, *locationFixture, Tunnel, *serviceRuntime) {
	t.Helper()
	f := newLocationFixture(t)
	state := &serviceRuntime{Active: "active", Enablement: "enabled", Invocation: "fixture-invocation", PID: os.Getpid()}
	f.manager.runtime = func(string) (serviceRuntime, error) { return *state, nil }
	input := Tunnel{Name: "diagnostic", Region: "DE", Protocols: []string{protocol}, Access: accessLocal, AuthRequired: true, SocksUsername: "fixture-user", SocksPassword: "fixture-pass"}
	if protocol == "http" {
		input.HTTPPort = port
	} else {
		input.SocksPort = port
	}
	if err := saveRegistry(f.manager.registry, []Tunnel{input}); err != nil {
		t.Fatal(err)
	}
	body, err := renderTunnelConfig(f.manager.data, input, f.manager.creds)
	if err != nil {
		t.Fatal(err)
	}
	if err := installTunnelConfig(f.manager.configs, f.manager.data, input, body); err != nil {
		t.Fatal(err)
	}
	return &app{locationStore: &f.manager, creds: f.manager.creds}, f, input, state
}

// Real loopback TCP sockets; a simulated systemd identity is deliberately
// different from the unrelated listener's actual owning PID.
func TestDiagnosticOwnershipAndStaleEndpoint(t *testing.T) {
	for _, protocol := range []string{"socks5", "http"} {
		t.Run(protocol, func(t *testing.T) {
			l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			a, f, input, state := diagnosticFixture(t, protocol, l.Addr().(*net.TCPAddr).Port)
			state.Active = "inactive"
			if r := a.probeLocation("tcp", input.Name); r.OK {
				t.Fatal("stopped service diagnostic succeeded")
			}
			state.Active = "active"
			state.PID = os.Getpid() + 1
			if r := a.probeLocation("tcp", input.Name); r.OK {
				t.Fatal("unrelated listener diagnostic succeeded")
			}
			// No connection, let alone authentication bytes, is made to
			// the unrelated listener after the ownership preflight.
			l.SetDeadline(time.Now().Add(100 * time.Millisecond))
			if c, err := l.Accept(); err == nil {
				c.Close()
				t.Fatal("unrelated listener received a connection")
			}
			l.SetDeadline(time.Time{})
			state.PID = os.Getpid()
			e, err := a.diagnosticEndpoint(input.Name)
			if err != nil {
				t.Fatal(err)
			}
			// An edit wins the lifecycle lock before an in-flight probe
			// resolves its socket. It must reject the old snapshot.
			a.mu.Lock()
			result := make(chan probeResult, 1)
			started := make(chan struct{})
			go func() { close(started); result <- probeTCP(e) }()
			<-started
			changed := input
			changed.Region = "NL"
			if err := saveRegistry(f.manager.registry, []Tunnel{changed}); err != nil {
				a.mu.Unlock()
				t.Fatal(err)
			}
			body, err := renderTunnelConfig(f.manager.data, changed, f.manager.creds)
			if err != nil {
				a.mu.Unlock()
				t.Fatal(err)
			}
			err = writePrivateFile(filepath.Join(f.manager.configs, input.Name+".json"), body)
			a.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if r := <-result; r.OK {
				t.Fatal("stale diagnostic accepted")
			}
			l.SetDeadline(time.Now().Add(100 * time.Millisecond))
			if c, err := l.Accept(); err == nil {
				c.Close()
				t.Fatal("stale diagnostic connected")
			}
			l.SetDeadline(time.Time{})

			// Intended listener actually receives the configured handshake,
			// and a valid CONNECT is returned without an external provider.
			done := make(chan error, 1)
			go func() {
				c, err := l.Accept()
				if err != nil {
					done <- err
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(5 * time.Second))
				if protocol == "http" {
					req, err := http.ReadRequest(bufio.NewReader(c))
					if err != nil {
						done <- err
						return
					}
					if req.Method != "CONNECT" || req.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(input.SocksUsername+":"+input.SocksPassword)) {
						done <- fmt.Errorf("unexpected HTTP handshake")
						return
					}
					_, err = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
					done <- err
					return
				}
				b := make([]byte, 3)
				if _, err := io.ReadFull(c, b); err != nil {
					done <- err
					return
				}
				if b[0] != 5 || b[1] != 1 || b[2] != 2 {
					done <- fmt.Errorf("unexpected SOCKS method")
					return
				}
				if _, err := c.Write([]byte{5, 2}); err != nil {
					done <- err
					return
				}
				r := bufio.NewReader(c)
				ver, err := r.ReadByte()
				if err != nil {
					done <- err
					return
				}
				readField := func() (string, error) {
					n, err := r.ReadByte()
					if err != nil {
						return "", err
					}
					b := make([]byte, int(n))
					_, err = io.ReadFull(r, b)
					return string(b), err
				}
				u, err := readField()
				if err != nil {
					done <- err
					return
				}
				pw, err := readField()
				if err != nil {
					done <- err
					return
				}
				if ver != 1 || u != input.SocksUsername || pw != input.SocksPassword {
					done <- fmt.Errorf("unexpected SOCKS authentication")
					return
				}
				if _, err := c.Write([]byte{1, 0}); err != nil {
					done <- err
					return
				}
				head := make([]byte, 5)
				if _, err := io.ReadFull(r, head); err != nil {
					done <- err
					return
				}
				if head[0] != 5 || head[1] != 1 || head[3] != 3 {
					done <- fmt.Errorf("unexpected CONNECT")
					return
				}
				if _, err := io.ReadFull(r, make([]byte, int(head[4])+2)); err != nil {
					done <- err
					return
				}
				_, err = c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0})
				done <- err
			}()
			e, err = a.diagnosticEndpoint(input.Name)
			if err != nil {
				t.Fatal(err)
			}
			r := probeTCP(e)
			if !r.OK {
				t.Fatal("owned diagnostic failed", r.Error)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The accepted server socket check is independent of the listening port
// preflight, and rejects a peer held by any other process identity.
func TestAcceptedSocketOwnership(t *testing.T) {
	for _, network := range []string{"tcp4", "tcp6"} {
		t.Run(network, func(t *testing.T) {
			ip := net.IPv4(127, 0, 0, 1)
			if network == "tcp6" {
				ip = net.IPv6loopback
			}
			l, err := net.ListenTCP(network, &net.TCPAddr{IP: ip})
			if err != nil {
				if network == "tcp6" {
					t.Skip("IPv6 loopback unavailable")
				}
				t.Fatal(err)
			}
			defer l.Close()
			c, err := net.Dial(network, l.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			peer, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if owned, err := acceptedSocketOwned(ctx, c, os.Getpid()); err != nil || !owned {
				t.Fatal("owned socket not recognized", err)
			}
			if owned, err := acceptedSocketOwned(ctx, c, os.Getpid()+1); err != nil || owned {
				t.Fatal("unrelated socket recognized", err)
			}
		})
	}
}

func TestDiagnosticConfigMismatch(t *testing.T) {
	a, f, input, _ := diagnosticFixture(t, "http", 17880)
	p := filepath.Join(f.manager.configs, input.Name+".json")
	body, _ := os.ReadFile(p)
	var cfg map[string]any
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["LocalHttpProxyPort"] = 17881
	body, _ = json.Marshal(cfg)
	if err := writePrivateFile(p, body); err != nil {
		t.Fatal(err)
	}
	if _, err := a.diagnosticEndpoint(input.Name); err == nil {
		t.Fatal("mismatched installed config accepted")
	}
}

func TestDiagnosticBatchCancellation(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, _, input, state := diagnosticFixture(t, "socks5", l.Addr().(*net.TCPAddr).Port)
	e, err := a.diagnosticEndpoint(input.Name)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.mu.Lock()
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			c, err := e.guard.dial(ctx, e.Address)
			if c != nil {
				c.Close()
			}
			done <- err
		}()
	}
	cancel()
	a.mu.Unlock()
	for i := 0; i < 8; i++ {
		if err := <-done; err != context.Canceled {
			t.Errorf("dial %d: %v", i, err)
		}
	}
	if !e.guard.valid() {
		t.Fatal("canceled batch invalidated unchanged proxy")
	}
	go func() {
		if c, err := l.Accept(); err == nil {
			defer c.Close()
			io.Copy(io.Discard, c)
		}
	}()
	c, err := e.guard.dial(context.Background(), e.Address)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	state.Invocation = "replacement"
	if e.guard.valid() {
		t.Fatal("service replacement went undetected")
	}
}

func TestDiagnosticInterruptedInspection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ss"), []byte("#!/bin/sh\nexec /bin/sleep 5\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := checkListenerOwner(ctx, os.Getpid(), 12345); err != context.DeadlineExceeded {
		t.Fatalf("interrupted inspection: %v", err)
	}
	if listenerOwned(ctx, os.Getpid(), 12345) {
		t.Fatal("canceled inspection granted access")
	}
}

func TestDiagnosticSlowAcceptDoesNotBlockPanel(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, _, input, _ := diagnosticFixture(t, "socks5", l.Addr().(*net.TCPAddr).Port)
	e, err := a.diagnosticEndpoint(input.Name)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		close(started)
		io.Copy(io.Discard, c)
	}()
	dir := t.TempDir()
	ss, err := exec.LookPath("ss")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$2\" = -tnp ]; then touch " + dir + "/checking; sleep 0.5; fi\nexec " + ss + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ss"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	done := make(chan error, 1)
	go func() {
		c, err := e.guard.dial(context.Background(), e.Address)
		if c != nil {
			c.Close()
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("accept timeout")
	}
	for end := time.Now().Add(time.Second); ; {
		if _, err := os.Stat(dir + "/checking"); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("inspection timeout")
		}
		time.Sleep(time.Millisecond)
	}
	start := time.Now()
	a.mu.Lock()
	a.mu.Unlock()
	wait := time.Since(start)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	t.Log("panel wait", wait)
	if wait > 250*time.Millisecond {
		t.Fatal("blocked unrelated operations")
	}
}
