#!/bin/sh
# Installs the Homebrew cask that GoReleaser generated (dist/homebrew/Casks/kwoi.rb) from a
# temporary local tap, with the download URLs pointed at the local archives in dist/, then
# checks the installed binary and removes everything again.
#
#   goreleaser release --snapshot --clean && scripts/test-homebrew-cask.sh [DIST_DIR]
#
# Catches casks that Homebrew refuses to load or install (e.g. invalid install steps).
set -eu

dist=$(cd "${1:-dist}" && pwd)
cask="$dist/homebrew/Casks/kwoi.rb"
tap=kwoi-ci/test
[ -f "$cask" ] || { echo "missing $cask (run goreleaser first)" >&2; exit 1; }
if brew list --cask kwoi >/dev/null 2>&1; then
  echo "a kwoi cask is already installed; uninstall it first" >&2
  exit 1
fi

export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_ENV_HINTS=1
work=$(mktemp -d)
cleanup() {
  brew uninstall --cask "$tap/kwoi" >/dev/null 2>&1 || true
  brew untrust "$tap" >/dev/null 2>&1 || true
  brew untap "$tap" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT INT TERM

mkdir -p "$work/tap/Casks"
sed -E "s#https://github.com/la-agentic-projects/kwoi/releases/download/[^/]+/#file://$dist/#" \
  "$cask" > "$work/tap/Casks/kwoi.rb"
grep -q "file://$dist/" "$work/tap/Casks/kwoi.rb" || { echo "no release URL rewritten in $cask" >&2; exit 1; }
git -C "$work/tap" init -q
git -C "$work/tap" add .
git -C "$work/tap" -c user.name=ci -c user.email=ci@localhost commit -qm cask

brew --version | head -1
brew tap "$tap" "$work/tap"
if brew commands | grep -qx trust; then brew trust "$tap"; fi
brew install --cask "$tap/kwoi"

bin="$(brew --prefix)/bin/kwoi"
want=$(sed -nE 's/^  version "(.*)"$/\1/p' "$cask")
got=$("$bin" --version)
echo "$got"
[ "$got" = "kwoi version $want" ] || { echo "expected kwoi version $want" >&2; exit 1; }
if [ "$(uname -s)" = Darwin ] && xattr "$(readlink -f "$bin")" | grep -q com.apple.quarantine; then
  echo "installed binary still carries com.apple.quarantine" >&2
  exit 1
fi
echo "cask OK"
