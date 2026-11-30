package main

import (
	"fmt"
	"io"
	"strings"
)

// Output a typed, secret-free plan for the fixed root-owned helper. Do not
// parse JSON with regexes, interpolate raw values into iptables-restore, or
// expose credentials to shell scripts. Interface availability is deliberately
// checked by the location itself, not a host-wide firewall boot prerequisite.
func writeRegistryPlan(path string, w io.Writer) error {
	list, err := loadRegistry(path)
	if err != nil {
		return fmt.Errorf("read location registry: %w", err)
	}
	names, ports := map[string]bool{}, map[int]bool{}
	var lines []string
	for _, t := range list {
		t.ListenInterface = ""
		t, err = normalizeLocation(t, nil)
		if err != nil {
			return fmt.Errorf("invalid location registry: %w", err)
		}
		if names[t.Name] {
			return fmt.Errorf("duplicate location ID")
		}
		names[t.Name] = true
		if (t.socksEnabled() && t.SocksPort == 0) || (t.httpEnabled() && t.HTTPPort == 0) {
			return fmt.Errorf("unassigned proxy port")
		}
		for _, p := range t.ports() {
			if ports[p] {
				return fmt.Errorf("duplicate proxy port")
			}
			ports[p] = true
			lines = append(lines, fmt.Sprintf("%s %d %s %s", t.Name, p, t.Access, strings.Join(t.AllowedCIDRs, ",")))
		}
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}
