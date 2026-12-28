package main

import (
	"context"
	"net/url"
	"psi-panel/quality"
	"strings"
	"testing"
)

func TestCapacityConfig(t *testing.T) {
	t.Setenv("REGIONHOP_SPEED_ORIGINS", "https://one.example, https://two.example")
	t.Setenv("REGIONHOP_SPEED_CAP_MIB", "96")
	cfg := panelCapacity()
	if cfg.Error != "" || len(cfg.Origins) != 3 || cfg.MiB != 96 {
		t.Fatal(cfg)
	}
	for _, s := range []string{"-1", "3", "https://outside.example", ""} {
		r := new(app).measureWithOptions(context.Background(), quality.Mode{Direction: quality.Download}, "test", url.Values{"origin": {s}})
		if r.Error != "invalid diagnostic destination" {
			t.Fatal(r)
		}
	}
	t.Setenv("REGIONHOP_SPEED_ORIGINS", "https://a:b@example.com")
	if panelCapacity().Error == "" {
		t.Fatal("credentials")
	}
	t.Setenv("REGIONHOP_SPEED_CAP_MIB", "0")
	if panelCapacity().Error != "invalid REGIONHOP_SPEED_CAP_MIB" {
		t.Fatal("cap")
	}
}

func TestOriginList(t *testing.T) {
	t.Setenv("REGIONHOP_SPEED_ORIGINS", "https://speed.cloudflare.com/,https://one.example,https://ONE.example/")
	origins, err := speedOrigins(quality.DefaultBudget())
	extra := alternatives(origins)
	if err != "" || len(origins) != 4 || origins[2] != "https://one.example" || len(extra) != 1 || extra[0] != origins[2] {
		t.Fatal(origins, err)
	}
}
func TestProbeOriginNote(t *testing.T) {
	rate := 12.5
	for _, ok := range []bool{false, true} {
		sp := throughputResult{Result: quality.Result{Origin: "https://second.example/<unsafe>", Mbps: &rate, OK: ok}}
		note := formatProbeNote("download", probeResult{OK: ok, Speed: &sp})
		if !strings.Contains(note, "https://second.example/&lt;unsafe&gt;") {
			t.Fatal(note)
		}
	}
}
