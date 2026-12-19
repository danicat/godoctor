#!/usr/bin/env node

import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const PLUGIN_NAME = 'godoctor';
const CHECKSUMS_TIMEOUT_MS = 30_000;
const BINARY_TIMEOUT_MS = 120_000;
const IGNORED_PRUNE_CODES = new Set(['ENOENT', 'EBUSY', 'EPERM']);
const RENAME_RACE_CODES = new Set(['EEXIST', 'EPERM', 'EBUSY']);

function parseDataDirArg(argv = []) {
  let value = '';
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--') break;
    if (arg === '--data-dir') {
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith('-')) {
        value = next;
        i += 1;
      }
      continue;
    }
    if (arg.startsWith('--data-dir=')) {
      value = arg.slice('--data-dir='.length);
    }
  }
  return value;
}

export function isUnexpandedPlaceholder(val) {
  if (typeof val !== 'string') return true;
  const trimmed = val.trim();
  if (!trimmed) return true;
  return trimmed.includes('${') || trimmed.includes('}');
}

export function sanitizeChildArgs(argv = []) {
  const out = [];
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--') {
      out.push(...argv.slice(i));
      break;
    }
    if (arg === '--data-dir') {
      const next = argv[i + 1];
      if (next !== undefined && !next.startsWith('-')) {
        if (isUnexpandedPlaceholder(next)) {
          i += 1;
          continue;
        }
        out.push(arg, next);
        i += 1;
        continue;
      }
      out.push(arg);
      continue;
    }
    if (arg.startsWith('--data-dir=')) {
      const val = arg.slice('--data-dir='.length);
      if (isUnexpandedPlaceholder(val)) {
        continue;
      }
    }
    out.push(arg);
  }
  return out;
}

export function sanitizeChildEnv(env = process.env) {
  const out = { ...env };
  for (const key of ['PLUGIN_DATA', 'GODOCTOR_DATA_DIR']) {
    if (Object.prototype.hasOwnProperty.call(out, key) && isUnexpandedPlaceholder(out[key])) {
      delete out[key];
    }
  }
  return out;
}

export function resolvePlatform(platform = process.platform, arch = process.arch) {
  let goOs;
  if (platform === 'darwin') {
    goOs = 'darwin';
  } else if (platform === 'linux') {
    goOs = 'linux';
  } else if (platform === 'win32') {
    goOs = 'windows';
  } else {
    throw new Error(
      `Unsupported operating system "${platform}". Supported: darwin, linux, windows. Build locally with "make build".`,
    );
  }

  let goArch;
  if (arch === 'arm64') {
    goArch = 'arm64';
  } else if (arch === 'x64') {
    goArch = 'amd64';
  } else {
    throw new Error(
      `Unsupported CPU architecture "${arch}" on ${platform}. Supported: arm64, x64. Build locally with "make build".`,
    );
  }

  const ext = goOs === 'windows' ? '.exe' : '';
  return { goOs, goArch, ext };
}

export function resolveCacheDir({
  argv = [],
  env = process.env,
  platform = process.platform,
  homeDir = os.homedir(),
} = {}) {
  const fromArg = parseDataDirArg(argv);
  const candidates = [fromArg, env?.PLUGIN_DATA, env?.GODOCTOR_DATA_DIR];
  for (const candidate of candidates) {
    if (!isUnexpandedPlaceholder(candidate)) {
      return path.join(candidate.trim(), 'bin');
    }
  }

  if (platform === 'darwin') {
    return path.join(homeDir, 'Library', 'Caches', PLUGIN_NAME, 'bin');
  }
  if (platform === 'win32') {
    const localAppData = !isUnexpandedPlaceholder(env?.LOCALAPPDATA)
      ? env.LOCALAPPDATA.trim()
      : path.join(homeDir, 'AppData', 'Local');
    return path.join(localAppData, PLUGIN_NAME, 'Cache', 'bin');
  }
  const xdgCache = !isUnexpandedPlaceholder(env?.XDG_CACHE_HOME)
    ? env.XDG_CACHE_HOME.trim()
    : path.join(homeDir, '.cache');
  return path.join(xdgCache, PLUGIN_NAME, 'bin');
}

