package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Upstream: an optional hop every ConsoleClient dials Psiphon's servers
// through, for hosts whose own network blocks or throttles direct
// connections. Psiphon's core supports this natively via UpstreamProxyUrl.
// "proxy" mode points that straight at a SOCKS/HTTP proxy; "v2ray" mode
// runs a bundled Xray (regionhop-upstream.service) with the user's outbound
// and a loopback-only SOCKS inbound, and points UpstreamProxyUrl at that.
var upstreamSettingsPath = "/opt/psi-panel/data/upstream.json"

const (
	upstreamXrayConfig = "/opt/psi-panel/data/upstream-xray.json"
	upstreamUnit       = "regionhop-upstream.service"
	// Outside the tunnels' 19000-19999 range; loopback-only either way.
	upstreamXrayPort = 18999
)

// A variable so tests can point it at a binary in a temp location.
var xrayBinary = "/opt/psi-panel/core/xray"

const (
	upstreamNone  = "none"
	upstreamProxy = "proxy"
	upstreamV2Ray = "v2ray"
)

type upstreamSettings struct {
	Mode     string `json:"mode"`
	ProxyURL string `json:"proxy_url,omitempty"`
	V2Ray    string `json:"v2ray,omitempty"` // share link or Xray outbound JSON
}

func (u upstreamSettings) effectiveProxyURL() string {
	switch u.Mode {
	case upstreamProxy:
		return u.ProxyURL
	case upstreamV2Ray:
		return fmt.Sprintf("socks5://127.0.0.1:%d", upstreamXrayPort)
	}
	return ""
}

func loadUpstream() upstreamSettings {
	s := upstreamSettings{Mode: upstreamNone}
	b, err := os.ReadFile(upstreamSettingsPath)
	if err != nil {
		return s
	}
	if json.Unmarshal(b, &s) != nil || s.Mode == "" {
		s.Mode = upstreamNone
	}
	return s
}

func saveUpstream(s upstreamSettings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(upstreamSettingsPath, b)
}

func normalizeUpstream(s upstreamSettings) (upstreamSettings, error) {
	s.ProxyURL = strings.TrimSpace(s.ProxyURL)
	s.V2Ray = strings.TrimSpace(s.V2Ray)
	switch s.Mode {
	case "", upstreamNone:
		s.Mode = upstreamNone
	case upstreamProxy:
		if s.ProxyURL == "" {
			return s, fmt.Errorf("proxy URL is required")
		}
		if err := validateUpstreamProxyURL(s.ProxyURL); err != nil {
			return s, err
		}
	case upstreamV2Ray:
		if s.V2Ray == "" {
			return s, fmt.Errorf("V2Ray link or config is required")
		}
		if _, err := parseV2RayOutbound(s.V2Ray); err != nil {
			return s, err
		}
	default:
		return s, fmt.Errorf("unknown upstream mode %q", s.Mode)
	}
	return s, nil
}

// applyUpstreamService brings regionhop-upstream.service in line with s:
// writes and syntax-checks the Xray config and (re)starts it in v2ray mode,
// stops and disables it otherwise.
// Return whether service/config mutation was attempted; a validation
// failure before any mutation must not restart the previous upstream.
func applyUpstreamService(s upstreamSettings) (bool, error) {
	if s.Mode != upstreamV2Ray {
		state, err := readServiceRuntime(upstreamUnit)
		if err != nil {
			return false, err
		}
		_, err = os.Stat(upstreamXrayConfig)
		missing := os.IsNotExist(err)
		if err != nil && !missing {
			return false, err
		}
		if missing && !state.running() && state.Enablement == "disabled" {
			return false, nil
		}
		if err = mutateService(upstreamUnit, "disable", "--now"); err != nil {
			return true, err
		}
		if missing {
			return true, nil
		}
		return true, os.Remove(upstreamXrayConfig)
	}
	if _, err := os.Stat(xrayBinary); err != nil {
		return false, fmt.Errorf("Xray is not installed on this server")
	}
	outbound, err := parseV2RayOutbound(s.V2Ray)
	if err != nil {
		return false, err
	}
	body, err := json.MarshalIndent(buildXrayConfig(outbound, upstreamXrayPort), "", "  ")
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(upstreamXrayConfig), "upstream-*.json")
	if err != nil {
		return false, err
	}
	path := tmp.Name()
	defer os.Remove(path)
	_, err = tmp.Write(body)
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return false, err
	}
	if out, err := xrayTest(path); err != nil {
		// Xray config errors can contain the input link/credentials. Retain
		// the stage and exit status without printing the raw configuration.
		return false, fmt.Errorf("Xray rejected the upstream configuration (%v): %s", err, redactUpstreamError(outbound, s.V2Ray, lastLines(out, 3)))
	}
	if err := os.Rename(path, upstreamXrayConfig); err != nil {
		return false, err
	}
	wasRunning := activeLocation(upstreamServiceState())
	if out, err := runSystemctlPrivileged("enable", "--now", upstreamUnit); err != nil {
		return true, wrapErr(out, err)
	}
	if wasRunning {
		if out, err := runSystemctlPrivileged("restart", upstreamUnit); err != nil {
			return true, wrapErr(out, err)
		}
	}
	return true, waitUpstreamListener()
}

