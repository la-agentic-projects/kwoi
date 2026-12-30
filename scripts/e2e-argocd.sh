#!/usr/bin/env bash
# Old name of scripts/e2e.sh (the e2e environment for Argo CD, Flux and Sveltos), kept so existing
# commands keep working.
exec "$(dirname "$0")/e2e.sh" "$@"
