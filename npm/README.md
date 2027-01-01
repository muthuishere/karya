# @muthuishere/karya

**A coding agent with a configurable harness.** Website: <https://muthuishere.github.io/karya/>

![Karya finds and fixes a failing test. It asks before it runs a command.](https://raw.githubusercontent.com/muthuishere/karya/main/docs/images/demo.gif)

Karya is a coding agent for your terminal. Use the agent CLI you already pay for, an API key, or a free local model. This package installs its single binary.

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

Guide and help: <https://muthuishere.github.io/karya/docs/>. Source: <https://github.com/muthuishere/karya>.
