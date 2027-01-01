# @muthuishere/karya

npm installer wrapper for [Karya](https://github.com/muthuishere/karya), a Go CLI coding agent runtime shipped as a single binary.

## Install

```bash
npm install -g @muthuishere/karya
karya --version
```

The first time you run `karya`, this package downloads the matching prebuilt binary and `checksums.txt` from [GitHub Releases](https://github.com/muthuishere/karya/releases), verifies its SHA-256 checksum, and installs it alongside the wrapper.

There is no install script, so npm, pnpm and bun need no extra flag. If the package folder is not writable (`sudo npm install -g`), the binary goes to your user cache folder.

## Supported platforms

- macOS: `arm64`, `x64`
- Linux: `arm64`, `x64`
- Windows: `arm64`, `x64`

## Documentation

See the main repository at <https://github.com/muthuishere/karya>.
