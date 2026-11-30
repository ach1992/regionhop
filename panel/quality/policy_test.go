package quality

import (
	"math"
	"testing"
	"time"
)

func pair(d, u, lat float64, region string) Pair {
	sample := func(m float64) Result {
		return Result{OK: true, Mbps: &m, Bytes: 100, ExpectedBytes: 100, DurationMs: 10, Flows: 1, Completed: 1}
	}
	return Pair{Download: sample(d), Upload: sample(u), LatencyMs: lat, Region: region}
}

func TestSettingsAndHistory(t *testing.T) {
	s := Settings{Enabled: true, DownloadMbps: 200, UploadMbps: 50, IntervalMinutes: 15}
	if s.Validate() != nil || s.Interval() != 15*time.Minute {
		t.Fatal(s)
	}
	for _, bad := range []Settings{{Enabled: true}, {Enabled: true, DownloadMbps: 1}, {DownloadMbps: math.NaN()}, {UploadMbps: math.Inf(1)}, {IntervalMinutes: math.MaxInt64}, {IntervalMinutes: -1}} {
		if bad.Validate() == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if (Settings{Enabled: true, DownloadMbps: 1000, IntervalMinutes: 1000000}).Validate() != nil {
		t.Fatal("arbitrary maximum")
	}
	h := History{}
	slow := pair(190, 60, 50, "AT")
	if h.Observe(s, "first", slow) || !h.Observe(s, "first", slow) {
		t.Fatal("persistent low quality")
	}
	if h.Observe(s, "first", Pair{}) || h.Observe(s, "first", slow) {
		t.Fatal("invalid sample must reset")
	}
	if h.Observe(s, "second", slow) {
		t.Fatal("route change must reset")
	}
	if h.Observe(s, "second", pair(201, 55, 50, "AT")) {
		t.Fatal("healthy")
	}
	if h.Observe(Settings{}, "second", slow) {
		t.Fatal("disabled")
	}
	s.DownloadMbps = 0
	if s.Below(pair(1, 60, 50, "AT")) || !s.Below(pair(1000, 30, 50, "AT")) {
		t.Fatal("independent upload objective")
	}
}

func TestCandidatePolicy(t *testing.T) {
	s := Settings{Enabled: true, DownloadMbps: 200, UploadMbps: 50, IntervalMinutes: 1}
	old := pair(50, 60, 80, "AT")
	cases := []struct {
		next Pair
		want bool
	}{
		{pair(100, 60, 80, "AT"), true},
		{pair(100, 60, 80, "IN"), false},
		{pair(100, 30, 80, "AT"), false},
		{pair(100, 55, 200, "AT"), false},
		{pair(53, 60, 80, "AT"), false},
		{pair(200, 49, 80, "AT"), false},
		{Pair{}, false},
	}
	for _, c := range cases {
		if s.Prefer(old, c.next) != c.want {
			t.Fatalf("bad decision %+v", c)
		}
	}
	if s.Prefer(pair(200, 50, 80, "AT"), pair(500, 500, 50, "AT")) {
		t.Fatal("healthy connection churn")
	}
	if !s.Prefer(pair(250, 10, 80, "AT"), pair(240, 30, 85, "AT")) {
		t.Fatal("upload improvement")
	}
	bad := pair(100, 60, 80, "AT")
	bad.Download.ExpectedBytes = 101
	if s.Prefer(old, bad) {
		t.Fatal("mismatched measurement")
	}
}
