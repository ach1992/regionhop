package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// Last observed Core catalog (2026-12-28). A fallback for fresh installs
// and hosts without journal access, never a validation allowlist.
var initialRegions = []string{"AT", "AU", "BE", "BR", "CA", "CH", "CZ", "DE", "DK", "ES", "FR", "GB", "ID", "IE", "IN", "IT", "JP", "LT", "NL", "NO", "PL", "RO", "RS", "SE", "SG", "US"}

var nativeRegions regionCatalog

type regionCatalog struct {
	mu    sync.RWMutex
	at    time.Time
	codes []string
}

// Published slices are immutable. Callers that sort must copy them.
func (c *regionCatalog) current() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.codes == nil {
		return initialRegions
	}
	return c.codes
}

func (c *regionCatalog) observe(messages string) {
	for _, line := range strings.Split(messages, "\n") {
		if !strings.Contains(line, "AvailableEgressRegions") {
			continue
		}
		var n struct {
			NoticeType string
			Timestamp  time.Time
			Data       struct{ Regions []string }
		}
		if json.Unmarshal([]byte(line), &n) != nil || n.NoticeType != "AvailableEgressRegions" || n.Timestamp.IsZero() || n.Timestamp.After(time.Now().Add(time.Minute)) || n.Data.Regions == nil {
			continue
		}
		codes := n.Data.Regions
		if slices.ContainsFunc(codes, func(code string) bool { return countryNames[code] == "" }) {
			continue
		}
		slices.Sort(codes)
		c.mu.Lock()
		if n.Timestamp.After(c.at) {
			c.at, c.codes = n.Timestamp, slices.Compact(codes)
		}
		c.mu.Unlock()
	}
}

// Warm once outside the request path. Later updates ride existing status reads.
func loadNativeRegions() {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "journalctl", "-q", "-u", "psi-tunnel@*", "--grep", "AvailableEgressRegions", "--since", "7 days ago", "-n", "3", "-o", "cat", "--no-pager").Output()
	if err == nil {
		nativeRegions.observe(string(out))
	}
}
