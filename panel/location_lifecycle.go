package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

// One serialized lifecycle for the panel, Telegram, CLI and restore. Keep
// the original config bytes for rollback; rebuilding from the current
// global deployment JSON is not equivalent to restoring the prior config.
type locationManager struct {
	registry, configs, data             string
	creds                               psiphonCreds
	refresh                             func() error
	runtime                             func(string) (serviceRuntime, error)
	restore                             func(string, serviceRuntime, bool) error
	start, stop, pause, resume, restart func(string) error
	ready                               func(Tunnel) error
	verifySwitch                        func(Tunnel) error
}

func (a *app) locations() locationManager {
	if a.locationStore != nil {
		m := *a.locationStore
		m.creds = a.creds
		return m
	}
	return locationManager{registry: registryPath, configs: configsDir, data: dataDir,
		creds: a.creds, refresh: refreshSudoersRule,
		runtime: func(id string) (serviceRuntime, error) { return readServiceRuntime(unitName(id)) },
		restore: func(id string, s serviceRuntime, restart bool) error {
			invalidateNoticeCache(id)
			return restoreServiceRuntime(unitName(id), s, restart)
		},
		start: startTunnel,
		stop:  stopTunnel, pause: pauseTunnel, resume: resumeTunnel, restart: restartTunnel,
		ready: waitLocationListener, verifySwitch: waitEngineExit}
}

func activeLocation(state string) bool {
	return state == "active" || state == "activating" || state == "reloading"
}

