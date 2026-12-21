# @muthuishere/karya

npm installer wrapper for [Karya](https://github.com/muthuishere/karya), a Go CLI coding agent runtime shipped as a single binary.

## Install

```bash
npm install -g @muthuishere/karya
karya --version
```

During `postinstall`, this package downloads the matching prebuilt binary and `checksums.txt` from [GitHub Releases](https://github.com/muthuishere/karya/releases), verifies its SHA-256 checksum, and installs it alongside the wrapper.

If your package manager skips install scripts (npm `--ignore-scripts`, npm's `allowScripts` policy, pnpm, bun), the same download and checksum check run the first time you run `karya`.

## Supported platforms

- macOS: `arm64`, `x64`
- Linux: `arm64`, `x64`
- Windows: `arm64` (after v0.1.8), `x64`

Set `KARYA_SKIP_DOWNLOAD=1` to skip downloading the binary during `npm install`.

## Documentation

See the main repository at <https://github.com/muthuishere/karya>.
