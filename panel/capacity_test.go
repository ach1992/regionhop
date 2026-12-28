package main

import (
	"context"
	"net/url"
	"psi-panel/quality"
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
	if err != "" || len(origins) != 2 || origins[1] != "https://one.example" {
		t.Fatal(origins, err)
	}
}
