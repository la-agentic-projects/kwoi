package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"kwoi.dev/kwoi/internal/app"
	"kwoi.dev/kwoi/internal/ui"
)

// scenarioSource adapts the scenario manager to the UI.
type scenarioSource struct{ a *app.App }

func (s scenarioSource) Active() []ui.ScenarioInfo {
	var out []ui.ScenarioInfo
	for _, sc := range s.a.Scenarios.List() {
		full, err := s.a.Scenarios.Get(sc.ID)
		if err != nil { // ended in between
			continue
		}
		out = append(out, ui.ScenarioInfo{ID: sc.ID, Type: sc.Spec.Type, Count: sc.Count, Selector: sc.Spec.Selector,
			EndsAt: sc.EndsAt, Targets: full.Targets})
	}
	return out
}

func startUI(a *app.App, listen string, log *slog.Logger) (*ui.Server, error) {
	u := ui.New(ui.Options{Listen: listen, Version: version, APIServer: a.Server.URL(), Clusters: a.Clusters,
		Scenarios: scenarioSource{a}, QueueDepth: a.Engine.QueueLen})
	if err := u.Start(); err != nil {
		return nil, fmt.Errorf("--ui-listen: %w", err)
	}
	if u.Loopback() {
		log.Info("web UI listening", "url", u.URL())
	} else {
		log.Warn("web UI listening on a non-loopback address; it has no authentication and shows all clusters", "url", u.URL())
	}
	return u, nil
}

func uiCmd() *cobra.Command {
	var noOpen bool
	c := &cobra.Command{
		Use:   "ui",
		Short: "Open the read-only web UI of the running server (started with kwoi serve --ui)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := os.ReadFile(filepath.Join(dataDir, "admin.json"))
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("no running server found in %s; start one with: kwoi serve --ui", dataDir)
			} else if err != nil {
				return err
			}
			var f app.AdminFile
			if err := json.Unmarshal(b, &f); err != nil {
				return fmt.Errorf("%s: %w", filepath.Join(dataDir, "admin.json"), err)
			}
			if f.UI == "" {
				return errors.New("the running server has no web UI; restart it with: kwoi serve --ui")
			}
			fmt.Fprintln(cmd.OutOrStdout(), f.UI)
			if noOpen {
				return nil
			}
			return openBrowser(f.UI)
		},
	}
	c.Flags().BoolVar(&noOpen, "no-open", false, "only print the address")
	return c
}

func openBrowser(url string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("open the address in a browser yourself (%w)", err)
	}
	return c.Process.Release()
}
