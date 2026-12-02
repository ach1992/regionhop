package quality

import (
	"reflect"
	"testing"
	"time"
)

func TestPathQualityObservations(t *testing.T) {
	now := time.Now()
	p := NewPathQuality(time.Minute)
	if d, _ := p.WindowFeedback(now); d != 0 {
		t.Fatal("invented latency")
	}
	p.ObserveOpen(now, 50*time.Millisecond)
	p.ObserveKeepAlive(now, 20*time.Millisecond)
	if d, congested := p.WindowFeedback(now); d != 20*time.Millisecond || congested {
		t.Fatal(d, congested)
	}
	for i := 0; i < 4; i++ {
		p.ObserveKeepAlive(now, 200*time.Millisecond)
	}
	if _, congested := p.WindowFeedback(now); !congested {
		t.Fatal("inflation missed")
	}
	p.ObserveTimeout(now, time.Second)
	if got := p.PoolSample(now, 3); got.Timeout != time.Second || got.Load != 3 {
		t.Fatal(got)
	}
	p.ObserveOpen(now, 50*time.Millisecond)
	if got := p.PoolSample(now, 0); got.Timeout != 0 {
		t.Fatal("successful open did not clear timeout")
	}
	if d, congested := p.WindowFeedback(now.Add(2 * time.Minute)); d != 0 || congested {
		t.Fatal("stale signal retained", d, congested)
	}
	p.ObserveKeepAlive(now.Add(2*time.Minute), time.Second)
	if d, congested := p.WindowFeedback(now.Add(2 * time.Minute)); d != time.Second || congested {
		t.Fatal("changed path did not relearn", d, congested)
	}
}

func TestPoolOrder(t *testing.T) {
	ms := time.Millisecond
	tests := []struct {
		name    string
		samples []PoolSample
		want    []int
	}{
		{"unknown RR", []PoolSample{{}, {}, {}}, []int{0, 1, 2}},
		{"no common signal RR", []PoolSample{{Open: 20 * ms}, {}, {Open: 40 * ms}}, []int{0, 1, 2}},
		{"same kind", []PoolSample{{Open: 5 * ms, RTT: 30 * ms}, {RTT: 20 * ms}}, []int{1, 0}},
		{"not incomparable", []PoolSample{{Open: 5 * ms}, {RTT: 20 * ms}}, []int{0, 1}},
		{"latency", []PoolSample{{Open: 100 * ms}, {Open: 20 * ms}}, []int{1, 0}},
		{"load", []PoolSample{{Open: 20 * ms, Load: 6}, {Open: 60 * ms}}, []int{1, 0}},
		{"temporary delay", []PoolSample{{Open: 5 * ms, Timeout: time.Second}, {Open: 20 * ms}}, []int{1, 0}},
		{"no exclusions", []PoolSample{{Open: 5 * ms}, {Open: 20 * ms}, {Timeout: time.Second}}, []int{0, 1, 2}},
		{"tie RR", []PoolSample{{Open: 20 * ms}, {Open: 20 * ms}}, []int{0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys := make([]int, len(tt.samples))
			for i := range keys {
				keys[i] = i
			}
			var scheduler PoolScheduler[int]
			if got := scheduler.Order(keys, tt.samples); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got %v want %v", got, tt.want)
			}
		})
	}
}

func TestPoolSchedulerSharesRecoveryAndMembership(t *testing.T) {
	var scheduler PoolScheduler[string]
	keys := []string{"slow", "fast"}
	samples := []PoolSample{{Open: 100 * time.Millisecond}, {Open: 20 * time.Millisecond}}
	count := map[string]int{}
	for i := 0; i < 60; i++ {
		o := scheduler.Order(keys, samples)
		if len(o) != 2 || o[0] == o[1] {
			t.Fatal("lost eligible candidate", o)
		}
		count[keys[o[0]]]++
	}
	if count["fast"] != 50 || count["slow"] != 10 {
		t.Fatal("weighted sharing did not preserve both eligible paths", count)
	}
	// A timed-out path receives a smaller share, not a permanent exclusion.
	samples[1].Timeout = time.Second
	count = map[string]int{}
	for i := 0; i < 22; i++ {
		count[keys[scheduler.Order(keys, samples)[0]]]++
	}
	if count["slow"] <= count["fast"] || count["fast"] == 0 {
		t.Fatal("timeout weighting", count)
	}
	// Fresh success and a changed eligible set reset obsolete state.
	samples[1].Timeout = 0
	newKeys := []string{"replacement", "fast"}
	if got := scheduler.Order(newKeys, samples); got[0] != 1 {
		t.Fatal("replacement inherited obsolete credit", got)
	}
	if _, ok := scheduler.credit["slow"]; ok {
		t.Fatal("old session retained")
	}
	samples[0] = PoolSample{Load: 2}
	got := scheduler.Order(newKeys, samples)
	if len(got) != 2 || scheduler.credit != nil {
		t.Fatal("incomparable signal did not reset scheduler", got)
	}
}

func TestPoolFallbackRepeatedUnsampledAndRecovery(t *testing.T) {
	var scheduler PoolScheduler[int]
	now := time.Now()
	known, unknown := NewPathQuality(time.Minute), NewPathQuality(time.Minute)
	known.ObserveOpen(now, 20*time.Millisecond)
	paths := []*PathQuality{known, unknown}
	cursor := 0
	// An ordinary rejected open produces no sample. RR must still
	// advance each time, regardless of the unknown member's idle load.
	for turn := 0; turn < 12; turn++ {
		keys := []int{cursor, 1 - cursor}
		samples := []PoolSample{paths[keys[0]].PoolSample(now, 0), paths[keys[1]].PoolSample(now, 0)}
		order := scheduler.Order(keys, samples)
		if order[0] != 0 || order[1] != 1 {
			t.Fatalf("turn %d: lost RR on missing evidence: %v", turn, order)
		}
		cursor = 1 - keys[order[0]]
	}
	unknown.ObserveOpen(now, 100*time.Millisecond)
	if got := scheduler.Order([]int{1, 0}, []PoolSample{unknown.PoolSample(now, 0), known.PoolSample(now, 0)}); got[0] != 1 {
		t.Fatal("successful learning did not restore quality selection", got)
	}
	later := now.Add(2 * time.Minute)
	unknown.ObserveOpen(later, 10*time.Millisecond)
	if got := scheduler.Order([]int{0, 1}, []PoolSample{known.PoolSample(later, 0), unknown.PoolSample(later, 0)}); got[0] != 0 || scheduler.credit != nil {
		t.Fatal("stale evidence did not restore RR", got)
	}
	known.ObserveOpen(later, 80*time.Millisecond)
	if got := scheduler.Order([]int{0, 1}, []PoolSample{known.PoolSample(later, 0), unknown.PoolSample(later, 0)}); got[0] != 1 {
		t.Fatal("recovered path did not relearn", got)
	}
}
