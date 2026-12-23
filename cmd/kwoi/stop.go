package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"kwoi.dev/kwoi/internal/adminclient"
)

func stopCmd() *cobra.Command {
	var force bool
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "stop",
		Short: "Stop the kwoi serve process of the data directory",
		Long: "Finds the `kwoi serve` process that belongs to --data-dir ($KWOI_DATA_DIR), shows it and asks\n" +
			"before stopping it (SIGTERM, graceful shutdown). The process is identified by asking the\n" +
			"server itself (admin API with the token in admin.json), never by name or a PID file alone.\n" +
			"--force stops without asking and kills the process if it has not exited after --timeout.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			interactive := term.IsTerminal(int(os.Stdin.Fd()))
			return stopServer(dataDir, cmd.InOrStdin(), cmd.OutOrStdout(), interactive, force, timeout)
		},
	}
	c.Flags().BoolVarP(&force, "force", "f", false, "stop without asking; kill the process if it does not exit within --timeout")
	c.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "how long to wait for the process to exit")
	return c
}

// stopServer stops the server of dir; in is read for the confirmation unless force is set.
func stopServer(dir string, in io.Reader, out io.Writer, interactive, force bool, timeout time.Duration) error {
	cl, err := adminclient.FromDataDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(out, "No kwoi serve is running for data dir %s (no admin.json).\n", dir)
		return nil
	}
	if err != nil {
		return err
	}
	cl.SetTimeout(5 * time.Second)
	st, err := cl.Stats(false)
	if err != nil {
		fmt.Fprintf(out, "No kwoi serve answers at %s (data dir %s): %v\nadmin.json is left over from a server that is no longer running.\n", cl.Server, dir, err)
		return nil
	}
	if st.PID <= 0 {
		return fmt.Errorf("the server at %s does not report its PID (kwoi serve older than this CLI); stop it manually", cl.Server)
	}
	if st.PID == os.Getpid() {
		return fmt.Errorf("refusing to stop the current process")
	}
	fmt.Fprintf(out, "kwoi serve for data dir %s\n  PID       %d\n  Server    %s\n  Uptime    %s\n  Clusters  %d (%d objects, heap %d MiB)\n",
		dir, st.PID, cl.Server, time.Since(st.StartedAt).Round(time.Second), st.Clusters, st.Objects, st.HeapInuse>>20)
	if !force {
		if !interactive {
			return fmt.Errorf("not stopping without confirmation: stdin is not a terminal (use --force)")
		}
		fmt.Fprint(out, "Stop this server? All simulated clusters are lost. [y/N] ")
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Fprintln(out, "Not stopped.")
			return nil
		}
	}
	p, err := os.FindProcess(st.PID)
	if err != nil {
		return err
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop PID %d: %w", st.PID, err)
	}
	fmt.Fprintf(out, "Sent SIGTERM to PID %d, waiting up to %s ...\n", st.PID, timeout)
	if waitExit(p, timeout) {
		fmt.Fprintln(out, "Stopped.")
		return nil
	}
	if !force {
		return fmt.Errorf("PID %d is still running after %s (use --force to kill it)", st.PID, timeout)
	}
	if err := p.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill PID %d: %w", st.PID, err)
	}
	if !waitExit(p, 5*time.Second) {
		return fmt.Errorf("PID %d is still running after SIGKILL", st.PID)
	}
	fmt.Fprintf(out, "PID %d did not exit within %s; killed.\n", st.PID, timeout)
	return nil
}

// waitExit polls until the process is gone (signal 0 fails) or the timeout expires.
func waitExit(p *os.Process, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if p.Signal(syscall.Signal(0)) != nil {
			return true
		}
	}
	return p.Signal(syscall.Signal(0)) != nil
}
