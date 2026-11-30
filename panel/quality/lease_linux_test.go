package quality

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// An actual second process stands in for a native controller that survives
// the panel. The lock must not depend on any panel process's memory.
func TestDiagnosticLeaseProcessOwner(t *testing.T) {
	if location := os.Getenv("REGIONHOP_TEST_LEASE_OWNER"); location != "" {
		l, err := TryDiagnosticLease(location)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		fmt.Println("ready")
		in := bufio.NewScanner(os.Stdin)
		if !in.Scan() || in.Text() != "release bulk" {
			t.Fatal("missing release command")
		}
		l.ReleaseBulk()
		fmt.Println("bulk released")
		if !in.Scan() {
			return
		}
		t.Fatal("unexpected command")
	}
	root := t.TempDir()
	first, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestDiagnosticLeaseProcessOwner$")
	cmd.Env = append(os.Environ(), "REGIONHOP_TEST_LEASE_OWNER="+first)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		in.Close()
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	scanner := bufio.NewScanner(out)
	read := func(want string) {
		t.Helper()
		if !scanner.Scan() || scanner.Text() != want {
			t.Fatalf("owner response=%q; want %q", scanner.Text(), want)
		}
	}
	checkBusy := func(dir string, want error) {
		t.Helper()
		l, err := TryDiagnosticLease(dir)
		l.Close()
		if !errors.Is(err, want) {
			t.Fatalf("lease %s: %v, want %v", filepath.Base(dir), err, want)
		}
	}
	read("ready")
	checkBusy(first, ErrDiagnosticLocation)
	checkBusy(second, ErrDiagnosticCapacity)
	if _, err = fmt.Fprintln(in, "release bulk"); err != nil {
		t.Fatal(err)
	}
	read("bulk released")
	checkBusy(first, ErrDiagnosticLocation)
	l, err := TryDiagnosticLease(second)
	if err != nil {
		t.Fatal("healthy location blocked:", err)
	}
	l.Close()
	// Actual process exit is the generation boundary; no explicit close
	// handler or persisted panel record is needed to reclaim its lease.
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waited = true
	l, err = TryDiagnosticLease(first)
	if err != nil {
		t.Fatal("dead owner retained location:", err)
	}
	l.Close()
}
