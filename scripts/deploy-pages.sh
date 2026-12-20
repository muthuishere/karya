#!/usr/bin/env bash
# Build the Astro site in site/ and publish site/dist to the gh-pages branch.
#
# The publish happens in a temporary directory: the working tree, its index and
# its branches are never touched. Served at https://muthuishere.github.io/karya/
#
# Usage: scripts/deploy-pages.sh            (or: task site:deploy)
# Env:   REMOTE (default: origin)  BRANCH (default: gh-pages)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
REMOTE="${REMOTE:-origin}"
BRANCH="${BRANCH:-gh-pages}"
URL="$(git -C "$ROOT" remote get-url "$REMOTE")"
SHA="$(git -C "$ROOT" rev-parse --short HEAD)"

echo "==> building site/"
(cd "$ROOT/site" && npm ci --no-audit --no-fund && npm run build)
test -f "$ROOT/site/dist/index.html" || { echo "no site/dist/index.html: build failed" >&2; exit 1; }
test -f "$ROOT/site/dist/.nojekyll" || { echo "site/dist/.nojekyll missing: _astro/ would not be served" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

echo "==> preparing $BRANCH in $TMP"
if git ls-remote --exit-code --heads "$URL" "$BRANCH" >/dev/null 2>&1; then
  git clone --quiet --depth 1 --branch "$BRANCH" "$URL" "$TMP/pages"
else
  git init --quiet "$TMP/pages"
  git -C "$TMP/pages" checkout --quiet --orphan "$BRANCH"
  git -C "$TMP/pages" remote add origin "$URL"
fi

# Replace the branch contents with the fresh build (keep .git only).
find "$TMP/pages" -mindepth 1 -maxdepth 1 ! -name .git -exec rm -rf {} +
cp -R "$ROOT/site/dist/." "$TMP/pages/"

cd "$TMP/pages"
git add --all .
if git diff --cached --quiet; then
  echo "==> nothing changed; $BRANCH is up to date"
  exit 0
fi
git -c user.name="Muthukumaran Navaneethakrishnan" -c user.email="muthuishere@gmail.com" \
  commit --quiet -m "Deploy site from $SHA"
git push --quiet origin "HEAD:$BRANCH"
echo "==> published to $BRANCH: https://muthuishere.github.io/karya/"
