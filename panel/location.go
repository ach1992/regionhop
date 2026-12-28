package main

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const (
	accessLocal     = "local"
	accessAllowlist = "allowlist"
	accessPublic    = "public"
)

func validRegion(s string) bool { return s == "" || validRegionCode(s) }

func (t Tunnel) accessMode() string {
	if t.Access == "" {
		return accessLocal
	}
	return t.Access
}

// The pinned Core uses 1–128 maximum-sized SSH packets (32 KiB each).
// Outside that range it silently falls back to its default. Report invalid
// overrides here rather than saving a value which the Core will ignore.
const maxSSHChannelWindowSize = 128

// MAX_TUNNEL_POOL_SIZE in the pinned Core controller. Imported native JSON
// keeps its existing behavior; this is the effective per-Location override.
const maxTunnelPoolSize = 32

// Normalize the input before persistence. A blank password on an unrelated
// edit retains the current password; disabling authentication clears it.
func normalizeLocation(t Tunnel, previous *Tunnel) (Tunnel, error) {
	if err := t.normalizeEngine(previous); err != nil {
		return t, err
	}
	if t.TunnelPoolSize == nil && previous != nil {
		t.TunnelPoolSize = previous.TunnelPoolSize
	}
	if t.TunnelPoolSize != nil {
		size := *t.TunnelPoolSize
		switch {
		case size == 0:
			t.TunnelPoolSize = nil
		case size < 0 || size > maxTunnelPoolSize:
			return t, fmt.Errorf("tunnel pool size must be 1–%d, or inherit (0)", maxTunnelPoolSize)
		default:
			t.TunnelPoolSize = &size
		}
	}

	if t.Tuning == nil && previous != nil {
		t.Tuning = previous.Tuning
	}
	// Omission was resolved above. Explicit off and the pre-feature nil
	// value render the same native config; store one canonical disabled
	// state so an unchanged form save does not restart a running service.
	if !t.Tuning.Enabled() {
		t.Tuning = nil
	} else {
		copy := *t.Tuning
		t.Tuning = &copy
	}

	if t.SSHChannelWindowSize == nil && previous != nil {
		t.SSHChannelWindowSize = previous.SSHChannelWindowSize
	}
	if t.SSHChannelWindowSize != nil {
		size := *t.SSHChannelWindowSize
		switch {
		case size == 0:
			t.SSHChannelWindowSize = nil
		case size < 0 || size > maxSSHChannelWindowSize:
			return t, fmt.Errorf("SSH channel window must be 1–%d packets, or inherit (0)", maxSSHChannelWindowSize)
		default:
			t.SSHChannelWindowSize = &size
		}
	}
	if t.Smart == nil && previous != nil {
		t.Smart = previous.Smart
	}
	if t.Smart != nil {
		if err := t.Smart.Validate(); err != nil {
			return t, err
		}
		copy := *t.Smart
		t.Smart = &copy
	}
	t.Name = strings.TrimSpace(t.Name)
	t.Region = strings.ToUpper(strings.TrimSpace(t.Region))
	if !validName(t.Name) {
		return t, fmt.Errorf("invalid location name: use lowercase letters, digits and hyphens (1-62 characters)")
	}
	if !validRegion(t.Region) {
		return t, fmt.Errorf("region must be Any or a two-letter region code")
	}
	if t.DisplayName != "" {
		t.DisplayName = strings.TrimSpace(t.DisplayName)
		if !validName(t.DisplayName) {
			return t, fmt.Errorf("invalid location display name")
		}
		if t.DisplayName == t.Name {
			t.DisplayName = ""
		}
	}
	if t.LegacyHTTP != nil {
		if t.Protocols != nil || t.accessMode() != accessLocal || t.AuthRequired {
			return t, fmt.Errorf("legacy HTTP requires an unmanaged local-only location without authentication")
		}
		if t.LegacyHTTP.Port < 0 || t.LegacyHTTP.Port > 65535 || (!t.LegacyHTTP.Enabled && t.LegacyHTTP.Port != 0) {
			return t, fmt.Errorf("invalid legacy HTTP port")
		}
	}
	if t.Protocols != nil {
		seen := map[string]bool{}
		for _, protocol := range t.Protocols {
			if protocol != "socks5" && protocol != "http" {
				return t, fmt.Errorf("invalid proxy protocol")
			}
			seen[protocol] = true
		}
		t.Protocols = []string{}
		for _, protocol := range []string{"socks5", "http"} {
			if seen[protocol] {
				t.Protocols = append(t.Protocols, protocol)
			}
		}
		if len(t.Protocols) == 0 {
			return t, fmt.Errorf("enable at least one proxy protocol")
		}
	}
	if t.SocksPort < 0 || t.SocksPort > 65535 || t.HTTPPort < 0 || t.HTTPPort > 65535 {
		return t, fmt.Errorf("proxy port must be between 1 and 65535, or automatic")
	}
	if t.socksEnabled() {
		if t.SocksPort == 0 && previous != nil && previous.socksEnabled() {
			t.SocksPort = previous.SocksPort
		}
	} else {
		t.SocksPort = 0
	}
	if t.httpEnabled() {
		if t.HTTPPort == 0 && previous != nil && previous.httpEnabled() {
			t.HTTPPort = previous.HTTPPort
		}
	} else {
		t.HTTPPort = 0
	}
	if t.LegacyHTTP != nil && t.LegacyHTTP.Enabled && t.LegacyHTTP.Port > 0 && t.LegacyHTTP.Port == t.SocksPort {
		return t, fmt.Errorf("SOCKS and legacy HTTP must use different ports")
	}
	if t.SocksPort != 0 && t.SocksPort == t.HTTPPort {
		return t, fmt.Errorf("SOCKS and HTTP must use different ports")
	}
	t.Access = t.accessMode()
	switch t.Access {
	case accessLocal:
		t.ListenInterface, t.AllowedCIDRs = "", nil
	case accessAllowlist:
		var cidrs []string
		seen := map[string]bool{}
		for _, raw := range t.AllowedCIDRs {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			p, err := netip.ParsePrefix(raw)
			if err != nil {
				ip, ipErr := netip.ParseAddr(raw)
				if ipErr != nil || ip.Zone() != "" {
					return t, fmt.Errorf("invalid IP address or CIDR in allowlist")
				}
				ip = ip.Unmap()
				p = netip.PrefixFrom(ip, ip.BitLen())
			}
			if !p.IsValid() || p.Addr().Is4In6() || p.Addr().Zone() != "" {
				return t, fmt.Errorf("invalid allowlist address family; use native IPv4 or IPv6 CIDR")
			}
			canonical := p.Masked().String()
			if !seen[canonical] {
				seen[canonical] = true
				cidrs = append(cidrs, canonical)
			}
		}
		if len(cidrs) == 0 {
			return t, fmt.Errorf("allowed IP addresses requires at least one IP or CIDR")
		}
		t.AllowedCIDRs = cidrs
	case accessPublic:
		t.AllowedCIDRs = nil
	default:
		return t, fmt.Errorf("invalid network access policy")
	}
	t.ListenInterface = strings.TrimSpace(t.ListenInterface)
	if t.Access != accessLocal {
		if _, err := t.localHost(); err != nil {
			return t, err
		}
	}
	if !t.AuthRequired {
		t.SocksUsername, t.SocksPassword = "", ""
	} else {
		if t.SocksPassword == "" && previous != nil && previous.AuthRequired {
			t.SocksPassword = previous.SocksPassword
		}
		if t.SocksUsername == "" || t.SocksPassword == "" {
			return t, fmt.Errorf("proxy authentication requires username and password")
		}
		if t.socksEnabled() && (len(t.SocksUsername) > 255 || len(t.SocksPassword) > 255) {
			return t, fmt.Errorf("SOCKS5 username and password must each be at most 255 bytes")
		}
		if t.httpEnabled() && strings.Contains(t.SocksUsername, ":") {
			return t, fmt.Errorf("HTTP Basic authentication username cannot contain a colon")
		}
	}
	return t, nil
}

