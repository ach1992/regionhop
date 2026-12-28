package quality

import (
	"context"
	"crypto/tls"
	"io"
	"sync"
	"time"
)

// WindowOptions applies only to explicit panel capacity tests.
type WindowOptions struct {
	Flows   int
	Seconds int
	Limit   int64
}
type WindowResult struct {
	MeasuredBytes int64    `json:"measuredBytes"`
	MeasuredMs    float64  `json:"measuredMs"`
	PeakMbps      *float64 `json:"peakMbps,omitempty"`
	Capped        bool     `json:"capped"`
}
type observedReader struct {
	io.Reader
	progress func(int)
}

func (r observedReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.progress(n)
	}
	return n, err
}

// Bucket payload as it crosses the application boundary, never as a
// lump sum at request completion. Publish only after every response validates.
type meter struct {
	start time.Time
	bins  []int64
}

func (m *meter) add(at time.Time, n int) {
	elapsed := at.Sub(m.start)
	if elapsed >= 0 && elapsed < time.Duration(len(m.bins))*time.Second {
		m.bins[int(elapsed/time.Second)] += int64(n)
	}
}
func (m *meter) result(end time.Time) WindowResult {
	span := min(end.Sub(m.start), time.Duration(len(m.bins))*time.Second)
	w := WindowResult{MeasuredMs: max(0, span.Truncate(time.Second).Seconds()*1000), Capped: span < time.Duration(len(m.bins))*time.Second}
	for i, n := range m.bins {
		if time.Duration(i+1)*time.Second <= span {
			w.MeasuredBytes += n
			rate := float64(n) * 8 / 1e6
			if w.PeakMbps == nil || rate > *w.PeakMbps {
				w.PeakMbps = &rate
			}
		}
	}
	return w
}

func MeasureWindow(ctx context.Context, b Budget, d Direction, o WindowOptions, dial Dial) Result {
	return runWindow(ctx, b, d, o, dial, nil, 1500*time.Millisecond)
}
func runWindow(parent context.Context, b Budget, d Direction, o WindowOptions, dial Dial, config *tls.Config, warm time.Duration) (r Result) {
	return windowTarget(parent, b, d, o, dial, config, warm, false)
}
func (o WindowOptions) valid() bool {
	return (o.Flows == 1 || o.Flows == 4 || o.Flows == 8) && (o.Seconds == 3 || o.Seconds == 5) && o.Limit >= int64(4*o.Flows)
}

// Start conservatively on an unknown path. Increase only on quick
// acknowledgements, and shrink slow or final transfers. LibreSpeed GETs
// must remain whole MiB. The total byte cap and deadline never change.
type windowChunk struct{ size, floor, ceiling int64 }

