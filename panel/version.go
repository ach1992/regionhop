package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CurrentVersion is set at build time via -ldflags "-X main.CurrentVersion=x.y.z"
// by install.sh; it falls back to "dev" for local/manual builds.
var CurrentVersion = "dev"

const releasesAPI = "https://api.github.com/repos/ach1992/regionhop/releases/latest"

type updateStatus struct {
	mu        sync.Mutex
	latest    string
	checkedAt time.Time
	checkErr  string
}

var updates = &updateStatus{}

func (u *updateStatus) snapshot() (latest string, available bool, checkedAt time.Time, errMsg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	avail := CurrentVersion != "dev" && versionLess(CurrentVersion, u.latest)
	return u.latest, avail, u.checkedAt, u.checkErr
}

// Fork tags are ordered by upstream version and then ACh revision. An
// upstream version is revision zero, not a prerelease of its fork.
var releaseVersionPattern = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:-ach\.([1-9][0-9]*))?$`)

func releaseVersion(s string) ([4]uint64, bool) {
	var version [4]uint64
	parts := releaseVersionPattern.FindStringSubmatch(s)
	if parts == nil {
		return version, false
	}
	for i, part := range parts[1:] {
		if part == "" {
			continue
		}
		value, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return version, false
		}
		version[i] = value
	}
	return version, true
}

func versionLess(a, b string) bool {
	av, okA := releaseVersion(a)
	bv, okB := releaseVersion(b)
	if !okA || !okB {
		return false
	}
	for i := range av {
		if av[i] != bv[i] {
			return av[i] < bv[i]
		}
	}
	return false
}

// checkForUpdateNow synchronously refreshes the cached "latest release"
// value; used both by the periodic ticker and the panel's "Check for
// updates" button.
func checkForUpdateNow() {
	latest, err := fetchLatestVersion()
	updates.mu.Lock()
	updates.checkedAt = time.Now()
	if err != nil {
		updates.checkErr = err.Error()
	} else {
		updates.latest = latest
		updates.checkErr = ""
	}
	updates.mu.Unlock()
}

// startUpdateChecker polls GitHub's "latest release" API on an interval and
// caches the result; the dashboard reads the cache so page loads never block
// on a network call to GitHub.
func startUpdateChecker(interval time.Duration) {
	go func() {
		checkForUpdateNow()
		t := time.NewTicker(interval)
		defer t.Stop()
		for range t.C {
			checkForUpdateNow()
		}
	}()
}

type ghRelease struct {
	TagName string `json:"tag_name"`
}

func fetchLatestVersion() (string, error) {
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest(http.MethodGet, releasesAPI, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "regionhop-panel")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release lookup: HTTP %d", resp.StatusCode)
	}

	var rel ghRelease
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return "", err
	}
	if _, ok := releaseVersion(rel.TagName); !ok {
		return "", fmt.Errorf("release lookup: invalid version tag")
	}
	return strings.TrimPrefix(rel.TagName, "v"), nil
}
