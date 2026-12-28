package quality

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestWindowMeter(t *testing.T) {
	start := time.Now()
	m := meter{start, make([]int64, 5)}
	for _, ms := range []int{-1, 0, 500, 999, 1000, 3600, 5000, 5100} {
		m.add(start.Add(time.Duration(ms)*time.Millisecond), 1000000)
	}
	w := m.result(start.Add(8 * time.Second))
	if w.MeasuredBytes != 5000000 || *w.PeakMbps != 24 || w.MeasuredMs != 5000 || w.Capped {
		t.Fatal(w)
	}
}
func TestWindowTransfers(t *testing.T) {
	for _, d := range []Direction{Upload, Download} {
		t.Run(string(d), func(t *testing.T) {
			b, dial, tls, calls := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					n, _ := io.Copy(io.Discard, r.Body)
					time.Sleep(300 * time.Millisecond)
					w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
					w.WriteHeader(204)
				} else {
					n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
					time.Sleep(600 * time.Millisecond)
					io.CopyN(w, zeros{}, n)
				}
			})
			b.Timeout = 8 * time.Second
			o := WindowOptions{4, 5, 16 << 20}
			r := runWindow(context.Background(), b, d, o, dial, tls, 100*time.Millisecond)
			if !r.OK || r.Bytes != o.Limit || r.Completed != 4 || r.Window == nil || !r.Window.Capped || r.Window.MeasuredBytes > r.Bytes || r.Window.PeakMbps == nil || *r.Mbps <= 0 || calls.Load() != 4 {
				t.Fatalf("%+v calls=%d", r, calls.Load())
			}
			if d == Upload && (r.Confirmation != "receipt" || r.AttemptedBytes != r.Bytes) {
				t.Fatal(r)
			}
		})
	}
}
func TestWindowFailures(t *testing.T) {
	b, dial, tls, calls := fixture(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
	for _, o := range []WindowOptions{{3, 5, 1024}, {4, 15, 1024}, {8, 10, -1}} {
		if r := MeasureWindow(context.Background(), b, Download, o, dial); r.OK || r.Error == "" || calls.Load() != 0 {
			t.Fatal(r)
		}
	}
	o := WindowOptions{8, 10, 8 << 20}
	r := runWindow(context.Background(), b, Download, o, dial, tls, time.Second)
	if r.OK || r.Error != "speed test origin HTTP 403" || r.Mbps != nil || r.Window != nil {
		t.Fatal(r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r = MeasureWindow(ctx, b, Upload, o, dial)
	if r.OK || r.Mbps != nil || r.Error == "" {
		t.Fatal(r)
	}
}
func TestCappedWindowDropsPartialSecond(t *testing.T) {
	m := meter{time.Now(), []int64{1000000, 2000000}}
	w := m.result(m.start.Add(1500 * time.Millisecond))
	if !w.Capped || w.MeasuredMs != 1000 || w.MeasuredBytes != 1000000 || *w.PeakMbps != 8 {
		t.Fatal(w)
	}
}
func TestWindowRetainsReceiptsOnFailure(t *testing.T) {
	b, dial, tls, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		if n == 1<<20 {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
		w.WriteHeader(204)
	})
	r := runWindow(context.Background(), b, Upload, WindowOptions{1, 5, 2 << 20}, dial, tls, 300*time.Millisecond)
	if r.OK || r.Bytes != 512<<10 || r.AttemptedBytes != 1536<<10 || r.Completed != 0 || r.Mbps != nil || r.Window != nil || r.Error != "speed test origin HTTP 403" {
		t.Fatalf("%+v", r)
	}
}