func waitUpstreamListener() error {
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		state, err := readServiceRuntime(upstreamUnit)
		if err == nil && state.live() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			c, err := dialOwnedService(ctx, upstreamUnit, state, fmt.Sprintf("127.0.0.1:%d", upstreamXrayPort), readServiceRuntime)
			cancel()
			if err == nil {
				c.Close()
				return nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("upstream service did not open its owned local listener")
}

func redactUpstreamError(outbound map[string]any, input, message string) string {
	if input != "" {
		message = strings.ReplaceAll(message, input, "[redacted input]")
	}
	var visit func(any, bool)
	visit = func(v any, secret bool) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				key := strings.ToLower(k)
				switch key {
				case "id", "uuid", "password", "pass", "user", "username", "email", "privatekey", "publickey", "shortid", "token", "secret", "key", "presharedkey":
					visit(val, true)
				default:
					visit(val, secret)
				}
			}
		case []any:
			for _, val := range x {
				visit(val, secret)
			}
		case string:
			if secret && x != "" {
				message = strings.ReplaceAll(message, x, "[redacted]")
			}
		}
	}
	visit(outbound, false)
	return message
}

// Apply only the upstream setting to each installed config, rather than
// regenerating it from the current global deployment JSON. Preflight every
// config and port before changing the service; restore exact previous
// bytes and restart the previous running units if an application fails.
func (a *app) applyUpstream(s upstreamSettings) error {
	m := a.locations()
	var before serviceRuntime
	var config backupSettingFile
	apply := func(next upstreamSettings) (bool, error) {
		var err error
		before, err = readServiceRuntime(upstreamUnit)
		if err != nil {
			return false, err
		}
		config, err = captureBackupSetting(upstreamXrayConfig)
		if err != nil {
			return false, err
		}
		return applyUpstreamService(next)
	}
	recoverUpstream := func() error {
		return restoreUpstreamRuntime(before, config, func() (serviceRuntime, error) { return readServiceRuntime(upstreamUnit) }, func(args ...string) error { return mutateService(upstreamUnit, args...) }, waitUpstreamListener)
	}
	if err := m.applyUpstreamChange(s, loadUpstream(), apply, recoverUpstream, saveUpstream); err != nil {
		return err
	}
	a.creds.UpstreamProxyURL = s.effectiveProxyURL()
	invalidateRows()
	return nil
}

// Restore the exact file before starting the prior service, and restore
// its runtime and boot state independently of the persisted proxy mode.
func restoreUpstreamRuntime(before serviceRuntime, config backupSettingFile, read func() (serviceRuntime, error), mutate func(...string) error, ready func() error) error {
	if err := mutate("stop"); err != nil {
		return err
	}
	if err := config.restore(); err != nil {
		return err
	}
	if err := reconcileServiceRuntime(before, false, read, mutate); err != nil {
		return err
	}
	if before.running() {
		return ready()
	}
	return nil
}

