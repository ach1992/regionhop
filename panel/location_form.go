package main

import (
	"fmt"
	"net"
	"net/http"
	"psi-panel/quality"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type warpInput struct{ Name, Label, Value string }

func warpInputs(s WarpSettings) []warpInput {
	return []warpInput{
		{"health_seconds", "engine.health", strconv.Itoa(s.HealthSeconds)},
		{"region_seconds", "engine.region", strconv.Itoa(s.RegionSeconds)},
		{"confirmations", "engine.confirm", strconv.Itoa(s.Confirmations)},
		{"retry_seconds", "engine.retry", strconv.Itoa(s.RetrySeconds)},
	}
}

type locationForm struct {
	Method, Group   string
	Groups          connectionGroups
	HasConfig       bool
	BootstrapConfig string
	Engine          string
	WarpInputs      []warpInput
	Fallback        bool

	Smart                                                                                   quality.Settings
	Editing                                                                                 bool
	ID, Name, Region, CustomRegion, Access, InterfaceMode, InterfaceName, Allowed, Username string
	Socks, HTTP, Auth, HasPassword                                                          bool
	SocksPortMode, HTTPPortMode, SocksPortValue, HTTPPortValue                              string
	SmartDownloadValue, SmartUploadValue, SmartIntervalValue                                string
	SSHChannelWindowValue, TunnelPoolValue                                                  string
	SSHChannelWindowMax, TunnelPoolMax                                                      int
	Tuning                                                                                  quality.Tuning
	Regions, PsiphonRegions                                                                 []regionOpt
	Interfaces                                                                              []string
}

var allRegionOptions = func() []regionOpt {
	var opts []regionOpt
	for code, label := range countryNames {
		opts = append(opts, regionOpt{Code: code, Label: label + " (" + code + ")"})
	}
	sort.Slice(opts, func(i, j int) bool { return opts[i].Label < opts[j].Label })
	return append([]regionOpt{{Label: "Any (no preference)"}}, opts...)
}()

func (f locationForm) FullCatalog() bool {
	return f.Engine == warpEngine && f.Method != "" && f.Method != "direct"
}

func nativeOptions(codes []string, selected string, full bool) []regionOpt {
	opts := []regionOpt{allRegionOptions[0]}
	for _, o := range allRegionOptions[1:] {
		if slices.Contains(codes, o.Code) || (!full && selected == o.Code) {
			opts = append(opts, o)
		}
	}
	return opts
}

func locationFormFor(t Tunnel, editing bool) locationForm {
	ws := t.warpSettings()
	f := locationForm{Groups: groupSettings(), Method: ws.Method, Group: ws.Group, HasConfig: ws.Config != "", Engine: t.Engine, WarpInputs: warpInputs(ws), Fallback: ws.Fallback, Editing: editing, ID: t.Name, Name: t.label(), Region: t.Region, SSHChannelWindowMax: maxSSHChannelWindowSize, TunnelPoolMax: maxTunnelPoolSize,
		Access: t.accessMode(), Socks: t.socksEnabled(), HTTP: t.httpEnabled(),
		Auth: t.AuthRequired, HasPassword: t.SocksPassword != "", Username: t.SocksUsername,
		SocksPortMode: "auto", HTTPPortMode: "auto", Allowed: strings.Join(t.AllowedCIDRs, "\n")}
	if t.SSHChannelWindowSize != nil && *t.SSHChannelWindowSize != 0 {
		f.SSHChannelWindowValue = strconv.Itoa(*t.SSHChannelWindowSize)
	}
	if t.TunnelPoolSize != nil && *t.TunnelPoolSize != 0 {
		f.TunnelPoolValue = strconv.Itoa(*t.TunnelPoolSize)
	}
	if t.Tuning != nil {
		f.Tuning = *t.Tuning
	}
	if t.SocksPort != 0 {
		f.SocksPortMode, f.SocksPortValue = "manual", strconv.Itoa(t.SocksPort)
	}
	if t.HTTPPort != 0 {
		f.HTTPPortMode, f.HTTPPortValue = "manual", strconv.Itoa(t.HTTPPort)
	}
	if t.Smart != nil {
		f.Smart = *t.Smart
		if f.Smart.DownloadMbps != 0 {
			f.SmartDownloadValue = strconv.FormatFloat(f.Smart.DownloadMbps, 'f', -1, 64)
		}
		if f.Smart.UploadMbps != 0 {
			f.SmartUploadValue = strconv.FormatFloat(f.Smart.UploadMbps, 'f', -1, 64)
		}
		if f.Smart.IntervalMinutes != 0 {
			f.SmartIntervalValue = strconv.FormatInt(f.Smart.IntervalMinutes, 10)
		}
	}
	if _, ok := countryNames[t.Region]; !ok && t.Region != "" {
		f.Region = "custom"
		f.CustomRegion = t.Region
	}
	f.Regions = allRegionOptions
	f.PsiphonRegions = nativeOptions(nativeRegions.current(), t.Region, f.FullCatalog())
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

// Re-render the submitted non-secret fields, not the partially parsed
// Tunnel: validation can return before ports, access or Smart settings have
// been decoded. Never send submitted passwords or public-access confirmation
// back to the browser.
func submittedLocationForm(f locationForm, r *http.Request) locationForm {
	if r.PostForm == nil {
		return f
	}
	get := r.PostForm.Get
	if r.PostForm.Has("engine") {
		f.Engine = get("engine")
	}
	if get("engine") == warpEngine {
		f.Method = get("bootstrap")
		f.Group = get("group")
		f.Fallback = get("warp_fallback") == "on"
		for i, input := range f.WarpInputs {
			if r.PostForm.Has(input.Name) {
				f.WarpInputs[i].Value = get(input.Name)
			}
		}
	}
	f.Name, f.Region, f.CustomRegion = get("name"), get("region"), get("custom_region")
	f.PsiphonRegions = nativeOptions(nativeRegions.current(), f.Region, f.FullCatalog())
	f.Access, f.InterfaceMode, f.InterfaceName = get("network_access"), get("interface_mode"), get("interface_name")
	f.Allowed, f.Username = get("allowed_cidrs"), get("username")
	f.Auth = get("require_auth") == "on"
	f.Socks, f.HTTP = false, false
	for _, protocol := range r.PostForm["protocol"] {
		f.Socks = f.Socks || protocol == "socks5"
		f.HTTP = f.HTTP || protocol == "http"
	}
	f.SocksPortMode, f.SocksPortValue = get("socks_port_mode"), get("socks_port")
	f.HTTPPortMode, f.HTTPPortValue = get("http_port_mode"), get("http_port")
	if r.PostForm.Has("ssh_channel_window_size") {
		f.SSHChannelWindowValue = get("ssh_channel_window_size")
	}
	if r.PostForm.Has("tunnel_pool_size") {
		f.TunnelPoolValue = get("tunnel_pool_size")
	}
	if get("tuning_present") == "1" {
		f.Tuning = quality.Tuning{
			AdaptiveWindow:   get("adaptive_window") == "on",
			QualityAwarePool: get("quality_aware_pool") == "on",
		}
	}
	if get("smart_present") == "1" {
		f.Smart.Enabled = get("smart_enabled") == "on"
		f.SmartDownloadValue, f.SmartUploadValue, f.SmartIntervalValue = get("smart_download"), get("smart_upload"), get("smart_interval")
	}
	return f
}

func locationRangeError(r *http.Request, key string, max int) string {
	return fmt.Sprintf(t(currentLang(r), key), max)
}

func parseEngine(r *http.Request, location *Tunnel) error {
	location.Engine = r.PostForm.Get("engine")
	if location.Engine != warpEngine {
		return nil
	}
	ws := location.warpSettings()
	if r.PostForm.Has("bootstrap") {
		ws.Bootstrap = Bootstrap{Method: r.PostForm.Get("bootstrap"), Config: strings.TrimSpace(r.PostForm.Get("bootstrap_config")), Group: r.PostForm.Get("group")}
	}
	ws.Fallback = r.PostForm.Get("warp_fallback") == "on"
	fields := []*int{&ws.HealthSeconds, &ws.RegionSeconds, &ws.Confirmations, &ws.RetrySeconds}
	for i, input := range warpInputs(ws) {
		if !r.PostForm.Has(input.Name) {
			continue
		}
		n, err := strconv.Atoi(r.PostForm.Get(input.Name))
		if err != nil || n < 1 || (input.Name != "confirmations" && !validWarpSeconds(n)) {
			lang := currentLang(r)
			return fmt.Errorf("%s · %s", t(lang, input.Label), t(lang, "engine.positive"))
		}
		*fields[i] = n
	}
	location.Warp = &ws
	return nil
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
	if err := parseEngine(r, &t); err != nil {
		return t, err
	}
	if t.Engine != warpEngine {
		// Omission preserves an existing override. Blank or 0 explicitly
		// restores inheritance. Both ranges come from the native Core contract.
		for _, field := range []struct {
			name, errorKey string
			max            int
			value          **int
		}{
			{"ssh_channel_window_size", "location.window_invalid", maxSSHChannelWindowSize, &t.SSHChannelWindowSize},
			{"tunnel_pool_size", "location.pool_invalid", maxTunnelPoolSize, &t.TunnelPoolSize},
		} {
			if !r.PostForm.Has(field.name) {
				continue
			}
			size := 0
			if raw := strings.TrimSpace(r.PostForm.Get(field.name)); raw != "" {
				v, err := strconv.Atoi(raw)
				if err != nil || v < 0 || v > field.max {
					return t, fmt.Errorf("%s", locationRangeError(r, field.errorKey, field.max))
				}
				size = v
			}
			*field.value = &size
		}
		// An unchecked checkbox is an explicit off only for a form that
		// knows about tuning; old forms must not clear the stored settings.
		if r.PostForm.Get("tuning_present") == "1" {
			t.Tuning = &quality.Tuning{
				AdaptiveWindow:   r.PostForm.Get("adaptive_window") == "on",
				QualityAwarePool: r.PostForm.Get("quality_aware_pool") == "on",
			}
		}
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
	if editing && r.Method == http.MethodGet && f.Engine == warpEngine && f.FullCatalog() {
		f.BootstrapConfig = t.warpSettings().Config
	}
	if r.Method == http.MethodPost && code >= 400 {
		f = submittedLocationForm(f, r)
		f.HasConfig = f.HasConfig && f.Method == t.warpSettings().Method
	}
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
			// The original view supplies fields omitted by older clients;
			// submittedLocationForm overlays all present non-secret input,
			// even when parsing failed before the tuning fields.
			a.renderLocationForm(w, r, display, true, code, err.Error())
			return
		}
		http.Redirect(w, r, urlFor("/"), http.StatusSeeOther)
	default:
		http.Error(w, "method not allowed", 405)
	}
}
