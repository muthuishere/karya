#!/usr/bin/env bash
set -euo pipefail

BIN="${1:-}"
GOOS="${2:-}"

if [ "$GOOS" != "darwin" ] || [ "$(uname)" != "Darwin" ]; then
  exit 0
fi

if [ -z "$BIN" ]; then
  echo "usage: codesign-darwin.sh <binary-path> <goos>" >&2
  exit 1
fi

codesign -s - -f -i io.github.muthuishere.karya "$BIN"
