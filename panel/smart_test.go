package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"psi-panel/quality"
	"strings"
	"testing"
)

func TestSmartLocationRoundTrip(t *testing.T) {
	form := url.Values{"name": {"fixture"}, "region": {"US"}, "network_access": {"local"}, "protocol": {"socks5"}, "socks_port_mode": {"manual"}, "socks_port": {"18080"}, "smart_present": {"1"}, "smart_enabled": {"on"}, "smart_download": {"200.5"}, "smart_upload": {"0"}, "smart_interval": {"7"}}
	parse := func() (Tunnel, error) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return parseLocationForm(httptest.NewRecorder(), r, "")
	}
	loc, err := parse()
	if err != nil {
		t.Fatal(err)
	}
	want := quality.Settings{Enabled: true, DownloadMbps: 200.5, UploadMbps: 0, IntervalMinutes: 7}
	if loc.Smart == nil || *loc.Smart != want {
		t.Fatalf("smart: %+v", loc.Smart)
	}
	edited := loc
	edited.Smart = nil
	edited, err = normalizeLocation(edited, &loc)
	if err != nil || edited.Smart == nil || *edited.Smart != want {
		t.Fatal("omitted edit lost settings", err)
	}
	b := backupFile{FormatVersion: backupFormatVersion, Tunnels: []Tunnel{loc}, ExtraConfig: "{}"}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var restored backupFile
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if err = normalizeBackup(&restored); err != nil {
		t.Fatal(err)
	}
	if restored.Tunnels[0].Smart == nil || *restored.Tunnels[0].Smart != want {
		t.Fatal("backup lost settings")
	}
	for _, key := range []string{"REGIONHOP_SPEED_ORIGIN", "REGIONHOP_SPEED_DOWNLOAD_BYTES", "REGIONHOP_SPEED_UPLOAD_BYTES", "REGIONHOP_SPEED_TIMEOUT", "REGIONHOP_SPEED_FLOWS"} {
		t.Setenv(key, "")
	}
	creds := psiphonCreds{ConfigJSON: `{"regionhopsmartoptimization":{"enabled":true,"download_mbps":999},"RegionHopQualityBudget":{"Origin":"https://invalid.example"}}`}
	body, err := renderTunnelConfig(t.TempDir(), loc, creds)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		RegionHopSmartOptimization *quality.Settings
		RegionHopQualityBudget     *quality.Budget
	}
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.RegionHopSmartOptimization == nil || *config.RegionHopSmartOptimization != want || config.RegionHopQualityBudget == nil || config.RegionHopQualityBudget.Origin != quality.DefaultBudget().Origin {
		t.Fatal("global JSON overrode per-location policy")
	}
	loc.Smart = nil
	body, err = renderTunnelConfig(t.TempDir(), loc, creds)
	if err != nil {
		t.Fatal(err)
	}
	config.RegionHopSmartOptimization = nil
	if err = json.Unmarshal(body, &config); err != nil {
		t.Fatal(err)
	}
	if config.RegionHopSmartOptimization != nil && config.RegionHopSmartOptimization.Enabled {
		t.Fatal("legacy location silently enabled")
	}
	form.Set("smart_download", "NaN")
	if _, err = parse(); err == nil {
		t.Fatal("accepted nonfinite speed target")
	}
}

func TestQualityPeerOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quality.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := dialOwnedQuality(context.Background(), path, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c, err = dialOwnedQuality(context.Background(), path, os.Getpid()+1)
	if err == nil {
		c.Close()
		t.Fatal("accepted wrong process")
	}
}

func TestMeasuredRouteAttribution(t *testing.T) {
	good := `{"noticeType":"ConnectedServerRegion","timestamp":"2026-01-01T00:00:03Z","data":{"serverRegion":"US"}}
{"noticeType":"ActiveTunnel","timestamp":"2026-01-01T00:00:02Z","data":{"diagnosticID":"route","protocol":"SSH"}}
{"noticeType":"Tunnels","timestamp":"2026-01-01T00:00:01Z","data":{"count":1}}`
	if r := parseMeasuredRoute(good); r.region != "US" || r.protocol != "SSH" || r.id != "route" {
		t.Fatalf("route=%+v", r)
	}
	for _, out := range []string{strings.Replace(good, `"count":1`, `"count":2`, 1), strings.Replace(good, `"count":1`, `"count":0`, 1), strings.Replace(good, "00:00:03Z", "00:00:00Z", 1)} {
		if r := parseMeasuredRoute(out); r.id != "" {
			t.Fatalf("ambiguous route=%+v", r)
		}
	}
}
