package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Apply the location's network policy before parsing requests or issuing
// authentication challenges, including on a dual-protocol location.
type warpHTTPListener struct {
	net.Listener
	front *warpFront
}

func (l warpHTTPListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		remote, rok := c.RemoteAddr().(*net.TCPAddr)
		local, lok := c.LocalAddr().(*net.TCPAddr)
		if rok && lok && l.front.allowed(remote.AddrPort().Addr(), local.AddrPort().Addr()) {
			return c, nil
		}
		c.Close()
	}
}

func (f *warpFront) serveHTTP(ctx context.Context, l net.Listener) error {
	// ReverseProxy removes hop-by-hop headers and streams request and response
	// bodies. There is no direct, environment, URL-relay or local DNS path.
	// Avoid pooled upstream sockets crossing an engine switch or authentication boundary.
	tr := &http.Transport{DialContext: f.warpHTTPDial, DisableCompression: true, DisableKeepAlives: true}
	forward := &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.Host = p.In.URL.Host
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.Out.Header.Del("Proxy-Authorization")
			p.Out.Trailer = nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "Tunnel unavailable", http.StatusBadGateway)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	t := f.location
	want := sha256.Sum256([]byte(t.SocksUsername + ":" + t.SocksPassword))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t.AuthRequired {
			scheme, payload, ok := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
			raw, err := base64.StdEncoding.DecodeString(payload)
			got := sha256.Sum256(raw)
			if !ok || len(r.Header.Values("Proxy-Authorization")) != 1 || !strings.EqualFold(scheme, "Basic") || err != nil || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				w.Header().Set("Proxy-Authenticate", `Basic realm="RegionHop"`)
				http.Error(w, "Proxy authentication required", http.StatusProxyAuthRequired)
				return
			}
		}
		r.Header.Del("Proxy-Authorization")
		if r.Method == http.MethodConnect {
			if r.URL.Host == "" || r.URL.Host != r.RequestURI || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				http.Error(w, "Expected a CONNECT authority", http.StatusBadRequest)
				return
			}
			f.warpHTTPConnect(w, r)
			return
		}
		if r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
			http.Error(w, "Expected an absolute HTTP URL or CONNECT", http.StatusBadRequest)
			return
		}
		forward.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 15 * time.Second, DisableGeneralOptionsHandler: true,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(warpHTTPListener{l, f})
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (f *warpFront) warpHTTPDial(ctx context.Context, _, address string) (net.Conn, error) {
	p := f.acquire()
	if p == nil {
		return nil, errors.New("tunnel unavailable")
	}
	c, err := f.dialWorker(ctx, p, address)
	if err != nil {
		f.release(p)
		return nil, err
	}
	return &warpHTTPConn{c, p, sync.OnceFunc(func() { f.release(p) })}, nil
}

type warpHTTPConn struct {
	net.Conn
	worker  *warpProcess
	release func()
}

func (c *warpHTTPConn) Close() error {
	defer c.release()
	return c.Conn.Close()
}

func (c *warpHTTPConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.worker.received.Add(uint64(n))
	return n, err
}
func (c *warpHTTPConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.worker.sent.Add(uint64(n))
	return n, err
}

func (f *warpFront) dialWorker(ctx context.Context, p *warpProcess, address string) (net.Conn, error) {
	host, rawPort, err := net.SplitHostPort(address)
	port, e := strconv.ParseUint(rawPort, 10, 16)
	if err != nil || e != nil || port == 0 || len(host) == 0 || len(host) > 255 {
		return nil, errors.New("invalid proxy target")
	}
	if p == nil {
		return nil, errors.New("tunnel unavailable")
	}
	b, err := p.connectLocal(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.failed.Add(1)
			select {
			case f.stalled <- p:
			default:
			}
		}
		return nil, err
	}
	req := []byte{5, 1, 0}
	ip := net.ParseIP(host)
	switch {
	case ip.To4() != nil:
		req = append(append(req, 1), ip.To4()...)
	case ip != nil:
		req = append(append(req, 4), ip...)
	default:
		req = append(append(req, 3, byte(len(host))), host...)
	}
	b, reply, err := p.requestTCP(ctx, b, binary.BigEndian.AppendUint16(req, uint16(port)))
	if err != nil {
		return nil, err
	}
	if reply[1] != 0 {
		b.Close()
		return nil, errors.New("tunnel CONNECT failed")
	}
	b.SetDeadline(time.Time{})
	return b, nil
}

func (f *warpFront) warpHTTPConnect(w http.ResponseWriter, r *http.Request) {
	p := f.acquire()
	if p != nil {
		defer f.release(p)
	}
	upstream, err := f.dialWorker(r.Context(), p, r.URL.Host)
	if err != nil {
		http.Error(w, "Tunnel unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	downstream, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer downstream.Close()
	tcp, ok := downstream.(*net.TCPConn)
	if !ok {
		return
	}
	stop := context.AfterFunc(r.Context(), func() { downstream.Close(); upstream.Close() })
	defer stop()
	if _, err = io.WriteString(downstream, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	p.relayWarp(tcp, rw.Reader, upstream.(*net.TCPConn))
}