func (m locationManager) save(input Tunnel, editID string) (int, error) {
	list, err := loadRegistry(m.registry)
	if err != nil {
		return 500, err
	}
	index := -1
	var previous *Tunnel
	for i := range list {
		if list[i].Name == editID {
			index = i
			old := list[i]
			previous = &old
			break
		}
	}
	if editID != "" && previous == nil {
		return 404, fmt.Errorf("location not found")
	}
	if previous != nil {
		if input.Name != "" && input.Name != editID && input.DisplayName == "" {
			input.DisplayName = input.Name
		}
		input.Name = previous.Name
		if input.Protocols == nil && previous.Protocols != nil {
			input.Protocols = previous.Protocols
		}
	}
	// WARP owns every enabled listener, including inherited HTTP ports.
	if input.Engine == warpEngine && input.Protocols == nil {
		legacy := input.LegacyHTTP
		if previous != nil {
			effective, e := m.effectiveLocation(*previous)
			if e != nil {
				return 400, e
			}
			legacy = effective.LegacyHTTP
		}
		input.Protocols = []string{"socks5"}
		if legacy != nil && legacy.Enabled {
			input.Protocols = append(input.Protocols, "http")
			input.HTTPPort = legacy.Port
		}
		input.LegacyHTTP = nil
	}
	normalizePrevious := previous
	if previous != nil && input.Protocols != nil {
		old := m.editableLocation(*previous)
		normalizePrevious = &old
	}
	input, err = normalizeLocation(input, normalizePrevious)
	if err != nil {
		return 400, err
	}
	if group := input.warpSettings().Group; group != "" {
		gs, e := loadGroups()
		if e != nil {
			return 500, e
		}
		if _, ok := gs[group]; !ok {
			return 400, fmt.Errorf("unknown connection group")
		}
	}
	for _, t := range list {
		if t.Name == editID {
			continue
		}
		if t.Name == input.Name || t.Name == input.label() || t.label() == input.Name || t.label() == input.label() {
			return 409, fmt.Errorf("location name already exists")
		}
	}
	// Assign ports before changing files or stopping an existing unit.
	used := map[int]bool{}
	for _, t := range list {
		if t.Name == editID {
			continue
		}
		for _, port := range m.reservedPorts(t) {
			used[port] = true
		}
	}
	var before serviceRuntime
	var running bool
	if previous != nil {
		before, err = m.runtime(editID)
		if err != nil {
			return 409, err
		}
		running = before.running()
	}
	retained := map[int]bool{}
	if previous != nil && running {
		for _, p := range m.reservedPorts(*previous) {
			retained[p] = true
		}
	}
	allocate := func(port int) (int, error) {
		if port != 0 {
			if used[port] || (!retained[port] && !portAvailable(port)) {
				return 0, fmt.Errorf("port %d unavailable", port)
			}
			used[port] = true
			return port, nil
		}
		for p := portBase; p <= portMax; p++ {
			// An automatic assignment must not steal a retained old port
			// which belongs to the other selected protocol.
			if !used[p] && !retained[p] && portAvailable(p) {
				used[p] = true
				return p, nil
			}
		}
		return 0, fmt.Errorf("no free port in range %d-%d", portBase, portMax)
	}
	legacyReserved := 0
	if input.LegacyHTTP != nil && input.LegacyHTTP.Enabled && input.LegacyHTTP.Port > 0 {
		legacyReserved, err = allocate(input.LegacyHTTP.Port)
		if err != nil {
			return 409, err
		}
	}
	// Reserve requested explicit ports first so auto allocation cannot
	// consume a manually selected port for the second protocol.
	if input.socksEnabled() && input.SocksPort != 0 {
		input.SocksPort, err = allocate(input.SocksPort)
		if err != nil {
			return 409, err
		}
	}
	if input.httpEnabled() && input.HTTPPort != 0 {
		input.HTTPPort, err = allocate(input.HTTPPort)
		if err != nil {
			return 409, err
		}
	}
	if input.socksEnabled() && input.SocksPort == 0 {
		input.SocksPort, err = allocate(0)
		if err != nil {
			return 409, err
		}
	}
	if input.httpEnabled() && input.HTTPPort == 0 {
		input.HTTPPort, err = allocate(0)
		if err != nil {
			return 409, err
		}
	}
	path := filepath.Join(m.configs, input.Name+".json")
	original, readErr := os.ReadFile(path)
	if previous != nil && readErr != nil {
		return 500, fmt.Errorf("read previous config: %w", readErr)
	}
	if previous != nil && input.Protocols == nil && input.LegacyHTTP == nil {
		input.LegacyHTTP, err = parseLegacyHTTP(original)
		if err != nil {
			return 400, err
		}
	}

	if previous == nil && !os.IsNotExist(readErr) {
		return 409, fmt.Errorf("existing location config requires recovery before create")
	}
	candidate, err := renderTunnelConfig(m.data, input, m.creds)
	if err != nil {
		return 400, fmt.Errorf("prepare location config: %w", err)
	}
	var beforeObj, afterObj any
	if previous != nil && reflect.DeepEqual(*previous, input) &&
		json.Unmarshal(original, &beforeObj) == nil && json.Unmarshal(candidate, &afterObj) == nil && reflect.DeepEqual(beforeObj, afterObj) {
		return 0, nil
	}
	// Legacy HTTP is local-only and may use an automatic port. Persist
	// its effective setting independently of global defaults.
	if input.Protocols == nil {
		input.LegacyHTTP, err = parseLegacyHTTP(candidate)
		if err != nil {
			return 400, err
		}
		if _, err = normalizeLocation(input, previous); err != nil {
			return 400, err
		}
		if input.LegacyHTTP.Enabled && input.LegacyHTTP.Port > 0 {
			port := input.LegacyHTTP.Port
			if port != legacyReserved && (used[port] || (!retained[port] && !portAvailable(port))) {
				return 409, fmt.Errorf("legacy HTTP port %d unavailable", port)
			}
		}
	}
	ports := input.ports()

	updated := append([]Tunnel(nil), list...)
	if previous == nil {
		updated = append(updated, input)
	} else {
		updated[index] = input
	}
	// Pause without changing boot enablement; close prior sockets before
	// replacing access policy. Recheck ports after stop to detect a race.
	if running {
		if err = m.pause(input.Name); err != nil {
			return 500, recoveryError(fmt.Errorf("pause location: %w", err), m.restoreState(*previous, before, false))
		}
	}
	rollback := func(cause error) (int, error) {
		var recovery error
		if previous == nil {
			// Keep the registered recovery path if stop fails; never remove
			// the policy while a candidate might still be serving.
			if stopErr := m.stop(input.Name); stopErr != nil {
				return 500, errors.Join(cause, fmt.Errorf("stop failed; location retained for recovery: %w", stopErr))
			}
		} else if running {
			if stopErr := m.pause(input.Name); stopErr != nil {
				return 500, errors.Join(cause, fmt.Errorf("candidate stop failed; inspect location before retry: %w", stopErr))
			}
		}
		if previous != nil {
			recovery = errors.Join(recovery, writePrivateFile(path, original))
		} else {
			if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
				recovery = errors.Join(recovery, removeErr)
			}
		}
		recovery = errors.Join(recovery, saveRegistry(m.registry, list))
		recovery = errors.Join(recovery, m.refresh())
		if previous != nil && recovery == nil {
			recovery = m.restoreState(*previous, before, false)
		}
		if recovery != nil {
			return 500, errors.Join(cause, fmt.Errorf("rollback incomplete: %w", recovery))
		}
		return 500, fmt.Errorf("%w; previous location state restored", cause)
	}
	// Until registration/start succeeds, there is no new unit to stop.
	// On pre-registration failure restore files directly.
	restoreBeforeStart := func(cause error) (int, error) {
		var recovery error
		if previous != nil {
			recovery = writePrivateFile(path, original)
		} else {
			if e := os.Remove(path); e != nil && !os.IsNotExist(e) {
				recovery = e
			}
		}
		if previous != nil && recovery == nil {
			recovery = m.restoreState(*previous, before, false)
		}
		if recovery != nil {
			return 500, errors.Join(cause, fmt.Errorf("rollback incomplete: %w", recovery))
		}
		return 500, cause
	}
	for _, p := range ports {
		if !portAvailable(p) {
			return restoreBeforeStart(fmt.Errorf("port %d became unavailable", p))
		}
	}
	if err = installTunnelConfig(m.configs, m.data, input, candidate); err != nil {
		return restoreBeforeStart(fmt.Errorf("write config: %w", err))
	}
	if err = saveRegistry(m.registry, updated); err != nil {
		return restoreBeforeStart(fmt.Errorf("save registry: %w", err))
	}
	if err = m.refresh(); err != nil {
		// No candidate started yet; the prior state can be restored even
		// if the new sudoers permission was never installed.
		if previous == nil {
			e := errors.Join(saveRegistry(m.registry, list), m.refresh())
			_, restoreErr := restoreBeforeStart(fmt.Errorf("refresh access policy: %w", err))
			if e != nil {
				return 500, errors.Join(restoreErr, fmt.Errorf("rollback incomplete: %w", e))
			}
			return 500, restoreErr
		}
		return rollback(fmt.Errorf("refresh access policy: %w", err))
	}
	if previous == nil {
		err = m.start(input.Name)
	} else if running {
		err = m.resume(input.Name)
	}
	if err == nil && (previous == nil || running) {
		effective, e := m.effectiveLocation(input)
		if e != nil {
			err = e
		} else {
			err = m.ready(effective)
			if err == nil && m.verifySwitch != nil && verifyActivation(previous, input) {
				err = m.verifySwitch(effective)
				// A new location can wait behind an arbitrarily long group queue.
				// A live edit must still verify its replacement or restore the old service.
				if previous == nil && errors.Is(err, errQueued) {
					err = nil
				}
			}
		}
	}
	if err != nil {
		return rollback(fmt.Errorf("location listener did not start: %w", err))
	}
	return 0, nil
}

