package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Lives under data/, not panel/: panel/ is root-owned so root-run commands
// (the installer, sudo'd scripts) can't be tricked into trusting something
// the unprivileged panel process wrote — see install.sh's
// fix_prefix_ownership for the full reasoning. data/ is where the panel
// legitimately writes at runtime.
var extraConfigPath = "/opt/psi-panel/data/extra-config.json"

// psiphonCreds holds the user-supplied Psiphon config, applied to every new
// location. It's a raw JSON object pasted in from the user's own legitimate
// Psiphon deployment config (PropagationChannelId, SponsorId,
// RemoteServerListUrl, signature public keys, NetworkID, whatever else they
// have) — regionhop doesn't supply, validate the authenticity of, or know
// the meaning of any of it. It's merged into the generated config, but
// protected fields in writeTunnelConfig are applied after the merge and
// always win: no pasted JSON can override the managed access policy or the
// port allocator's assignment.
type psiphonCreds struct {
	ConfigJSON       string
	UpstreamProxyURL string
}

func credsFromEnv() psiphonCreds {
	return psiphonCreds{ConfigJSON: loadExtraConfigJSON(), UpstreamProxyURL: loadUpstream().effectiveProxyURL()}
}

// validateUpstreamProxyURL accepts "" (disabled) or a scheme://[user:pass@]host:port
// URL in one of the schemes psiphon-tunnel-core's UpstreamProxyUrl supports.
func validateUpstreamProxyURL(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	switch u.Scheme {
	case "socks5", "socks4a", "http":
	default:
		return fmt.Errorf("scheme must be socks5://, socks4a:// or http://")
	}
	if u.Hostname() == "" || u.Port() == "" {
		return fmt.Errorf("must include host and port, e.g. socks5://127.0.0.1:1080")
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		return fmt.Errorf("must not include a path or query")
	}
	return nil
}

func loadExtraConfigJSON() string {
	b, err := os.ReadFile(extraConfigPath)
	if err != nil {
		return ""
	}
	return string(b)
}

func saveExtraConfigJSON(s string) error {
	if strings.TrimSpace(s) == "" {
		if err := os.Remove(extraConfigPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writePrivateFile(extraConfigPath, []byte(s))
}

// validateExtraConfigJSON requires either an empty string or a JSON object
// (not an array/scalar) so it can be merged as key/value pairs.
func validateExtraConfigJSON(s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return fmt.Errorf("must be a JSON object: %w", err)
	}
	if v == nil {
		return fmt.Errorf("must be a JSON object, not null")
	}
	return nil
}

// writeTunnelConfig renders the Psiphon JSON config for one tunnel instance:
// the user's pasted config JSON merged with regionhop's own required and
// protected fields. Protected fields are applied last and always win, so
// pasted JSON can never change a managed SOCKS access policy or override the
// port allocator's assignment — that guarantee doesn't depend on the
// content of ConfigJSON at all.
func installTunnelConfig(configsDir, dataDir string, t Tunnel, body []byte) error {
	if !validName(t.Name) {
		return fmt.Errorf("invalid location identity")
	}
	if err := os.MkdirAll(filepath.Join(dataDir, t.Name), 0700); err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(configsDir, t.Name+".json"), body)
}

