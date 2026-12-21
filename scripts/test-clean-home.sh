#!/bin/sh
# Runs `go test` in a module with HOME set to an empty folder, then fails if a
# test wrote a user file into it: a test that does would write into the
# developer's real home (usage ledger, skills) when run without this script.
#
#   scripts/test-clean-home.sh core ./...
set -eu
mod=$1
shift

# Go's own folders stay the real ones, so nothing is downloaded or built again.
GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH) GOENV=$(go env GOENV)
export GOCACHE GOMODCACHE GOPATH GOENV

home=$(mktemp -d)
trap 'chmod -R u+w "$home" 2>/dev/null || true; rm -rf "$home"' EXIT

rc=0
(cd "$mod" && HOME="$home" USERPROFILE="$home" go test "$@") || rc=$?

# The go command keeps its telemetry under HOME; everything else came from a test.
left=$(find "$home" -type f ! -path "$home/Library/Application Support/go/*" ! -path "$home/.config/go/*" | sed "s#^$home#~#" | head -20)
if [ -n "$left" ]; then
	echo "tests in $mod wrote into HOME (use testhome.Isolate in the package's TestMain, or t.Setenv HOME):" >&2
	echo "$left" >&2
	exit 1
fi
exit "$rc"
