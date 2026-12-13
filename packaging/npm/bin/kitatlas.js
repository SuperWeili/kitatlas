#!/usr/bin/env node
'use strict';

// Ultra-thin zero-dependency launcher for `npx kitatlas`.
// Downloads the exact matching Go binary from GitHub Releases on first run,
// verifies its SHA-256 checksum against checksums.txt, caches it locally,
// and forwards all arguments, stdio, and exit codes directly to the native binary.

const crypto = require('node:crypto');
const fs = require('node:fs');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');

const PKG = require('../package.json');
const REPO = process.env.KITATLAS_REPO || 'SuperWeili/kitatlas';
const VERSION = (process.env.KITATLAS_VERSION || PKG.version).replace(/^v/, '');

function resolveTarget() {
  const platMap = { win32: 'windows', darwin: 'darwin', linux: 'linux' };
  const archMap = { x64: 'amd64', arm64: 'arm64' };
  const goos = platMap[process.platform];
  const goarch = archMap[process.arch];
  if (!goos || !goarch) {
    throw new Error(`Unsupported platform: ${process.platform}/${process.arch}`);
  }
  const ext = goos === 'windows' ? 'zip' : 'tar.gz';
  const binName = goos === 'windows' ? 'kitatlas.exe' : 'kitatlas';
  return {
    goos,
    goarch,
    ext,
    binName,
    archive: `kitatlas_${VERSION}_${goos}_${goarch}.${ext}`
  };
}

function cacheDir() {
  const base = process.env.KITATLAS_HOME && process.env.KITATLAS_HOME.trim()
    ? path.resolve(process.env.KITATLAS_HOME.trim())
    : path.join(os.homedir(), '.kitatlas');
  return path.join(base, 'bin', `v${VERSION}`);
}

function downloadBuffer(url, redirects = 5, timeoutMs = 180000) {
  return new Promise((resolve, reject) => {
    if (redirects < 0) return reject(new Error('Too many HTTP redirects'));
    if (!/^https:\/\//i.test(url)) return reject(new Error(`Refusing non-HTTPS download URL: ${url}`));
    let settled = false;
    const done = (fn, val) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      fn(val);
    };
    const req = https.get(url, { headers: { 'User-Agent': `kitatlas-npm/${VERSION}` }, timeout: 20000 }, res => {
      if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
        res.resume();
        return done(resolve, downloadBuffer(res.headers.location, redirects - 1, timeoutMs));
      }
      if (res.statusCode !== 200) {
        res.resume();
        return done(reject, new Error(`GET ${url} returned HTTP ${res.statusCode}`));
      }
      const chunks = [];
      res.on('data', c => chunks.push(c));
      res.on('end', () => done(resolve, Buffer.concat(chunks)));
      res.on('error', err => done(reject, err));
    });
    const timer = setTimeout(() => {
      req.destroy(new Error(`Download timed out after ${Math.round(timeoutMs / 1000)}s: ${url}`));
    }, timeoutMs);
    req.on('timeout', () => {
      req.destroy(new Error(`Connection timed out: ${url}`));
    });
    req.on('error', err => done(reject, err));
  });
}

function extractArchive(archivePath, destDir, isZip) {
  fs.mkdirSync(destDir, { recursive: true });
  if (isZip) {
    const ps = spawnSync('powershell.exe', [
      '-NoProfile', '-NonInteractive', '-Command',
      `Expand-Archive -LiteralPath '${archivePath.replace(/'/g, "''")}' -DestinationPath '${destDir.replace(/'/g, "''")}' -Force`
    ], { stdio: 'inherit' });
    if (ps.status !== 0) throw new Error('Failed to extract Windows zip archive');
    return;
  }
  const tar = spawnSync('tar', ['-xzf', archivePath, '-C', destDir], { stdio: 'inherit' });
  if (tar.status !== 0) throw new Error('Failed to extract tar.gz archive');
}

async function ensureBinary() {
  if (process.env.KITATLAS_BIN && fs.existsSync(process.env.KITATLAS_BIN)) {
    return process.env.KITATLAS_BIN;
  }
  const target = resolveTarget();
  const dir = cacheDir();
  const binPath = path.join(dir, target.binName);
  if (fs.existsSync(binPath)) return binPath;

  const baseUrl = `https://github.com/${REPO}/releases/download/v${VERSION}`;
  process.stderr.write(`KitAtlas: downloading ${target.archive} (v${VERSION})...\n`);

  const [checksumRaw, archiveBuf] = await Promise.all([
    downloadBuffer(`${baseUrl}/checksums.txt`),
    downloadBuffer(`${baseUrl}/${target.archive}`)
  ]);

  const expectedLine = checksumRaw.toString('utf8').split(/\r?\n/).find(line => line.trim().endsWith(` ${target.archive}`) || line.trim().endsWith(`*${target.archive}`));
  if (!expectedLine) {
    throw new Error(`Checksum entry not found for ${target.archive} in checksums.txt`);
  }
  const expectedHash = expectedLine.trim().split(/\s+/)[0].toLowerCase();
  const actualHash = crypto.createHash('sha256').update(archiveBuf).digest('hex').toLowerCase();
  if (actualHash !== expectedHash) {
    throw new Error(`SHA-256 mismatch for ${target.archive}: expected ${expectedHash}, got ${actualHash}`);
  }

  const parentDir = path.dirname(dir);
  fs.mkdirSync(parentDir, { recursive: true });
  const stageDir = path.join(parentDir, `.stage-${VERSION}-${process.pid}-${Date.now()}`);
  const tmpArchive = path.join(stageDir, target.archive);
  try {
    fs.mkdirSync(stageDir, { recursive: true });
    fs.writeFileSync(tmpArchive, archiveBuf);
    extractArchive(tmpArchive, stageDir, target.ext === 'zip');
    try { fs.unlinkSync(tmpArchive); } catch {}

    const stageBin = path.join(stageDir, target.binName);
    if (!fs.existsSync(stageBin)) {
      throw new Error(`Expected binary ${stageBin} after extraction`);
    }
    if (process.platform !== 'win32') {
      fs.chmodSync(stageBin, 0o755);
    }
    try {
      fs.renameSync(stageDir, dir);
    } catch (renameErr) {
      if (!fs.existsSync(binPath)) throw renameErr;
    }
  } finally {
    try { fs.rmSync(stageDir, { recursive: true, force: true }); } catch {}
  }

  if (!fs.existsSync(binPath)) {
    throw new Error(`Expected binary ${binPath} after extraction`);
  }
  return binPath;
}

ensureBinary().then(bin => {
  const res = spawnSync(bin, process.argv.slice(2), { stdio: 'inherit' });
  if (res.error) {
    process.stderr.write(`KitAtlas launch error: ${res.error.message}\n`);
    process.exit(1);
  }
  process.exit(res.status === null ? 1 : res.status);
}).catch(err => {
  process.stderr.write(`KitAtlas setup failed: ${err.message}\n`);
  process.exit(1);
});
