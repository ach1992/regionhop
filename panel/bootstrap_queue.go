package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// systemd isolates each tunnel's /tmp. StateDirectory supplies a shared
// writable directory without opening the rest of the data tree for writes.
var queueRoot = "/var/lib/regionhop-queue"

type groupTicket struct {
	dir, path      string
	file           *os.File
	active, urgent bool
}

func (q *groupTicket) close() {
	if q.file == nil {
		return
	}
	if q.active {
		// Publish completion atomically with slot release. Any remaining
		// unlocked run file indicates an interrupted worker.
		if dir, e := os.Open(q.dir); e == nil {
			if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX) == nil {
				if os.WriteFile(filepath.Join(q.dir, "gap"), nil, 0600) == nil {
					os.Remove(q.path)
				}
			}
			dir.Close()
		}
		q.file.Close()
	} else {
		os.Remove(q.path)
		q.file.Close()
	}
	*q = groupTicket{}
}

// Ticket locks live for the lifetime of the helper. A crash releases the
// descriptor. Reap a finished ticket under the group lock and start the gap
// from completion (conservatively from detection after a crash).
func (q *groupTicket) try(name string, urgent bool, policy groupPolicy) (bool, error) {
	dir := filepath.Join(queueRoot, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	lock, e := os.Open(dir)
	if e != nil {
		return false, e
	}
	defer lock.Close()
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		if errors.Is(e, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return false, e
	}
	if q.file != nil && q.urgent != urgent {
		q.close()
	}
	if q.file == nil {
		priority := 1
		if urgent {
			priority = 0
		}
		f, e := os.CreateTemp(dir, fmt.Sprintf("%d-%020d-", priority, time.Now().UnixNano()))
		if e != nil {
			return false, e
		}
		if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
			f.Close()
			os.Remove(f.Name())
			return false, e
		}
		*q = groupTicket{dir: dir, path: f.Name(), file: f, urgent: urgent}
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return false, e
	}
	active, ahead := 0, 0
	for _, entry := range files {
		n := entry.Name()
		if n == "gap" {
			continue
		}
		path := filepath.Join(dir, n)
		if path == q.path {
			continue
		}
		f, e := os.Open(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return false, e
		}
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		f.Close()
		running := strings.HasPrefix(n, "run-")
		if e == nil {
			if running {
				if e = os.WriteFile(filepath.Join(dir, "gap"), nil, 0600); e != nil {
					return false, e
				}
			}
			if e = os.Remove(path); e != nil && !os.IsNotExist(e) {
				return false, e
			}
			continue
		}
		if !errors.Is(e, syscall.EWOULDBLOCK) {
			return false, e
		}
		if running {
			active++
		} else if path < q.path {
			ahead++
		}
	}
	if active >= policy.Limit || ahead != 0 {
		return false, nil
	}
	stamp := filepath.Join(dir, "gap")
	if info, e := os.Stat(stamp); e == nil {
		if time.Since(info.ModTime()) < time.Duration(policy.Gap)*time.Second {
			return false, nil
		}
	} else if !os.IsNotExist(e) {
		return false, e
	}
	next := filepath.Join(dir, "run-"+filepath.Base(q.path))
	if e = os.WriteFile(stamp, nil, 0600); e != nil {
		return false, e
	}
	if e = os.Rename(q.path, next); e != nil {
		return false, e
	}
	q.path = next
	q.active = true
	return true, nil
}
