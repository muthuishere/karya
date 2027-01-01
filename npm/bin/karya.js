#!/usr/bin/env node
"use strict";

const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const { version } = require("../package.json");

const win = process.platform === "win32";
const binName = win ? "karya-bin.exe" : "karya-bin";

// The binary lives in the package, or in the user's cache folder when the
// package was installed by someone else (sudo npm install -g).
function cacheDir() {
  if (win) return process.env.LOCALAPPDATA || path.join(os.homedir(), "AppData", "Local");
  if (process.env.XDG_CACHE_HOME) return process.env.XDG_CACHE_HOME;
  return path.join(os.homedir(), process.platform === "darwin" ? "Library/Caches" : ".cache");
}
const inPackage = path.join(__dirname, binName);
const inCache = path.join(cacheDir(), "karya", "npm", version, binName);

function writable(dir) {
  try {
    fs.accessSync(dir, fs.constants.W_OK);
    return true;
  } catch {
    return false;
  }
}

// There is no install script: npm 12, pnpm and bun do not run one. The first
// start downloads the release and checks its SHA-256.
let binPath = [inPackage, inCache].find((p) => fs.existsSync(p));
if (!binPath) {
  binPath = writable(__dirname) ? inPackage : inCache;
  const installer = path.join(__dirname, "..", "scripts", "install.js");
  // stdout stays clean for the command being run; progress goes to stderr.
  const got = spawnSync(process.execPath, [installer, binPath], { stdio: ["ignore", 2, 2] });
  if (got.status !== 0 || !fs.existsSync(binPath)) {
    console.error("karya: could not get the binary; run karya again to retry, or see https://github.com/muthuishere/karya#install");
    process.exit(1);
  }
}

const result = spawnSync(binPath, process.argv.slice(2), {
  stdio: "inherit",
});

if (result.error) {
  console.error(`karya: failed to launch ${binPath}: ${result.error.message}`);
  process.exit(1);
}

if (result.signal) {
  process.kill(process.pid, result.signal);
}

process.exit(result.status ?? 0);
