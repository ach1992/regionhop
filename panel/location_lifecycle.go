package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
)

// One serialized lifecycle for the panel, Telegram, CLI and restore. Keep
// the original config bytes for rollback; rebuilding from the current
// global deployment JSON is not equivalent to restoring the prior config.
type locationManager struct {
	registry, configs, data             string
	creds                               psiphonCreds
	refresh                             func() error
	state                               func(string) string
	start, stop, pause, resume, restart func(string) error
	ready                               func(Tunnel) error
}

func (a *app) locations() locationManager {
	if a.locationStore != nil {
		m := *a.locationStore
		m.creds = a.creds
		return m
	}
	return locationManager{registry: registryPath, configs: configsDir, data: dataDir,
		creds: a.creds, refresh: refreshSudoersRule, state: tunnelStatus, start: startTunnel,
		stop: stopTunnel, pause: pauseTunnel, resume: resumeTunnel, restart: restartTunnel,
		ready: waitLocationListener}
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
	normalizePrevious := previous
	if previous != nil && input.Protocols != nil {
		old := m.editableLocation(*previous)
		normalizePrevious = &old
	}
	input, err = normalizeLocation(input, normalizePrevious)
	if err != nil {
		return 400, err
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
	var running bool
	if previous != nil {
		state := m.state(editID)
		if state == "unknown" || state == "" || state == "deactivating" {
			return 409, fmt.Errorf("location service state unavailable or changing")
		}
		running = activeLocation(state)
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
	if previous != nil && input.Protocols == nil {
		var oldConfig, globalConfig map[string]any
		if err := json.Unmarshal(original, &oldConfig); err != nil {
			return 500, fmt.Errorf("invalid previous config: %w", err)
		}
		globalConfig = map[string]any{}
		if strings.TrimSpace(m.creds.ConfigJSON) != "" {
			if err := json.Unmarshal([]byte(m.creds.ConfigJSON), &globalConfig); err != nil || globalConfig == nil {
				return 400, fmt.Errorf("invalid deployment config")
			}
		}
		for _, key := range []string{"DisableLocalHTTPProxy", "LocalHttpProxyPort"} {
			var value any
			for k, v := range oldConfig {
				if strings.EqualFold(k, key) {
					value = v
					break
				}
			}
			// Core defaults to HTTP enabled when the disable flag is absent.
			if key == "DisableLocalHTTPProxy" && value == nil {
				value = false
			}
			setConfigValue(globalConfig, key, value)
		}
		body, err := json.Marshal(globalConfig)
		if err != nil {
			return 500, err
		}
		m.creds.ConfigJSON = string(body)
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
	// A legacy unmanaged HTTP port is not part of the managed registry
	// schema, but a configured positive port still needs collision checks.
	ports := input.ports()
	if input.Protocols == nil {
		if enabled, port := legacyHTTPSettings(candidate); enabled && port > 0 {
			if used[port] || (!retained[port] && !portAvailable(port)) {
				return 409, fmt.Errorf("legacy HTTP port %d unavailable", port)
			}
			ports = append(ports, port)
		}
	}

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
			return 500, fmt.Errorf("pause location: %w", err)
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
		if running && recovery == nil {
			recovery = m.resume(input.Name)
			if recovery == nil {
				recovery = m.ready(*previous)
			}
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
		if running && recovery == nil {
			recovery = m.resume(input.Name)
			if recovery == nil {
				recovery = m.ready(*previous)
			}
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
		err = m.ready(input)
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
		state := m.state(id)
		if state == "unknown" || state == "" || state == "deactivating" {
			return fmt.Errorf("location service state unavailable or changing")
		}
		wasRunning := activeLocation(state)
		if !wasRunning {
			for _, port := range t.ports() {
				if !portAvailable(port) {
					return fmt.Errorf("port %d unavailable", port)
				}
			}
		}
		if err = m.refresh(); err != nil {
			return fmt.Errorf("refresh access policy: %w", err)
		}
		if action == "start" {
			err = m.start(id)
		} else {
			err = m.restart(id)
		}
		if err == nil {
			err = m.ready(t)
		}
		if err != nil && !wasRunning {
			return errors.Join(err, m.stop(id))
		}
		return err
	case "stop":
		return m.stop(id)
	case "remove":
		state := m.state(id)
		if state == "unknown" || state == "" || state == "deactivating" {
			return fmt.Errorf("location service state unavailable or changing")
		}
		wasRunning := activeLocation(state)
		if err = m.stop(id); err != nil {
			return fmt.Errorf("stop before removal: %w", err)
		}
		updated := append([]Tunnel(nil), list[:index]...)
		updated = append(updated, list[index+1:]...)
		if err = saveRegistry(m.registry, updated); err != nil {
			if wasRunning {
				err = errors.Join(err, m.start(id))
			}
			return err
		}
		if err = m.refresh(); err != nil {
			recovery := errors.Join(saveRegistry(m.registry, list), m.refresh())
			if wasRunning && recovery == nil {
				recovery = m.start(id)
			}
			return errors.Join(fmt.Errorf("remove access policy: %w", err), recovery)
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
	code, err := a.locations().save(input, editID)
	invalidateRows()
	if a.onLocationChanged != nil {
		a.onLocationChanged()
	}
	return code, err
}

func (a *app) locationAction(id, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	err := a.locations().action(id, action)
	invalidateRows()
	if action == "remove" && a.onLocationChanged != nil {
		a.onLocationChanged()
	}
	return err
}
