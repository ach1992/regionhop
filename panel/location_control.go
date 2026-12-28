package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"psi-panel/quality"
	"strings"
	"time"
)

// The local CLI uses the panel's existing mutex and lifecycle, rather than
// introducing a second writer of the registry. This mux is served ONLY on
// a private Unix socket in the systemd-owned 0700 runtime directory.
type locationControlInput struct {
	Location      Tunnel `json:"location"`
	ConfirmPublic bool   `json:"confirm_public,omitempty"`
}

func (a *app) locationControl(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 1 || parts[0] != "locations" {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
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
		a.mu.Unlock()
		if err != nil {
			http.Error(w, "failed reading registry", 500)
			return
		}
		// Omit passwords from CLI output, including JSON and error paths.
		for i := range list {
			list[i].SocksPassword = ""
			if list[i].Warp != nil {
				ws := *list[i].Warp
				ws.Config = ""
				list[i].Warp = &ws
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if len(parts) == 1 {
			json.NewEncoder(w).Encode(list)
			return
		}
		if len(parts) == 2 {
			for _, t := range list {
				if t.Name == parts[1] {
					json.NewEncoder(w).Encode(locationControlInput{Location: t})
					return
				}
			}
		}
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var id, action string
	if len(parts) == 2 && parts[1] == "add" {
		action = "add"
	} else if len(parts) == 3 && validName(parts[1]) {
		id, action = parts[1], parts[2]
	} else {
		http.NotFound(w, r)
		return
	}
	if action == "add" || action == "edit" {
		if action == "add" && id != "" || action == "edit" && id == "" {
			http.NotFound(w, r)
			return
		}
		limitBody(w, r, 64<<10)
		var input locationControlInput
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			http.Error(w, "invalid location JSON", 400)
			return
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			http.Error(w, "expected a single JSON object", 400)
			return
		}
		if input.Location.Access == accessPublic && !input.Location.AuthRequired && !input.ConfirmPublic {
			http.Error(w, "confirm_public required for unauthenticated public access", 400)
			return
		}
		if id == "" && input.Location.Protocols == nil && input.Location.LegacyHTTP == nil {
			input.Location.Protocols = []string{"socks5"}
		}
		code, err := a.saveLocation(input.Location, id)
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		fmt.Fprintln(w, "Location saved; listener readiness checked if running.")
		return
	}
	if id == "" {
		http.NotFound(w, r)
		return
	}
	if action == "test" {
		mode := r.URL.Query().Get("mode")
		if _, ok := quality.ParseMode(mode); !ok && mode != "tcp" && mode != "http" && mode != "real" && mode != "google" {
			http.Error(w, "invalid mode", 400)
			return
		}
		a.respondProbe(w, r, mode, id)
		return
	}
	if err := a.locationAction(id, action); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	fmt.Fprintln(w, "Location action completed.")
}

func (a *app) startLocationControl(path string) error {
	if path == "" {
		return nil
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("control path is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err = os.Chmod(path, 0600); err != nil {
		l.Close()
		return err
	}
	server := &http.Server{Handler: http.HandlerFunc(a.locationControl), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute, IdleTimeout: 30 * time.Second}
	go func() {
		if err := server.Serve(l); err != nil && err != http.ErrServerClosed {
			log.Printf("local control socket: %v", err)
		}
	}()
	return nil
}