func initialChunk(d Direction, flows int, libre bool) windowChunk {
	c := windowChunk{floor: 64 << 10, ceiling: 4 << 20}
	if d == Upload {
		c.ceiling = 1 << 20
	} else if libre {
		c.floor = 1 << 20
	}
	c.size = max(c.floor, min(c.ceiling, (2<<20)/int64(flows)))
	return c
}
func (c *windowChunk) next(elapsed, remaining time.Duration) {
	if elapsed > time.Second || remaining <= elapsed {
		c.size = max(c.floor, c.size/2)
	} else if elapsed < 400*time.Millisecond && remaining > 2*elapsed {
		c.size = min(c.ceiling, c.size*2)
	}
}
func windowTarget(parent context.Context, b Budget, d Direction, o WindowOptions, dial Dial, config *tls.Config, warm time.Duration, libre bool) (r Result) {
	if err := b.Validate(); err != nil {
		r.Error = err.Error()
		return
	}
	if dial == nil || (d != Download && d != Upload) || !o.valid() {
		r.Error = "invalid capacity test settings"
		return
	}
	u, _ := b.origin()
	controlled := controlledOrigin(b, libre)
	if libre && d == Download {
		o.Limit = o.Limit / (int64(o.Flows) << 20) * (int64(o.Flows) << 20)
	}
	ctx, cancel := context.WithTimeout(parent, b.Timeout)
	defer cancel()
	r.Flows = o.Flows
	// Reserve bytes before starting requests. Share the cap across all flows,
	// including warm-up and any requests still draining at the window boundary.
	var mu sync.Mutex
	var lastPayload time.Time
	type flowResult struct {
		accepted, attempted, reserved int64
		err                           error
	}
	done := make(chan flowResult, o.Flows)
	start := time.Now()
	m := meter{start.Add(warm), make([]int64, o.Seconds)}
	end := m.start.Add(time.Duration(o.Seconds) * time.Second)
	progress := func(n int) { mu.Lock(); lastPayload = time.Now(); m.add(lastPayload, n); mu.Unlock() }
	// Split the cap before launching workers. A fast worker must not spend
	// another connection's allowance during either phase.
	for i := range o.Flows {
		go func() {
			limit := o.Limit / int64(o.Flows)
			if int64(i) < o.Limit%int64(o.Flows) {
				limit++
			}

			c, closeClient := tunnelClient(ctx, u, dial, config, true)
			var f flowResult
			chunk := initialChunk(d, o.Flows, libre)
			defer func() { closeClient(); done <- f }()
			for ctx.Err() == nil && time.Now().Before(end) {
				left := limit - f.reserved
				if left == 0 {
					break
				}
				size := min(chunk.size, left)
				warming := time.Now().Before(m.start)
				if warming {
					available := limit/4 - f.reserved
					if libre && d == Download {
						available = available >> 20 << 20
					}
					if available == 0 {
						select {
						case <-ctx.Done():
						case <-time.After(time.Until(m.start)):
						}
						continue
					}
					size = min(size, available)
				}
				// Finish a small capped sample in one request when possible.
				if left <= chunk.ceiling && left <= 2*size && !warming {
					size = left
				}
				f.reserved += size
				sent := time.Now()
				s := transferProgress(ctx, c, u, d, size, controlled, progress, libre)
				chunk.next(time.Since(sent), time.Until(end))
				f.attempted += s.n
				if d == Download {
					f.accepted += s.n
				}
				if s.err != nil {
					f.err = s.err
					return
				}
				if d == Upload {
					f.accepted += s.n
				}
			}
			f.err = ctx.Err()
		}()
	}
	for range o.Flows {
		s := <-done
		if d == Upload {
			r.AttemptedBytes += s.attempted
		}
		r.Bytes += s.accepted
		r.ExpectedBytes += s.reserved
		if s.err == nil && s.accepted > 0 {
			r.Completed++
		} else if s.err != nil && r.Error == "" {
			r.Error = s.err.Error()
			r.retryable = unavailable(s.err)
			cancel()
		}
	}
	finish := time.Now()
	r.DurationMs = finish.Sub(start).Seconds() * 1000

	if r.Error != "" {
		return
	}
	if ctx.Err() != nil {
		r.Error = ctx.Err().Error()
		return
	}
	// Waiting for an upload receipt cannot extend a capped sample.
	if r.ExpectedBytes == o.Limit {
		finish = lastPayload
	}
	w := m.result(finish)

	if w.PeakMbps == nil && r.Bytes == o.Limit {
		r.Error = "byte cap reached before one full second of measurement"
		return
	}
	if w.PeakMbps != nil && w.MeasuredBytes == 0 {
		r.Error = "no payload during measurement window"
		return
	}
	if w.PeakMbps == nil || r.Bytes != r.ExpectedBytes || r.Completed != r.Flows {
		r.Error = "insufficient measured payload or duration"
		return
	}
	r.Window = &w
	if d == Upload {
		r.Confirmation = "http"
		if controlled {
			r.Confirmation = "receipt"
		}
	}
	rate := float64(w.MeasuredBytes) * 8 / 1000 / w.MeasuredMs
	r.Mbps = &rate
	r.OK = true
	return
}