export function parseChecksums(text) {
  const map = new Map();
  if (typeof text !== 'string') return map;

  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    const match = /^([0-9a-fA-F]{64})\s+\*?(.+)$/.exec(line);
    if (!match) continue;
    const hash = match[1].toLowerCase();
    let filename = match[2].trim();
    if (filename.startsWith('./')) {
      filename = filename.slice(2);
    }
    if (filename) {
      map.set(filename, hash);
    }
  }
  return map;
}

export function pruneOldBinaries(
  cacheDir,
  keepFilename,
  { readdirSync = fs.readdirSync, unlinkSync = fs.unlinkSync } = {},
) {
  let entries;
  try {
    entries = readdirSync(cacheDir);
  } catch (err) {
    if (err && err.code === 'ENOENT') {
      return [];
    }
    throw err;
  }

  const pruned = [];
  for (const name of entries) {
    if (name === keepFilename) continue;
    if (!name.startsWith(`${PLUGIN_NAME}-v`)) continue;
    try {
      unlinkSync(path.join(cacheDir, name));
      pruned.push(name);
    } catch (err) {
      if (err && IGNORED_PRUNE_CODES.has(err.code)) {
        continue;
      }
      throw err;
    }
  }
  return pruned;
}

export function buildAugmentedEnv(
  baseEnv = process.env,
  { platform = process.platform, homeDir = os.homedir() } = {},
) {
  const out = sanitizeChildEnv(baseEnv);
  if (platform === 'win32') {
    return out;
  }

  const preferred = [
    path.join(homeDir, 'go', 'bin'),
    path.join(homeDir, 'homebrew', 'bin'),
    '/opt/homebrew/bin',
    '/usr/local/go/bin',
    '/usr/local/bin',
  ];
  const existing = typeof out.PATH === 'string' ? out.PATH.split(':') : [];
  const seen = new Set();
  const merged = [];

  for (const dir of [...preferred, ...existing]) {
    if (!dir || seen.has(dir)) continue;
    seen.add(dir);
    merged.push(dir);
  }

  out.PATH = merged.join(':');
  return out;
}

