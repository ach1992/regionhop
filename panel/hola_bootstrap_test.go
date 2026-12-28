package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHolaCountry(t *testing.T) {
	for _, tc := range []struct {
		want, got string
		ok        bool
	}{{"TR", "TR", true}, {"AE", "US", false}, {"AE", "", false}, {"", "", false}, {"TR", "XX", false}} {
		if (confirmHola(warpState{country: tc.got}, tc.want) == nil) != tc.ok {
			t.Fatal(tc)
		}
	}
}

func TestHolaSessionLock(t *testing.T) {
	file := filepath.Join(t.TempDir(), "hola-proxy")
	if err := os.WriteFile(file, []byte("stub"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	unlock, err := lockHola(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if release, err := lockHola(stopped, file); err == nil {
		release()
		t.Fatal("overlapping helpers")
	}
	unlock()
	again, err := lockHola(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestHolaMissingHelper(t *testing.T) {
	dir := t.TempDir()
	o := warpOptions{core: dir, dir: dir, identity: filepath.Join(dir, "warp.toml"), location: Tunnel{Region: "TR", Engine: warpEngine, Warp: &WarpSettings{Provider: "hola"}}}
	for _, p := range []string{"aether", "warp.toml"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if p, _, err := o.start(context.Background(), nil, false); p != nil || !errors.Is(err, errHola) {
		t.Fatal("missing helper must not use Psiphon or trigger identity repair", err)
	}
}

func TestHolaLifecycle(t *testing.T) {
	for _, tool := range []string{"python3", "ss"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool)
		}
	}
	o := warpOptions{core: t.TempDir(), location: Tunnel{Region: "TR"}}
	path := filepath.Join(o.core, "hola-proxy")
	fixture := `#!/usr/bin/env python3
import socket,sys,time
assert sys.argv[1:4]==['-country','tr','-bind-address']
assert sys.argv[5:]==['-proxy-type','direct']
s=socket.socket()
s.bind(('127.0.0.1',int(sys.argv[4].split(':')[1])))
s.listen()
time.sleep(30)
`
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := os.WriteFile(path, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"TR", "US"} {
		addr, release, err := o.hola(ctx, func(context.Context, *http.Client) warpState { return warpState{country: code} })
		if release != nil {
			release()
		}
		if code == "TR" {
			if err != nil || !strings.HasPrefix(addr, "http://127.0.0.1:") {
				t.Fatal(addr, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "observed US") || addr != "" {
			t.Fatal(addr, err)
		}
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'secret temporary ban detected' >&2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := o.hola(ctx, exitState); err == nil || !strings.Contains(err.Error(), "temporarily blocked") || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}
