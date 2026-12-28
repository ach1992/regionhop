package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// backupFormatVersion guards against importing a file from an incompatible
// future export format; bump it only if the shape of backupFile changes in
// a way older code can't just ignore.
const backupFormatVersion = 3

// backupFile is the single-file, portable snapshot of everything needed to
// recreate a regionhop panel's locations on a freshly-installed server:
// the tunnel registry (names/regions/ports) and the user's pasted Psiphon
// deployment config. Deliberately excludes the admin password hash and
// session secret (panel.env) — those are host-specific secrets a fresh
// install already generates its own of, and carrying them across servers
// would be a step backward for security, not a convenience.
type backupFile struct {
	Groups        connectionGroups `json:"connection_groups,omitempty"`
	FormatVersion int              `json:"format_version"`
	ExportedAt    string           `json:"exported_at"`
	PanelVersion  string           `json:"panel_version"`
	Tunnels       []Tunnel         `json:"tunnels"`
	ExtraConfig   string           `json:"extra_config_json"`
	// Pointer so a backup made before upstream support existed (field
	// absent) leaves the current server's upstream alone on import.
	Upstream *upstreamSettings `json:"upstream,omitempty"`
	// Same reasoning: absent in older backups, which then leave the current
	// auto-restart schedule alone.
	AutoRestart *autoRestartSettings `json:"auto_restart,omitempty"`
}

// buildBackup returns the backup JSON and its suggested file name.
func (a *app) buildBackup() ([]byte, string, error) {
	a.mu.Lock()
	m := a.locations()
	list, err := loadRegistry(m.registry)
	if err == nil {
		for i := range list {
			list[i], err = m.effectiveLocation(list[i])
			if err != nil {
				break
			}
		}
	}
	creds := a.creds
	groups, ge := loadGroups()
	if err == nil {
		err = ge
	}
	upstream := loadUpstream()
	autoRestart := loadAutoRestart()
	a.mu.Unlock()
	if err != nil {
		return nil, "", fmt.Errorf("failed reading registry: %w", err)
	}

	b := backupFile{
		Groups: groups, FormatVersion: backupFormatVersion,
		ExportedAt:   time.Now().UTC().Format(time.RFC3339),
		PanelVersion: CurrentVersion,
		Tunnels:      list,
		ExtraConfig:  creds.ConfigJSON,
		Upstream:     &upstream,
		AutoRestart:  &autoRestart,
	}
	body, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, "", fmt.Errorf("failed encoding backup: %w", err)
	}
	return body, fmt.Sprintf("regionhop-backup-%s.json", time.Now().UTC().Format("2006-01-02")), nil
}

// handleBackupExport streams the current registry + Psiphon config as a
// single downloadable JSON file.
func (a *app) handleBackupExport(w http.ResponseWriter, r *http.Request) {
	body, filename, err := a.buildBackup()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Write(body)
}

// backupImportResult summarizes what happened, shown back on the settings
// page — imports are best-effort per-location so one bad entry (e.g. a name
// that now collides with an existing location) doesn't abort the rest.
type backupImportResult struct {
	Added   []string
	Skipped map[string]string // name -> reason
}

// handleBackupImport restores a backup produced by handleBackupExport:
// the Psiphon config is applied first (so every restored location's config
// is written with it already merged in, matching how it originally
// happened one at a time through handleAdd), then each location not already
// present is recreated — its config file written, appended to the
// registry, and started — following exactly the same sequence handleAdd
// uses for a single new location. Existing locations with a name collision
// are left untouched and reported as skipped rather than overwritten.
func (a *app) handleBackupImport(w http.ResponseWriter, r *http.Request) {
	setLangCookie(w, r)
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	limitBody(w, r, 16<<20)

	b, confirmPublic, err := readBackup(r)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.renderSettingsError(w, r, 400, "backup: "+err.Error())
		return
	}

	if err := a.applyBackupSettings(b); err != nil {
		a.renderSettingsError(w, r, 500, "backup: "+err.Error())
		return
	}

	result := backupImportResult{Skipped: map[string]string{}}
	for _, t := range b.Tunnels {
		if t.accessMode() == accessPublic && !t.AuthRequired && !confirmPublic {
			result.Skipped[t.Name] = "public proxy without authentication requires explicit confirmation"
			continue
		}
		if (t.socksEnabled() && t.SocksPort == 0) || (t.httpEnabled() && t.HTTPPort == 0) {
			result.Skipped[t.Name] = "backup has no assigned proxy port"
			continue
		}
		if _, err := a.locations().save(t, ""); err != nil {
			result.Skipped[t.Name] = err.Error()
		} else {
			result.Added = append(result.Added, t.Name)
		}
	}
	invalidateRows()

	data := credsTemplateData(a.creds, false, "")
	data["ImportResult"] = result
	tmpl.ExecuteTemplate(w, "settings.html", withLang(r, data))
}