func (m locationManager) action(id, action string) error {
	list, err := loadRegistry(m.registry)
	if err != nil {
		return err
	}
	index := -1
	for i, t := range list {
		if t.Name == id {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("location not found")
	}
	t := list[index]
	switch action {
	case "start", "restart":
		before, err := m.runtime(id)
		if err != nil {
			return err
		}
		effective, err := m.effectiveLocation(t)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		for _, port := range effective.ports() {
			if !portAvailable(port) && (!before.live() || !listenerOwned(ctx, before.PID, port)) {
				cancel()
				return fmt.Errorf("port %d unavailable or held by another service", port)
			}
		}
		cancel()
		if err = m.refresh(); err != nil {
			return fmt.Errorf("refresh access policy: %w", err)
		}
		if action == "start" {
			err = m.start(id)
		} else {
			err = m.restart(id)
		}
		if err == nil {
			err = m.ready(effective)
		}
		if err != nil {
			return recoveryError(err, m.restoreState(t, before, true))
		}
		return nil
	case "stop":
		before, err := m.runtime(id)
		if err != nil {
			return err
		}
		if err = m.stop(id); err != nil {
			return recoveryError(err, m.restoreState(t, before, false))
		}
		return nil
	case "remove":
		before, err := m.runtime(id)
		if err != nil {
			return err
		}
		if err = m.stop(id); err != nil {
			return recoveryError(fmt.Errorf("stop before removal: %w", err), m.restoreState(t, before, false))
		}
		updated := append([]Tunnel(nil), list[:index]...)
		updated = append(updated, list[index+1:]...)
		if err = saveRegistry(m.registry, updated); err != nil {
			return recoveryError(err, m.restoreState(t, before, false))
		}
		if err = m.refresh(); err != nil {
			recovery := errors.Join(saveRegistry(m.registry, list), m.refresh())
			if recovery == nil {
				recovery = m.restoreState(t, before, false)
			}
			return recoveryError(fmt.Errorf("remove access policy: %w", err), recovery)
		}
		// Only after service, registry and firewall removal succeed.
		var cleanup error
		if err = os.Remove(filepath.Join(m.configs, id+".json")); err != nil && !os.IsNotExist(err) {
			cleanup = err
		}
		if err = os.RemoveAll(filepath.Join(m.data, id)); err != nil {
			cleanup = errors.Join(cleanup, err)
		}
		if cleanup != nil {
			return fmt.Errorf("location stopped and unregistered; file cleanup incomplete: %w", cleanup)
		}
		return nil
	default:
		return fmt.Errorf("invalid location action")
	}
}

func (a *app) saveLocation(input Tunnel, editID string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.saveLocationLocked(input, editID)
}
func (a *app) saveLocationForm(input Tunnel, editID string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.locations()
	old, ok := locationInfoAt(m.registry, editID)
	if ok && input.Engine != warpEngine && old.Protocols == nil && input.socksEnabled() && input.httpEnabled() && input.accessMode() == accessLocal && !input.AuthRequired {
		effective, err := m.effectiveLocation(old)
		if err != nil {
			return 400, err
		}
		if effective.LegacyHTTP != nil && effective.LegacyHTTP.Enabled {
			port := input.HTTPPort
			if port == 0 {
				port = effective.LegacyHTTP.Port
			}
			input.LegacyHTTP = &LegacyHTTP{Enabled: true, Port: port}
			input.Protocols = nil
			input.HTTPPort = 0
		}
	}
	return a.saveLocationLocked(input, editID)
}
func (a *app) saveLocationLocked(input Tunnel, editID string) (int, error) {
	if editID != "" {
		a.cancelSmartLocked(editID)
	}
	code, err := a.locations().save(input, editID)
	if err == nil {
		delete(a.smartSchedule, editID)
		delete(a.smartSchedule, input.Name)
	}
	invalidateRows()
	return code, err
}

func (a *app) locationAction(id, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if action == "stop" || action == "restart" || action == "remove" {
		a.cancelSmartLocked(id)
	}
	err := a.locations().action(id, action)
	if err == nil {
		delete(a.smartSchedule, id)
	}
	invalidateRows()
	return err
}

func verifyActivation(old *Tunnel, next Tunnel) bool {
	if old == nil {
		return next.Engine == warpEngine
	}
	return old.Engine != next.Engine || next.Engine == warpEngine && (old.Region != next.Region || old.warpSettings().Bootstrap != next.warpSettings().Bootstrap)
}