func (t Tunnel) label() string {
	if t.DisplayName != "" {
		return t.DisplayName
	}
	return t.Name
}
func (t Tunnel) socksEnabled() bool {
	if t.Protocols == nil {
		return true
	} // existing installations
	for _, p := range t.Protocols {
		if p == "socks5" {
			return true
		}
	}
	return false
}
func (t Tunnel) httpEnabled() bool {
	for _, p := range t.Protocols {
		if p == "http" {
			return true
		}
	}
	return false
}
func (t Tunnel) ports() []int {
	var ports []int
	if t.socksEnabled() && t.SocksPort != 0 {
		ports = append(ports, t.SocksPort)
	}
	if t.httpEnabled() && t.HTTPPort != 0 {
		ports = append(ports, t.HTTPPort)
	}
	if t.Protocols == nil && t.LegacyHTTP != nil && t.LegacyHTTP.Enabled && t.LegacyHTTP.Port > 0 && t.LegacyHTTP.Port != t.SocksPort {
		ports = append(ports, t.LegacyHTTP.Port)
	}
	return ports
}

// Matches the native Core's interface selection: the first usable IPv4,
// otherwise IPv6. Wildcard/local listeners use the local loopback endpoint.
func (t Tunnel) localHost() (string, error) {
	if t.accessMode() == accessLocal || t.ListenInterface == "" || t.ListenInterface == "any" {
		return "127.0.0.1", nil
	}
	iface, err := net.InterfaceByName(t.ListenInterface)
	if err != nil || iface.Flags&net.FlagUp == 0 {
		return "", fmt.Errorf("SOCKS listen interface is unavailable")
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return "", fmt.Errorf("cannot read SOCKS listen interface addresses")
	}
	var v6 string
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.IsLinkLocalUnicast() {
			continue
		}
		if ipnet.IP.To4() != nil {
			return ipnet.IP.String(), nil
		}
		if v6 == "" {
			v6 = ipnet.IP.String()
		}
	}
	if v6 != "" {
		return v6, nil
	}
	return "", fmt.Errorf("SOCKS listen interface has no usable address")
}

