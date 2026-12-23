// Package update tells CLI users about a newer kwoi release, like the gh or claude CLIs do.
//
// The latest release tag is read from the redirect of github.com/<repo>/releases/latest (no
// API token, no API rate limit) at most once per Interval and cached in the user cache
// directory. Nothing but that HTTPS request leaves the machine. Disabled for development
// builds, in CI, when stderr is not a terminal, and with KWOI_NO_UPDATE_NOTIFIER set.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/version"
)

const (
	// Repo is the GitHub repository releases are published to.
	Repo = "la-agentic-projects/kwoi"
	// Interval between two checks.
	Interval = 24 * time.Hour
	// DisableEnv turns the notifier off when set to any non-empty value.
	DisableEnv = "KWOI_NO_UPDATE_NOTIFIER"
)

// State is the cached result of the last check.
type State struct {
	CheckedAt time.Time `json:"checkedAt"`
	Latest    string    `json:"latest"` // release version without "v", e.g. 0.2.0
}

// Checker runs one check per CLI invocation: Start before the command, Notice after it.
type Checker struct {
	Current   string // running version, e.g. 0.1.1
	CacheFile string
	BaseURL   string // https://github.com
	Client    *http.Client
	Now       func() time.Time

	cached State
	done   chan State // nil when no refresh is running
}

// NewChecker returns a Checker for the running version with the default cache file.
func NewChecker(current string) *Checker {
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return &Checker{
		Current:   current,
		CacheFile: filepath.Join(dir, "kwoi", "update-check.json"),
		BaseURL:   "https://github.com",
		Client:    &http.Client{Timeout: 3 * time.Second},
		Now:       time.Now,
	}
}

// Release reports whether v is a plain release version (no pre-release, no build metadata).
// Development builds (git describe output, "dev") are not.
func Release(v string) bool {
	sv, err := version.ParseSemantic(strings.TrimPrefix(v, "v"))
	return err == nil && sv.PreRelease() == "" && sv.BuildMetadata() == ""
}

// Enabled reports whether the notifier should run in this environment.
func Enabled(current string, getenv func(string) string, stderrIsTerminal bool) bool {
	return Release(current) && getenv(DisableEnv) == "" && getenv("CI") == "" && stderrIsTerminal
}

// StderrIsTerminal reports whether stderr is a character device (an interactive terminal).
func StderrIsTerminal() bool {
	st, err := os.Stderr.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// Start loads the cache and, when it is older than Interval, refreshes it in the background.
func (c *Checker) Start(ctx context.Context) {
	c.cached = c.load()
	if c.Now().Sub(c.cached.CheckedAt) < Interval {
		return
	}
	c.done = make(chan State, 1)
	go func() {
		st := State{CheckedAt: c.Now(), Latest: c.cached.Latest} // also on failure: no retry storm offline
		if latest, err := LatestVersion(ctx, c.Client, c.BaseURL, Repo); err == nil {
			st.Latest = latest
		}
		c.save(st)
		c.done <- st
	}()
}

// Notice waits at most wait for a running refresh and returns the message for a newer
// release, or "" when the running version is current or nothing is known.
func (c *Checker) Notice(wait time.Duration, upgradeHint string) string {
	st := c.cached
	if c.done != nil {
		select {
		case st = <-c.done:
		case <-time.After(wait):
		}
	}
	return Message(c.Current, st.Latest, upgradeHint)
}

// Message formats the notice when latest is newer than current.
func Message(current, latest, upgradeHint string) string {
	cur, err1 := version.ParseSemantic(strings.TrimPrefix(current, "v"))
	lat, err2 := version.ParseSemantic(strings.TrimPrefix(latest, "v"))
	if err1 != nil || err2 != nil || !cur.LessThan(lat) {
		return ""
	}
	return fmt.Sprintf("\nA new release of kwoi is available: %s → %s\nTo upgrade, run: %s\nhttps://github.com/%s/releases/tag/v%s\n",
		cur, lat, upgradeHint, Repo, lat)
}

// LatestVersion returns the version of the latest release ("0.2.0") from the redirect of
// <baseURL>/<repo>/releases/latest.
func LatestVersion(ctx context.Context, client *http.Client, baseURL, repo string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, baseURL+"/"+repo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	nc := *client
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := nc.Do(req)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	tag := loc[strings.LastIndex(loc, "/")+1:]
	if resp.StatusCode/100 != 3 || !strings.Contains(loc, "/releases/tag/") || !Release(tag) {
		return "", fmt.Errorf("no release found (status %d, location %q)", resp.StatusCode, loc)
	}
	return strings.TrimPrefix(tag, "v"), nil
}

// UpgradeHint returns the upgrade command matching how the binary at exe was installed.
func UpgradeHint(exe string) string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if strings.Contains(filepath.ToSlash(exe), "/Caskroom/kwoi/") {
		// brew refreshes taps before upgrade only if the last refresh is a day old: right after
		// a release, a plain upgrade reports the old version as the latest.
		return "brew update && brew upgrade --cask kwoi"
	}
	cmd := "curl -fsSL https://raw.githubusercontent.com/" + Repo + "/main/scripts/install.sh | "
	// Reinstall into the same directory, so the upgraded binary replaces this one.
	if dir := filepath.Dir(exe); dir != "/usr/local/bin" && filepath.IsAbs(dir) {
		return cmd + "KWOI_INSTALL_DIR=" + dir + " sh"
	}
	return cmd + "sh"
}

func (c *Checker) load() State {
	var st State
	if b, err := os.ReadFile(c.CacheFile); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func (c *Checker) save(st State) {
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.CacheFile), 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.CacheFile), ".update-check-*") // unique: parallel kwoi runs
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr != nil || cerr != nil || os.Rename(tmp.Name(), c.CacheFile) != nil {
		_ = os.Remove(tmp.Name())
	}
}
