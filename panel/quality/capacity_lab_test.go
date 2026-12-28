package quality

import (
	"context"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"
)

// Loopback TLS with actual transfer/receipt validation. Model response
// latency, not a claim about throughput on a particular external route.
func TestCapacityLab(t *testing.T) {
	if os.Getenv("REGIONHOP_QUEUE_LAB") != "1" {
		t.Skip("opt-in load test")
	}
	for _, d := range []Direction{Download, Upload} {
		for _, seconds := range []int{3, 5} {
			b, dial, c, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				n := r.ContentLength
				if r.Method == "POST" {
					io.Copy(io.Discard, r.Body)
				} else {
					n, _ = strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
				}
				time.Sleep(350 * time.Millisecond)
				if r.Method == "POST" {
					w.Header().Set("X-RegionHop-Received-Bytes", strconv.FormatInt(n, 10))
					w.WriteHeader(204)
				} else {
					io.CopyN(w, zeros{}, n)
				}
			})
			b.Timeout = 12 * time.Second
			o := WindowOptions{8, seconds, 128 << 20}
			r := runWindow(context.Background(), b, d, o, dial, c, 1500*time.Millisecond)
			if !r.OK || r.Completed != 8 || r.Bytes != r.ExpectedBytes || r.Bytes > o.Limit || r.Window == nil || r.Window.MeasuredMs < 1000 || d == Upload && r.Confirmation != "receipt" {
				t.Fatalf("%+v", r)
			}
			t.Logf("%s %ds %.1f Mbps validated %d measured %.0fms total %.0fms", d, seconds, *r.Mbps, r.Bytes, r.Window.MeasuredMs, r.DurationMs)
		}
	}
}