// Credentials must never appear in diagnostic strings or dashboard rows.
type proxyEndpoint struct {
	Protocol string // empty means SOCKS, for existing callers
	Address  string
	Username string
	Password string
	guard    *diagnosticGuard
}

func (t Tunnel) endpoint() (proxyEndpoint, error) {
	host, err := t.localHost()
	if err != nil {
		return proxyEndpoint{}, err
	}
	port, protocol := t.SocksPort, "socks"
	if !t.socksEnabled() {
		port, protocol = t.HTTPPort, "http"
	}
	if port < 1 {
		return proxyEndpoint{}, fmt.Errorf("proxy port not assigned")
	}
	e := proxyEndpoint{Address: net.JoinHostPort(host, strconv.Itoa(port)), Protocol: protocol}
	if t.AuthRequired {
		e.Username, e.Password = t.SocksUsername, t.SocksPassword
	}
	return e, nil
}

func (e proxyEndpoint) kind() string {
	if e.Protocol == "http" {
		return "http"
	}
	return "socks"
}

func (t Tunnel) bindingLabel() string {
	var labels []string
	if t.socksEnabled() {
		labels = append(labels, "SOCKS5 "+t.bindingAddress(t.SocksPort))
	}
	if t.httpEnabled() {
		labels = append(labels, "HTTP "+t.bindingAddress(t.HTTPPort))
	}
	return strings.Join(labels, " · ")
}

func (t Tunnel) bindingAddress(port int) string {
	if port == 0 {
		return "auto"
	}
	if t.accessMode() != accessLocal && (t.ListenInterface == "" || t.ListenInterface == "any") {
		return fmt.Sprintf("*:%d", port)
	}
	host, err := t.localHost()
	if err != nil {
		return fmt.Sprintf("%s:%d", t.ListenInterface, port)
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}
