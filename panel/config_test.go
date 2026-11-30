package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestTunnelConfig(configs, data string, t Tunnel, c psiphonCreds) error {
	body, err := renderTunnelConfig(data, t, c)
	if err != nil {
		return err
	}
	return installTunnelConfig(configs, data, t, body)
}

func TestEnsureNoEstablishTimeout(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.json"), []byte(`{"EgressRegion":"NL"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "b.json"), []byte(`{"EstablishTunnelTimeoutSeconds":60}`), 0o600)
	ensureNoEstablishTimeout(dir)
	for f, want := range map[string]string{"a.json": "0", "b.json": "60"} {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		cfg := map[string]any{}
		json.Unmarshal(b, &cfg)
		if got := fmt.Sprint(cfg["EstablishTunnelTimeoutSeconds"]); got != want {
			t.Errorf("%s: got %s want %s", f, got, want)
		}
	}
}

func TestProtectedConfigAliases(t *testing.T) {
	dir := t.TempDir()
	location := Tunnel{Name: "test", Region: "DE", SocksPort: 19023}
	creds := psiphonCreds{ConfigJSON: `{"egressregion":"US","localSocksProxyPort":1234,"listeninterface":"any","disableLocalSocksProxy":true,"dataRootDirectory":"/elsewhere","regionhopsocksusername":"ignored","regionhopsockspassword":"ignored","useunixdomainsockets":true,"OtherSetting":"preserved"}`}
	if err := writeTestTunnelConfig(dir, dir, location, creds); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, location.Name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"EgressRegion": "DE", "LocalSocksProxyPort": float64(19023),
		"ListenInterface": "lo", "DisableLocalSocksProxy": false,
		"DataRootDirectory":      filepath.Join(dir, location.Name),
		"RegionHopSocksUsername": "", "RegionHopSocksPassword": "",
		"UseUnixDomainSockets": false, "OtherSetting": "preserved",
	}
	for key, value := range want {
		if cfg[key] != value {
			t.Errorf("incorrect protected config %s", key)
		}
		for actual := range cfg {
			if actual != key && strings.EqualFold(actual, key) {
				t.Errorf("unexpected alias %s for %s", actual, key)
			}
		}
	}
}
