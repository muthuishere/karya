#!/usr/bin/env bash
# release-local.sh: the whole release, from this Mac, no GitHub Actions.
#
#   task release -- 0.1.0          (or: bash scripts/release-local.sh 0.1.0)
#
# 1. Preflight: goreleaser and gh present, gh/git identity, npm signed in as
#    muthuishere, main checked out, tracked files clean, tag free, npm version
#    free. SKIP_NPM=1 skips the npm checks and the publish.
# 2. vet + tests for core and term (SKIP_TESTS=1 skips the tests, not vet).
# 3. Set npm/package.json to <version> and commit it, so the tag carries it.
# 4. Tag v<version> on HEAD, push main and the tag.
# 5. goreleaser builds 5 targets in a clean worktree of the tag.
# 6. gh release create with the archives and checksums.
# 7. npm publish of the @muthuishere/karya wrapper in npm/. The wrapper
#    downloads the binary from this GitHub release, so it goes out last.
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
  NPM_USER="$(npm whoami 2>/dev/null || true)"
  [ -n "$NPM_USER" ] || { echo "npm is not signed in: run npm login (or SKIP_NPM=1 to release without npm)" >&2; exit 1; }
  [ "$NPM_USER" = "muthuishere" ] || { echo "npm must be signed in as muthuishere (got '$NPM_USER')" >&2; exit 1; }
  [ -z "$(npm view "$NPM_PKG@$VERSION" version 2>/dev/null || true)" ] || { echo "$NPM_PKG@$VERSION is already on npm" >&2; exit 1; }
fi
[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || { echo "release from main" >&2; exit 1; }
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
  --title "karya $TAG" --generate-notes

echo "released $TAG: $(gh release view "$TAG" --json url -q .url)"

if [ "${SKIP_NPM:-}" = 1 ]; then
  echo "== npm publish skipped (SKIP_NPM=1); publish later with: task npm:publish"
else
  echo "== npm publish $NPM_PKG@$VERSION"
  (cd npm && npm publish --access public) || {
    echo "npm publish failed. GitHub release $TAG is already out; retry with: task npm:publish" >&2
    exit 1
  }
  echo "published https://www.npmjs.com/package/$NPM_PKG/v/$VERSION"
fi
