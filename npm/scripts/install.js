"use strict";

const { execFileSync } = require("node:child_process");
const crypto = require("node:crypto");
const fs = require("node:fs");
const http = require("node:http");
const https = require("node:https");
const os = require("node:os");
const path = require("node:path");

// Run by bin/karya.js on the first start: node install.js <where the binary goes>.
// Everything it says goes to stderr: stdout belongs to the command being run.
const destBin = process.argv[2];
if (!destBin) {
  console.error("usage: node install.js <destination file>");
  process.exit(2);
}

const pkg = JSON.parse(
  fs.readFileSync(path.join(__dirname, "..", "package.json"), "utf8")
);

const version = pkg.version;
const repo = pkg.karya && pkg.karya.repo;
const targets = pkg.karya && pkg.karya.targets;

if (!version || !repo || !targets) {
  console.error("karya: invalid package.json manifest (missing version or karya.targets)");
  process.exit(1);
}

const key = `${process.platform}-${process.arch}`;
const template = targets[key];
if (!template) {
  console.error(
    `karya: unsupported platform ${key}. Supported targets: ${Object.keys(targets).join(", ")}`
  );
  process.exit(1);
}

const archive = template.replaceAll("{version}", version);
const tag = `v${version}`;
const baseUrl = `https://github.com/${repo}/releases/download/${tag}`;

function download(url, destPath, redirectsLeft = 10) {
  return new Promise((resolve, reject) => {
    if (redirectsLeft < 0) {
      reject(new Error(`too many redirects while downloading ${url}`));
      return;
    }
    const client = url.startsWith("https:") ? https : http;
    const req = client.get(
      url,
      { headers: { "User-Agent": `karya-npm/${version}` } },
      (res) => {
        if (
          res.statusCode >= 300 &&
          res.statusCode < 400 &&
          res.headers.location
        ) {
          res.resume();
          const nextUrl = new URL(res.headers.location, url).toString();
          download(nextUrl, destPath, redirectsLeft - 1).then(resolve, reject);
          return;
        }
        if (res.statusCode !== 200) {
          res.resume();
          reject(new Error(`GET ${url} failed with HTTP ${res.statusCode}`));
          return;
        }
        const out = fs.createWriteStream(destPath);
        res.on("error", reject);
        res.pipe(out);
        out.on("finish", () => out.close(resolve));
        out.on("error", reject);
      }
    );
    req.setTimeout(60000, () => {
      req.destroy(new Error(`timed out downloading ${url}`));
    });
    req.on("error", reject);
  });
}

function sha256File(filePath) {
  const hash = crypto.createHash("sha256");
  hash.update(fs.readFileSync(filePath));
  return hash.digest("hex");
}

function parseChecksum(checksumsText, filename) {
  for (const line of checksumsText.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const parts = trimmed.split(/\s+/);
    if (parts.length >= 2 && parts[1] === filename) {
      return parts[0].toLowerCase();
    }
  }
  return null;
}

async function main() {
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "karya-install-"));
  try {
    const archivePath = path.join(tmpDir, archive);
    const checksumsPath = path.join(tmpDir, "checksums.txt");

    await download(`${baseUrl}/${archive}`, archivePath);
    await download(`${baseUrl}/checksums.txt`, checksumsPath);

    const checksumsText = fs.readFileSync(checksumsPath, "utf8");
    const expected = parseChecksum(checksumsText, archive);
    if (!expected) {
      throw new Error(`checksum for ${archive} not found in checksums.txt`);
    }

    const actual = sha256File(archivePath).toLowerCase();
    if (actual !== expected) {
      throw new Error(
        `SHA-256 mismatch for ${archive}: expected ${expected}, got ${actual}`
      );
    }

    const extractDir = path.join(tmpDir, "extracted");
    fs.mkdirSync(extractDir, { recursive: true });

    const isWin = process.platform === "win32";
    if (isWin) {
      const psCmd = `Expand-Archive -Path '${archivePath.replace(/'/g, "''")}' -DestinationPath '${extractDir.replace(/'/g, "''")}' -Force`;
      execFileSync(
        "powershell",
        ["-NoProfile", "-NonInteractive", "-Command", psCmd],
        { stdio: ["ignore", 2, 2] }
      );
    } else {
      execFileSync("tar", ["-xzf", archivePath, "-C", extractDir], {
        stdio: ["ignore", 2, 2],
      });
    }

    const extractedName = isWin ? "karya.exe" : "karya";
    const srcBin = path.join(extractDir, extractedName);

    if (!fs.existsSync(srcBin)) {
      throw new Error(`${extractedName} not found in ${archive}`);
    }

    // Copy beside the destination, then rename: two first starts at once never
    // see half a file.
    fs.mkdirSync(path.dirname(destBin), { recursive: true });
    const part = `${destBin}.${process.pid}.part`;
    try {
      fs.copyFileSync(srcBin, part);
      if (!isWin) fs.chmodSync(part, 0o755);
      try {
        fs.renameSync(part, destBin);
      } catch (err) {
        if (!fs.existsSync(destBin)) throw err; // Windows: another start put it there and runs it
      }
    } finally {
      fs.rmSync(part, { force: true });
    }
    console.error(
      `karya: installed ${archive} from ${tag} (${key}), sha256 verified`
    );
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}

main().catch((err) => {
  console.error(`karya: download failed: ${err.message}`);
  process.exit(1);
});
