package quality

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

var (
	ErrDiagnosticCapacity = errors.New("another throughput diagnostic is running; retry after it completes")
	ErrDiagnosticLocation = errors.New("location diagnostic active or cleanup pending; retry after it completes")
)

// DiagnosticLease uses the existing data directory inodes, not a lockfile
// that a panel restart, upgrade or cleanup could unlink and recreate. The
// managed data root is stable across panel restarts; each location directory
// survives edits and is removed only after its service stops. Linux flock
// works on a read-only directory descriptor (including ProtectSystem=strict).
// A service owns its own descriptors until actual work/cleanup ends or exits.
type DiagnosticLease struct {
	bulk, location         *os.File
	bulkOnce, locationOnce sync.Once
}

func lockDiagnosticDirectory(path string, busy error) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open diagnostic ownership directory: %w", err)
	}
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		f.Close()
		return nil, errors.New("invalid diagnostic ownership directory")
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, busy
		}
		return nil, fmt.Errorf("cannot acquire diagnostic ownership: %w", err)
	}
	return f, nil
}

// TryDiagnosticLease acquires the per-location cleanup owner and then the
// shared active diagnostic slot. Both are nonblocking. User proxy traffic
// never uses either lease.
func TryDiagnosticLease(location string) (*DiagnosticLease, error) {
	location = filepath.Clean(location)
	root := filepath.Dir(location)
	if root == location {
		return nil, errors.New("invalid location diagnostic directory")
	}
	local, err := lockDiagnosticDirectory(location, ErrDiagnosticLocation)
	if err != nil {
		return nil, err
	}
	bulk, err := lockDiagnosticDirectory(root, ErrDiagnosticCapacity)
	if err != nil {
		local.Close()
		return nil, err
	}
	return &DiagnosticLease{bulk: bulk, location: local}, nil
}

// ReleaseBulk is only for an owner that has stopped all payload work and
// irrevocably prevented any future payload on this operation. Outstanding
// native opens can retain the separate location lease until disposed.
func (l *DiagnosticLease) ReleaseBulk() {
	if l != nil {
		l.bulkOnce.Do(func() { _ = l.bulk.Close() })
	}
}

func (l *DiagnosticLease) Close() {
	if l != nil {
		l.ReleaseBulk()
		l.locationOnce.Do(func() { _ = l.location.Close() })
	}
}
