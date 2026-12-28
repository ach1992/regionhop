package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"psi-panel/quality"
	"regexp"
)

// Tunnel is one location/region entry managed by the panel.
// LegacyHTTP records the effective unmanaged, local-only HTTP setting
// independently of the global deployment JSON. Nil means an older record
// whose effective setting must be read from its installed config.
type LegacyHTTP struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}

type Tunnel struct {
	Engine          string            `json:"engine,omitempty"`
	Warp            *WarpSettings     `json:"warp,omitempty"`
	Smart           *quality.Settings `json:"smart_optimization,omitempty"`
	Tuning          *quality.Tuning   `json:"adaptive_tuning,omitempty"`
	Name            string            `json:"name"`
	Region          string            `json:"region"`
	SocksPort       int               `json:"socks_port"`
	HTTPPort        int               `json:"http_port,omitempty"`
	LegacyHTTP      *LegacyHTTP       `json:"legacy_http,omitempty"`
	Protocols       []string          `json:"protocols,omitempty"`
	DisplayName     string            `json:"display_name,omitempty"`
	Access          string            `json:"network_access,omitempty"`
	ListenInterface string            `json:"listen_interface,omitempty"`
	AllowedCIDRs    []string          `json:"allowed_cidrs,omitempty"`
	AuthRequired    bool              `json:"auth_required,omitempty"`
	SocksUsername   string            `json:"socks_username,omitempty"`
	SocksPassword   string            `json:"socks_password,omitempty"`

	// Nil inherits the imported deployment configuration. On edit, omission
	// preserves the existing override; an explicit zero clears it.
	SSHChannelWindowSize *int `json:"ssh_channel_window_size,omitempty"`
	// Nil inherits the native/imported pool size; zero on edit clears it.
	TunnelPoolSize *int `json:"tunnel_pool_size,omitempty"`
}

// Telegram callbacks use a two-byte action prefix and a maximum 64-byte payload.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,61}$`)

func validName(name string) bool {
	return namePattern.MatchString(name)
}

// regionCodes are common choices, not a provider capability allowlist.
var regionCodes = map[string]string{
	"":   "Any (no preference)",
	"AT": "Austria",
	"BE": "Belgium",
	"BG": "Bulgaria",
	"CH": "Switzerland",
	"CZ": "Czechia",
	"DE": "Germany",
	"DK": "Denmark",
	"EE": "Estonia",
	"FI": "Finland",
	"FR": "France",
	"GB": "United Kingdom",
	"IT": "Italy",
	"LT": "Lithuania",
	"NL": "Netherlands",
	"NO": "Norway",
	"PL": "Poland",
	"RO": "Romania",
	"RS": "Serbia",
	"SE": "Sweden",
	"ES": "Spain",
	"IE": "Ireland",
	"IN": "India",
	"ID": "Indonesia",
	"JP": "Japan",
	"SG": "Singapore",
	"CA": "Canada",
	"US": "United States",
	"BR": "Brazil",
	"AU": "Australia",
}

// portAvailable reports whether nothing on this machine is listening on the
// TCP port right now. regionhop shares its host with other software (3x-ui
// panels and inbounds, notably, which pick random ports that can land in
// 19000-19999), so a port not used by another location isn't necessarily
// free. A variable so tests can substitute it.
var portAvailable = func(p int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func loadRegistry(path string) ([]Tunnel, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []Tunnel{}, nil
	}
	if err != nil {
		return nil, err
	}
	var list []Tunnel
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func saveRegistry(path string, list []Tunnel) error {
	if list == nil {
		list = []Tunnel{}
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, b)
}

// Write atomically with a private mode even when replacing an older file.
func writePrivateFile(path string, body []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".regionhop-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func findFreePort(existing []Tunnel, base, max int) (int, error) {
	used := map[int]bool{}
	for _, t := range existing {
		for _, p := range t.ports() {
			used[p] = true
		}
	}
	for p := base; p <= max; p++ {
		if !used[p] && portAvailable(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port in range %d-%d", base, max)
}

// explicitPortAvailable checks the actual port, independent of the range used
// to allocate new locations. Binding privileges and competing listeners are
// discovered by portAvailable rather than guessed from the port number.
func explicitPortAvailable(used map[int]bool, port int) bool {
	return port > 0 && port <= 65535 && !used[port] && portAvailable(port)
}
