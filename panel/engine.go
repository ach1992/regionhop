package main

import (
	"fmt"
	"time"
)

// The empty registry value keeps existing locations on Psiphon. An explicit
// "psiphon" distinguishes switching back from an older client's omitted field.
const warpEngine = "warp"

func validWarpSeconds(v int) bool { return v > 0 && int64(v) <= int64((1<<63-1)/time.Second) }

type WarpSettings struct {
	Bootstrap
	HealthSeconds int  `json:"health_seconds"`
	RegionSeconds int  `json:"region_seconds"`
	Confirmations int  `json:"confirmations"`
	RetrySeconds  int  `json:"retry_seconds"`
	Fallback      bool `json:"fallback"`
}

func (l Tunnel) warpSettings() WarpSettings {
	var s WarpSettings
	if l.Warp != nil {
		s = *l.Warp
	}
	if s.HealthSeconds == 0 {
		s.HealthSeconds = 5
	}
	if s.RegionSeconds == 0 {
		s.RegionSeconds = 60
	}
	if s.Confirmations == 0 {
		s.Confirmations = 2
	}
	if s.RetrySeconds == 0 {
		s.RetrySeconds = 60
	}
	return s
}

func (l *Tunnel) normalizeEngine(previous *Tunnel) error {
	if previous != nil {
		if l.Engine == "" {
			l.Engine = previous.Engine
		}
		if l.Warp == nil {
			l.Warp = previous.Warp
		}
	}
	switch l.Engine {
	case "", "psiphon":
		l.Engine = ""
	case warpEngine:
	default:
		return fmt.Errorf("unknown output engine")
	}
	s := l.warpSettings()
	if s.Method == "psiphon" {
		s.Method = ""
	}
	if s.Group != "" && !groupName.MatchString(s.Group) {
		return fmt.Errorf("invalid connection group")
	}
	if s.Method == "" || s.Method == "direct" {
		s.Config = ""
		if s.Method == "direct" {
			s.Group = ""
			if l.Engine == warpEngine && l.Region != "" {
				return fmt.Errorf("Direct requires Any region")
			}
		}
	} else {
		if s.Config == "" && previous != nil && previous.warpSettings().Method == s.Method {
			s.Config = previous.warpSettings().Config
		}
		if _, e := s.outbound(); e != nil {
			return e
		}
	}
	for _, v := range []int{s.HealthSeconds, s.RegionSeconds, s.RetrySeconds} {
		if !validWarpSeconds(v) {
			return fmt.Errorf("invalid WARP interval in seconds")
		}
	}
	if s.Confirmations < 1 {
		return fmt.Errorf("invalid WARP confirmation count")
	}
	if s == (Tunnel{}).warpSettings() {
		l.Warp = nil
	} else {
		l.Warp = &s
	}
	return nil
}

// A running service that reports a failed engine is still retrying.
// Keep the Stop action available until systemd stops the unit.
func (r *row) setWarp(d WarpDetails) {
	r.Warp = &d
	r.ExitRegion = exitRegionLabel(d.Region)
	r.ExitFlagURL = flagImageURL(d.Region)
	switch d.State {
	case "connected":
		r.Status, r.StatusClass = "active", "active"
	case "correcting", "reconnecting", "fallback":
		r.Status, r.StatusClass = d.State, "connecting"
	case "failed":
		r.Status, r.StatusClass = "failed", "engine-failed"
	case "starting", "queued":
		r.Status, r.StatusClass = "connecting", "connecting"
	}
}
