package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testGroupRoot(t *testing.T) {
	old, prev := queueRoot, groupsPath
	queueRoot = t.TempDir()
	groupsPath = filepath.Join(t.TempDir(), "groups.json")
	t.Cleanup(func() { queueRoot, groupsPath = old, prev })
}
func TestGroupTenLocations(t *testing.T) {
	testGroupRoot(t)
	var wg sync.WaitGroup
	var active, done atomic.Int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var q groupTicket
			defer q.close()
			for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond * 5) {
				ok, e := q.try("Personal", true, groupPolicy{1, 0})
				if e != nil {
					t.Error(e)
					return
				}
				if !ok {
					continue
				}
				if active.Add(1) != 1 {
					t.Error("overlap")
				}
				time.Sleep(15 * time.Millisecond)
				active.Add(-1)
				done.Add(1)
				return
			}
			t.Error("stalled")
		}()
	}
	wg.Wait()
	if done.Load() != 10 {
		t.Fatal(done.Load())
	}
}
func TestGroupPriorityGapAndCrash(t *testing.T) {
	testGroupRoot(t)
	var a, b, c, d groupTicket
	defer a.close()
	defer b.close()
	defer c.close()
	defer d.close()
	policy := groupPolicy{1, 1}
	try := func(q *groupTicket, name string, urgent, want bool) {
		t.Helper()
		ok, e := q.try(name, urgent, policy)
		if e != nil || ok != want {
			t.Fatalf("group %s got %t: %v", name, ok, e)
		}
	}
	try(&a, "A", true, true)
	try(&b, "A", false, false)
	try(&c, "A", true, false)
	try(&d, "B", true, true)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(a.path, old, old)
	a.file.Close()
	a = groupTicket{}
	try(&c, "A", true, false)
	time.Sleep(1100 * time.Millisecond)
	try(&b, "A", false, false)
	try(&c, "A", true, true)
	c.close()
	try(&b, "A", false, false)
	policy = groupPolicy{2, 0}
	try(&b, "A", false, true)
	try(&a, "A", true, true)
	try(&c, "A", true, false)
}
func TestGroupSecrets(t *testing.T) {
	testGroupRoot(t)
	if e := saveGroups(connectionGroups{"G": {1, 15}}); e != nil {
		t.Fatal(e)
	}
	f := newLocationFixture(t)
	l := fixtureLocation()
	l.Engine = warpEngine
	l.Warp = &WarpSettings{Bootstrap: Bootstrap{"http", "http://user:private-token@localhost:8080", "G"}}
	if _, e := f.manager.save(l, ""); e != nil {
		t.Fatal(e)
	}
	a := app{locationStore: &f.manager, creds: f.manager.creds}
	for _, path := range []string{"/locations", "/locations/" + l.Name} {
		w := httptest.NewRecorder()
		a.locationControl(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "private-token") || !strings.Contains(w.Body.String(), "bootstrap") {
			t.Fatal(path, w.Code)
		}
	}
	b, _, e := a.buildBackup()
	if e != nil || !strings.Contains(string(b), "private-token") || !strings.Contains(string(b), "gap_seconds") {
		t.Fatal("backup", e)
	}
	old := f.get(t, l.Name)
	l.Warp = &WarpSettings{Bootstrap: Bootstrap{Method: "http", Group: "G"}}
	next, e := normalizeLocation(l, &old)
	if e != nil || next.Warp.Config != old.Warp.Config {
		t.Fatal("secret not retained", e)
	}
}
func TestBootstrapValidation(t *testing.T) {
	for _, b := range []Bootstrap{{"wireguard", "[Interface]\nPostUp=echo bad", ""}, {"http", "socks5://localhost:80", ""}, {"xray", "{\"protocol\":\"Freedom\"}", ""}, {"socks5", "socks5://user:secret@localhost:bad", ""}, {"unknown", "", ""}} {
		if _, e := b.outbound(); e == nil || strings.Contains(e.Error(), "secret") {
			t.Fatal("unsafe validation", b.Method)
		}
	}
}

