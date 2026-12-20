# 008 — CI, Release, And Homebrew Publishing

## Scope

Define CI/CD, release automation, artifacts, checksums, changelog, and Homebrew publishing for Karya.

## CI

Add `.github/workflows/ci.yml` for pushes and pull requests.

Required jobs:

- `fmt`: `task fmt`
- `test`: `task test`
- `vet`: `task vet`
- `build`: `task build`
- `docs`: `task docs:check`
- `check`: `task check`

Rules:

- no real LLM API calls
- no `.env` loading
- no network-dependent tests by default
- use fake providers, fake MCP servers, `t.TempDir`, and `t.Setenv`

## Release Trigger

Releases are tag-driven:

```text
vMAJOR.MINOR.PATCH
v0.2.0-rc.1
```

## Release Tooling

Use GoReleaser unless there is a strong reason not to.

Files:

- `.goreleaser.yaml`
- `.github/workflows/release.yml`
- `CHANGELOG.md`

## Artifacts

Build `karya` for:

- `darwin/arm64`
- `darwin/amd64`
- `linux/amd64`
- `linux/arm64`
- optional later: `windows/amd64`

Each archive includes:

- `karya` binary
- `README.md` if present
- `LICENSE` if present

Generate `checksums.txt`.

## Version Metadata

`karya version` prints:

- version tag
- commit SHA
- build date
- Go version
- OS/arch

Local builds report `dev` when metadata is absent.

## Homebrew

Publish formula:

```text
muthuishere/homebrew-tap/karya
```

Install command:

```bash
brew install muthuishere/tap/karya
```

Use a scoped token:

- `HOMEBREW_TAP_GITHUB_TOKEN`

No LLM provider secrets are needed for CI or release.

## Taskfile Targets

Required:

- `task ci`
- `task snapshot`
- `task release:check`
- `task release:dry-run`
- `task changelog:check`

Optional:

- `task install:local`
- `task brew:test`

## Acceptance Criteria

- `task check` passes locally and in GitHub Actions without secrets
- PRs cannot merge unless CI passes
- tag `vX.Y.Z` publishes GitHub Release
- release includes archives and checksums
- Homebrew tap formula updates automatically
- `brew install muthuishere/tap/karya` installs the released binary
- release notes are attached
- failure modes are clear and actionable
