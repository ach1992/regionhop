/*
	Package quality measures application-level throughput without choosing a

network route. The caller supplies an explicitly owned, tunneled dialer.
*/
package quality

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"

	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"

	"sync"

	"time"
)

const DefaultOrigin = "https://speed.cloudflare.com"

// Budget bounds measurement traffic, not the proxy's user traffic. Bytes
// are the TOTAL per test, divided across the requested number of flows.
type Budget struct {
	Origin                     string
	DownloadBytes, UploadBytes int64
	Timeout                    time.Duration
	AggregateFlows             int
}

func DefaultBudget() Budget {
	return Budget{DefaultOrigin, 3 << 20, 2 << 20, 45 * time.Second, 3}
}

// CheckTimeout is the overall native quality operation budget: four pairs
// of three requests, plus establishment/control overhead. Cleanup may
// continue after cancellation, and must still be acknowledged separately.
func (b Budget) CheckTimeout() time.Duration {
	const overhead = 5 * time.Minute
	const max = time.Duration(math.MaxInt64)
	if b.Timeout > (max-overhead)/12 {
		return max
	}
	return 12*b.Timeout + overhead
}

func (b Budget) origin() (*url.URL, error) {
	u, err := url.Parse(b.Origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("speed test origin must be a bare HTTPS origin")
	}
	if u.Port() != "" {
		p, err := strconv.Atoi(u.Port())
		if err != nil || p < 1 || p > 65535 {
			return nil, errors.New("invalid speed test origin port")
		}
	}
	return u, nil
}

func (b Budget) Validate() error {
	if _, err := b.origin(); err != nil {
		return err
	}
	// +1 detects an oversized download without accepting a partial sample.
	if b.DownloadBytes <= 0 || b.UploadBytes <= 0 || b.DownloadBytes == math.MaxInt64 ||
		b.Timeout <= 0 || b.AggregateFlows <= 0 ||
		int64(b.AggregateFlows) > b.DownloadBytes || int64(b.AggregateFlows) > b.UploadBytes {
		return errors.New("invalid speed test byte, duration or flow budget")
	}
	return nil
}

type Direction string

const (
	Download Direction = "download"
	Upload   Direction = "upload"
)

type Mode struct {
	Direction Direction
	Aggregate bool
}

func ParseMode(s string) (Mode, bool) {
	switch s {
	case "download":
		return Mode{Download, false}, true
	case "upload":
		return Mode{Upload, false}, true
	case "download-aggregate":
		return Mode{Download, true}, true
	case "upload-aggregate":
		return Mode{Upload, true}, true
	default:
		return Mode{}, false
	}
}

// A missing Mbps is intentional: partial transfers, early HTTP responses,
// rejected requests and canceled diagnostics are not zero-speed samples.
type Result struct {
	Origin    string `json:"origin,omitempty"`
	retryable bool
	OK        bool     `json:"ok"`
	Mbps      *float64 `json:"mbps,omitempty"`
	// Download: bytes received. Upload: bytes in completed, accepted flows;
	// exact remote delivery is asserted only for a controlled receipt.
	Bytes          int64   `json:"bytes"`
	AttemptedBytes int64   `json:"attemptedBytes,omitempty"`
	ExpectedBytes  int64   `json:"expectedBytes"`
	DurationMs     float64 `json:"durationMs"`
	Flows          int     `json:"flows"`
	Completed      int     `json:"completed"`
	Error          string  `json:"error,omitempty"`
	// For uploads, a controlled origin returns an exact receipt. The
	// public default supplies HTTP acceptance, not an exact remote count.
	Confirmation string        `json:"confirmation,omitempty"`
	Window       *WindowResult `json:"window,omitempty"`
}

type Dial func(context.Context, string) (net.Conn, error)

type sample struct {
	n   int64
	err error
}

type countReader struct {
	mu     sync.Mutex
	r      io.Reader
	n      int64
	closed bool
}

func (r *countReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := r.r.Read(p)
	r.n += int64(n)
	return n, err
}
func (r *countReader) Close() error {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	return nil
}

// Freeze consumption even if net/http's request writer has not exited.
func (r *countReader) finish() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.n
}

