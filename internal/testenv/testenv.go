// Package testenv applies test environment settings shared by the integration and
// compatibility suites.
package testenv

import (
	"fmt"
	"os"
	"strings"

	"kwoi.dev/kwoi/internal/app"
)

// Storage selects the storage profile from the environment: KWOI_STORAGE=etcd runs the suite
// on the etcd storage profile (binary built with -tags etcd) against KWOI_ETCD_ENDPOINTS
// (default http://127.0.0.1:2379), under a key prefix of its own that is reset at start.
// It returns a description for test logs.
func Storage(cfg *app.Config, suite string) string {
	switch os.Getenv("KWOI_STORAGE") {
	case "", "memory":
		return "memory"
	case "etcd":
		ep := os.Getenv("KWOI_ETCD_ENDPOINTS")
		if ep == "" {
			ep = "http://127.0.0.1:2379"
		}
		cfg.Etcd.Endpoints = strings.Split(ep, ",")
		cfg.Etcd.Prefix = "/kwoi-test-" + suite
		cfg.Etcd.Reset = true
		return fmt.Sprintf("etcd %s prefix %s", ep, cfg.Etcd.Prefix)
	default:
		fmt.Fprintln(os.Stderr, "KWOI_STORAGE must be memory or etcd")
		os.Exit(2)
		return ""
	}
}
