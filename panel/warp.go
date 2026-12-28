package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type warpProcess struct {
	addr                     string
	cmd                      *exec.Cmd
	done                     chan struct{}
	cleanup                  string
	listenerPath, listenerID string
}

func (p *warpProcess) stop() {
	if p.cleanup != "" {
		defer os.RemoveAll(p.cleanup)
	}
	select {
	case <-p.done:
		return
	default:
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

// Record the exact listening socket once per generation. After connecting,
// verify the same socket is still held. Avoid spawning ss per customer flow.
func (p *warpProcess) pinListener(ctx context.Context) bool {
	_, port, err := net.SplitHostPort(p.addr)
	if err != nil {
		return false
	}
	pid := p.cmd.Process.Pid
	out, err := exec.CommandContext(ctx, "ss", "-H", "-ltnpe", "sport = :"+port).Output()
	if err != nil || !socketOwnersMatch(string(out), pid) {
		return false
	}
	fd := regexp.MustCompile("pid=" + strconv.Itoa(pid) + ",fd=([0-9]+)").FindSubmatch(out)
	inode := regexp.MustCompile("ino:([0-9]+)").FindSubmatch(out)
	if len(fd) != 2 || len(inode) != 2 {
		return false
	}
	p.listenerPath = fmt.Sprintf("/proc/%d/fd/%s", pid, fd[1])
	p.listenerID = "socket:[" + string(inode[1]) + "]"
	return p.ownsListener()
}
func (p *warpProcess) ownsListener() bool {
	select {
	case <-p.done:
		return false
	default:
	}
	id, err := os.Readlink(p.listenerPath)
	return err == nil && id == p.listenerID
}

func (p *warpProcess) dial(ctx context.Context) (*net.TCPConn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", p.addr)
	if err != nil {
		return nil, err
	}
	if !p.ownsListener() {
		c.Close()
		return nil, errUnownedProxy
	}
	return c.(*net.TCPConn), nil
}

func loopAddress() (string, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer l.Close()
	return l.Addr().String(), nil
}

func runChild(dir, addr, exe string, args ...string) (*warpProcess, error) {
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "AETHER_REPROVISION=0"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &warpProcess{addr: addr, cmd: cmd, done: make(chan struct{})}
	go func() { cmd.Wait(); close(p.done) }()
	return p, nil
}

type warpOptions struct {
	core, identity, dir string
	config              map[string]any
	location            Tunnel
}

// Consume the same protected fields as ConsoleClient, never custom engine
// paths or command arguments supplied in imported deployment JSON.
func readWarpOptions(path, identity, core string) (warpOptions, error) {
	var o warpOptions
	b, err := os.ReadFile(path)
	if err != nil {
		return o, err
	}
	var cfg struct {
		EgressRegion, DataRootDirectory, RegionHopSocksAccess, RegionHopSocksListenInterface, RegionHopSocksUsername, RegionHopSocksPassword string
		RegionHopSocksAllowedCIDRs                                                                                                           []string
		LocalSocksProxyPort                                                                                                                  int
		DisableLocalHTTPProxy, DisableLocalSocksProxy, RegionHopHTTPManaged                                                                  bool
	}
	if json.Unmarshal(b, &cfg) != nil || json.Unmarshal(b, &o.config) != nil {
		return o, errors.New("invalid location configuration")
	}
	if cfg.DisableLocalSocksProxy || !cfg.DisableLocalHTTPProxy || cfg.RegionHopHTTPManaged || cfg.LocalSocksProxyPort == 0 || cfg.EgressRegion == "" {
		return o, errors.New("WARP requires a country and a SOCKS-only location")
	}
	name := strings.TrimSuffix(filepath.Base(path), ".json")
	t, err := normalizeLocation(Tunnel{Name: name, Region: cfg.EgressRegion, SocksPort: cfg.LocalSocksProxyPort, Access: cfg.RegionHopSocksAccess, ListenInterface: cfg.RegionHopSocksListenInterface, AllowedCIDRs: cfg.RegionHopSocksAllowedCIDRs, AuthRequired: cfg.RegionHopSocksUsername != "" || cfg.RegionHopSocksPassword != "", SocksUsername: cfg.RegionHopSocksUsername, SocksPassword: cfg.RegionHopSocksPassword}, nil)
	if err != nil {
		return o, err
	}
	if !filepath.IsAbs(cfg.DataRootDirectory) || filepath.Base(cfg.DataRootDirectory) != name || !filepath.IsAbs(core) || !filepath.IsAbs(identity) {
		return o, errors.New("invalid WARP service paths")
	}
	o.location = t
	o.core = core
	o.dir = cfg.DataRootDirectory
	o.identity = identity
	return o, nil
}

type bootstrapProvider func(context.Context) (string, func(), error)

func (o warpOptions) psiphon(ctx context.Context) (string, func(), error) {
	addr, err := loopAddress()
	if err != nil {
		return "", nil, err
	}
	_, raw, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(raw)
	cfg := make(map[string]any)
	for k, v := range o.config {
		if !strings.HasPrefix(strings.ToLower(k), "regionhop") {
			cfg[k] = v
		}
	}
	for k, v := range map[string]any{"LocalSocksProxyPort": port, "ListenInterface": "lo", "RegionHopSocksAccess": "local", "DisableLocalHTTPProxy": true, "TunnelPoolSize": 1, "SplitTunnelOwnRegion": false, "SplitTunnelRegions": []string{}, "EnableLightProxyFallback": false, "EnableLightProxy": false, "DisableTunnels": false, "UseUnixDomainSockets": false} {
		setConfigValue(cfg, k, v)
	}
	f, err := os.CreateTemp("", ".bootstrap-*")
	if err != nil {
		return "", nil, err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(cfg)
	f.Close()
	if err != nil {
		return "", nil, err
	}
	p, err := runChild(o.dir, addr, filepath.Join(o.core, "ConsoleClient"), "-config", f.Name())
	if err != nil {
		return "", nil, err
	}
	for {
		select {
		case <-p.done:
			return "", nil, errors.New("Psiphon exited before bootstrap")
		case <-ctx.Done():
			p.stop()
			return "", nil, ctx.Err()
		case <-time.After(300 * time.Millisecond):
			if listenerOwned(ctx, p.cmd.Process.Pid, port) {
				return "socks5://" + addr, p.stop, nil
			}
		}
	}
}

func (o warpOptions) candidate(ctx context.Context, acquire bootstrapProvider) (*warpProcess, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	identity, err := os.Lstat(o.identity)
	if err != nil || !identity.Mode().IsRegular() || identity.Mode().Perm()&0077 != 0 || identity.Size() == 0 {
		return nil, errors.New("missing or insecure WARP identity")
	}
	via, release, err := acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	dir, err := os.MkdirTemp("", ".handoff-*")
	if err != nil {
		return nil, err
	}
	owned := true
	defer func() {
		if owned {
			os.RemoveAll(dir)
		}
	}()
	key := filepath.Join(dir, "masque.toml")
	data, err := os.ReadFile(o.identity)
	if err != nil {
		return nil, err
	}
	if err = os.WriteFile(key, data, 0600); err != nil {
		return nil, err
	}
	addr, err := loopAddress()
	if err != nil {
		return nil, err
	}
	p, err := runChild(dir, addr, filepath.Join(o.core, "aether"), "--masque-config", key, "--bind", addr, "--h3", "-4", "--turbo", "--handshake-via", via)
	if err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			p.stop()
			return nil, ctx.Err()
		case <-p.done:
			return nil, errors.New("WARP engine exited during handoff")
		case <-time.After(350 * time.Millisecond):
			if state := observe(ctx, p.addr, true); state.verified {
				if p.pinListener(ctx) {
					owned = false
					p.cleanup = dir
					return p, nil
				}
			}
		}
	}
}

type warpState struct {
	up, verified, off bool
	country           string
}

func observe(ctx context.Context, addr string, geo bool) warpState {
	proxy := &url.URL{Scheme: "socks5", Host: addr}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}
	client := http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if geo {
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://www.cloudflare.com/cdn-cgi/trace", nil)
		if res, err := client.Do(req); err == nil {
			b, e := io.ReadAll(io.LimitReader(res.Body, 8192))
			res.Body.Close()
			if e == nil && res.StatusCode == 200 {
				var loc, warp string
				for _, line := range strings.Split(string(b), "\n") {
					k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
					switch k {
					case "loc":
						loc = v
					case "warp":
						warp = v
					}
				}
				if warp == "off" {
					return warpState{off: true}
				}
				if warp == "on" || warp == "plus" {
					if !validRegionCode(loc) {
						loc = ""
					}
					return warpState{up: true, verified: true, country: loc}
				}
			}
		}
	}
	client.Timeout = 1500 * time.Millisecond
	for _, host := range []string{"example.com", "www.cloudflare.com"} {
		req, _ := http.NewRequestWithContext(ctx, "HEAD", "https://"+host+"/", nil)
		if res, err := client.Do(req); err == nil {
			res.Body.Close()
			return warpState{up: true}
		}
	}
	return warpState{}
}

