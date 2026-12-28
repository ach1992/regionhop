package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (l Tunnel) usesBootstrap() bool {
	m := l.warpSettings().Method
	return m != "direct" && (m != "" || l.Region != "")
}

var errBootstrap = errors.New("bootstrap failed")

type Bootstrap struct {
	Method string `json:"bootstrap,omitempty"`
	Config string `json:"bootstrap_config,omitempty"`
	Group  string `json:"group,omitempty"`
}

func (b Bootstrap) outbound() (map[string]any, error) {
	switch b.Method {
	case "wireguard":
		return wireguardOutbound(b.Config)
	case "xray":
		ob, e := parseV2RayOutbound(b.Config)
		if e != nil {
			return nil, errors.New("invalid Xray share link or outbound JSON")
		}
		proto, _ := ob["protocol"].(string)
		proto = strings.ToLower(strings.TrimSpace(proto))
		ob["protocol"] = proto
		if proto == "direct" || proto == "block" || proto == "" || proto == "freedom" || proto == "blackhole" || proto == "dns" {
			return nil, errors.New("expected an Xray proxy outbound")
		}
		return ob, nil
	case "http", "socks5":
		u, e := url.Parse(b.Config)
		if e != nil || validateUpstreamProxyURL(b.Config) != nil || u.Scheme != b.Method || u.Fragment != "" {
			return nil, errors.New("expected matching proxy URL with host and port")
		}
		port, e := parsePort(u.Port())
		if e != nil {
			return nil, errors.New("invalid proxy port")
		}
		server := map[string]any{"address": u.Hostname(), "port": port}
		if u.User != nil {
			pass, _ := u.User.Password()
			server["users"] = []any{map[string]string{"user": u.User.Username(), "pass": pass}}
		}
		return map[string]any{"protocol": strings.TrimSuffix(b.Method, "5"), "settings": map[string]any{"servers": []any{server}}}, nil
	}
	return nil, errors.New("unknown bootstrap method")
}

func wireguardOutbound(raw string) (map[string]any, error) {
	fields := map[string]string{}
	section := ""
	for _, line := range strings.Split(raw, "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			switch strings.ToLower(line) {
			case "[interface]":
				if section != "" {
					return nil, errors.New("expected one WireGuard interface")
				}
				section = "interface"
			case "[peer]":
				if section != "interface" {
					return nil, errors.New("expected one WireGuard peer after interface")
				}
				section = "peer"
			default:
				return nil, errors.New("unknown WireGuard section")
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if !ok || value == "" {
			return nil, errors.New("invalid WireGuard field")
		}
		switch section + "." + key {
		case "interface.address", "peer.allowedips":
			if fields[key] != "" {
				value = fields[key] + "," + value
			}
		case "interface.privatekey", "interface.mtu", "peer.endpoint", "peer.publickey", "peer.presharedkey", "peer.persistentkeepalive":
		case "interface.dns", "interface.table", "interface.listenport", "interface.fwmark":
			continue
		default:
			return nil, errors.New("unsupported WireGuard directive (hooks are never run)")
		}
		fields[key] = value
	}
	for _, k := range []string{"privatekey", "publickey", "presharedkey"} {
		if k == "presharedkey" && fields[k] == "" {
			continue
		}
		v, e := base64.StdEncoding.DecodeString(fields[k])
		if e != nil || len(v) != 32 {
			return nil, fmt.Errorf("invalid WireGuard %s", k)
		}
	}
	host, port, e := net.SplitHostPort(fields["endpoint"])
	_, pe := parsePort(port)
	if e != nil || host == "" || pe != nil {
		return nil, errors.New("invalid WireGuard endpoint")
	}
	peer := map[string]any{"endpoint": fields["endpoint"], "publicKey": fields["publickey"]}
	if fields["presharedkey"] != "" {
		peer["preSharedKey"] = fields["presharedkey"]
	}
	settings := map[string]any{"secretKey": fields["privatekey"], "peers": []any{peer}, "noKernelTun": true}
	for _, key := range []string{"address", "allowedips"} {
		var addrs []string
		for _, s := range strings.Split(fields[key], ",") {
			s = strings.TrimSpace(s)
			if _, e := netip.ParsePrefix(s); e != nil {
				if _, e := netip.ParseAddr(s); e != nil || key != "address" {
					return nil, fmt.Errorf("invalid WireGuard %s", key)
				}
			}
			addrs = append(addrs, s)
		}
		if key == "address" {
			settings["address"] = addrs
		} else {
			peer["allowedIPs"] = addrs
		}
	}
	for _, key := range []string{"mtu", "persistentkeepalive"} {
		if fields[key] == "" {
			continue
		}
		n, e := strconv.ParseUint(fields[key], 10, 16)
		if e != nil {
			return nil, fmt.Errorf("invalid WireGuard %s", key)
		}
		if key == "mtu" {
			settings["mtu"] = n
		} else {
			peer["keepAlive"] = n
		}
	}
	return map[string]any{"protocol": "wireguard", "settings": settings}, nil
}

// The proxy URL passed on argv contains no credentials. Only a private,
// temporary Xray config holds the remote credentials.
func (o warpOptions) customHelper(ctx context.Context, probe func(context.Context, string, bool) warpState) (*warpProcess, string, error) {
	ob, e := o.location.warpSettings().Bootstrap.outbound()
	if e != nil {
		return nil, "", e
	}
	addr, e := loopAddress()
	if e != nil {
		return nil, "", e
	}
	_, raw, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(raw)
	dir, e := os.MkdirTemp("", ".rh-bootstrap-*")
	if e != nil {
		return nil, "", e
	}
	path := filepath.Join(dir, "proxy.json")
	body, e := json.Marshal(buildXrayConfig(ob, port))
	if e != nil || os.WriteFile(path, body, 0600) != nil {
		os.RemoveAll(dir)
		return nil, "", errors.New("cannot stage bootstrap configuration")
	}
	p, e := runChild(dir, addr, filepath.Join(o.core, "xray"), "run", "-config", path)
	if e != nil {
		os.RemoveAll(dir)
		return nil, "", errors.New("Xray unavailable; repair installation")
	}
	p.cleanup = dir
	for {
		select {
		case <-p.done:
			p.stop()
			return nil, "", errors.New("Xray rejected bootstrap configuration")
		case <-ctx.Done():
			p.stop()
			return nil, "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
			if !p.pinListener(ctx) {
				continue
			}
			os.Remove(path)
			target := o.location.Region
			if target == "" {
				return p, "", nil
			}
			state := probe(ctx, addr, true)
			if !p.ownsListener() {
				p.stop()
				return nil, "", errors.New("bootstrap stopped during verification")
			}
			if state.country == "" && !state.up && !state.off {
				p.stop()
				return nil, "", errors.New("bootstrap connectivity check failed")
			}
			// A provider's IP geolocation is advisory. Verify WARP independently.
			if state.country != target {
				observed := state.country
				if observed == "" {
					observed = "?"
				}
				return p, observed, nil
			}
			return p, "", nil
		}
	}
}
