package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var groupsPath = dataDir + "/connection-groups.json"

type groupPolicy struct {
	Limit int `json:"limit"`
	Gap   int `json:"gap_seconds"`
}
type connectionGroups map[string]groupPolicy

var groupName = regexp.MustCompile(`^[\pL\pN][\pL\pN_. -]{0,63}$`)

func (gs connectionGroups) validate() error {
	for name, p := range gs {
		if !groupName.MatchString(name) || strings.TrimSpace(name) != name {
			return errors.New("invalid connection group name")
		}
		if p.Limit < 1 || p.Gap < 0 || (p.Gap > 0 && !validWarpSeconds(p.Gap)) {
			return errors.New("expected concurrency ≥ 1 and gap ≥ 0 seconds")
		}
	}
	return nil
}
func loadGroups() (connectionGroups, error) {
	gs := connectionGroups{}
	b, e := os.ReadFile(groupsPath)
	if os.IsNotExist(e) {
		return gs, nil
	}
	if e != nil || json.Unmarshal(b, &gs) != nil || gs == nil {
		return nil, errors.New("cannot read connection groups")
	}
	return gs, gs.validate()
}
func saveGroups(gs connectionGroups) error {
	if e := gs.validate(); e != nil {
		return e
	}
	b, e := json.Marshal(gs)
	if e != nil {
		return e
	}
	return writePrivateFile(groupsPath, b)
}
func groupSettings() connectionGroups { gs, _ := loadGroups(); return gs }
func (a *app) changeGroup(r *http.Request) error {
	if e := r.ParseForm(); e != nil {
		return errors.New("invalid group form")
	}
	gs, e := loadGroups()
	if e != nil {
		return e
	}
	get := r.PostForm.Get
	name := strings.TrimSpace(get("group"))
	if get("action") == "delete" {
		list, e := loadRegistry(a.locations().registry)
		if e != nil {
			return e
		}
		for _, l := range list {
			if l.warpSettings().Group == name {
				return errors.New("group is still assigned to a location")
			}
		}
		delete(gs, name)
	} else {
		if _, ok := gs[name]; ok && get("action") != "update" {
			return errors.New("group already exists")
		}
		n, e := strconv.Atoi(get("limit"))
		gap, err := strconv.Atoi(get("gap"))
		if e != nil || err != nil {
			return errors.New("invalid concurrency or interval")
		}
		gs[name] = groupPolicy{n, gap}
	}
	return saveGroups(gs)
}
func (a *app) handleGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST required", 405)
		return
	}
	limitBody(w, r, 64<<10)
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.changeGroup(r)
	data := credsTemplateData(a.creds, false, "")
	if e != nil {
		data["GroupError"] = e.Error()
		w.WriteHeader(400)
	} else {
		data["GroupSaved"] = true
	}
	tmpl.ExecuteTemplate(w, "settings.html", withLang(r, data))
}
