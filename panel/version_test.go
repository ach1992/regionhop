package main

import "testing"

func TestForkVersionOrder(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"1.28.0", "1.28.0-ach.1", true},
		{"1.28.0-ach.1", "1.28.0-ach.2", true},
		{"1.28.0-ach.9", "1.28.0-ach.10", true},
		{"1.28.0-ach.10", "1.29.0-ach.1", true},
		{"1.28.0-ach.1", "1.28.0", false},
		{"1.28.0-ach.1", "1.28.0-ach.1", false},
		{"v1.28.0", "v1.28.1-ach.1", true},
		{"dev", "1.28.0-ach.1", false},
		{"1.28.0", "", false},
		{"1.28.0", "1.28.0-unknown", false},
	} {
		if got := versionLess(tc.a, tc.b); got != tc.want {
			t.Errorf("versionLess(%q,%q)=%v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
