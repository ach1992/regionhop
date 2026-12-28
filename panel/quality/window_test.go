package quality

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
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
					time.Sleep(420 * time.Millisecond)
					w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
					w.WriteHeader(204)
				} else {
					n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
					time.Sleep(550 * time.Millisecond)
					w.WriteHeader(200)
					io.CopyN(w, zeros{}, n/2)
					time.Sleep(200 * time.Millisecond)
					n -= n / 2
					io.CopyN(w, zeros{}, n)
				}
			})
			b.Timeout = 8 * time.Second
			o := WindowOptions{4, 3, 16 << 20}
			if d == Download {
				o.Limit = 8 << 20
			} // exercise cap before the window ends with smaller initial GETs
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
	for _, o := range []WindowOptions{{3, 5, 1024}, {4, 15, 1024}, {8, 5, -1}, {4, 10, 1024}} {
		if r := MeasureWindow(context.Background(), b, Download, o, dial); r.OK || r.Error == "" || calls.Load() != 0 {
			t.Fatal(r)
		}
	}
	o := WindowOptions{8, 5, 8 << 20}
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
func TestWindowDelayedReceipt(t *testing.T) {
	b, dial, tls, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		if n == 768<<10 {
			time.Sleep(1100 * time.Millisecond)
		}
		w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
		w.WriteHeader(204)
	})
	r := runWindow(context.Background(), b, Upload, WindowOptions{1, 5, 1 << 20}, dial, tls, 250*time.Millisecond)
	if r.OK || r.Bytes != 1<<20 || r.Mbps != nil || r.Error != "byte cap reached before one full second of measurement" {
		t.Fatal(r)
	}
}
func TestWindowFairShare(t *testing.T) {
	for _, d := range []Direction{Upload, Download} {
		t.Run(string(d), func(t *testing.T) {
			var active atomic.Int32
			ready := make(chan struct{})
			b, dial, tls, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				n := r.ContentLength
				if d == Download {
					n, _ = strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
				} else {
					io.Copy(io.Discard, r.Body)
				}
				if n == 384<<10 {
					if active.Add(1) == 8 {
						close(ready)
					}
					select {
					case <-ready:
					case <-r.Context().Done():
						return
					case <-time.After(2 * time.Second):
						return
					}
				}
				if d == Download {
					io.CopyN(w, zeros{}, n)
				} else {
					w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
					w.WriteHeader(204)
				}
			})
			r := runWindow(context.Background(), b, d, WindowOptions{8, 5, 4 << 20}, dial, tls, 700*time.Millisecond)
			if active.Load() != 8 || r.Bytes != 4<<20 || r.Completed != 8 {
				t.Fatalf("%+v active=%d", r, active.Load())
			}
		})
	}
}
func TestWindowTruncatedDownload(t *testing.T) {
	for _, flows := range []int{1, 4} {
		var calls atomic.Int32
		b, dial, tls, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				io.CopyN(w, zeros{}, 32<<10)
				return
			}
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		})
		r := runWindow(context.Background(), b, Download, WindowOptions{flows, 5, 8 << 20}, dial, tls, time.Second)
		if r.Bytes != 32<<10 || r.OK || r.Mbps != nil || r.Completed != 0 || r.Error == "" {
			t.Fatal(r)
		}
	}
}

func TestChunkAdaptation(t *testing.T) {
	for _, d := range []Direction{Upload, Download} {
		c := initialChunk(d, 8, false)
		if c.size != 256<<10 {
			t.Fatal(c)
		}
		for range 8 {
			c.next(150*time.Millisecond, 3*time.Second)
		}
		if c.size != c.ceiling {
			t.Fatal(c)
		}
		for range 8 {
			c.next(2*time.Second, time.Second)
		}
		if c.size != 64<<10 {
			t.Fatal(c)
		}
	}
	c := initialChunk(Download, 8, true)
	c.next(2*time.Second, time.Second)
	if c.size != 1<<20 {
		t.Fatal(c)
	}
}
func TestWindowReadDeadline(t *testing.T) {
	b, d, c, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	b.Timeout = 500 * time.Millisecond
	r := runWindow(context.Background(), b, Download, WindowOptions{1, 3, 8 << 20}, d, c, time.Second)
	if r.OK || r.Error != context.DeadlineExceeded.Error() || r.Bytes != 7 || r.Mbps != nil {
		t.Fatal(r)
	}
}