// Measure uses whole-request elapsed time, including connection/TLS setup.
// Aggregate throughput uses total completed bytes / wall-clock duration,
// not the sum of independently timed request rates.
func Measure(ctx context.Context, b Budget, m Mode, dial Dial) Result {
	return measure(ctx, b, m, dial, nil)
}

func measure(ctx context.Context, b Budget, m Mode, dial Dial, tlsConfig *tls.Config) Result {
	return measureTarget(ctx, b, m, dial, tlsConfig, false)
}
func measureTarget(ctx context.Context, b Budget, m Mode, dial Dial, tlsConfig *tls.Config, libre bool) Result {
	var result Result
	if err := b.Validate(); err != nil {
		result.Error = err.Error()
		return result
	}
	if dial == nil || (m.Direction != Download && m.Direction != Upload) {
		result.Error = "invalid speed test route or direction"
		return result
	}
	u, _ := b.origin()
	n := b.DownloadBytes
	if m.Direction == Upload {
		n = b.UploadBytes
	}
	flows := 1
	if m.Aggregate {
		flows = b.AggregateFlows
	}
	result.ExpectedBytes, result.Flows = n, flows
	ctx, cancel := context.WithTimeout(ctx, b.Timeout)
	defer cancel()
	client, closeClient := tunnelClient(ctx, u, dial, tlsConfig, false)
	defer closeClient()
	controlled := controlledOrigin(b, libre)
	// Launch a single bounded batch, with a shared start and deadline.
	done := make(chan sample)
	start := time.Now()
	for i := 0; i < flows; i++ {
		size := n / int64(flows)
		if int64(i) < n%int64(flows) {
			size++
		}
		go func(size int64) { done <- transferProgress(ctx, client, u, m.Direction, size, controlled, nil, libre) }(size)
	}
	for i := 0; i < flows; i++ {
		s := <-done
		if m.Direction == Upload {
			result.AttemptedBytes += s.n
			if s.err == nil {
				result.Bytes += s.n
				result.Confirmation = "http"
				if controlled {
					result.Confirmation = "receipt"
				}
			}
		} else {
			result.Bytes += s.n
		}
		if s.err == nil {
			result.Completed++
		} else if result.Error == "" {
			result.Error = s.err.Error()
			result.retryable = unavailable(s.err)
			// A rejected/incomplete batch cannot be used as a speed
			// measurement. Cancel its remaining traffic promptly.
			cancel()
		}
	}
	elapsed := time.Since(start)
	result.DurationMs = float64(elapsed) / float64(time.Millisecond)
	if result.Completed == flows && result.Bytes == n && elapsed > 0 && ctx.Err() == nil {
		mbps := float64(n) * 8 / elapsed.Seconds() / 1e6
		result.OK, result.Mbps = true, &mbps
	} else if result.Error == "" {
		result.Error = "speed test did not complete"
	}
	// net/http may have returned a canceled request before its dial
	// goroutine returns. Close admission before waiting for actual dials.
	cancel()
	return result
}