func (m locationManager) applyUpstreamChange(next, previous upstreamSettings, apply func(upstreamSettings) (bool, error), restoreUpstream func() error, persist func(upstreamSettings) error) error {
	list, err := loadRegistry(m.registry)
	if err != nil {
		return err
	}
	var base struct{ UpstreamProxyUrl string }
	if strings.TrimSpace(m.creds.ConfigJSON) != "" {
		if err := json.Unmarshal([]byte(m.creds.ConfigJSON), &base); err != nil {
			return fmt.Errorf("invalid deployment upstream setting")
		}
	}
	proxyURL := next.effectiveProxyURL()
	if proxyURL == "" {
		proxyURL = base.UpstreamProxyUrl
	}
	type change struct {
		location      Tunnel
		path          string
		before, after []byte
		runtime       serviceRuntime
		written       bool
	}
	var changes []change
	for _, t := range list {
		if !validName(t.Name) {
			return fmt.Errorf("invalid location identity")
		}
		if next.Mode == upstreamV2Ray {
			for _, port := range m.reservedPorts(t) {
				if port == upstreamXrayPort {
					return fmt.Errorf("upstream port %d conflicts with location %s; change that location's port first", port, t.label())
				}
			}
		}
		path := filepath.Join(m.configs, t.Name+".json")
		before, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s config: %w", t.Name, err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(before, &cfg); err != nil || cfg == nil {
			return fmt.Errorf("invalid config for %s", t.Name)
		}
		canonical, _ := json.Marshal(cfg)
		var value any
		if proxyURL != "" {
			value = proxyURL
		}
		setConfigValue(cfg, "UpstreamProxyUrl", value)
		after, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		updated, _ := json.Marshal(cfg)
		if bytes.Equal(canonical, updated) {
			after = before
		}
		state, err := m.runtime(t.Name)
		if err != nil {
			return fmt.Errorf("read %s service: %w", t.Name, err)
		}
		t, err = m.effectiveLocation(t)
		if err != nil {
			return err
		}
		changes = append(changes, change{location: t, path: path, before: before, after: after, runtime: state})
	}
	if next.Mode == upstreamV2Ray && previous.Mode != upstreamV2Ray && !portAvailable(upstreamXrayPort) {
		return fmt.Errorf("upstream listener port %d is unavailable", upstreamXrayPort)
	}
	mutated, err := apply(next)
	if err != nil && !mutated {
		return err
	}
	recoverChange := func(cause error) error {
		var recovery error
		failedConfigs := map[string]bool{}
		for _, c := range changes {
			if c.written {
				if err := writePrivateFile(c.path, c.before); err != nil {
					failedConfigs[c.location.Name] = true
					recovery = errors.Join(recovery, fmt.Errorf("restore %s config: %w", c.location.Name, err))
				}
			}
		}
		if mutated {
			recovery = errors.Join(recovery, restoreUpstream())
		}
		for _, c := range changes {
			if (mutated || c.written) && !failedConfigs[c.location.Name] {
				if e := m.restoreState(c.location, c.runtime, true); e != nil {
					recovery = errors.Join(recovery, fmt.Errorf("restore previous %s: %w", c.location.Name, e))
				}
			}
		}
		if recovery != nil {
			return errors.Join(cause, fmt.Errorf("upstream rollback incomplete: %w", recovery))
		}
		return fmt.Errorf("%w; previous upstream and location configuration restored", cause)
	}
	if err != nil {
		return recoverChange(err)
	}
	for i := range changes {
		c := &changes[i]
		if !bytes.Equal(c.before, c.after) {
			if err := writePrivateFile(c.path, c.after); err != nil {
				return recoverChange(fmt.Errorf("write %s: %w", c.location.Name, err))
			}
			c.written = true
		}
	}
	for _, c := range changes {
		if c.runtime.running() && (mutated || c.written) {
			if err := m.restart(c.location.Name); err != nil {
				return recoverChange(fmt.Errorf("restart %s: %w", c.location.Name, err))
			}
			if err := m.ready(c.location); err != nil {
				return recoverChange(fmt.Errorf("listener readiness %s: %w", c.location.Name, err))
			}
		}
	}
	if err := persist(next); err != nil {
		return recoverChange(fmt.Errorf("save upstream: %w", err))
	}
	return nil
}

func buildXrayConfig(outbound map[string]any, port int) map[string]any {
	return map[string]any{
		"log": map[string]any{"loglevel": "warning"},
		"inbounds": []any{map[string]any{
			"tag": "psiphon-in", "listen": "127.0.0.1", "port": port,
			"protocol": "socks", "settings": map[string]any{"auth": "noauth", "udp": false},
		}},
		"outbounds": []any{outbound},
	}
}

func xrayTest(path string) (string, error) {
	return xrayTestWith(xrayBinary, path)
}

func xrayTestWith(bin, path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "run", "-test", "-c", path).CombinedOutput()
	return string(out), err
}

func upstreamServiceState() string {
	out, _ := runSystemctl("is-active", upstreamUnit)
	return strings.TrimSpace(out)
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}

