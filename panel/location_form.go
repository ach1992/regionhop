package main

import (
	"fmt"
	"net"
	"net/http"
	"psi-panel/quality"
	"sort"
	"strconv"
	"strings"
)

type locationForm struct {
	Smart                                                                                   quality.Settings
	Editing                                                                                 bool
	ID, Name, Region, CustomRegion, Access, InterfaceMode, InterfaceName, Allowed, Username string
	Socks, HTTP, Auth, HasPassword                                                          bool
	SocksPort, HTTPPort                                                                     int
	Regions                                                                                 []regionOpt
	Interfaces                                                                              []string
}

func locationFormFor(t Tunnel, editing bool) locationForm {
	f := locationForm{Editing: editing, ID: t.Name, Name: t.label(), Region: t.Region,
		Access: t.accessMode(), Socks: t.socksEnabled(), HTTP: t.httpEnabled(),
		Auth: t.AuthRequired, HasPassword: t.SocksPassword != "", Username: t.SocksUsername,
		SocksPort: t.SocksPort, HTTPPort: t.HTTPPort, Allowed: strings.Join(t.AllowedCIDRs, "\n")}
	if t.Smart != nil {
		f.Smart = *t.Smart
	}
	if _, ok := regionCodes[t.Region]; !ok {
		f.Region = "custom"
		f.CustomRegion = t.Region
	}
	for code, label := range regionCodes {
		f.Regions = append(f.Regions, regionOpt{Code: code, Label: label})
	}
	sort.Slice(f.Regions, func(i, j int) bool { return f.Regions[i].Label < f.Regions[j].Label })
	switch t.ListenInterface {
	case "":
		f.InterfaceMode = "auto"
	case "any":
		f.InterfaceMode = "all"
	default:
		f.InterfaceMode = "custom"
		f.InterfaceName = t.ListenInterface
	}
	if interfaces, err := net.Interfaces(); err == nil {
		for _, iface := range interfaces {
			if iface.Name != "lo" {
				f.Interfaces = append(f.Interfaces, iface.Name)
			}
		}
	}
	sort.Strings(f.Interfaces)
	return f
}

func parseLocationForm(w http.ResponseWriter, r *http.Request, id string) (Tunnel, error) {
	limitBody(w, r, 64<<10)
	if err := r.ParseForm(); err != nil {
		return Tunnel{}, fmt.Errorf("invalid location form")
	}
	t := Tunnel{Name: r.PostForm.Get("name"), Region: r.PostForm.Get("region"),
		Access: r.PostForm.Get("network_access"), AuthRequired: r.PostForm.Get("require_auth") == "on",
		SocksUsername: r.PostForm.Get("username"), SocksPassword: r.PostForm.Get("password"),
		Protocols: append([]string{}, r.PostForm["protocol"]...)}
	if r.PostForm.Get("smart_present") == "1" {
		settings := quality.Settings{Enabled: r.PostForm.Get("smart_enabled") == "on"}
		t.Smart = &settings
		for _, field := range []struct {
			name  string
			value *float64
		}{
			{"smart_download", &settings.DownloadMbps}, {"smart_upload", &settings.UploadMbps},
		} {
			if raw := r.PostForm.Get(field.name); raw != "" {
				v, err := strconv.ParseFloat(raw, 64)
				if err != nil {
					return t, fmt.Errorf("invalid speed target")
				}
				*field.value = v
			}
		}
		if raw := r.PostForm.Get("smart_interval"); raw != "" {
			v, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return t, fmt.Errorf("invalid check interval")
			}
			settings.IntervalMinutes = v
		}
		if err := settings.Validate(); err != nil {
			return t, err
		}
	}
	if strings.TrimSpace(t.Name) == "" {
		return t, fmt.Errorf("enter a location name")
	}
	if id != "" {
		t.DisplayName = t.Name
		t.Name = id
	}
	if t.Region == "custom" {
		t.Region = r.PostForm.Get("custom_region")
		if strings.TrimSpace(t.Region) == "" {
			return t, fmt.Errorf("enter a custom region code")
		}
	}
	port := func(protocol string) (int, error) {
		switch r.PostForm.Get(protocol + "_port_mode") {
		case "auto":
			return 0, nil
		case "manual":
			p, err := strconv.Atoi(r.PostForm.Get(protocol + "_port"))
			if err != nil || p < 1 || p > 65535 {
				return 0, fmt.Errorf("enter a valid %s port", protocol)
			}
			return p, nil
		default:
			return 0, fmt.Errorf("invalid %s port mode", protocol)
		}
	}
	var err error
	if t.socksEnabled() {
		t.SocksPort, err = port("socks")
		if err != nil {
			return t, err
		}
	}
	if t.httpEnabled() {
		t.HTTPPort, err = port("http")
		if err != nil {
			return t, err
		}
	}
	if t.Access == accessAllowlist {
		t.AllowedCIDRs = strings.FieldsFunc(r.PostForm.Get("allowed_cidrs"), func(c rune) bool { return c == ',' || c == '\n' || c == '\r' || c == ' ' || c == '\t' })
	}
	if t.Access != accessLocal {
		switch r.PostForm.Get("interface_mode") {
		case "auto":
			t.ListenInterface = ""
		case "all":
			t.ListenInterface = "any"
		case "custom":
			t.ListenInterface = r.PostForm.Get("interface_name")
			if strings.TrimSpace(t.ListenInterface) == "" {
				return t, fmt.Errorf("enter a listen interface")
			}
		default:
			return t, fmt.Errorf("invalid interface selection")
		}
	}
	if t.Access == accessPublic && !t.AuthRequired && r.PostForm.Get("confirm_public") != "on" {
		return t, fmt.Errorf("confirm public access without authentication")
	}
	return t, nil
}

func (a *app) renderLocationForm(w http.ResponseWriter, r *http.Request, t Tunnel, editing bool, code int, message string) {
	f := locationFormFor(t, editing)
	w.WriteHeader(code)
	tmpl.ExecuteTemplate(w, "location.html", withLang(r, map[string]any{"Form": f, "Error": message}))
}

func (a *app) handleEdit(w http.ResponseWriter, r *http.Request, id string) {
	a.mu.Lock()
	manager := a.locations()
	old, ok := locationInfoAt(manager.registry, id)
	display := manager.editableLocation(old)
	a.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		a.renderLocationForm(w, r, display, true, 200, "")
	case http.MethodPost:
		input, err := parseLocationForm(w, r, id)
		code := 400
		if err == nil {
			code, err = a.saveLocationForm(input, id)
		}
		if err != nil {
			// The existing password is never serialized to the view.
			input.Name = id
			input.SocksPassword = old.SocksPassword
			a.renderLocationForm(w, r, input, true, code, err.Error())
			return
		}
		http.Redirect(w, r, urlFor("/"), http.StatusSeeOther)
	default:
		http.Error(w, "method not allowed", 405)
	}
}
