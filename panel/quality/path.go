package quality

import (
	"sort"
	"sync"
	"time"
)

// Tuning is opt-in and independent of Settings (active candidate selection).
// No option changes tunnel eligibility, traffic limits or peer-owned SSH credit.
type Tuning struct {
	AdaptiveWindow   bool `json:"adaptive_window"`
	QualityAwarePool bool `json:"quality_aware_pool"`
}

func (t *Tuning) WindowEnabled() bool { return t != nil && t.AdaptiveWindow }
func (t *Tuning) PoolEnabled() bool   { return t != nil && t.QualityAwarePool }
func (t *Tuning) Enabled() bool       { return t.WindowEnabled() || t.PoolEnabled() }

// latencySeries separates different measurements: a remote TCP open includes
// destination setup, whereas an SSH keepalive measures the established
// multiplexed transport. Never subtract or compare their baselines.
type latencySeries struct {
	mean, floor float64 // nanoseconds, EWMA and slowly relearning lower envelope
	at          time.Time
}

func (s *latencySeries) fresh(now time.Time, horizon time.Duration) bool {
	return s.mean > 0 && !s.at.IsZero() && now.Sub(s.at) <= horizon
}

func (s *latencySeries) observe(now time.Time, horizon, d time.Duration) {
	if d <= 0 {
		return
	}
	v := float64(d)
	if !s.fresh(now, horizon) {
		*s = latencySeries{v, v, now}
		return
	}
	// A single outlier should not redirect all traffic or permanently pin the
	// latency floor. The faster mean responds to sustained changes; the slower
	// floor relearns a changed provider path without extra probes.
	s.mean = .75*s.mean + .25*v
	if v < s.floor {
		s.floor = v
	} else {
		s.floor += .03125 * (v - s.floor)
	}
	s.at = now
}

func (s *latencySeries) delay() time.Duration { return time.Duration(s.mean) }
func (s *latencySeries) inflated() bool {
	return s.mean > s.floor*1.5
}

// PathQuality is local to one established SSH session. It owns passive,
// non-sensitive quality observations only. It sends no traffic, has no timers,
// and does not persist endpoint identities or samples across reconnects.
// Horizon is derived by the caller from the existing native dial/keepalive
// timings, so an idle or replaced path is not permanently penalized.
type PathQuality struct {
	mu           sync.Mutex
	horizon      time.Duration
	open, rtt    latencySeries
	timeoutAt    time.Time
	timeoutDelay time.Duration
	stats        TuningStats
}

func NewPathQuality(horizon time.Duration) *PathQuality {
	return &PathQuality{horizon: horizon}
}

func (p *PathQuality) ObserveOpen(now time.Time, d time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open.observe(now, p.horizon, d)
	p.stats.OpenSamples++
	// A successful open is fresh evidence of progress. Do not blacklist a
	// tunnel because an earlier destination happened to time out.
	p.timeoutAt = time.Time{}
	p.timeoutDelay = 0
}

func (p *PathQuality) ObserveKeepAlive(now time.Time, d time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rtt.observe(now, p.horizon, d)
	p.stats.KeepAliveSamples++
}

func (p *PathQuality) ObserveTimeout(now time.Time, d time.Duration) {
	if p == nil || d <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timeoutAt, p.timeoutDelay = now, d
	p.stats.OpenTimeouts++
}

func (p *PathQuality) recentTimeout(now time.Time) bool {
	return !p.timeoutAt.IsZero() && now.Sub(p.timeoutAt) <= p.horizon
}

