package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRowCacheConcurrentRefresh(t *testing.T) {
	var c rowCache
	c.latest = &rowSnapshot{at: time.Now().Add(-4 * time.Second), rows: []row{{Name: "old"}}}
	started, release := make(chan struct{}), make(chan struct{})
	slow := func() ([]row, error) { close(started); <-release; return []row{{Name: "detached"}}, nil }
	rows, err := c.get(slow, true)
	if err != nil || rows[0].Name != "old" {
		t.Fatal("missing usable page snapshot")
	}
	<-started
	c.mu.Lock()
	pending := c.pending
	c.mu.Unlock()
	fallback := func() ([]row, error) { t.Error("duplicate computation"); return nil, nil }
	if rows, _ := c.get(fallback, true); len(rows) != 1 || rows[0].Name != "old" {
		t.Fatal("refresh was not shared")
	}
	c.invalidate()
	fresh := func() ([]row, error) { return []row{{Name: "fresh"}}, nil }
	if rows, _ := c.get(fresh, false); rows[0].Name != "fresh" {
		t.Fatal("old result after invalidation")
	}
	close(release)
	<-pending.done
	if rows, _ := c.get(fallback, false); len(rows) != 1 || rows[0].Name != "fresh" {
		t.Fatal("late refresh repopulated cache")
	}
}

func TestRunInfoJournalWindow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("FAKE_JOURNAL", dir)
	script := `#!/bin/sh
echo "$*" >> "$FAKE_JOURNAL/calls"
case "$*" in
 *--grep*) cat "$FAKE_JOURNAL/fallback" ;;
 *) cat "$FAKE_JOURNAL/lines" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const name = "test-window"
	defer invalidateNoticeCache(name)
	expect := func(id, state, region string, incremental bool, n int) {
		t.Helper()
		write("calls", "")
		got, loc := tunnelRunInfo(name, id)
		b, err := os.ReadFile(filepath.Join(dir, "calls"))
		calls := string(b)
		if err != nil || got != state || loc != region || strings.Count(calls, "\n") != n || strings.Contains(calls, "--since") != incremental || strings.Count(calls, "_SYSTEMD_INVOCATION_ID="+id) != n {
			t.Fatalf("got %q %q, calls=%q err=%v", got, loc, calls, err)
		}
	}
	age := func(d time.Duration) {
		runCacheMu.Lock()
		defer runCacheMu.Unlock()
		entry := runCache[name]
		entry.fetchedAt = time.Now().Add(-d)
		runCache[name] = entry
	}
	write("lines", lineTunnels1+"\n"+lineRegionUS+"\n")
	expect("abc", "active", "US", false, 1)
	expect("abc", "active", "US", false, 0)
	age(time.Minute)
	write("lines", lineInfo+"\n")
	expect("abc", "active", "US", true, 1)
	age(time.Minute)
	write("lines", lineTunnels0+"\n")
	expect("abc", "connecting", "US", true, 1)
	age(time.Minute)
	write("lines", strings.Repeat(lineInfo+"\n", 201))
	write("fallback", lineTunnels1+"\n"+lineRegionDE+"\n")
	expect("abc", "active", "DE", true, 3)
	age(3 * time.Minute)
	write("lines", lineTunnels0+"\n")
	expect("abc", "connecting", "", false, 1)
	write("lines", lineTunnels1+"\n"+lineRegionUS+"\n")
	expect("def", "active", "US", false, 1)
	expect("", "connecting", "", false, 0)
}
