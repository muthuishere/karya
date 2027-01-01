#!/usr/bin/env bash
# release-local.sh: the whole release, from this Mac. GitHub Actions only
# publishes the npm wrapper, after the GitHub release is out.
#
#   task release -- 0.1.0          (or: bash scripts/release-local.sh 0.1.0)
#
# 1. Preflight: goreleaser and gh present, gh/git identity, main checked out,
#    tracked files clean, tag free, npm version free, and a section for the
#    version in CHANGELOG.md. No npm login is needed.
# 2. vet + tests for core and term (SKIP_TESTS=1 skips the tests, not vet).
# 3. Set npm/package.json to <version> and commit it, so the tag carries it.
# 4. Tag v<version> on HEAD, push main and the tag.
# 5. goreleaser builds 5 targets in a clean worktree of the tag.
# 6. gh release create with the archives and checksums; the notes are the
#    version's section of CHANGELOG.md.
# 7. The release starts .github/workflows/npm-publish.yml, which publishes the
#    @muthuishere/karya wrapper in npm/; npm-wait.sh waits for it to appear.
#    SKIP_NPM=1 skips the npm check and the wait, not the workflow.
#
# Users install via install.sh (macOS/Linux), install.cmd (Windows), or
# npm install -g @muthuishere/karya.
set -euo pipefail
unset GH_TOKEN
cd "$(dirname "$0")/.."
export GOWORK=off

VERSION="${1:-}"
VERSION="${VERSION#v}"
[ -n "$VERSION" ] || { echo "usage: task release -- <version>   (e.g. 0.1.0)" >&2; exit 1; }
TAG="v$VERSION"

command -v goreleaser >/dev/null || { echo "goreleaser not on PATH (brew install goreleaser)" >&2; exit 1; }
command -v node >/dev/null || { echo "node not on PATH (needed to version npm/package.json)" >&2; exit 1; }
gh auth status >/dev/null 2>&1 || { echo "gh is not signed in: gh auth login" >&2; exit 1; }
GH_LOGIN="$(gh api user -q .login 2>/dev/null || true)"
[ "$GH_LOGIN" = "muthuishere" ] || { echo "gh must be signed in as muthuishere (got '${GH_LOGIN:-none}')" >&2; exit 1; }
GIT_EMAIL="$(git config user.email 2>/dev/null || true)"
[ "$GIT_EMAIL" = "muthuishere@gmail.com" ] || { echo "git user.email must be muthuishere@gmail.com (got '${GIT_EMAIL:-none}')" >&2; exit 1; }
NPM_PKG="$(node -p 'require("./npm/package.json").name')"
if [ "${SKIP_NPM:-}" != 1 ]; then
  [ -z "$(npm view "$NPM_PKG@$VERSION" version 2>/dev/null || true)" ] || { echo "$NPM_PKG@$VERSION is already on npm" >&2; exit 1; }
fi
[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || { echo "release from main" >&2; exit 1; }
NOTES="$(mktemp)"
awk -v v="$VERSION" '/^## /{on = ($2 == v); next} on' CHANGELOG.md >"$NOTES"
grep -q '[^[:space:]]' "$NOTES" || { echo "CHANGELOG.md has no section '## $VERSION - <date>'" >&2; exit 1; }
PREV="$(git describe --tags --abbrev=0 2>/dev/null || true)"
[ -z "$PREV" ] || printf '\n**Full Changelog**: https://github.com/muthuishere/karya/compare/%s...%s\n' "$PREV" "$TAG" >>"$NOTES"
git diff --quiet && git diff --staged --quiet || { echo "tracked files have changes; commit first" >&2; exit 1; }
git fetch -q --tags origin
git rev-parse -q --verify "refs/tags/$TAG" >/dev/null && { echo "tag $TAG already exists" >&2; exit 1; }

echo "== vet and tests"
(cd core && go vet ./... && GOOS=windows go vet ./... && GOOS=linux go vet ./...)
(cd term && go vet ./...)
if [ "${SKIP_TESTS:-}" != 1 ]; then
  (cd core && go test ./... -count=1)
  (cd term && go test ./... -count=1)
fi

echo "== npm/package.json version $VERSION"
node -e 'const fs = require("fs"), f = "npm/package.json", p = JSON.parse(fs.readFileSync(f, "utf8")); p.version = process.argv[1]; fs.writeFileSync(f, JSON.stringify(p, null, 2) + "\n")' "$VERSION"
if ! git diff --quiet -- npm/package.json; then
  git add npm/package.json
  git commit -q -m "release: $TAG"
fi

echo "== tag $TAG and push"
git tag -a "$TAG" -m "karya $TAG"
git push origin main
git push origin "$TAG"

echo "== build"
WT="$(mktemp -d)/karya-$TAG"
git worktree add -q --detach "$WT" "$TAG"
trap 'git worktree remove --force "$WT" >/dev/null 2>&1 || true' EXIT
(cd "$WT" && goreleaser release --clean --skip=publish)
"$WT/dist/karya_$(go env GOOS)_$(go env GOARCH)"*/karya --version

echo "== GitHub release"
gh release create "$TAG" "$WT"/dist/*.tar.gz "$WT"/dist/*.zip "$WT"/dist/checksums.txt \
  --title "karya $TAG" --notes-file "$NOTES"

echo "released $TAG: $(gh release view "$TAG" --json url -q .url)"

if [ "${SKIP_NPM:-}" = 1 ]; then
  echo "== not waiting for npm (SKIP_NPM=1); the workflow still publishes. Check with: task npm:wait -- $VERSION"
else
  bash scripts/npm-wait.sh "$VERSION"
fi
