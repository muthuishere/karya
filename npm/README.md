# @muthuishere/karya

npm installer wrapper for [Karya](https://github.com/muthuishere/karya), a Go CLI coding agent runtime shipped as a single binary.

## Install

```bash
npm install -g @muthuishere/karya
karya --version
```

During `postinstall`, this package downloads the matching prebuilt binary and `checksums.txt` from [GitHub Releases](https://github.com/muthuishere/karya/releases), verifies its SHA-256 checksum, and installs it alongside the wrapper.

## Supported platforms

- macOS: `arm64`, `x64`
- Linux: `arm64`, `x64`
- Windows: `x64`

Set `KARYA_SKIP_DOWNLOAD=1` to skip downloading the binary during `npm install`.

## Documentation

See the main repository at <https://github.com/muthuishere/karya>.
