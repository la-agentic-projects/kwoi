package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeGitHub answers /<repo>/releases/latest like github.com: a redirect to the tag page.
func fakeGitHub(t *testing.T, tag string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if r.URL.Path != "/"+Repo+"/releases/latest" {
			http.NotFound(w, r)
			return
		}
		if tag == "" { // no release yet: GitHub redirects to the releases list
			http.Redirect(w, r, "/"+Repo+"/releases", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/"+Repo+"/releases/tag/"+tag, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLatestVersion(t *testing.T) {
	ctx := context.Background()
	got, err := LatestVersion(ctx, http.DefaultClient, fakeGitHub(t, "v0.2.0", nil).URL, Repo)
	if err != nil || got != "0.2.0" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := LatestVersion(ctx, http.DefaultClient, fakeGitHub(t, "", nil).URL, Repo); err == nil {
		t.Fatal("no release: want error")
	}
	if _, err := LatestVersion(ctx, http.DefaultClient, fakeGitHub(t, "v0.3.0-rc.1", nil).URL, Repo); err == nil {
		t.Fatal("pre-release tag: want error")
	}
}

func TestReleaseAndEnabled(t *testing.T) {
	for v, want := range map[string]bool{
		"0.1.1": true, "v1.2.3": true, "dev": false, "871a5f3-dirty": false,
		"v0.1.1-3-g871a5f3": false, "0.0.0-SNAPSHOT-376e359": false, "1.0.0+meta": false,
	} {
		if got := Release(v); got != want {
			t.Errorf("Release(%q) = %v, want %v", v, got, want)
		}
	}
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if !Enabled("0.1.1", getenv, true) {
		t.Fatal("want enabled")
	}
	if Enabled("0.1.1", getenv, false) || Enabled("dev", getenv, true) {
		t.Fatal("no terminal or dev build: want disabled")
	}
	env["CI"] = "true"
	if Enabled("0.1.1", getenv, true) {
		t.Fatal("CI: want disabled")
	}
	delete(env, "CI")
	env[DisableEnv] = "1"
	if Enabled("0.1.1", getenv, true) {
		t.Fatal("opt-out: want disabled")
	}
}

func TestMessage(t *testing.T) {
	msg := Message("0.1.1", "0.2.0", "brew upgrade --cask kwoi")
	for _, want := range []string{"0.1.1 → 0.2.0", "brew upgrade --cask kwoi", "/releases/tag/v0.2.0"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
	for _, latest := range []string{"0.1.1", "0.1.0", "", "garbage"} {
		if m := Message("0.1.1", latest, "x"); m != "" {
			t.Errorf("latest %q: want no message, got %q", latest, m)
		}
	}
}

func newTestChecker(t *testing.T, current, baseURL string, now time.Time) *Checker {
	t.Helper()
	return &Checker{Current: current, CacheFile: filepath.Join(t.TempDir(), "kwoi", "update-check.json"),
		BaseURL: baseURL, Client: &http.Client{Timeout: 2 * time.Second}, Now: func() time.Time { return now }}
}

func TestCheckerCachesForInterval(t *testing.T) {
	var hits atomic.Int32
	srv := fakeGitHub(t, "v0.2.0", &hits)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	c := newTestChecker(t, "0.1.1", srv.URL, now)

	c.Start(context.Background())
	if msg := c.Notice(2*time.Second, "brew upgrade --cask kwoi"); !strings.Contains(msg, "0.1.1 → 0.2.0") {
		t.Fatalf("first run: %q", msg)
	}
	// Second run within the interval: answered from the cache, no request.
	c2 := newTestChecker(t, "0.1.1", srv.URL, now.Add(time.Hour))
	c2.CacheFile = c.CacheFile
	c2.Start(context.Background())
	if msg := c2.Notice(0, "x"); !strings.Contains(msg, "0.2.0") || hits.Load() != 1 {
		t.Fatalf("cached run: msg %q, hits %d", msg, hits.Load())
	}
	// After the interval: checks again.
	c3 := newTestChecker(t, "0.1.1", srv.URL, now.Add(Interval+time.Minute))
	c3.CacheFile = c.CacheFile
	c3.Start(context.Background())
	c3.Notice(2*time.Second, "x")
	if hits.Load() != 2 {
		t.Fatalf("hits %d after interval, want 2", hits.Load())
	}
}

func TestCheckerOfflineAndSlow(t *testing.T) {
	now := time.Now()
	// Offline: no message, but the failed check is cached so the next run does not retry.
	c := newTestChecker(t, "0.1.1", "http://127.0.0.1:1", now)
	c.Start(context.Background())
	if msg := c.Notice(2*time.Second, "x"); msg != "" {
		t.Fatalf("offline: %q", msg)
	}
	if st := c.load(); !st.CheckedAt.Equal(now) {
		t.Fatalf("failed check not cached: %+v", st)
	}

	// Slow server: Notice returns after wait instead of blocking the CLI.
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	t.Cleanup(slow.Close)
	c = newTestChecker(t, "0.1.1", slow.URL, now)
	c.Start(context.Background())
	// Registered after the checker's TempDir, so it runs first: unblock the server and wait
	// for the background refresh to write its cache file before the directory is removed.
	t.Cleanup(func() { close(block); <-c.done })
	start := time.Now()
	if msg := c.Notice(100*time.Millisecond, "x"); msg != "" || time.Since(start) > time.Second {
		t.Fatalf("slow: msg %q after %v", msg, time.Since(start))
	}
}

func TestUpgradeHint(t *testing.T) {
	dir := t.TempDir()
	cask := filepath.Join(dir, "Caskroom", "kwoi", "0.1.1", "kwoi")
	if err := os.MkdirAll(filepath.Dir(cask), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cask, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "bin-kwoi")
	if err := os.Symlink(cask, link); err != nil {
		t.Fatal(err)
	}
	if got := UpgradeHint(link); got != "brew update && brew upgrade --cask kwoi" {
		t.Fatalf("brew: %q", got)
	}
	if got := UpgradeHint("/usr/local/bin/kwoi"); !strings.HasSuffix(got, "install.sh | sh") {
		t.Fatalf("install.sh: %q", got)
	}
	if got := UpgradeHint("/home/me/.local/bin/kwoi"); !strings.HasSuffix(got, "install.sh | KWOI_INSTALL_DIR=/home/me/.local/bin sh") {
		t.Fatalf("install.sh in other dir: %q", got)
	}
}