func TestQueuedActivation(t *testing.T) {
	testGroupRoot(t)
	if e := saveGroups(connectionGroups{"Demo": {1, 15}}); e != nil {
		t.Fatal(e)
	}
	f := newLocationFixture(t)
	l := fixtureLocation()
	l.Engine = warpEngine
	l.Warp = &WarpSettings{Bootstrap: Bootstrap{"socks5", "socks5://localhost:7777", "Demo"}}
	f.manager.verifySwitch = func(Tunnel) error { return errQueued }
	if _, e := f.manager.save(l, ""); e != nil {
		t.Fatal(e)
	}
	changed := l
	changed.Region = "FR"
	if _, e := f.manager.save(changed, l.Name); e == nil || f.get(t, l.Name).Region != l.Region || f.states[l.Name] != "active" {
		t.Fatal("country edit failed to restore service")
	}
	l.Warp = &WarpSettings{Bootstrap: Bootstrap{"http", "http://localhost:8888", "Demo"}}
	if _, e := f.manager.save(l, l.Name); e == nil || f.get(t, l.Name).Warp.Method != "socks5" {
		t.Fatal("queued edit lost previous service")
	}
	old := fixtureLocation()
	old.Region = ""
	old.Engine = warpEngine
	old.Warp = &WarpSettings{Bootstrap: Bootstrap{Method: "direct"}}
	next := fixtureLocation()
	next.Engine = "psiphon"
	if _, err := normalizeLocation(next, &old); err != nil {
		t.Fatal(err)
	}
}

func TestGroupTemplates(t *testing.T) {
	testGroupRoot(t)
	if e := saveGroups(connectionGroups{"Personal": {1, 15}}); e != nil {
		t.Fatal(e)
	}
	f := newLocationFixture(t)
	a := app{locationStore: &f.manager, creds: f.manager.creds}
	l := fixtureLocation()
	l.Engine = warpEngine
	l.Warp = &WarpSettings{Bootstrap: Bootstrap{"http", "http://user:private-token@localhost:8080", "Personal"}}
	for _, lang := range supportedLangs {
		req := httptest.NewRequest("GET", "/edit?lang="+lang.Code, nil)
		w := httptest.NewRecorder()
		a.renderLocationForm(w, req, l, true, 200, "")
		s := w.Body.String()
		if !strings.Contains(s, "Personal") || strings.Count(s, "private-token") != 1 || !strings.Contains(s, l.Warp.Config+"</textarea>") || !strings.Contains(s, "</html>") {
			t.Fatal("invalid form", lang.Code)
		}
	}
	req := httptest.NewRequest("POST", "/settings/groups", strings.NewReader("group=Team&limit=2&gap=3&action=create"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	a.handleGroups(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Team") || !strings.Contains(w.Body.String(), "</html>") || groupSettings()["Team"].Gap != 3 {
		t.Fatal("cannot create group", w.Code)
	}
}

func TestGroupProcesses(t *testing.T) {
	if dir := os.Getenv("RH_TEST_GROUP_DIR"); dir != "" {
		queueRoot = dir
		var q groupTicket
		defer q.close()
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			ok, err := q.try("one-account", true, groupPolicy{1, 0})
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				continue
			}
			marker := filepath.Join(dir, "active")
			f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				t.Fatal("overlapping processes", e)
			}
			f.Close()
			time.Sleep(35 * time.Millisecond)
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatal("process never admitted")
	}
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestGroupProcesses$")
			cmd.Env = append(os.Environ(), "RH_TEST_GROUP_DIR="+dir)
			if out, e := cmd.CombinedOutput(); e != nil {
				t.Errorf("group worker: %v %s", e, out)
			}
		}()
	}
	wg.Wait()
}
