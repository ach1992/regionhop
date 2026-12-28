package quality

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Only the built-in manual pool uses LibreSpeed. Operator-provided origins
// always keep their existing protocol and receipt requirements.
const (
	clouvider = "https://ams.speedtest.clouvider.net"
	sharktech = "https://amsspeed.sharktech.net"
)

type destination struct {
	origin string
	libre  bool
}

type statusError int

func (s statusError) Error() string { return fmt.Sprintf("speed test origin HTTP %d", s) }

var errRequest = errors.New("speed test request failed")

func unavailable(err error) bool {
	code, ok := err.(statusError)
	return err == errRequest || ok && (code == 403 || code == 429 || code >= 500)
}

// Check for a rejected POST without spending any of the upload allowance.
// A successful probe never substitutes for validation of the actual upload.
func checkUpload(parent context.Context, b Budget, target destination, dial Dial, config *tls.Config) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	u, _ := b.origin()
	client, closeClient := tunnelClient(ctx, u, dial, config, false)
	defer closeClient()
	u.Path = "/__up"
	if target.libre {
		u.Path = "/backend/empty.php"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), http.NoBody)
	if err != nil {
		return errRequest
	}
	requestHeaders(req)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := client.Do(req)
	if err != nil {
		return errRequest
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 204 {
		return statusError(resp.StatusCode)
	}
	return nil
}

// MeasureOrigins is for manual diagnostics only. No retry after a single
// payload byte, even if a concurrent sibling received a rejection.
func MeasureOrigins(ctx context.Context, b Budget, m Mode, o *WindowOptions, dial Dial, extra []string, public bool) Result {
	pool := []destination{{origin: b.Origin}}
	for _, s := range extra {
		pool = append(pool, destination{origin: s})
	}
	if public && b.Origin == DefaultOrigin && len(extra) == 0 {
		pool = append(pool, destination{clouvider, true}, destination{sharktech, true})
	}
	return measurePool(ctx, b, m, o, dial, pool, nil)
}

func measurePool(parent context.Context, b Budget, m Mode, o *WindowOptions, dial Dial, pool []destination, config *tls.Config) (r Result) {
	if dial == nil || len(pool) == 0 || (m.Direction != Download && m.Direction != Upload) {
		return Result{Error: "invalid speed test route or direction"}
	}
	if o != nil && !o.valid() {
		return Result{Error: "invalid capacity test settings"}
	}
	for _, target := range pool {
		b.Origin = target.origin
		if err := b.Validate(); err != nil {
			return Result{Error: err.Error()}
		}
	}
	ctx, cancel := context.WithTimeout(parent, b.Timeout)
	defer cancel()
	for _, target := range pool {
		if ctx.Err() != nil {
			return Result{Error: ctx.Err().Error()}
		}
		b.Origin = target.origin
		if target.libre && m.Direction == Download {
			// LibreSpeed serves whole MiB only. Never round a Quick request up.
			flows := 1
			if m.Aggregate {
				flows = b.AggregateFlows
			}
			if o == nil && (b.DownloadBytes%int64(flows) != 0 || (b.DownloadBytes/int64(flows))%(1<<20) != 0) || o != nil && o.Limit < int64(o.Flows)<<20 {
				continue
			}
		}
		if len(pool) > 1 && m.Direction == Upload {
			// An empty body can be rejected by a working upload endpoint.
			// A method refusal explicitly rules out the payload POST.
			if err := checkUpload(ctx, b, target, dial, config); unavailable(err) || err == statusError(http.StatusMethodNotAllowed) {
				r = Result{Origin: target.origin, Error: err.Error()}
				continue
			}
		}
		if o == nil {
			r = measureTarget(ctx, b, m, dial, config, target.libre)
		} else {
			r = windowTarget(ctx, b, m.Direction, *o, dial, config, 1500*time.Millisecond, target.libre)
		}
		r.Origin = target.origin
		if !r.retryable || r.Bytes != 0 || r.AttemptedBytes != 0 || r.Completed != 0 {
			break
		}
	}
	return r
}

func controlledOrigin(b Budget, libre bool) bool {
	return !libre && strings.TrimSuffix(b.Origin, "/") != DefaultOrigin
}

func requestHeaders(req *http.Request) {
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "regionhop")
}
