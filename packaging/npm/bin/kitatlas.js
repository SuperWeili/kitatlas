#!/usr/bin/env node
'use strict';

// Ultra-thin zero-dependency launcher for `npx kitatlas`.
// Downloads the exact matching Go binary from GitHub Releases on first run,
// verifies its SHA-256 checksum against checksums.txt, caches it locally,
// and forwards all arguments, stdio, and exit codes directly to the native binary.

const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const os = require('node:os');
const path = require('node:path');
const tls = require('node:tls');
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

let cachedWinProxy;
let cachedMacProxy;
let warnedUnsupportedProxy = false;

function normalizeProxyURL(raw) {
  const s = (raw || '').trim();
  if (!s) return null;
  if (/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//.test(s)) return s;
  return `http://${s}`;
}

function parseWinProxyServer(raw) {
  const s = (raw || '').trim();
  if (!s) return null;
  if (!s.includes('=')) return normalizeProxyURL(s);
  const map = {};
  for (const seg of s.split(';')) {
    const idx = seg.indexOf('=');
    if (idx <= 0) continue;
    const k = seg.slice(0, idx).trim().toLowerCase();
    const v = seg.slice(idx + 1).trim();
    if (v) map[k] = v;
  }
  return normalizeProxyURL(map.https || map.http || '');
}

function hostMatchesBypass(hostname, listRaw, sep) {
  if (!listRaw) return false;
  const host = (hostname || '').toLowerCase();
  for (const item of listRaw.split(sep)) {
    const rule = item.trim().toLowerCase();
    if (!rule) continue;
    if (rule === '*') return true;
    if (rule === '<local>') {
      if (!host.includes('.')) return true;
      continue;
    }
    const cleanRule = rule.replace(/:\d+$/, '');
    if (cleanRule.includes('*')) {
      const escaped = cleanRule.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*');
      if (new RegExp(`^${escaped}$`, 'i').test(host)) return true;
      continue;
    }
    const bare = cleanRule.startsWith('.') ? cleanRule.slice(1) : cleanRule;
    if (host === bare || host.endsWith(`.${bare}`)) return true;
  }
  return false;
}

function readWindowsSystemProxy() {
  if (cachedWinProxy !== undefined) return cachedWinProxy;
  cachedWinProxy = { url: null, override: '' };
  if (process.platform !== 'win32') return cachedWinProxy;
  try {
    const res = spawnSync(
      'reg.exe',
      ['query', 'HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings'],
      { encoding: 'utf8', timeout: 2000, windowsHide: true }
    );
    if (res.status !== 0 || !res.stdout) return cachedWinProxy;
    const out = res.stdout;
    const enableMatch = out.match(/^\s*ProxyEnable\s+REG_DWORD\s+0x([0-9a-fA-F]+)/m);
    if (!enableMatch || parseInt(enableMatch[1], 16) !== 1) return cachedWinProxy;
    const serverMatch = out.match(/^\s*ProxyServer\s+REG_SZ\s+(.+)$/m);
    const overrideMatch = out.match(/^\s*ProxyOverride\s+REG_SZ\s+(.+)$/m);
    cachedWinProxy = {
      url: parseWinProxyServer(serverMatch ? serverMatch[1] : ''),
      override: overrideMatch ? overrideMatch[1].trim() : ''
    };
  } catch {}
  return cachedWinProxy;
}

function readMacSystemProxy() {
  if (cachedMacProxy !== undefined) return cachedMacProxy;
  cachedMacProxy = { url: null, override: '' };
  if (process.platform !== 'darwin') return cachedMacProxy;
  try {
    const res = spawnSync('scutil', ['--proxy'], { encoding: 'utf8', timeout: 2000 });
    if (res.status !== 0 || !res.stdout) return cachedMacProxy;
    const kv = {};
    const exceptions = [];
    let inExc = false;
    for (const rawLine of res.stdout.split(/\r?\n/)) {
      const line = rawLine.trim();
      if (!line) continue;
      if (inExc) {
        if (line === '}') { inExc = false; continue; }
        const idx = line.indexOf(':');
        if (idx > 0) {
          const rule = line.slice(idx + 1).trim();
          if (rule) exceptions.push(rule);
        }
        continue;
      }
      const idx = line.indexOf(':');
      if (idx <= 0) continue;
      const k = line.slice(0, idx).trim();
      const v = line.slice(idx + 1).trim();
      if (k === 'ExceptionsList' && v.includes('<array>')) { inExc = true; continue; }
      kv[k] = v;
    }
    let raw = '';
    if (kv.HTTPSEnable === '1' && kv.HTTPSProxy) {
      raw = kv.HTTPSProxy + (kv.HTTPSPort && kv.HTTPSPort !== '0' ? `:${kv.HTTPSPort}` : '');
    } else if (kv.HTTPEnable === '1' && kv.HTTPProxy) {
      raw = kv.HTTPProxy + (kv.HTTPPort && kv.HTTPPort !== '0' ? `:${kv.HTTPPort}` : '');
    }
    cachedMacProxy = {
      url: normalizeProxyURL(raw),
      override: exceptions.join(',')
    };
  } catch {}
  return cachedMacProxy;
}

function resolveProxyURL(targetURL) {
  let host = '';
  try { host = new URL(targetURL).hostname; } catch { return null; }
  const noProxy = process.env.NO_PROXY || process.env.no_proxy || '';
  if (hostMatchesBypass(host, noProxy, ',')) return null;

  const envProxy = process.env.HTTPS_PROXY || process.env.https_proxy ||
    process.env.HTTP_PROXY || process.env.http_proxy ||
    process.env.ALL_PROXY || process.env.all_proxy || '';
  if (envProxy.trim()) return normalizeProxyURL(envProxy);

  const win = readWindowsSystemProxy();
  if (win.url && !hostMatchesBypass(host, win.override, ';')) {
    return win.url;
  }
  const mac = readMacSystemProxy();
  if (mac.url && !hostMatchesBypass(host, mac.override, ',')) {
    return mac.url;
  }
  return null;
}

function downloadBuffer(url, redirects = 5, timeoutMs = 180000) {
  return new Promise((resolve, reject) => {
    if (redirects < 0) return reject(new Error('Too many HTTP redirects'));
    if (!/^https:\/\//i.test(url)) return reject(new Error(`Refusing non-HTTPS download URL: ${url}`));
    const target = new URL(url);
    const proxyRaw = resolveProxyURL(url);

    let settled = false;
    let activeReq = null;
    let activeTunnelReq = null;
    let activeSocket = null;
    const cleanup = () => {
      if (activeTunnelReq) { try { activeTunnelReq.destroy(); } catch {} activeTunnelReq = null; }
      if (activeReq) { try { activeReq.destroy(); } catch {} activeReq = null; }
      if (activeSocket) { try { activeSocket.destroy(); } catch {} activeSocket = null; }
    };
    const done = (fn, val) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      fn(val);
    };
    const fail = err => {
      cleanup();
      done(reject, err);
    };

    const timer = setTimeout(() => {
      fail(new Error(`Download timed out after ${Math.round(timeoutMs / 1000)}s: ${url}`));
    }, timeoutMs);

    const startHTTPSGet = extraOpts => {
      const reqOpts = Object.assign(
        { headers: { 'User-Agent': `kitatlas-npm/${VERSION}` }, timeout: 20000 },
        extraOpts || {}
      );
      const req = https.get(url, reqOpts, res => {
        if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
          res.resume();
          const nextURL = new URL(res.headers.location, url).toString();
          return done(resolve, downloadBuffer(nextURL, redirects - 1, timeoutMs));
        }
        if (res.statusCode !== 200) {
          res.resume();
          return fail(new Error(`GET ${url} returned HTTP ${res.statusCode}`));
        }
        const chunks = [];
        res.on('data', c => chunks.push(c));
        res.on('end', () => done(resolve, Buffer.concat(chunks)));
        res.on('error', fail);
      });
      activeReq = req;
      req.on('timeout', () => {
        fail(new Error(`Connection timed out: ${url}`));
      });
      req.on('error', fail);
    };

    if (!proxyRaw) {
      startHTTPSGet();
      return;
    }

    let proxy;
    try {
      proxy = new URL(proxyRaw);
    } catch {
      startHTTPSGet();
      return;
    }
    if (proxy.protocol !== 'http:' && proxy.protocol !== 'https:') {
      if (!warnedUnsupportedProxy) {
        warnedUnsupportedProxy = true;
        process.stderr.write(`KitAtlas: unsupported proxy protocol "${proxy.protocol}" (use an http:// HTTPS_PROXY); falling back to direct connection.\n`);
      }
      startHTTPSGet();
      return;
    }

    const targetPort = target.port || '443';
    const authority = `${target.hostname}:${targetPort}`;
    const proxyHeaders = { Host: authority };
    if (proxy.username || proxy.password) {
      const creds = `${decodeURIComponent(proxy.username)}:${decodeURIComponent(proxy.password)}`;
      proxyHeaders['Proxy-Authorization'] = `Basic ${Buffer.from(creds).toString('base64')}`;
    }
    const proxyMod = proxy.protocol === 'https:' ? https : http;
    const proxyPort = proxy.port || (proxy.protocol === 'https:' ? '443' : '80');
    const safeProxyLabel = `${proxy.protocol}//${proxy.host}`;

    const connectReq = proxyMod.request({
      host: proxy.hostname,
      port: proxyPort,
      method: 'CONNECT',
      path: authority,
      headers: proxyHeaders,
      timeout: 20000
    });
    activeTunnelReq = connectReq;

    connectReq.on('connect', (res, socket, head) => {
      activeTunnelReq = null;
      activeSocket = socket;
      if (res.statusCode !== 200) {
        return fail(new Error(`Proxy ${safeProxyLabel} CONNECT failed with HTTP ${res.statusCode}`));
      }
      socket.setTimeout(0);
      if (head && head.length) {
        socket.unshift(head);
      }
      const agent = new https.Agent({ keepAlive: false });
      agent.createConnection = () => {
        const tlsSock = tls.connect({ socket, servername: target.hostname });
        activeSocket = tlsSock;
        return tlsSock;
      };
      startHTTPSGet({ agent });
    });
    connectReq.on('timeout', () => {
      fail(new Error(`Proxy connection timed out (${safeProxyLabel})`));
    });
    connectReq.on('error', err => {
      fail(new Error(`Proxy error (${safeProxyLabel}): ${err.message}`));
    });
    connectReq.end();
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
