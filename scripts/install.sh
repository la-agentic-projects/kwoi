#!/bin/sh
# Installs the kwoi binary from a GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/la-agentic-projects/kwoi/main/scripts/install.sh | sh
#
# Environment:
#   KWOI_VERSION      release to install, e.g. v0.1.0 (default: latest release)
#   KWOI_INSTALL_DIR  target directory (default: /usr/local/bin if writable, else ~/.local/bin)
#   KWOI_ARCHIVE      install from this local release archive instead of downloading; its
#                     checksum is verified when checksums.txt lies next to it (used by CI)
set -eu

REPO="la-agentic-projects/kwoi"

say() { printf 'kwoi-install: %s\n' "$*" >&2; }
die() { say "error: $*"; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || die "'$1' is required"; }

fetch() { # fetch URL FILE
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 -o "$2" "$1"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$2" "$1"
  else
    die "curl or wget is required"
  fi
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    die "sha256sum or shasum is required"
  fi
}

latest_tag() {
  # The /releases/latest page redirects to /releases/tag/<tag>; no API token or rate limit.
  url="https://github.com/$REPO/releases/latest"
  if command -v curl >/dev/null 2>&1; then
    loc=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$url")
  else
    loc=$(wget -q -S --spider "$url" 2>&1 | awk '/^  Location: /{l=$2} END{print l}')
  fi
  tag=${loc##*/}
  case "$tag" in
    v*) printf '%s\n' "$tag" ;;
    *) die "could not determine the latest release (no release published yet?)" ;;
  esac
}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
  linux|darwin) ;;
  *) die "unsupported OS: $os (releases exist for linux and darwin)" ;;
esac
arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture: $arch (releases exist for amd64 and arm64)" ;;
esac

need tar
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

if [ -n "${KWOI_ARCHIVE:-}" ]; then
  [ -f "$KWOI_ARCHIVE" ] || die "archive not found: $KWOI_ARCHIVE"
  archive_name=$(basename "$KWOI_ARCHIVE")
  cp "$KWOI_ARCHIVE" "$tmp/$archive_name"
  sums="$(dirname "$KWOI_ARCHIVE")/checksums.txt"
  if [ -f "$sums" ]; then cp "$sums" "$tmp/checksums.txt"; fi
  label="$archive_name"
else
  tag=${KWOI_VERSION:-$(latest_tag)}
  case "$tag" in v*) ;; *) tag="v$tag" ;; esac
  archive_name="kwoi_${tag#v}_${os}_${arch}.tar.gz"
  base="https://github.com/$REPO/releases/download/$tag"
  say "downloading kwoi $tag ($os/$arch)"
  fetch "$base/$archive_name" "$tmp/$archive_name" || die "download failed: $base/$archive_name"
  fetch "$base/checksums.txt" "$tmp/checksums.txt" || die "download failed: $base/checksums.txt"
  label="kwoi $tag"
fi

if [ -f "$tmp/checksums.txt" ]; then
  want=$(awk -v f="$archive_name" '$2 == f {print $1}' "$tmp/checksums.txt")
  [ -n "$want" ] || die "$archive_name is not listed in checksums.txt"
  got=$(sha256 "$tmp/$archive_name")
  [ "$want" = "$got" ] || die "checksum mismatch for $archive_name (want $want, got $got)"
  say "checksum verified"
elif [ -z "${KWOI_ARCHIVE:-}" ]; then
  die "checksums.txt missing"
fi

tar -xzf "$tmp/$archive_name" -C "$tmp" kwoi || die "archive does not contain kwoi"

dir=${KWOI_INSTALL_DIR:-}
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir" 2>/dev/null || true
if [ -w "$dir" ]; then
  install -m 0755 "$tmp/kwoi" "$dir/kwoi"
else
  need sudo
  say "$dir is not writable, using sudo"
  sudo mkdir -p "$dir"
  sudo install -m 0755 "$tmp/kwoi" "$dir/kwoi"
fi

say "installed $label to $dir/kwoi"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "note: $dir is not in PATH; add it, e.g. export PATH=\"$dir:\$PATH\"" ;;
esac
