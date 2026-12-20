#!/bin/sh
# Karya installer for macOS and Linux.
#
#   curl -fsSL https://raw.githubusercontent.com/muthuishere/karya/main/install.sh | sh
#
# Optional environment variables:
#   KARYA_VERSION      Install a specific version (e.g. 0.1.7 or v0.1.7)
#   KARYA_INSTALL_DIR  Destination directory (default: $HOME/.local/bin)
set -eu

REPO="muthuishere/karya"
INSTALL_DIR="${KARYA_INSTALL_DIR:-$HOME/.local/bin}"

fail() {
  echo "karya install: $*" >&2
  exit 1
}

fetch() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$out"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    fail "curl or wget is required"
  fi
}

fetch_stdout() {
  url="$1"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO- "$url"
  else
    fail "curl or wget is required"
  fi
}

sha256_file() {
  file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    fail "sha256sum or shasum is required to verify download"
  fi
}

OS="$(uname -s)"
case "$OS" in
  Darwin) OS="darwin" ;;
  Linux)  OS="linux" ;;
  *)      fail "unsupported OS: $OS (use install.cmd on Windows)" ;;
esac

ARCH="$(uname -m)"
case "$ARCH" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64)  ARCH="amd64" ;;
  *)             fail "unsupported architecture: $ARCH" ;;
esac

if [ -n "${KARYA_VERSION:-}" ]; then
  VER="${KARYA_VERSION#v}"
  TAG="v$VER"
else
  TAG="$(fetch_stdout "https://api.github.com/repos/$REPO/releases/latest" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
    | head -n 1)"
  [ -n "$TAG" ] || fail "could not determine latest release tag from GitHub"
  VER="${TAG#v}"
fi

ARCHIVE="karya_${VER}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/$REPO/releases/download/$TAG"

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT INT TERM

echo "Downloading $ARCHIVE ($TAG)..."
fetch "$BASE_URL/$ARCHIVE" "$TMPDIR/$ARCHIVE"
fetch "$BASE_URL/checksums.txt" "$TMPDIR/checksums.txt"

EXPECTED="$(awk -v f="$ARCHIVE" '$2 == f {print $1; exit}' "$TMPDIR/checksums.txt")"
[ -n "$EXPECTED" ] || fail "checksum for $ARCHIVE not found in checksums.txt"

ACTUAL="$(sha256_file "$TMPDIR/$ARCHIVE")"
if [ "$ACTUAL" != "$EXPECTED" ]; then
  fail "SHA-256 mismatch for $ARCHIVE (expected $EXPECTED, got $ACTUAL)"
fi

tar -xzf "$TMPDIR/$ARCHIVE" -C "$TMPDIR"
[ -f "$TMPDIR/karya" ] || fail "karya binary not found in $ARCHIVE"

mkdir -p "$INSTALL_DIR"
mv "$TMPDIR/karya" "$INSTALL_DIR/karya"
chmod +x "$INSTALL_DIR/karya"

echo "Installed karya to $INSTALL_DIR/karya"
"$INSTALL_DIR/karya" --version

case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;
  *)
    echo ""
    echo "Note: $INSTALL_DIR is not on your PATH. Add it with:"
    echo "  export PATH=\"$INSTALL_DIR:\$PATH\""
    ;;
esac