// WindowFeedback prefers transport RTT, falling back to actual successful
// channel-open elapsed time as a conservative epoch estimate. The two series
// assess inflation independently; a recent timeout discourages further credit.
// No estimate means the SSH window uses the operator's initial setting.
func (p *PathQuality) WindowFeedback(now time.Time) (time.Duration, bool) {
	if p == nil {
		return 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	rtt, open := p.rtt.fresh(now, p.horizon), p.open.fresh(now, p.horizon)
	congested := (rtt && p.rtt.inflated()) || (open && p.open.inflated()) || p.recentTimeout(now)
	switch {
	case rtt:
		return p.rtt.delay(), congested
	case open:
		return p.open.delay(), congested
	default:
		return 0, congested
	}
}

// TuningStats is an aggregate diagnostic summary for the native session.
// It contains no destinations, payloads, credentials, or per-flow history.
type TuningStats struct {
	OpenSamples, KeepAliveSamples, OpenTimeouts, PoolSelections uint64
	WindowIncreases, WindowDecreases                            uint64
	MinWindowPackets, MaxWindowPackets                          int
}

func (p *PathQuality) ObserveWindowChange(oldPackets, newPackets int) {
	if p == nil || oldPackets == newPackets {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if newPackets > oldPackets {
		p.stats.WindowIncreases++
	} else {
		p.stats.WindowDecreases++
	}
	lo, hi := min(oldPackets, newPackets), max(oldPackets, newPackets)
	if p.stats.MinWindowPackets == 0 || lo < p.stats.MinWindowPackets {
		p.stats.MinWindowPackets = lo
	}
	p.stats.MaxWindowPackets = max(p.stats.MaxWindowPackets, hi)
}

func (p *PathQuality) ObservePoolSelection() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stats.PoolSelections++
}

func (p *PathQuality) Stats() TuningStats {
	if p == nil {
		return TuningStats{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// PoolSample exposes separate estimates so callers compare the same signal
// across candidates. A timed-out open is evidence of delayed service, not a
// permanent failure or a reason to remove an eligible tunnel.
type PoolSample struct {
	Open, RTT, Timeout time.Duration
	Load               int
}

func (p *PathQuality) PoolSample(now time.Time, load int) PoolSample {
	s := PoolSample{Load: max(0, load)}
	if p == nil {
		return s
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open.fresh(now, p.horizon) {
		s.Open = p.open.delay()
	}
	if p.rtt.fresh(now, p.horizon) {
		s.RTT = p.rtt.delay()
	}
	if p.recentTimeout(now) {
		s.Timeout = p.timeoutDelay
	}
	return s
}

// PoolScheduler is a smooth weighted round-robin scheduler owned by a single
// native Controller (the caller serializes use). The weights are derived from
// passive comparable service latency and outstanding channel ownership.
// It preserves a learning turn for an unsampled path and a nonzero share for
// every measured eligible path. A lower score is never an exclusion or a
// destination-policy bypass. State is only for current native tunnel identities.
type PoolScheduler[K comparable] struct {
	credit map[K]float64
}

// Order consumes one scheduling turn and returns the selected candidate first,
// then every other candidate in preference order. Input order is the existing
// RR order, also used for ties. For UDP, the caller retains carrier negotiation
// and fallback over this full list.
func (p *PoolScheduler[K]) Order(keys []K, samples []PoolSample) []int {
	order := make([]int, len(samples))
	allOpen, allRTT := len(samples) > 0, len(samples) > 0
	for i, s := range samples {
		order[i] = i
		allOpen = allOpen && max(s.Open, s.Timeout) > 0
		allRTT = allRTT && s.RTT > 0
	}
	if len(keys) != len(samples) || len(samples) < 2 {
		p.credit = nil
		return order
	}
	if !allOpen && !allRTT {
		// No comparable common signal: use RR, not incomparable scores.
		// Give an idle unsampled path a learning turn, not a flood of
		// concurrent requests while its first observation is pending.
		p.credit = nil
		sort.SliceStable(order, func(i, j int) bool {
			a, b := samples[order[i]], samples[order[j]]
			unknown := func(s PoolSample) bool {
				return s.Load == 0 && s.Open == 0 && s.RTT == 0 && s.Timeout == 0
			}
			return unknown(a) && !unknown(b)
		})
		return order
	}
	costs := make([]float64, len(samples))
	best := 0.0
	for i, s := range samples {
		d := s.RTT
		if allOpen {
			d = s.Open
		}
		d = max(d, s.Timeout)
		costs[i] = float64(d) * (1 + float64(max(0, s.Load)))
		if best == 0 || costs[i] < best {
			best = costs[i]
		}
	}
	// A changed active/eligible set must not inherit an old route's credits.
	// Keep a bounded map of current members only.
	same := len(p.credit) == len(keys)
	if same {
		for _, k := range keys {
			if _, ok := p.credit[k]; !ok {
				same = false
				break
			}
		}
	}
	if !same {
		p.credit = make(map[K]float64, len(keys))
	}
	total := 0.0
	selected := 0
	for i, k := range keys {
		weight := best / costs[i]
		total += weight
		p.credit[k] += weight
		if p.credit[k] > p.credit[keys[selected]] {
			selected = i
		}
	}
	p.credit[keys[selected]] -= total
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a == selected {
			return b != selected
		}
		if b == selected {
			return false
		}
		return costs[a] < costs[b]
	})
	return order
}