// parseV2RayOutbound turns a share link (vless/vmess/trojan/ss) or pasted
// Xray JSON (a single outbound object, or a full config with "outbounds")
// into one Xray outbound object tagged "proxy".
func parseV2RayOutbound(in string) (map[string]any, error) {
	in = strings.TrimSpace(in)
	var ob map[string]any
	var err error
	switch {
	case strings.HasPrefix(in, "{"):
		ob, err = outboundFromJSON(in)
	case strings.HasPrefix(in, "vless://"):
		ob, err = parseVLESSOrTrojan(in, "vless")
	case strings.HasPrefix(in, "trojan://"):
		ob, err = parseVLESSOrTrojan(in, "trojan")
	case strings.HasPrefix(in, "vmess://"):
		ob, err = parseVMess(in)
	case strings.HasPrefix(in, "ss://"):
		ob, err = parseShadowsocks(in)
	default:
		return nil, fmt.Errorf("unsupported V2Ray input: paste a vless://, vmess://, trojan:// or ss:// link, or Xray outbound JSON")
	}
	if err != nil {
		return nil, err
	}
	ob["tag"] = "proxy"
	return ob, nil
}

func outboundFromJSON(in string) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(in), &m); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	if obs, ok := m["outbounds"].([]any); ok {
		for _, o := range obs {
			om, ok := o.(map[string]any)
			if !ok {
				continue
			}
			switch om["protocol"] {
			case "freedom", "blackhole", "dns", nil:
				continue
			}
			return om, nil
		}
		return nil, fmt.Errorf("no proxy outbound found in \"outbounds\"")
	}
	if _, ok := m["protocol"].(string); !ok {
		return nil, fmt.Errorf("JSON must be an Xray outbound (with \"protocol\") or a config with \"outbounds\"")
	}
	return m, nil
}

func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("invalid port %q", s)
	}
	return p, nil
}

func parseVLESSOrTrojan(link, proto string) (map[string]any, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, fmt.Errorf("invalid %s link: %w", proto, err)
	}
	if u.User == nil || u.User.Username() == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid %s link: missing id/password or host", proto)
	}
	port, err := parsePort(u.Port())
	if err != nil {
		return nil, err
	}
	q := u.Query()
	var settings map[string]any
	if proto == "vless" {
		user := map[string]any{"id": u.User.Username(), "encryption": firstNonEmpty(q.Get("encryption"), "none")}
		if f := q.Get("flow"); f != "" {
			user["flow"] = f
		}
		settings = map[string]any{"vnext": []any{map[string]any{
			"address": u.Hostname(), "port": port, "users": []any{user},
		}}}
	} else {
		settings = map[string]any{"servers": []any{map[string]any{
			"address": u.Hostname(), "port": port, "password": u.User.Username(),
		}}}
	}
	defaultSec := "none"
	if proto == "trojan" {
		defaultSec = "tls"
	}
	stream := buildStream(streamParams{
		network: firstNonEmpty(q.Get("type"), "tcp"), security: firstNonEmpty(q.Get("security"), defaultSec),
		sni: q.Get("sni"), fp: q.Get("fp"), alpn: q.Get("alpn"), allowInsecure: q.Get("allowInsecure") == "1",
		pbk: q.Get("pbk"), sid: q.Get("sid"), spx: q.Get("spx"),
		path: q.Get("path"), host: q.Get("host"), headerType: q.Get("headerType"),
		serviceName: q.Get("serviceName"), mode: q.Get("mode"), seed: q.Get("seed"),
		defaultHost: u.Hostname(),
	})
	return map[string]any{"protocol": proto, "settings": settings, "streamSettings": stream}, nil
}

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("invalid base64")
}

