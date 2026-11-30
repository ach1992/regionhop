package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLocationNormalization(t *testing.T) {
	old := Tunnel{Name: "de", Region: "DE", SocksPort: 18080, Access: accessLocal,
		AuthRequired: true, SocksUsername: "fixture-user", SocksPassword: "fixture-password"}
	got, err := normalizeLocation(Tunnel{Name: "de", Region: " xa ", AuthRequired: true,
		SocksUsername: "fixture-user", Access: accessAllowlist, ListenInterface: "any",
		AllowedCIDRs: []string{"192.0.2.7", "192.0.2.7/32", "2001:db8::9/64", "::ffff:192.0.2.8"}}, &old)
	if err != nil {
		t.Fatal(err)
	}
	if got.SocksPort != old.SocksPort || got.Region != "XA" || got.SocksPassword != old.SocksPassword {
		t.Fatal("edit did not preserve assigned port, custom region, or credentials")
	}
	if !reflect.DeepEqual(got.AllowedCIDRs, []string{"192.0.2.7/32", "2001:db8::/64", "192.0.2.8/32"}) {
		t.Fatalf("incorrect normalization: %v", got.AllowedCIDRs)
	}
	got.AuthRequired = false
	got.Access = accessLocal
	got, err = normalizeLocation(got, &old)
	if err != nil || got.SocksUsername != "" || got.SocksPassword != "" || len(got.AllowedCIDRs) != 0 || got.ListenInterface != "" {
		t.Fatal("local-only/no-auth transition failed", err)
	}
	for _, input := range []Tunnel{
		{Name: "../escape"}, {Name: "de", Region: "long"},
		{Name: "de", SocksPort: 65536}, {Name: "de", Access: "unknown"},
		{Name: "de", Access: accessAllowlist},
		{Name: "de", Access: accessAllowlist, AllowedCIDRs: []string{"192.0.2.1/99"}},
		{Name: "de", Access: accessPublic, ListenInterface: "no-such-test-interface"},
		{Name: "de", AuthRequired: true, SocksUsername: "fixture-user"},
		{Name: "de", AuthRequired: true, SocksUsername: strings.Repeat("x", 256), SocksPassword: "p"},
	} {
		if _, err := normalizeLocation(input, nil); err == nil {
			t.Fatal("invalid input accepted")
		}
	}
	if !validName("a") || !validName(strings.Repeat("a", 62)) || validName(strings.Repeat("a", 63)) {
		t.Fatal("location ID/Telegram callback length mismatch")
	}
}

func TestLocationConfigPrivateAndManaged(t *testing.T) {
	dir := t.TempDir()
	location := Tunnel{Name: "de", Region: "XA", SocksPort: 17001, Access: accessAllowlist,
		ListenInterface: "any", AllowedCIDRs: []string{"192.0.2.1"}, AuthRequired: true,
		SocksUsername: "fixture-user", SocksPassword: "fixture-password"}
	cfgPath := filepath.Join(dir, "de.json")
	if err := os.WriteFile(cfgPath, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writeTestTunnelConfig(dir, dir, location, psiphonCreds{ConfigJSON: `{"regionhopsocksaccess":"public","RegionHopSocksAllowedCIDRs":["0.0.0.0/0"],"listeninterface":"any","OtherSetting":42}`}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["RegionHopSocksAccess"] != accessAllowlist || cfg["RegionHopSocksListenInterface"] != "any" ||
		cfg["ListenInterface"] != "lo" || cfg["RegionHopSocksPassword"] != location.SocksPassword ||
		!reflect.DeepEqual(cfg["RegionHopSocksAllowedCIDRs"], []any{"192.0.2.1/32"}) ||
		cfg["OtherSetting"] != float64(42) {
		t.Fatal("managed policy or imported setting not preserved")
	}
	if _, exists := cfg["regionhopsocksaccess"]; exists {
		t.Fatal("case alias survived")
	}
	if st, err := os.Stat(cfgPath); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("config not private", err)
	}
	reg := filepath.Join(dir, "registry.json")
	if err := os.WriteFile(reg, []byte("[]"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := saveRegistry(reg, []Tunnel{location}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(reg); err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("registry not private", err)
	}
	list, err := loadRegistry(reg)
	if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], location) {
		t.Fatal("registry roundtrip failed", err)
	}
}

// Wire-level client tests: local fixture exercises the real management
// client's RFC1929 negotiation and rejects no-auth downgrade.
func TestManagedSocksProbeAuthentication(t *testing.T) {
	for _, scenario := range []string{"success", "downgrade", "wrong"} {
		t.Run(scenario, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				var greet [3]byte
				if _, err := io.ReadFull(server, greet[:]); err != nil {
					result <- err
					return
				}
				if greet != [3]byte{5, 1, 2} {
					result <- io.ErrUnexpectedEOF
					return
				}
				if scenario == "downgrade" {
					_, err := server.Write([]byte{5, 0})
					result <- err
					return
				}
				if _, err := server.Write([]byte{5, 2}); err != nil {
					result <- err
					return
				}
				want := []byte{1, 1, 'u', 1, 'p'}
				got := make([]byte, len(want))
				if _, err := io.ReadFull(server, got); err != nil {
					result <- err
					return
				}
				if !reflect.DeepEqual(got, want) {
					result <- io.ErrUnexpectedEOF
					return
				}
				status := byte(0)
				if scenario == "wrong" {
					status = 1
				}
				_, err := server.Write([]byte{1, status})
				result <- err
			}()
			err := negotiateSocks(ctx, client, proxyEndpoint{Username: "u", Password: "p"})
			if (err == nil) != (scenario == "success") {
				t.Fatal("incorrect authentication result")
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}