func renderTunnelConfig(dataDir string, t Tunnel, creds psiphonCreds) ([]byte, error) {
	var err error
	t, err = normalizeLocation(t, nil)
	if err != nil {
		return nil, err
	}
	if (t.socksEnabled() && t.SocksPort == 0) || (t.httpEnabled() && t.HTTPPort == 0) {
		return nil, fmt.Errorf("enabled proxy requires an assigned port")
	}
	dir := filepath.Join(dataDir, t.Name)

	cfg := map[string]any{}
	if strings.TrimSpace(creds.ConfigJSON) != "" {
		if err := json.Unmarshal([]byte(creds.ConfigJSON), &cfg); err != nil {
			return nil, fmt.Errorf("invalid config JSON: %w", err)
		}
		if cfg == nil {
			return nil, fmt.Errorf("invalid config JSON: expected an object, not null")
		}
	}

	// An explicit Location override wins over imported JSON, including
	// case-insensitive aliases. Inherit leaves the native configuration intact.
	if t.SSHChannelWindowSize != nil {
		setConfigValue(cfg, "SSHChannelWindowSize", *t.SSHChannelWindowSize)
	}

	if t.TunnelPoolSize != nil {
		setConfigValue(cfg, "TunnelPoolSize", *t.TunnelPoolSize)
	}

	// Sane defaults — only if the user's JSON didn't already set them.
	setDefault(cfg, "DisableLocalHTTPProxy", true)
	setDefault(cfg, "EmitDiagnosticNotices", true)
	setDefault(cfg, "UseIndistinguishableTLS", true)
	// Psiphon gives up establishing a tunnel after 300s by default; 0 means keep
	// trying until it connects.
	setDefault(cfg, "EstablishTunnelTimeoutSeconds", 0)

	// The panel's own upstream setting wins over one in the pasted JSON;
	// when unset, whatever the pasted JSON says (if anything) stands.
	if creds.UpstreamProxyURL != "" {
		setConfigValue(cfg, "UpstreamProxyUrl", creds.UpstreamProxyURL)
	}

	// Go's config decoder accepts case-insensitive JSON keys. Remove aliases
	// before assigning protected fields so pasted JSON cannot override them
	// merely by changing the capitalization of a key.
	protected := map[string]any{
		"EgressRegion":           t.Region,
		"LocalSocksProxyPort":    t.SocksPort,
		"ListenInterface":        "lo",
		"DisableLocalSocksProxy": !t.socksEnabled(),
		"DataRootDirectory":      dir,
		// SOCKS authentication and network access are managed by Location settings.
		"RegionHopSocksUsername":        t.SocksUsername,
		"RegionHopSocksPassword":        t.SocksPassword,
		"RegionHopSocksAccess":          t.Access,
		"RegionHopSocksListenInterface": t.ListenInterface,
		"RegionHopSocksAllowedCIDRs":    t.AllowedCIDRs,
		"UseUnixDomainSockets":          false,
		"RegionHopHTTPManaged":          t.httpEnabled(),
	}
	// Legacy locations may have an explicitly configured local HTTP proxy
	// in the imported deployment JSON. Do not silently disable it on upgrade.
	// An explicit protocol selection, however, owns both listeners.
	if t.Protocols == nil && t.LegacyHTTP != nil {
		protected["DisableLocalHTTPProxy"] = !t.LegacyHTTP.Enabled
		protected["LocalHttpProxyPort"] = t.LegacyHTTP.Port
	}
	if t.Protocols != nil {
		protected["DisableLocalHTTPProxy"] = !t.httpEnabled()
		protected["LocalHttpProxyPort"] = t.HTTPPort
		// Managed regional proxies must not silently route a destination
		// directly or through a fallback which ignores EgressRegion.
		protected["SplitTunnelOwnRegion"] = false
		protected["SplitTunnelRegions"] = []string{}
		protected["EnableLightProxyFallback"] = false
		protected["EnableLightProxy"] = false
		protected["DisableTunnels"] = false
	}
	// Only the per-location setting may arm the native quality controller.
	// Global imported JSON must not silently enable it.
	// Native adaptive tuning is a per-Location opt-in, like Smart. The
	// user's imported settings and the explicit manual window remain intact.
	protected["RegionHopAdaptiveTuning"] = nil
	if t.Engine != warpEngine && t.Tuning != nil && t.Tuning.Enabled() {
		protected["RegionHopAdaptiveTuning"] = t.Tuning
	}
	protected["RegionHopSmartOptimization"] = t.Smart
	protected["RegionHopQualityBudget"] = nil
	protected["RegionHopEngine"] = nil
	protected["RegionHopWarp"] = nil
	if t.Engine == warpEngine {
		protected["RegionHopEngine"] = warpEngine
		protected["RegionHopWarp"] = t.warpSettings()
		protected["RegionHopSmartOptimization"] = nil
	} else if t.Smart != nil && t.Smart.Enabled {
		budget, err := throughputBudget()
		if err != nil {
			return nil, err
		}
		protected["RegionHopQualityBudget"] = budget
	}
	for key, value := range protected {
		setConfigValue(cfg, key, value)
	}

	body, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return body, nil
}