func parseVMess(link string) (map[string]any, error) {
	raw, err := decodeB64(strings.TrimPrefix(link, "vmess://"))
	if err != nil {
		return nil, fmt.Errorf("invalid vmess link: %w", err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("invalid vmess link: %w", err)
	}
	str := func(k string) string {
		switch x := v[k].(type) {
		case string:
			return x
		case float64:
			return strconv.Itoa(int(x))
		}
		return ""
	}
	if str("add") == "" || str("id") == "" {
		return nil, fmt.Errorf("invalid vmess link: missing address or id")
	}
	port, err := parsePort(str("port"))
	if err != nil {
		return nil, err
	}
	aid, _ := strconv.Atoi(firstNonEmpty(str("aid"), "0"))
	security := "none"
	if t := str("tls"); t == "tls" || t == "reality" {
		security = t
	}
	stream := buildStream(streamParams{
		network: firstNonEmpty(str("net"), "tcp"), security: security,
		sni: str("sni"), fp: str("fp"), alpn: str("alpn"),
		path: str("path"), host: str("host"), headerType: str("type"),
		serviceName: str("path"), defaultHost: str("add"),
	})
	return map[string]any{
		"protocol": "vmess",
		"settings": map[string]any{"vnext": []any{map[string]any{
			"address": str("add"), "port": port,
			"users": []any{map[string]any{"id": str("id"), "alterId": aid, "security": firstNonEmpty(str("scy"), "auto")}},
		}}},
		"streamSettings": stream,
	}, nil
}

// ss://BASE64(method:password)@host:port#name (SIP002), or the legacy
// ss://BASE64(method:password@host:port)#name.
func parseShadowsocks(link string) (map[string]any, error) {
	body := strings.TrimPrefix(link, "ss://")
	if i := strings.IndexByte(body, '#'); i >= 0 {
		body = body[:i]
	}
	if i := strings.IndexAny(body, "/?"); i >= 0 {
		body = body[:i]
	}
	var method, password, hostport string
	if at := strings.LastIndexByte(body, '@'); at >= 0 {
		userinfo, _ := url.PathUnescape(body[:at])
		hostport = body[at+1:]
		if dec, err := decodeB64(userinfo); err == nil && strings.Contains(string(dec), ":") {
			userinfo = string(dec)
		}
		method, password, _ = strings.Cut(userinfo, ":")
	} else {
		dec, err := decodeB64(body)
		if err != nil {
			return nil, fmt.Errorf("invalid ss link: %w", err)
		}
		cred, hp, ok := strings.Cut(string(dec), "@")
		if !ok {
			return nil, fmt.Errorf("invalid ss link")
		}
		method, password, _ = strings.Cut(cred, ":")
		hostport = hp
	}
	u, err := url.Parse("ss://" + hostport)
	if err != nil || u.Hostname() == "" || method == "" || password == "" {
		return nil, fmt.Errorf("invalid ss link")
	}
	port, err := parsePort(u.Port())
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"protocol": "shadowsocks",
		"settings": map[string]any{"servers": []any{map[string]any{
			"address": u.Hostname(), "port": port, "method": method, "password": password,
		}}},
	}, nil
}

type streamParams struct {
	network, security, sni, fp, alpn string
	allowInsecure                    bool
	pbk, sid, spx                    string
	path, host, headerType           string
	serviceName, mode, seed          string
	defaultHost                      string
}

func buildStream(p streamParams) map[string]any {
	network := p.network
	switch network {
	case "h2":
		network = "http"
	case "splithttp":
		network = "xhttp"
	}
	s := map[string]any{"network": network, "security": p.security}
	switch network {
	case "ws":
		s["wsSettings"] = map[string]any{"path": firstNonEmpty(p.path, "/"), "host": p.host}
	case "grpc":
		s["grpcSettings"] = map[string]any{"serviceName": p.serviceName, "multiMode": p.mode == "multi"}
	case "httpupgrade":
		s["httpupgradeSettings"] = map[string]any{"path": firstNonEmpty(p.path, "/"), "host": p.host}
	case "xhttp":
		x := map[string]any{"path": firstNonEmpty(p.path, "/"), "host": p.host}
		if p.mode != "" {
			x["mode"] = p.mode
		}
		s["xhttpSettings"] = x
	case "http":
		h := map[string]any{"path": firstNonEmpty(p.path, "/")}
		if p.host != "" {
			h["host"] = strings.Split(p.host, ",")
		}
		s["httpSettings"] = h
	case "kcp":
		k := map[string]any{"header": map[string]any{"type": firstNonEmpty(p.headerType, "none")}}
		if p.seed != "" {
			k["seed"] = p.seed
		}
		s["kcpSettings"] = k
	case "tcp":
		if p.headerType == "http" {
			req := map[string]any{"path": []any{firstNonEmpty(p.path, "/")}}
			if p.host != "" {
				req["headers"] = map[string]any{"Host": strings.Split(p.host, ",")}
			}
			s["tcpSettings"] = map[string]any{"header": map[string]any{"type": "http", "request": req}}
		}
	}
	sni := firstNonEmpty(p.sni, p.host, p.defaultHost)
	switch p.security {
	case "tls":
		t := map[string]any{"serverName": sni, "allowInsecure": p.allowInsecure}
		if p.fp != "" {
			t["fingerprint"] = p.fp
		}
		if p.alpn != "" {
			t["alpn"] = strings.Split(p.alpn, ",")
		}
		s["tlsSettings"] = t
	case "reality":
		s["realitySettings"] = map[string]any{
			"serverName": sni, "fingerprint": firstNonEmpty(p.fp, "chrome"),
			"publicKey": p.pbk, "shortId": p.sid, "spiderX": p.spx,
		}
	}
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
