package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWarpEngineTransition(t *testing.T) {
	old := portAvailable
	portAvailable = func(int) bool { return true }
	defer func() { portAvailable = old }()
	for _, form := range []bool{false, true} {
		f := newLocationFixture(t)
		m := &f.manager
		m.creds.ConfigJSON = `{"disableLocalHTTPProxy":false,"localHttpProxyPort":17812}`
		if _, err := m.save(Tunnel{Name: "old", Region: "NL", SocksPort: 17811}, ""); err != nil {
			t.Fatal(err)
		}
		original := f.get(t, "old")
		next := original
		if form {
			next = m.editableLocation(original)
		}
		next.Engine = warpEngine
		a := app{locationStore: m, creds: m.creds}
		save := func() (int, error) {
			if form {
				return a.saveLocationForm(next, "old")
			}
			return m.save(next, "old")
		}
		m.verifySwitch = func(Tunnel) error { return errors.New("unreachable") }
		if _, err := save(); err == nil || f.get(t, "old").Engine != "" || f.states["old"] != "active" {
			t.Fatal("engine rollback", err)
		}
		m.verifySwitch = func(Tunnel) error { return nil }
		if _, err := save(); err != nil {
			t.Fatal(err)
		}
		got := f.get(t, "old")
		if !got.httpEnabled() || got.HTTPPort != 17812 || got.SocksPort != 17811 || got.LegacyHTTP != nil || got.Engine != warpEngine {
			t.Fatalf("migration: %+v", got)
		}
	}
}

func TestWarpIdentityTransaction(t *testing.T) {
	root := t.TempDir()
	key := filepath.Join(root, "warp.toml")
	exe := filepath.Join(root, "aether")
	o := warpOptions{core: root, identity: key}
	write := func(body string) {
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		b, e := os.ReadFile(key)
		if e != nil || string(b) != want {
			t.Fatal("unexpected identity")
		}
	}
	write("echo -n initial > \"$4\"")
	if err := o.ensureIdentity(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	write("echo -n error > \"$4\"; exit 1")
	if err := o.ensureIdentity(context.Background(), false); err != nil {
		t.Fatal("existing key not reused")
	}
	if err := o.ensureIdentity(context.Background(), true); err == nil {
		t.Fatal("failed repair")
	}
	check("initial")
	write("test \"$AETHER_REPROVISION\" = 1 && test \"$(cat \"$4\")\" = initial && echo -n repaired > \"$4\"")
	if err := o.ensureIdentity(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	check("repaired")
	if err := os.Chmod(key, 0644); err != nil {
		t.Fatal(err)
	}
	if err := o.ensureIdentity(context.Background(), true); err == nil {
		t.Fatal("public key file accepted")
	}
}
func TestWarpIntervals(t *testing.T) {
	now := time.Now()
	if nextWarpDelay(600*time.Second, now, now.Add(time.Minute), now.Add(5*time.Second)) != 5*time.Second || nextWarpDelay(time.Hour, now, now.Add(time.Second), time.Time{}) != time.Second {
		t.Fatal("deadline starvation")
	}
	h := warpHealth{confirmations: 1}
	if h.update(warpState{up: true, country: "NL"}, "", true) || !h.update(warpState{up: true, country: "DE"}, "NL", true) {
		t.Fatal("country policy")
	}
}

func TestCountryCorrectionClearsTransientFailure(t *testing.T) {
	d := WarpDetails{State: "correcting", Reason: "country mismatch", Error: "candidate failed", Since: 42, Region: "CH"}
	d.connected()
	if d.State != "connected" || d.Error != "" || d.Reason != "" || d.Since != 42 {
		t.Fatal(d)
	}
	d.Region = ""
	var r row
	r.setWarp(d)
	if r.Status != "active" || r.ExitRegion == exitRegionLabel("CH") {
		t.Fatal("unverified geography retained")
	}
}

func TestCorrectionReplacementStatus(t *testing.T) {
	d := WarpDetails{State: "correcting", Reason: "country mismatch", Error: "failed candidate", Since: 15}
	d.activated(warpState{country: "CH", up: true, verified: true}, time.Unix(50, 0))
	if d.State != "connected" || d.Region != "CH" || d.Since != 50 || d.Checked != 50 || d.Recovered != 50 || d.Reason != "" || d.Error != "" {
		t.Fatal(d)
	}
}

func TestBootstrapWarningIsIndependentOfExit(t *testing.T) {
	var d WarpDetails
	s := warpState{country: "AE", up: true, verified: true, bootstrapWarning: "FR"}
	d.activated(s, time.Unix(123, 0))
	if d.BootstrapWarning != "FR" || d.Region != "AE" || d.State != "connected" || d.Error != "" || d.Reason != "" || d.Recovered != 0 {
		t.Fatal(d)
	}
	d.withdrawn("offline")
	if d.BootstrapWarning != "" || d.Region != "" || d.State != "reconnecting" {
		t.Fatal(d)
	}
	d.activated(s, time.Unix(234, 0))
	s.verified = false
	if promote(nil, warpState{}, s, "AE") {
		t.Fatal("unverified exit accepted")
	}
	s.verified = true
	s.bootstrapWarning = ""
	d.activated(s, time.Unix(456, 0))
	if d.BootstrapWarning != "" {
		t.Fatal("stale warning")
	}
}
