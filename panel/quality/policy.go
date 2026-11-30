package quality

import (
	"fmt"
	"math"
	"time"
)

// Settings expresses objectives, never traffic admission or rate limits.
// Zero disables the objective for that direction.
type Settings struct {
	Enabled         bool    `json:"enabled"`
	DownloadMbps    float64 `json:"download_mbps"`
	UploadMbps      float64 `json:"upload_mbps"`
	IntervalMinutes int64   `json:"interval_minutes"`
}

func (s Settings) Validate() error {
	for _, v := range []float64{s.DownloadMbps, s.UploadMbps} {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return fmt.Errorf("speed targets must be finite non-negative Mbps")
		}
	}
	if s.IntervalMinutes < 0 || s.IntervalMinutes > int64(math.MaxInt64)/int64(time.Minute) {
		return fmt.Errorf("check interval cannot be represented as a duration")
	}
	if s.Enabled && (s.IntervalMinutes == 0 || (s.DownloadMbps == 0 && s.UploadMbps == 0)) {
		return fmt.Errorf("enable at least one speed target and enter a positive check interval")
	}
	return nil
}

func (s Settings) Interval() time.Duration { return time.Duration(s.IntervalMinutes) * time.Minute }

// Pair compares complete tests with the same budget and origin. Region is
// the provider-reported country of the exact measured tunnel.
type Pair struct {
	Download, Upload Result
	LatencyMs        float64
	Region           string
}

func (p Pair) Valid() bool {
	valid := func(r Result) bool {
		return r.OK && r.Mbps != nil && *r.Mbps > 0 && !math.IsNaN(*r.Mbps) &&
			!math.IsInf(*r.Mbps, 0) && r.ExpectedBytes > 0 && r.Bytes == r.ExpectedBytes &&
			r.Flows > 0 && r.Completed == r.Flows && r.DurationMs > 0
	}
	return len(p.Region) == 2 && p.LatencyMs > 0 && !math.IsNaN(p.LatencyMs) &&
		!math.IsInf(p.LatencyMs, 0) && valid(p.Download) && valid(p.Upload)
}

// Unmet identifies valid measured objectives that still need improvement.
// Invalid measurements do not establish either success or failure.
func (s Settings) Unmet(p Pair) []Direction {
	if !p.Valid() {
		return nil
	}
	var unmet []Direction
	if s.DownloadMbps > 0 && *p.Download.Mbps < s.DownloadMbps {
		unmet = append(unmet, Download)
	}
	if s.UploadMbps > 0 && *p.Upload.Mbps < s.UploadMbps {
		unmet = append(unmet, Upload)
	}
	return unmet
}

func (s Settings) Below(p Pair) bool { return len(s.Unmet(p)) > 0 }

// History requires consecutive comparable, complete observations. A failed
// origin, changed route, or healthy sample breaks the degradation streak.
// Each caller owns its history and resets it on any configuration change.
type History struct {
	Route string
	Low   int
}

func (h *History) Observe(s Settings, route string, p Pair) bool {
	if route != h.Route {
		*h = History{Route: route}
	}
	if !s.Enabled || route == "" || !s.Below(p) {
		h.Low = 0
		return false
	}
	if h.Low < 2 {
		h.Low++
	}
	return h.Low >= 2
}

// Prefer is deliberately conservative: both complete directions must be
// comparable, neither may regress materially, and an unmet objective must
// improve beyond a noise margin. Latency is the same-origin small HTTPS
// request elapsed time, not ICMP. No cross-region substitution.
func (s Settings) Prefer(current, candidate Pair) bool {
	if !s.Enabled || !s.Below(current) || !candidate.Valid() || current.Region != candidate.Region {
		return false
	}
	comparable := func(a, b Result) bool {
		return a.ExpectedBytes == b.ExpectedBytes && a.Flows == b.Flows && a.Confirmation == b.Confirmation
	}
	if !comparable(current.Download, candidate.Download) || !comparable(current.Upload, candidate.Upload) {
		return false
	}
	cd, cu := *current.Download.Mbps, *current.Upload.Mbps
	nd, nu := *candidate.Download.Mbps, *candidate.Upload.Mbps
	if nd < cd*0.90 || nu < cu*0.90 || candidate.LatencyMs > math.Max(current.LatencyMs*1.20, current.LatencyMs+20) {
		return false
	}
	// Do not take an objective that was met below its target.
	if (s.DownloadMbps > 0 && cd >= s.DownloadMbps && nd < s.DownloadMbps) || (s.UploadMbps > 0 && cu >= s.UploadMbps && nu < s.UploadMbps) {
		return false
	}
	return (s.DownloadMbps > 0 && cd < s.DownloadMbps && nd > cd*1.15) ||
		(s.UploadMbps > 0 && cu < s.UploadMbps && nu > cu*1.15)
}
