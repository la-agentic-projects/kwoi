package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain lets the test binary act as `kwoi serve` for TestStop (a real server process).
func TestMain(m *testing.M) {
	if os.Getenv("KWOI_TEST_RUN_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// startServe starts `kwoi serve` on a free port with its own data dir and waits for admin.json.
func startServe(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "serve", "--listen", "127.0.0.1:0", "--log-level", "error", "--data-dir", dir)
	cmd.Env = append(os.Environ(), "KWOI_TEST_RUN_MAIN=1", "KWOI_NO_UPDATE_NOTIFIER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }() // reap, so an exited server is not a zombie
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "admin.json")); err == nil {
			return cmd
		}
	}
	t.Fatal("kwoi serve did not write admin.json")
	return nil
}

func running(cmd *exec.Cmd) bool { return cmd.Process.Signal(syscall.Signal(0)) == nil }

func TestStop(t *testing.T) {
	dir := t.TempDir()
	stop := func(input string, interactive, force bool) (string, error) {
		var out bytes.Buffer
		err := stopServer(dir, strings.NewReader(input), &out, interactive, force, 10*time.Second)
		return out.String(), err
	}

	if out, err := stop("", true, false); err != nil || !strings.Contains(out, "No kwoi serve is running") {
		t.Fatalf("without server: %v %q", err, out)
	}

	srv := startServe(t, dir)
	if _, err := stop("", false, false); err == nil || !running(srv) {
		t.Fatalf("non-interactive without --force must refuse (err %v, running %v)", err, running(srv))
	}
	out, err := stop("n\n", true, false)
	if err != nil || !strings.Contains(out, "Not stopped") || !running(srv) {
		t.Fatalf("answer n: %v %q running=%v", err, out, running(srv))
	}
	if !strings.Contains(out, "PID       "+strconv.Itoa(srv.Process.Pid)) {
		t.Fatalf("prompt does not show the server PID %d: %q", srv.Process.Pid, out)
	}
	if out, err := stop("y\n", true, false); err != nil || !strings.Contains(out, "Stopped.") {
		t.Fatalf("answer y: %v %q", err, out)
	}
	waitGone(t, srv)
	if _, err := os.Stat(filepath.Join(dir, "admin.json")); !os.IsNotExist(err) {
		t.Fatalf("admin.json not removed on shutdown: %v", err)
	}

	srv = startServe(t, dir)
	if out, err := stop("", false, true); err != nil || !strings.Contains(out, "Stopped.") {
		t.Fatalf("--force: %v %q", err, out)
	}
	waitGone(t, srv)

	// A server killed with SIGKILL leaves admin.json behind: reported, nothing signalled.
	srv = startServe(t, dir)
	_ = srv.Process.Kill()
	waitGone(t, srv)
	if out, err := stop("", false, true); err != nil || !strings.Contains(out, "no longer running") {
		t.Fatalf("stale admin.json: %v %q", err, out)
	}
}

func waitGone(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if !running(cmd) {
			return
		}
	}
	t.Fatalf("PID %d still running", cmd.Process.Pid)
}