func readBackup(r *http.Request) (backupFile, bool, error) {
	defer func() {
		if r.MultipartForm != nil {
			r.MultipartForm.RemoveAll()
		}
	}()
	var b backupFile
	file, _, err := r.FormFile("backup_file")
	if err != nil {
		return b, false, err
	}
	defer file.Close()
	dec := json.NewDecoder(file)
	if err := dec.Decode(&b); err != nil {
		return b, false, fmt.Errorf("invalid JSON file")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return b, false, fmt.Errorf("expected a single JSON object")
	}
	if err := normalizeBackup(&b); err != nil {
		return b, false, err
	}
	return b, r.FormValue("confirm_public") == "on", nil
}

// Validate all global settings before persisting any. Individual location
// conflicts remain best-effort and are reported explicitly by the import.
func normalizeBackup(b *backupFile) error {
	if e := b.Groups.validate(); e != nil {
		return e
	}
	if b.FormatVersion < 1 || b.FormatVersion > backupFormatVersion {
		return fmt.Errorf("unsupported format version %d", b.FormatVersion)
	}
	if err := validateExtraConfigJSON(b.ExtraConfig); err != nil {
		return fmt.Errorf("config in file: %w", err)
	}
	if b.Upstream != nil {
		s, err := normalizeUpstream(*b.Upstream)
		if err != nil {
			return fmt.Errorf("upstream: %w", err)
		}
		b.Upstream = &s
	}
	if b.AutoRestart != nil {
		s := *b.AutoRestart
		if err := validateAutoRestart(s); err != nil {
			return fmt.Errorf("auto restart: %w", err)
		}
		s.LastRun = 0
		if s.Enabled {
			s.LastRun = time.Now().Unix()
		}
		b.AutoRestart = &s
	}
	return nil
}

type backupSettingFile struct {
	path    string
	body    []byte
	existed bool
}

func captureBackupSetting(path string) (backupSettingFile, error) {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return backupSettingFile{}, err
	}
	return backupSettingFile{path: path, body: b, existed: err == nil}, nil
}
func (s backupSettingFile) restore() error {
	if s.existed {
		return writePrivateFile(s.path, s.body)
	}
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Caller holds a.mu. Global settings are applied before adding locations.
// If they fail, restore the previous settings, leaving the location
// import unstarted. applyUpstream owns recovery of its own runtime changes.
func (a *app) applyBackupSettings(b backupFile) error {
	oldCreds := a.creds
	var snapshots []backupSettingFile
	for _, path := range []string{extraConfigPath, autoRestartPath, groupsPath} {
		if path == groupsPath && len(b.Groups) == 0 {
			continue
		}
		if path == autoRestartPath && b.AutoRestart == nil {
			continue
		}
		s, err := captureBackupSetting(path)
		if err != nil {
			return err
		}
		snapshots = append(snapshots, s)
	}
	restore := func(cause error) error {
		a.creds = oldCreds
		var recovery error
		for _, s := range snapshots {
			recovery = errors.Join(recovery, s.restore())
		}
		if recovery != nil {
			return errors.Join(cause, fmt.Errorf("settings rollback incomplete: %w", recovery))
		}
		return cause
	}
	if len(b.Groups) > 0 {
		gs, e := loadGroups()
		if e != nil {
			return e
		}
		for name, g := range b.Groups {
			if old, ok := gs[name]; ok && old != g {
				return fmt.Errorf("conflicting group %s", name)
			}
			gs[name] = g
		}
		if e = saveGroups(gs); e != nil {
			return restore(e)
		}
	}
	if err := saveExtraConfigJSON(b.ExtraConfig); err != nil {
		return restore(fmt.Errorf("saving deployment config: %w", err))
	}
	a.creds.ConfigJSON = b.ExtraConfig
	if b.AutoRestart != nil {
		if err := saveAutoRestart(*b.AutoRestart); err != nil {
			return restore(fmt.Errorf("saving restart schedule: %w", err))
		}
	}
	if b.Upstream != nil && *b.Upstream != loadUpstream() {
		if err := a.applyUpstream(*b.Upstream); err != nil {
			return restore(fmt.Errorf("upstream: %w", err))
		}
	}
	return nil
}

func (a *app) renderSettingsError(w http.ResponseWriter, r *http.Request, code int, msg string) {
	data := credsTemplateData(a.creds, false, "")
	data["BackupError"] = msg
	w.WriteHeader(code)
	tmpl.ExecuteTemplate(w, "settings.html", withLang(r, data))
}