func runWarp(path, identity, core string) error {
	o, err := readWarpOptions(path, identity, core)
	if err != nil {
		return err
	}
	host, err := o.location.localHost()
	if err != nil {
		return err
	}
	if o.location.Access != accessLocal && (o.location.ListenInterface == "" || o.location.ListenInterface == "any") {
		host = ""
	}
	l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(o.location.SocksPort)))
	if err != nil {
		return err
	}
	defer l.Close()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer cancel()
	front := &warpFront{location: o.location, stalled: make(chan *warpProcess, 1)}
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				cancel()
				return
			}
			go front.handle(c.(*net.TCPConn))
		}
	}()
	warpNotice("ListeningSocksProxyPort", "port", o.location.SocksPort)
	warpNotice("Tunnels", "count", 0)
	log.Printf("WARP location %s target %s", o.location.Name, o.location.Region)
	return front.manage(ctx, func(ctx context.Context) (*warpProcess, error) { return o.candidate(ctx, o.psiphon) })
}

// A missing country is not evidence of drift. A reachable tunnel has
// priority over its country, including while a replacement is starting.
type warpHealth struct{ misses, drift int }

func (h *warpHealth) update(s warpState, target string, geo bool) bool {
	if !s.up {
		h.misses++
		return h.misses >= 2
	}
	h.misses = 0
	if geo {
		if s.country == "" || s.country == target {
			h.drift = 0
		} else {
			h.drift++
		}
	}
	return h.drift >= 2
}

