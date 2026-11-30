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

// Normalize the input before persistence. A blank password on an unrelated
// edit retains the current password; disabling authentication clears it.
func normalizeLocation(t Tunnel, previous *Tunnel) (Tunnel, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.Region = strings.ToUpper(strings.TrimSpace(t.Region))
	if !validName(t.Name) {
		return t, fmt.Errorf("invalid location name: use lowercase letters, digits and hyphens (1-62 characters)")
	}
	if !validRegion(t.Region) {
		return t, fmt.Errorf("region must be Any or a two-letter region code")
	}
	if t.SocksPort < 0 || t.SocksPort > 65535 {
		return t, fmt.Errorf("SOCKS port must be between 1 and 65535, or automatic")
	}
	if t.SocksPort == 0 && previous != nil {
		t.SocksPort = previous.SocksPort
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
		if len(t.SocksUsername) < 1 || len(t.SocksUsername) > 255 || len(t.SocksPassword) < 1 || len(t.SocksPassword) > 255 {
			return t, fmt.Errorf("SOCKS5 authentication requires username and password of 1-255 bytes each")
		}
	}
	return t, nil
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
type socksEndpoint struct {
	Address  string
	Username string
	Password string
}

func (t Tunnel) endpoint() (socksEndpoint, error) {
	host, err := t.localHost()
	if err != nil {
		return socksEndpoint{}, err
	}
	e := socksEndpoint{Address: net.JoinHostPort(host, strconv.Itoa(t.SocksPort))}
	if t.AuthRequired {
		e.Username, e.Password = t.SocksUsername, t.SocksPassword
	}
	return e, nil
}

func (t Tunnel) bindingLabel() string {
	if t.accessMode() != accessLocal && (t.ListenInterface == "" || t.ListenInterface == "any") {
		return fmt.Sprintf("*:%d", t.SocksPort)
	}
	host, err := t.localHost()
	if err != nil {
		return fmt.Sprintf("%s:%d", t.ListenInterface, t.SocksPort)
	}
	return net.JoinHostPort(host, strconv.Itoa(t.SocksPort))
}
