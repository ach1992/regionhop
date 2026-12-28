package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var errHola = errors.New("Hola bootstrap")

// Hola direct sessions share a source IP. Serialize only this short setup,
// across systemd instances, using the shared executable as the lock inode.
// A process exit releases its descriptor even if the manager is killed.
func lockHola(ctx context.Context, path string) (func(), error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, errors.New("hola-proxy is unavailable; repair the installation")
	}
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, errors.New("timed out waiting for another regional handshake")
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func confirmHola(s warpState, target string) error {
	if !validRegionCode(target) || s.country == "" {
		return errors.New("exit country unavailable")
	}
	if s.country != target {
		return fmt.Errorf("requested %s, observed %s", target, s.country)
	}
	return nil
}

func (o warpOptions) hola(ctx context.Context, lookup func(context.Context, *http.Client) warpState) (string, func(), error) {
	target := o.location.Region
	if !validRegionCode(target) {
		return "", nil, errors.New("expected a country")
	}
	exe := filepath.Join(o.core, "hola-proxy")
	unlock, e := lockHola(ctx, exe)
	if e != nil {
		return "", nil, e
	}
	var p *warpProcess
	var dir string
	release := func() {
		if p != nil {
			p.stop()
		}
		if dir != "" {
			os.RemoveAll(dir)
		}
		unlock()
	}
	keep := false
	defer func() {
		if !keep {
			release()
		}
	}()
	dir, e = os.MkdirTemp("", ".hola-*")
	if e != nil {
		return "", nil, e
	}
	addr, e := loopAddress()
	if e != nil {
		return "", nil, e
	}
	var diag holaDiagnostic
	p, e = runChildWithStderr(dir, addr, exe, &diag, "-country", strings.ToLower(target), "-bind-address", addr, "-proxy-type", "direct")
	if e != nil {
		return "", nil, e
	}
	deadline, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	u := &url.URL{Scheme: "http", Host: addr}
	tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		select {
		case <-p.done:
			return "", nil, diag.failure("helper exited before country verification")
		case <-deadline.Done():
			return "", nil, diag.failure("could not verify regional proxy in time")
		case <-time.After(400 * time.Millisecond):
			if !p.pinListener(deadline) {
				continue
			}
			s := lookup(deadline, client)
			if s.country == "" {
				continue
			}
			if e = confirmHola(s, target); e != nil {
				return "", nil, e
			}
			if !p.ownsListener() {
				return "", nil, errors.New("helper stopped during verification")
			}
			keep = true
			return u.String(), release, nil
		}
	}
}

// Retain only known failure categories. Helper output may contain credentials.
type holaDiagnostic struct{ banned, expired atomic.Bool }

func (d *holaDiagnostic) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("temporary ban detected")) {
		d.banned.Store(true)
	}
	if bytes.Contains(b, []byte("expired fallback config")) {
		d.expired.Store(true)
	}
	return len(b), nil
}
func (d *holaDiagnostic) failure(reason string) error {
	if d.banned.Load() {
		return errors.New("Hola temporarily blocked this IP; retry later")
	}
	if d.expired.Load() {
		return errors.New("Hola bootstrap configuration expired")
	}
	return errors.New(reason)
}