func promote(old *warpProcess, current, next warpState, target string) bool {
	return next.up && next.verified && (old == nil || !current.up || next.country == target)
}

func (f *warpFront) manage(ctx context.Context, start func(context.Context) (*warpProcess, error)) error {
	defer func() {
		if p := f.active.Swap(nil); p != nil {
			p.stop()
		}
	}()
	var health warpHealth
	var nextGeo, retry time.Time
	delay := time.Duration(0)
	for ctx.Err() == nil {
		p := f.active.Load()
		var done <-chan struct{}
		stalled := false
		if p != nil {
			done = p.done
		}
		select {
		case <-ctx.Done():
			return nil
		case failed := <-f.stalled:
			if failed != p || p == nil {
				delay = 0
				continue
			}
			// Confirm with a fresh socket. Leave the current path in place while
			// building a replacement, even if the failure was transient.
			if c, err := p.connectLocal(ctx); err == nil {
				c.Close()
				delay = 0
				continue
			}
			health.misses = 2
			stalled = true
		case <-done:
			f.active.Store(nil)
			p.stop()
			warpNotice("Tunnels", "count", 0)
			retry = time.Time{}
			health = warpHealth{}
			delay = 0
			log.Print("WARP exited; restoring")
			continue
		case <-time.After(delay):
		}
		delay = 5 * time.Second
		now := time.Now()
		var state warpState
		if p != nil {
			geo := !now.Before(nextGeo)
			if !p.ownsListener() {
				state.off = true
			} else if !stalled {
				state = observe(ctx, p.addr, geo)
			}
			if state.off {
				f.active.Store(nil)
				p.stop()
				warpNotice("Tunnels", "count", 0)
				health = warpHealth{}
				delay = time.Millisecond
				continue
			}
			if geo && !stalled {
				if state.up {
					warpNotice("ConnectedServerRegion", "serverRegion", state.country)
					warpNotice("Tunnels", "count", 1)
				}
				nextGeo = now.Add(time.Minute)
				if state.up && state.country != "" && state.country != f.location.Region {
					log.Printf("WARP exit %s, requested %s", state.country, f.location.Region)
				}
			}
			if state.up && health.misses >= 2 {
				warpNotice("Tunnels", "count", 1)
			}
			if !health.update(state, f.location.Region, geo) {
				if !state.up {
					delay = 250 * time.Millisecond
				}
				continue
			}
			if !state.up {
				warpNotice("Tunnels", "count", 0)
			}
			if state.up && now.Before(retry) {
				continue
			}
		}
		candidate, err := start(ctx)
		if err != nil {
			log.Printf("WARP bootstrap failed: %v", err)
		} else {
			// Verify again after releasing the temporary provider.
			next := observe(ctx, candidate.addr, true)
			if p != nil && next.country != f.location.Region {
				state = observe(ctx, p.addr, false)
			}
			if candidate.ownsListener() && promote(p, state, next, f.location.Region) {
				f.active.Store(candidate)
				warpNotice("ConnectedServerRegion", "serverRegion", next.country)
				warpNotice("Tunnels", "count", 1)
				log.Printf("WARP serving via %s", next.country)
				if p != nil {
					p.stop()
				}
				health = warpHealth{}
				retry = time.Time{}
				nextGeo = time.Now().Add(time.Minute)
				continue
			}
			candidate.stop()
			log.Print("WARP candidate rejected after provider release")
		}
		if p == nil || !state.up {
			delay = 2 * time.Second
		} else {
			retry = time.Now().Add(time.Minute)
		}
	}
	return nil
}

func warpNotice(kind, key string, value any) {
	b, _ := json.Marshal(map[string]any{"noticeType": kind, "timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), "data": map[string]any{key: value}})
	log.Print(string(b))
}
