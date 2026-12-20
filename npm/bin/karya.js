#!/usr/bin/env node
"use strict";

const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");

const binName = process.platform === "win32" ? "karya-bin.exe" : "karya-bin";
const binPath = path.join(__dirname, binName);
const postinstall = path.join(__dirname, "..", "scripts", "postinstall.js");

// Package managers that skip lifecycle scripts (npm --ignore-scripts, pnpm 10,
// bun) leave the binary missing; fetch it on first run instead of failing.
if (!fs.existsSync(binPath)) {
  const env = { ...process.env };
  delete env.KARYA_SKIP_DOWNLOAD;
  // stdout stays clean for the command being run; progress goes to stderr.
  spawnSync(process.execPath, [postinstall], { stdio: ["ignore", 2, 2], env });
}

if (!fs.existsSync(binPath)) {
  console.error(
    `karya: binary not found at ${binPath}.\n` +
      `Reinstall @muthuishere/karya or run: node ${postinstall}`
  );
  process.exit(1);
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
