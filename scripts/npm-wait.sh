#!/usr/bin/env bash
# npm-wait.sh: wait for .github/workflows/npm-publish.yml to put a version of
# the npm wrapper on npm. release-local.sh ends with this.
#
#   task npm:wait -- 0.1.9          (or: bash scripts/npm-wait.sh 0.1.9)
#
# Exits 0 once npm has the version. Exits 1 when the workflow run fails, or
# after NPM_WAIT_SECS (default 600), and prints the run URL and how to retry.
# Asks npm and GitHub every NPM_WAIT_INTERVAL seconds (default 10).
set -euo pipefail
unset GH_TOKEN
cd "$(dirname "$0")/.."

VERSION="${1:-}"
VERSION="${VERSION#v}"
[ -n "$VERSION" ] || { echo "usage: task npm:wait -- <version>   (e.g. 0.1.9)" >&2; exit 1; }
TAG="v$VERSION"
NPM_PKG="$(node -p 'require("./npm/package.json").name')"
WAIT="${NPM_WAIT_SECS:-600}"
INTERVAL="${NPM_WAIT_INTERVAL:-10}"
RUN_URL=""

fail() {
  {
    echo "$1"
    echo "run: ${RUN_URL:-none found; see https://github.com/muthuishere/karya/actions/workflows/npm-publish.yml}"
    echo "GitHub release $TAG is not affected. Retry the workflow (the sleep lets the new run show up, so the wait does not see this one):"
    echo "  env -u GH_TOKEN gh workflow run npm-publish.yml -f tag=$TAG && sleep 15 && task npm:wait -- $VERSION"
    echo "or publish by hand: task npm:publish -- --otp=<code>"
  } >&2
  exit 1
}

echo "== waiting up to ${WAIT}s for $NPM_PKG@$VERSION on npm"
SECONDS=0
while :; do
  if [ "$(npm view "$NPM_PKG@$VERSION" version 2>/dev/null || true)" = "$VERSION" ]; then
    echo "published https://www.npmjs.com/package/$NPM_PKG/v/$VERSION"
    exit 0
  fi
  # Newest run for this tag. npm decides success; GitHub only ends the wait early.
  RUNS="$(gh run list --workflow npm-publish.yml --limit 20 --json displayTitle,status,conclusion,url \
    -q '.[] | [.displayTitle, .status, .url, .conclusion] | @tsv' 2>/dev/null || true)"
  RUN="$(awk -F '\t' -v t="npm publish $TAG" '$1 == t { print $2 "\t" $3 "\t" $4; exit }' <<<"$RUNS")"
  if [ -n "$RUN" ]; then
    IFS=$'\t' read -r STATUS URL CONCLUSION <<<"$RUN"
    [ "$RUN_URL" = "$URL" ] || echo "run: $URL"
    RUN_URL="$URL"
    if [ "$STATUS" = completed ] && [ "$CONCLUSION" != success ]; then
      fail "the npm publish run ended with: ${CONCLUSION:-unknown}"
    fi
  fi
  [ "$SECONDS" -lt "$WAIT" ] || fail "$NPM_PKG@$VERSION is not on npm after ${WAIT}s"
  sleep "$INTERVAL"
done