func setConfigValue(m map[string]any, key string, value any) {
	for k := range m {
		if strings.EqualFold(k, key) {
			delete(m, k)
		}
	}
	if value != nil {
		m[key] = value
	}
}

func setDefault(m map[string]any, key string, val any) {
	for k := range m {
		if strings.EqualFold(k, key) {
			return
		}
	}
	m[key] = val
}

// Use the same case-insensitive JSON key semantics as the Core. Legacy
// HTTP is only inspected for pre-fork locations, never inferred from the
// current global deployment configuration for an already-installed unit.
func legacyHTTPConfig(configs string, t Tunnel) (bool, int) {
	if t.Protocols != nil || !validName(t.Name) {
		return false, 0
	}
	body, err := os.ReadFile(filepath.Join(configs, t.Name+".json"))
	if err != nil {
		return false, 0
	}
	return legacyHTTPSettings(body)
}

func parseLegacyHTTP(body []byte) (*LegacyHTTP, error) {
	var c struct {
		DisableLocalHTTPProxy bool
		LocalHttpProxyPort    int
		UseUnixDomainSockets  bool
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return nil, fmt.Errorf("invalid installed legacy HTTP configuration")
	}
	if c.UseUnixDomainSockets {
		return nil, fmt.Errorf("legacy HTTP Unix socket configuration is not a TCP listener")
	}
	if c.LocalHttpProxyPort < 0 || c.LocalHttpProxyPort > 65535 {
		return nil, fmt.Errorf("invalid installed legacy HTTP port")
	}
	if c.DisableLocalHTTPProxy {
		return &LegacyHTTP{}, nil
	}
	return &LegacyHTTP{Enabled: true, Port: c.LocalHttpProxyPort}, nil
}

func legacyHTTPSettings(body []byte) (bool, int) {
	h, err := parseLegacyHTTP(body)
	if err != nil {
		return false, 0
	}
	return h.Enabled, h.Port
}

// Inspect installed legacy values, not the current deployment defaults.
// Keep the registry's nil Protocols (unmanaged behavior) in backups/CLI.
func (m locationManager) effectiveLocation(t Tunnel) (Tunnel, error) {
	if t.Protocols != nil {
		return t, nil
	}
	if !validName(t.Name) {
		return t, fmt.Errorf("invalid location identity")
	}
	body, err := os.ReadFile(filepath.Join(m.configs, t.Name+".json"))
	if err != nil {
		return t, fmt.Errorf("read installed configuration for %s: %w", t.Name, err)
	}
	t.LegacyHTTP, err = parseLegacyHTTP(body)
	return t, err
}
func (m locationManager) editableLocation(t Tunnel) Tunnel {
	if effective, err := m.effectiveLocation(t); err == nil && effective.LegacyHTTP != nil && effective.LegacyHTTP.Enabled {
		t.Protocols = []string{"socks5", "http"}
		t.HTTPPort = effective.LegacyHTTP.Port
		t.LegacyHTTP = nil
	}
	return t
}
func (m locationManager) reservedPorts(t Tunnel) []int {
	if effective, err := m.effectiveLocation(t); err == nil {
		return effective.ports()
	}
	return t.ports()
}

func removeTunnelConfig(configsDir string, name string) error {
	return os.Remove(filepath.Join(configsDir, name+".json"))
}

// ensureNoEstablishTimeout adds EstablishTunnelTimeoutSeconds=0 to saved
// location configs written before regionhop set it, so they too keep trying
// instead of giving up after Psiphon's 300s default. A value the user set is
// left alone. Takes effect the next time each location restarts.
func ensureNoEstablishTimeout(dir string) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		cfg := map[string]any{}
		if json.Unmarshal(b, &cfg) != nil {
			continue
		}
		if _, ok := cfg["EstablishTunnelTimeoutSeconds"]; ok {
			continue
		}
		cfg["EstablishTunnelTimeoutSeconds"] = 0
		if out, err := json.MarshalIndent(cfg, "", "  "); err == nil {
			writePrivateFile(f, out)
		}
	}
}