function sha256Buffer(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function sha256File(filePath) {
  return sha256Buffer(fs.readFileSync(filePath));
}

function isExecutableFile(filePath, platform = process.platform) {
  try {
    const stat = fs.statSync(filePath);
    if (!stat.isFile()) return false;
    if (platform === 'win32') {
      fs.accessSync(filePath, fs.constants.F_OK);
    } else {
      fs.accessSync(filePath, fs.constants.X_OK);
    }
    return true;
  } catch {
    return false;
  }
}

function readPluginManifest(pluginRoot) {
  const manifestPath = path.join(pluginRoot, 'plugin.json');
  let raw;
  try {
    raw = fs.readFileSync(manifestPath, 'utf8');
  } catch (err) {
    throw new Error(
      `Failed to read ${manifestPath}: ${err.message}. Ensure the GoDoctor plugin is intact or build locally with "make build".`,
    );
  }

  let manifest;
  try {
    manifest = JSON.parse(raw);
  } catch (err) {
    throw new Error(`Invalid JSON in ${manifestPath}: ${err.message}.`);
  }

  const version = typeof manifest.version === 'string' ? manifest.version.trim().replace(/^v/, '') : '';
  if (!version) {
    throw new Error(`Missing "version" in ${manifestPath}.`);
  }

  const repoRaw =
    typeof manifest.repository === 'string'
      ? manifest.repository
      : typeof manifest.repository?.url === 'string'
        ? manifest.repository.url
        : '';

  return { version, repository: repoRaw.trim() };
}

function parseGitHubRepo(repository) {
  const match = /^https?:\/\/github\.com\/([^/]+)\/([^/]+?)(?:\.git)?\/?$/i.exec(repository);
  if (!match) {
    throw new Error(
      `Invalid GitHub repository URL "${repository}" in plugin.json. Expected https://github.com/<owner>/<repo>.`,
    );
  }
  return { owner: match[1], repo: match[2] };
}

function safeUnlink(filePath) {
  try {
    fs.unlinkSync(filePath);
  } catch (err) {
    if (!err || err.code !== 'ENOENT') {
      // Best-effort temp cleanup.
    }
  }
}

async function fetchWithContext(fetchImpl, url, timeoutMs, label) {
  let response;
  try {
    response = await fetchImpl(url, {
      redirect: 'follow',
      signal: AbortSignal.timeout(timeoutMs),
    });
  } catch (err) {
    throw new Error(
      `Failed to download ${label} from ${url}: ${err?.message || String(err)}. Check your network connection or build locally with "make build".`,
    );
  }

  if (!response.ok) {
    throw new Error(
      `Failed to download ${label} from ${url}: HTTP ${response.status} ${response.statusText || ''}. Build locally with "make build".`.replace(
        /\s+\./g,
        '.',
      ),
    );
  }

  return response;
}

export async function ensureBinary({
  pluginRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..'),
  argv = [],
  env = process.env,
  platform = process.platform,
  arch = process.arch,
  homeDir = os.homedir(),
  releaseBaseUrl,
  fetchImpl = globalThis.fetch,
  renameImpl = fs.renameSync,
  stderr = process.stderr,
} = {}) {
  const { goOs, goArch, ext } = resolvePlatform(platform, arch);

  // Step 1: Local dev override (read-only check; never write to or delete from PLUGIN_ROOT/bin).
  const localDevBinary = path.join(pluginRoot, 'bin', `${PLUGIN_NAME}${ext}`);
  if (isExecutableFile(localDevBinary, platform)) {
    return localDevBinary;
  }

  // Step 2: Resolve writable cache directory (never PLUGIN_ROOT or os.tmpdir()).
  const cacheDir = resolveCacheDir({ argv, env, platform, homeDir });

  // Step 3: Version-matched cache lookup in cacheDir.
  const { version, repository } = readPluginManifest(pluginRoot);
  const assetName = `${PLUGIN_NAME}-${goOs}-${goArch}${ext}`;
  const cachedFilename = `${PLUGIN_NAME}-v${version}-${goOs}-${goArch}${ext}`;
  const targetPath = path.join(cacheDir, cachedFilename);

  if (isExecutableFile(targetPath, platform)) {
    pruneOldBinaries(cacheDir, cachedFilename);
    return targetPath;
  }

  // Step 4: Atomic, race-safe download & strict SHA-256 verification.
  fs.mkdirSync(cacheDir, { recursive: true });

  let baseUrl = releaseBaseUrl || env?.GODOCTOR_RELEASE_BASE_URL || '';
  if (baseUrl) {
    baseUrl = baseUrl.replace(/\/+$/, '');
  } else {
    const { owner, repo } = parseGitHubRepo(repository);
    baseUrl = `https://github.com/${owner}/${repo}/releases/download/v${version}`;
  }

  const checksumsUrl = `${baseUrl}/checksums.txt`;
  const binaryUrl = `${baseUrl}/${assetName}`;

  stderr.write(`[${PLUGIN_NAME}] Downloading GoDoctor v${version} (${goOs}/${goArch})...\n`);

  const checksumsRes = await fetchWithContext(
    fetchImpl,
    checksumsUrl,
    CHECKSUMS_TIMEOUT_MS,
    'checksums.txt',
  );
  const checksumsText = await checksumsRes.text();
  const checksums = parseChecksums(checksumsText);
  const expectedHash = checksums.get(assetName);
  if (!expectedHash) {
    throw new Error(
      `Release asset "${assetName}" not listed in ${checksumsUrl}. Platform ${goOs}/${goArch} may be unsupported for v${version}; build locally with "make build".`,
    );
  }

  const binaryRes = await fetchWithContext(fetchImpl, binaryUrl, BINARY_TIMEOUT_MS, assetName);
  const binaryBytes = Buffer.from(await binaryRes.arrayBuffer());
  const actualHash = sha256Buffer(binaryBytes);

  if (actualHash !== expectedHash) {
    throw new Error(
      `SHA-256 checksum mismatch for ${assetName} (${binaryUrl}): expected ${expectedHash}, got ${actualHash}. Refusing to install unverified binary. Build locally with "make build".`,
    );
  }

  const tmpFilename = `.${cachedFilename}.tmp-${process.pid}-${crypto.randomBytes(6).toString('hex')}`;
  const tmpPath = path.join(cacheDir, tmpFilename);

  try {
    fs.writeFileSync(tmpPath, binaryBytes, { mode: 0o755 });
    if (platform !== 'win32') {
      fs.chmodSync(tmpPath, 0o755);
    }

    try {
      renameImpl(tmpPath, targetPath);
    } catch (renameErr) {
      if (renameErr && RENAME_RACE_CODES.has(renameErr.code)) {
        let verifiedExisting = false;
        try {
          if (fs.existsSync(targetPath) && sha256File(targetPath) === expectedHash) {
            verifiedExisting = true;
          }
        } catch {
          verifiedExisting = false;
        }
        safeUnlink(tmpPath);
        if (verifiedExisting) {
          pruneOldBinaries(cacheDir, cachedFilename);
          return targetPath;
        }
      }
      safeUnlink(tmpPath);
      throw new Error(
        `Failed to install ${cachedFilename} into ${cacheDir}: ${renameErr?.message || String(renameErr)}. Build locally with "make build".`,
      );
    }
  } catch (err) {
    safeUnlink(tmpPath);
    throw err;
  }

  // Step 5: Safe pruning of older cached versions in cacheDir.
  pruneOldBinaries(cacheDir, cachedFilename);
  return targetPath;
}

export async function main(
  argv = process.argv.slice(2),
  {
    pluginRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..'),
    env = process.env,
    platform = process.platform,
    arch = process.arch,
    homeDir = os.homedir(),
    stderr = process.stderr,
  } = {},
) {
  const binaryPath = await ensureBinary({
    pluginRoot,
    argv,
    env,
    platform,
    arch,
    homeDir,
    stderr,
  });

  const childArgs = sanitizeChildArgs(argv);
  const childEnv = buildAugmentedEnv(env, { platform, homeDir });

  return await new Promise((resolve, reject) => {
    const child = spawn(binaryPath, childArgs, {
      stdio: 'inherit',
      env: childEnv,
    });

    const forwardSignal = (signal) => {
      try {
        child.kill(signal);
      } catch {
        // Child may already have exited.
      }
    };

    const signals = platform === 'win32' ? ['SIGINT', 'SIGTERM'] : ['SIGINT', 'SIGTERM', 'SIGHUP'];
    const listeners = signals.map((sig) => {
      const fn = () => forwardSignal(sig);
      process.on(sig, fn);
      return [sig, fn];
    });

    const cleanup = () => {
      for (const [sig, fn] of listeners) {
        process.off(sig, fn);
      }
    };

    child.once('error', (err) => {
      cleanup();
      reject(new Error(`Failed to launch ${binaryPath}: ${err.message}`));
    });

    child.once('exit', (code, signal) => {
      cleanup();
      if (code !== null) {
        resolve(code);
      } else if (signal) {
        const sigNum = os.constants.signals[signal] || 0;
        resolve(sigNum ? 128 + sigNum : 1);
      } else {
        resolve(1);
      }
    });
  });
}

function isDirectExecution() {
  if (!process.argv[1]) return false;
  try {
    return fs.realpathSync(fileURLToPath(import.meta.url)) === fs.realpathSync(process.argv[1]);
  } catch {
    return false;
  }
}

if (isDirectExecution()) {
  main().then(
    (code) => {
      if (typeof code === 'number' && code !== 0) {
        process.exitCode = code;
      }
    },
    (err) => {
      process.stderr.write(`[${PLUGIN_NAME}] ${err?.message || String(err)}\n`);
      process.exitCode = 1;
    },
  );
}