func transfer(ctx context.Context, c *http.Client, origin *url.URL, direction Direction, size int64, controlled bool) sample {
	return transferProgress(ctx, c, origin, direction, size, controlled, nil, false)
}
func transferProgress(ctx context.Context, c *http.Client, origin *url.URL, direction Direction, size int64, controlled bool, progress func(int), libre bool) sample {
	u := *origin
	method := http.MethodGet
	var body *countReader
	var reader io.Reader
	var wrote chan error
	if direction == Download {
		u.Path = "/__down"
		u.RawQuery = url.Values{"bytes": {strconv.FormatInt(size, 10)}}.Encode()
	} else {
		method, u.Path = http.MethodPost, "/__up"
		// Incompressible, streaming data; allocation does not scale with
		// the byte budget. Never upload a local file or user data.
		body = &countReader{r: io.LimitReader(rand.Reader, size)}
		reader = body
		if progress != nil {
			reader = observedReader{body, progress}
		}
		wrote = make(chan error, 1)
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				select {
				case wrote <- info.Err:
				default:
				}
			},
		})
	}
	if libre {
		if direction == Download {
			u.Path = "/backend/garbage.php"
			u.RawQuery = url.Values{"ckSize": {strconv.FormatInt(size>>20, 10)}}.Encode()
		} else {
			u.Path = "/backend/empty.php"
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return sample{err: errors.New("cannot construct speed test request")}
	}
	requestHeaders(req)
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := c.Do(req)
	count := func() int64 {
		if body != nil {
			return body.finish()
		}
		return 0
	}
	if err != nil {
		// Do not return URLs or a nested proxy error that may contain
		// sensitive configuration; context and failure stage suffice.
		reason := errRequest
		if ctx.Err() != nil {
			reason = ctx.Err()
		}
		return sample{count(), reason}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && !(direction == Upload && resp.StatusCode == http.StatusNoContent) {
		return sample{count(), statusError(resp.StatusCode)}
	}
	if direction == Download {
		if libre && resp.Header.Get("Content-Type") != "application/octet-stream" {
			return sample{err: errors.New("unexpected speed test content type")}
		}
		if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
			return sample{err: errors.New("unexpected compressed download")}
		}
		if resp.ContentLength >= 0 && resp.ContentLength != size {
			return sample{err: errors.New("unexpected download content length")}
		}
		var src io.Reader = resp.Body
		if progress != nil {
			src = observedReader{src, progress}
		}
		n, err := io.Copy(io.Discard, io.LimitReader(src, size+1))
		if err != nil && ctx.Err() != nil {
			return sample{n, ctx.Err()}
		}
		if err != nil || n != size {
			return sample{n, errors.New("incomplete or oversized download")}
		}
		return sample{n, nil}
	}
	if libre && resp.ContentLength > 0 {
		return sample{count(), errors.New("unexpected upload response")}
	}
	// Read a small acknowledgement to completion; an oversized/failed
	// acknowledgement is not a completed upload.
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if err != nil && ctx.Err() != nil {
		return sample{count(), ctx.Err()}
	}
	if err != nil || n == 64<<10 || libre && n != 0 {
		return sample{count(), errors.New("incomplete upload or acknowledgement")}
	}
	// HTTP response completion and the write trace callback run in
	// different goroutines. Wait for the actual write result rather than
	// sampling a flag that may not have been published yet.
	select {
	case writeErr := <-wrote:
		if writeErr != nil {
			return sample{count(), errors.New("upload request write failed")}
		}
	case <-ctx.Done():
		return sample{count(), ctx.Err()}
	}
	if count() != size {
		return sample{count(), errors.New("incomplete upload")}
	}
	if controlled && resp.Header.Get("X-RegionHop-Received-Bytes") != strconv.FormatInt(size, 10) {
		return sample{count(), errors.New("upload receipt does not match requested bytes")}
	}
	return sample{count(), nil}
}

// Every diagnostic uses an isolated transport scoped to the verified endpoint.
func tunnelClient(ctx context.Context, u *url.URL, dial Dial, tlsConfig *tls.Config, reuse bool) (*http.Client, func()) {
	port := u.Port()
	if port == "" {
		port = "443"
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	// No environment proxies, redirects or compression. Reuse stays within one flow.
	// Every TCP socket is obtained from the caller's exact tunnel.
	var dialMu sync.Mutex
	var dials sync.WaitGroup
	var conns []net.Conn
	finished := false
	tr := &http.Transport{
		DisableCompression: true, DisableKeepAlives: !reuse, TLSClientConfig: tlsConfig,
		DialContext: func(_ context.Context, network, target string) (net.Conn, error) {
			if network != "tcp" || target != addr {
				return nil, errors.New("unexpected speed test destination")
			}
			dialMu.Lock()
			if finished || ctx.Err() != nil {
				dialMu.Unlock()
				return nil, context.Canceled
			}
			dials.Add(1)
			dialMu.Unlock()
			defer dials.Done()
			c, err := dial(ctx, addr)
			if ctx.Err() != nil && c != nil {
				c.Close()
				return nil, ctx.Err()
			}
			if c != nil {
				dialMu.Lock()
				conns = append(conns, c)
				dialMu.Unlock()
			}
			return c, err
		},
	}

	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return client, func() {
		tr.CloseIdleConnections()
		dialMu.Lock()
		finished = true
		dialMu.Unlock()
		dials.Wait()
		// Do not release the shared diagnostic budget while a transport-owned
		// connection can still carry measurement payload. No more dials can
		// append after the admission barrier and wait above.
		for _, c := range conns {
			_ = c.Close()
		}
	}
}
