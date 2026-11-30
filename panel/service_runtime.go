package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Runtime and boot enablement are independent. InvocationID/MainPID also
// identify the exact running instance for ownership-sensitive diagnostics.
type serviceRuntime struct {
	Active     string
	Enablement string
	Invocation string
	PID        int
}

func readServiceRuntime(unit string) (serviceRuntime, error) {
	var s serviceRuntime
	out, err := runSystemctl("show", "-p", "ActiveState", "-p", "UnitFileState", "-p", "InvocationID", "-p", "MainPID", unit)
	if err != nil {
		return s, fmt.Errorf("read service state: %w", err)
	}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "ActiveState":
			s.Active = v
		case "UnitFileState":
			s.Enablement = v
		case "InvocationID":
			s.Invocation = v
		case "MainPID":
			s.PID, _ = strconv.Atoi(v)
		}
	}
	switch s.Active {
	case "active", "activating", "reloading", "inactive", "failed":
	default:
		return s, fmt.Errorf("service runtime state unavailable or changing")
	}
	if s.Enablement == "" {
		return s, fmt.Errorf("service enablement state unavailable")
	}
	return s, nil
}
func (s serviceRuntime) running() bool { return activeLocation(s.Active) }
func (s serviceRuntime) live() bool {
	return s.Active == "active" && s.PID > 0 && s.Invocation != "" && strings.Trim(s.Invocation, "0") != ""
}

func mutateService(unit string, args ...string) error {
	out, err := runSystemctlPrivileged(append(args, unit)...)
	return wrapErr(out, err)
}

// Restore only what changed; never use enable --now as a synonym for
// start. Verify the observed result even after successful systemctl calls.
func restoreServiceRuntime(unit string, before serviceRuntime, restart bool) error {
	return reconcileServiceRuntime(before, restart, func() (serviceRuntime, error) { return readServiceRuntime(unit) }, func(args ...string) error { return mutateService(unit, args...) })
}

func reconcileServiceRuntime(before serviceRuntime, restart bool, read func() (serviceRuntime, error), mutate func(...string) error) error {
	current, err := read()
	if err != nil {
		return err
	}
	if !before.running() && current.running() {
		if err = mutate("stop"); err != nil {
			return err
		}
	}
	if current.Enablement != before.Enablement {
		switch before.Enablement {
		case "enabled", "enabled-runtime", "disabled":
			if current.Enablement == "enabled" || current.Enablement == "enabled-runtime" {
				if err = mutate("disable"); err != nil {
					return err
				}
			}
			if before.Enablement == "enabled" {
				if err = mutate("enable"); err != nil {
					return err
				}
			} else if before.Enablement == "enabled-runtime" {
				if err = mutate("enable", "--runtime"); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("cannot restore changed unit enablement %q", before.Enablement)
		}
	}
	if before.running() {
		if restart && current.running() {
			err = mutate("restart")
		} else if !current.running() {
			err = mutate("start")
		}
		if err != nil {
			return err
		}
	}
	after, err := read()
	if err != nil {
		return err
	}
	if after.running() != before.running() || after.Enablement != before.Enablement {
		return fmt.Errorf("service runtime or boot enablement was not restored")
	}
	return nil
}

func (m locationManager) restoreState(t Tunnel, before serviceRuntime, restart bool) error {
	if err := m.restore(t.Name, before, restart); err != nil {
		return err
	}
	if before.running() {
		effective, err := m.effectiveLocation(t)
		if err != nil {
			return err
		}
		return m.ready(effective)
	}
	return nil
}

func recoveryError(cause, recovery error) error {
	if recovery != nil {
		return errors.Join(cause, fmt.Errorf("rollback incomplete: %w", recovery))
	}
	return fmt.Errorf("%w; previous service state restored", cause)
}
