#!/usr/bin/env node
// Copyright 2026 Daniela Petruzalek
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const DEFAULT_TIMEOUT_MS = 30_000;
const DEFAULT_MAX_REDIRECTS = 5;
const REDIRECT_STATUSES = new Set([301, 302, 303, 307, 308]);
const LOOPBACK_HOSTS = new Set(['127.0.0.1', 'localhost', '[::1]']);
const UNEXPANDED_VAR_RE = /^\$\{[A-Za-z0-9_]+\}$/;
const SAFE_SEGMENT_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
const RENAME_RACE_CODES = new Set(['EEXIST', 'EACCES', 'EPERM', 'EBUSY']);
const PRUNE_IGNORE_CODES = new Set(['ENOENT', 'EBUSY', 'EPERM', 'EACCES']);
const VALID_COMPANION_OS = new Set(['darwin', 'linux', 'windows']);

function logErr(message) {
  process.stderr.write(`[launcher] ${message}\n`);
}

function safeRealpath(targetPath) {
  try {
    return fs.realpathSync(targetPath);
  } catch {
    return path.resolve(targetPath);
  }
}

function safeUnlink(filePath) {
  try {
    fs.unlinkSync(filePath);
  } catch {
    // Ignore cleanup errors on already-removed or non-existent temp files.
  }
}

export function isUnexpandedPlaceholder(value) {
  if (typeof value !== 'string') return true;
  const trimmed = value.trim();
  if (!trimmed) return true;
  if (UNEXPANDED_VAR_RE.test(trimmed)) return true;
  if (trimmed.includes('${PLUGIN_ROOT}') || trimmed.includes('${PLUGIN_DATA}')) {
    return true;
  }
  return false;
}

export function sanitizeEnvPath(value) {
  if (isUnexpandedPlaceholder(value)) return '';
  return value.trim();
}

export function resolvePluginRoot(env = process.env, scriptUrl = import.meta.url) {
  const envRoot = sanitizeEnvPath(env.PLUGIN_ROOT);
  if (envRoot) {
    return safeRealpath(path.resolve(envRoot));
  }
  const scriptPath = safeRealpath(fileURLToPath(scriptUrl));
  return safeRealpath(path.resolve(path.dirname(scriptPath), '..'));
}

export function parseGitHubRepo(repository) {
  let raw = '';
  if (typeof repository === 'string') {
    raw = repository.trim();
  } else if (repository && typeof repository === 'object' && typeof repository.url === 'string') {
    raw = repository.url.trim();
  }
  if (!raw) {
    throw new Error('plugin.json "repository" field is missing or empty; expected a GitHub repository URL or "owner/repo".');
  }

  let normalized = raw.replace(/^git\+/, '').replace(/\.git$/i, '').replace(/\/+$/, '');

  // Handle git@github.com:owner/repo and ssh://git@github.com/owner/repo
  const sshMatch = normalized.match(/^(?:ssh:\/\/)?git@github\.com[:/]([^/\s]+)\/([^/\s]+)$/i);
  if (sshMatch) {
    return { owner: sshMatch[1], repo: sshMatch[2] };
  }

  // Handle https://github.com/owner/repo or github.com/owner/repo
  const httpsMatch = normalized.match(/^(?:https?:\/\/)?(?:www\.)?github\.com\/([^/\s]+)\/([^/\s]+)$/i);
  if (httpsMatch) {
    return { owner: httpsMatch[1], repo: httpsMatch[2] };
  }

  // Handle shorthand owner/repo
  const shortMatch = normalized.match(/^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)$/);
  if (shortMatch) {
    return { owner: shortMatch[1], repo: shortMatch[2] };
  }

  throw new Error(`plugin.json "repository" value "${raw}" is not a valid GitHub repository reference (expected https://github.com/<owner>/<repo>).`);
}

function assertSafeName(value, label) {
  if (typeof value !== 'string' || !value.trim() || !SAFE_SEGMENT_RE.test(value.trim()) || value.includes('..')) {
    throw new Error(`Invalid ${label}: "${String(value)}". Must match ${SAFE_SEGMENT_RE}.`);
  }
  return value.trim();
}

export function readPluginManifest(pluginRoot) {
  const manifestPath = path.join(pluginRoot, 'plugin.json');
  let rawText;
  try {
    rawText = fs.readFileSync(manifestPath, 'utf8');
  } catch (err) {
    throw new Error(`Failed to read plugin manifest at ${manifestPath}: ${err.message}`);
  }

  let parsed;
  try {
    parsed = JSON.parse(rawText);
  } catch (err) {
    throw new Error(`Failed to parse JSON in ${manifestPath}: ${err.message}`);
  }

  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error(`Invalid plugin manifest at ${manifestPath}: root must be a JSON object.`);
  }

  // Strictly read ONLY standard plugin.json fields: name, version, repository.
  const name = assertSafeName(parsed.name, 'plugin.json "name"');

  if (typeof parsed.version !== 'string' || !parsed.version.trim()) {
    throw new Error(`plugin.json at ${manifestPath} is missing a valid "version" string.`);
  }
  const version = parsed.version.trim().replace(/^v/, '');
  if (!version || /[\\/\s]/.test(version) || version.includes('..')) {
    throw new Error(`Invalid plugin.json "version": "${parsed.version}".`);
  }

  const repo = parseGitHubRepo(parsed.repository);
  return { name, version, repository: repo };
}

function validateCompanionOs(osList, companionName) {
  if (osList === undefined) return null;
  if (!Array.isArray(osList) || osList.length === 0) {
    throw new Error(
      `Invalid launch.config.json companion "${companionName}" "os": expected a non-empty array of OS names ("darwin", "linux", "windows").`,
    );
  }
  const normalized = [];
  for (const entry of osList) {
    if (typeof entry !== 'string' || !VALID_COMPANION_OS.has(entry)) {
      throw new Error(
        `Invalid launch.config.json companion "${companionName}" "os" value "${String(entry)}": must be one of "darwin", "linux", "windows".`,
      );
    }
    normalized.push(entry);
  }
  return [...new Set(normalized)];
}

export function resolveCompanionsForOs(rawCompanions, targetOs) {
  if (!VALID_COMPANION_OS.has(targetOs)) {
    throw new Error(`Invalid target OS "${String(targetOs)}": must be one of "darwin", "linux", "windows".`);
  }
  if (!Array.isArray(rawCompanions)) {
    throw new Error('Invalid launch.config.json "companions": expected an array of binary names or companion objects.');
  }
  const matched = [];
  for (const item of rawCompanions) {
    if (typeof item === 'string') {
      matched.push(assertSafeName(item, 'launch.config.json companion name'));
      continue;
    }
    if (item && typeof item === 'object' && !Array.isArray(item)) {
      const name = assertSafeName(item.name, 'launch.config.json companion name');
      const osScope = validateCompanionOs(item.os, name);
      if (osScope === null || osScope.includes(targetOs)) {
        matched.push(name);
      }
      continue;
    }
    throw new Error('Invalid launch.config.json companion entry: expected a binary name string or {"name", ...} object.');
  }
  return [...new Set(matched)];
}

export function readLaunchConfig(pluginRoot, targetOs = resolvePlatformArch().osName) {
  const configPath = path.join(pluginRoot, 'bin', 'launch.config.json');
  let rawText;
  try {
    rawText = fs.readFileSync(configPath, 'utf8');
  } catch (err) {
    if (err && err.code === 'ENOENT') {
      return { binaryName: null, companions: [] };
    }
    throw new Error(`Failed to read launcher config at ${configPath}: ${err.message}`);
  }

  let parsed;
  try {
    parsed = JSON.parse(rawText);
  } catch (err) {
    throw new Error(`Failed to parse JSON in ${configPath}: ${err.message}`);
  }

  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error(`Invalid launcher config at ${configPath}: root must be a JSON object.`);
  }

  let binaryName = null;
  if (parsed.binaryName !== undefined) {
    binaryName = assertSafeName(parsed.binaryName, 'launch.config.json "binaryName"');
  }

  const companions = parsed.companions !== undefined
    ? resolveCompanionsForOs(parsed.companions, targetOs)
    : [];

  return { binaryName, companions };
}

export function parseLauncherArgs(argv) {
  const forwardedArgs = [];
  let hasExplicitDataDir = false;

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];

    if (arg === '--data-dir') {
      if (i + 1 >= argv.length) {
        // Bare trailing --data-dir with no value: strip it so it cannot break downstream.
        continue;
      }
      const nextVal = argv[i + 1];
      i += 1;
      if (isUnexpandedPlaceholder(nextVal)) {
        continue;
      }
      hasExplicitDataDir = true;
      forwardedArgs.push(arg, nextVal);
      continue;
    }

    if (arg.startsWith('--data-dir=')) {
      const val = arg.slice('--data-dir='.length);
      if (isUnexpandedPlaceholder(val)) {
        continue;
      }
      hasExplicitDataDir = true;
      forwardedArgs.push(arg);
      continue;
    }

    forwardedArgs.push(arg);
  }

  return {
    forwardedArgs,
    hasExplicitDataDir,
  };
}

function resolveUserHome(env, platform) {
  if (platform === 'win32') {
    const profile = sanitizeEnvPath(env.USERPROFILE);
    if (profile) return profile;
    if (env.HOMEDRIVE && env.HOMEPATH) {
      return path.join(env.HOMEDRIVE, env.HOMEPATH);
    }
    const home = sanitizeEnvPath(env.HOME);
    if (home) return home;
    return os.homedir();
  }
  const home = sanitizeEnvPath(env.HOME);
  if (home) return home;
  return os.homedir();
}

export function resolveCacheDir({ pluginName, env = process.env, platform = process.platform }) {
  const validPluginData = sanitizeEnvPath(env.PLUGIN_DATA);
  if (validPluginData) {
    const resolvedDataDir = path.resolve(validPluginData);
    return {
      cacheDir: path.join(resolvedDataDir, 'bin'),
      dataDir: resolvedDataDir,
      source: 'PLUGIN_DATA',
    };
  }

  const homeDir = resolveUserHome(env, platform);
  if (!homeDir) {
    throw new Error('Cannot resolve writable user cache directory: PLUGIN_DATA is unset and user home directory is unavailable.');
  }

  let cacheDir;
  if (platform === 'darwin') {
    cacheDir = path.join(homeDir, 'Library', 'Caches', pluginName, 'bin');
  } else if (platform === 'win32') {
    const localAppData = sanitizeEnvPath(env.LOCALAPPDATA) || path.join(homeDir, 'AppData', 'Local');
    cacheDir = path.join(localAppData, pluginName, 'Cache', 'bin');
  } else {
    const xdgCache = sanitizeEnvPath(env.XDG_CACHE_HOME) || path.join(homeDir, '.cache');
    cacheDir = path.join(xdgCache, pluginName, 'bin');
  }

  return {
    cacheDir: path.resolve(cacheDir),
    dataDir: '',
    source: 'os-cache',
  };
}

export function resolvePlatformArch(platform = process.platform, arch = process.arch) {
  const osMap = {
    darwin: 'darwin',
    linux: 'linux',
    win32: 'windows',
  };
  const archMap = {
    arm64: 'arm64',
    x64: 'amd64',
  };

  const osName = osMap[platform];
  const archName = archMap[arch];
  if (!osName || !archName) {
    throw new Error(
      `Unsupported platform/architecture: ${platform}/${arch}. Supported targets: darwin/arm64, darwin/amd64, linux/amd64, linux/arm64, windows/amd64, windows/arm64.`,
    );
  }

  return {
    osName,
    archName,
    ext: osName === 'windows' ? '.exe' : '',
  };
}

export function formatAssetName(binaryName, version, target) {
  return `${binaryName}-v${version}-${target.osName}-${target.archName}${target.ext}`;
}

function isExecutableFile(filePath, platform = process.platform) {
  try {
    const stat = fs.statSync(filePath);
    if (!stat.isFile()) return false;
    const mode = platform === 'win32' ? fs.constants.R_OK : fs.constants.X_OK;
    fs.accessSync(filePath, mode);
    return true;
  } catch {
    return false;
  }
}

export function sha256File(filePath) {
  const hash = crypto.createHash('sha256');
  const fd = fs.openSync(filePath, 'r');
  try {
    const buf = Buffer.allocUnsafe(64 * 1024);
    let bytesRead;
    while ((bytesRead = fs.readSync(fd, buf, 0, buf.length, null)) > 0) {
      hash.update(buf.subarray(0, bytesRead));
    }
    return hash.digest('hex');
  } finally {
    fs.closeSync(fd);
  }
}

export function parseChecksums(text) {
  const map = new Map();
  for (const rawLine of text.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith('#')) continue;
    const match = line.match(/^([a-fA-F0-9]{64})\s+\*?(.+)$/);
    if (!match) continue;
    const digest = match[1].toLowerCase();
    const filename = path.basename(match[2].trim().replace(/^\.\//, ''));
    map.set(filename, digest);
  }
  return map;
}

function buildLocalHint({ pluginRoot, binaryName, ext, repo, version }) {
  const localPath = path.join(pluginRoot, 'bin', `${binaryName}${ext}`);
  return `Hint: verify release v${version} exists at https://github.com/${repo.owner}/${repo.repo}/releases/tag/v${version}, or place a locally compiled binary at ${localPath}.`;
}

function resolveTimeoutMs(env = process.env) {
  const raw = env.MCP_APP_KIT_TIMEOUT_MS;
  if (!raw) return DEFAULT_TIMEOUT_MS;
  const parsed = Number.parseInt(raw, 10);
  if (!Number.isFinite(parsed) || parsed <= 0) {
    throw new Error(`Invalid MCP_APP_KIT_TIMEOUT_MS="${raw}": expected a positive integer in milliseconds.`);
  }
  return parsed;
}

function isLoopbackHost(hostname) {
  return LOOPBACK_HOSTS.has(String(hostname || '').toLowerCase());
}

export function validateReleaseUrl(
  rawUrl,
  label = 'release URL',
  { allowQueryAndHash = true } = {},
) {
  if (typeof rawUrl !== 'string' || !rawUrl.trim()) {
    throw new Error(`Invalid ${label}: URL must be a non-empty string.`);
  }
  let parsed;
  try {
    parsed = new URL(rawUrl.trim());
  } catch {
    throw new Error(`Invalid ${label} "${rawUrl}": expected a valid https:// URL.`);
  }

  const redactedUrl = `${parsed.protocol}//${parsed.host}${parsed.pathname}`;
  if (parsed.username || parsed.password) {
    throw new Error(
      `Invalid ${label} for "${redactedUrl}": embedded URL credentials are not allowed.`,
    );
  }

  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
    throw new Error(
      `Unsupported protocol "${parsed.protocol}" in ${label} "${rawUrl}": release downloads require https://.`,
    );
  }

  if (parsed.protocol === 'http:' && !isLoopbackHost(parsed.hostname)) {
    throw new Error(
      `Insecure ${label} "${rawUrl}": release downloads require https:// (plain http:// is only allowed for local loopback hosts 127.0.0.1, localhost, or [::1]).`,
    );
  }

  if (!allowQueryAndHash && (parsed.search || parsed.hash)) {
    throw new Error(
      `Invalid ${label} "${rawUrl}": release base URL must not include a query string or fragment.`,
    );
  }

  return parsed;
}

function cancelResponseBody(response) {
  try {
    const cancelResult = response?.body?.cancel?.();
    if (cancelResult && typeof cancelResult.catch === 'function') {
      cancelResult.catch(() => {});
    }
  } catch {
    // Ignore body cancellation errors on discarded redirect/error responses.
  }
}

export async function fetchOrThrow(
  url,
  { timeoutMs = DEFAULT_TIMEOUT_MS, hint = '', fetchImpl = fetch, maxRedirects = DEFAULT_MAX_REDIRECTS } = {},
) {
  if (typeof timeoutMs !== 'number' || !Number.isFinite(timeoutMs) || timeoutMs <= 0) {
    throw new Error(`Invalid timeoutMs "${String(timeoutMs)}": expected a positive finite number in milliseconds.`);
  }
  if (!Number.isInteger(maxRedirects) || maxRedirects < 0) {
    throw new Error(`Invalid maxRedirects "${String(maxRedirects)}": expected a non-negative integer.`);
  }

  const hintSuffix = hint ? ` ${hint}` : '';
  let currentUrl = validateReleaseUrl(url, 'release download URL');
  const hopCap = maxRedirects;
  const deadline = Date.now() + timeoutMs;

  for (let hop = 0; ; hop += 1) {
    const remainingMs = deadline - Date.now();
    if (remainingMs <= 0) {
      throw new Error(`Failed to fetch ${currentUrl}: request timed out after ${timeoutMs}ms.${hintSuffix}`);
    }

    let response;
    try {
      response = await fetchImpl(currentUrl.toString(), {
        redirect: 'manual',
        signal: AbortSignal.timeout(remainingMs),
        headers: {
          'User-Agent': 'mcp-app-kit-launcher/1.0',
        },
      });
    } catch (err) {
      const detail = err && err.name === 'TimeoutError'
        ? `request timed out after ${timeoutMs}ms`
        : (err && err.message) || String(err);
      throw new Error(`Failed to fetch ${currentUrl}: ${detail}.${hintSuffix}`);
    }

    if (REDIRECT_STATUSES.has(response.status)) {
      cancelResponseBody(response);
      const location = response.headers && typeof response.headers.get === 'function'
        ? response.headers.get('location')
        : null;
      if (!location || !location.trim()) {
        throw new Error(
          `Failed to fetch ${currentUrl}: HTTP ${response.status} redirect is missing a Location header.${hintSuffix}`,
        );
      }

      let nextUrl;
      try {
        nextUrl = new URL(location.trim(), currentUrl);
      } catch {
        throw new Error(
          `Failed to fetch ${currentUrl}: HTTP ${response.status} redirect has invalid Location "${location}".${hintSuffix}`,
        );
      }

      if (currentUrl.protocol === 'https:' && nextUrl.protocol !== 'https:') {
        throw new Error(
          `Refused insecure redirect downgrade from ${currentUrl} to ${nextUrl}: HTTPS release downloads cannot redirect to ${nextUrl.protocol}.${hintSuffix}`,
        );
      }

      try {
        nextUrl = validateReleaseUrl(nextUrl.toString(), 'redirect target URL');
      } catch (err) {
        const msg = err && err.message ? err.message : String(err);
        throw new Error(`${msg}${hintSuffix}`);
      }

      if (hop >= hopCap) {
        throw new Error(
          `Failed to fetch ${url}: exceeded maximum redirect limit (${hopCap} hops).${hintSuffix}`,
        );
      }

      currentUrl = nextUrl;
      continue;
    }

    if (!response.ok) {
      cancelResponseBody(response);
      throw new Error(
        `Failed to fetch ${currentUrl}: HTTP ${response.status} ${response.statusText}.${hintSuffix}`,
      );
    }

    return response;
  }
}

async function downloadAndVerifyAsset({
  url,
  assetName,
  expectedSha256,
  cacheDir,
  targetPath,
  timeoutMs,
  platform,
  hint,
}) {
  const tmpName = `.${assetName}.tmp.${process.pid}.${crypto.randomBytes(6).toString('hex')}`;
  const tmpPath = path.join(cacheDir, tmpName);
  let fd = null;

  try {
    const response = await fetchOrThrow(url, { timeoutMs, hint });
    if (!response.body) {
      throw new Error(`Empty response body when downloading ${url}. ${hint}`);
    }

    const hash = crypto.createHash('sha256');
    fd = fs.openSync(tmpPath, 'wx', 0o600);

    for await (const chunk of response.body) {
      const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
      hash.update(buf);
      let offset = 0;
      while (offset < buf.length) {
        offset += fs.writeSync(fd, buf, offset, buf.length - offset);
      }
    }

    fs.fsyncSync(fd);
    fs.closeSync(fd);
    fd = null;

    const actualSha256 = hash.digest('hex');
    if (actualSha256 !== expectedSha256) {
      throw new Error(
        `SHA-256 checksum mismatch for ${assetName} downloaded from ${url}: expected ${expectedSha256}, got ${actualSha256}. ${hint}`,
      );
    }

    if (platform !== 'win32') {
      fs.chmodSync(tmpPath, 0o755);
    }

    try {
      fs.renameSync(tmpPath, targetPath);
    } catch (renameErr) {
      if (renameErr && RENAME_RACE_CODES.has(renameErr.code) && fs.existsSync(targetPath)) {
        const existingSha256 = sha256File(targetPath);
        if (existingSha256 === expectedSha256) {
          safeUnlink(tmpPath);
          return targetPath;
        }
      }
      throw renameErr;
    }

    return targetPath;
  } catch (err) {
    if (fd !== null) {
      try {
        fs.closeSync(fd);
      } catch {
        // Ignore close errors during failure cleanup.
      }
    }
    safeUnlink(tmpPath);
    throw err;
  }
}

export function pruneOldVersions(cacheDir, binaryNames, activeFilenames) {
  let entries;
  try {
    entries = fs.readdirSync(cacheDir);
  } catch {
    return [];
  }

  const activeSet = new Set(activeFilenames);
  const prefixes = binaryNames.map((name) => `${name}-v`);
  const removed = [];

  for (const entry of entries) {
    if (activeSet.has(entry) || entry.startsWith('.')) continue;
    if (!prefixes.some((prefix) => entry.startsWith(prefix))) continue;

    const fullPath = path.join(cacheDir, entry);
    try {
      fs.unlinkSync(fullPath);
      removed.push(entry);
    } catch (err) {
      if (err && PRUNE_IGNORE_CODES.has(err.code)) continue;
      throw err;
    }
  }

  return removed;
}

export function findLocalDevOverride({ pluginRoot, binaryName, companions, ext, platform = process.platform }) {
  const localBinDir = path.join(pluginRoot, 'bin');
  const primaryPath = path.join(localBinDir, `${binaryName}${ext}`);
  if (!isExecutableFile(primaryPath, platform)) {
    return null;
  }

  const companionPaths = {};
  for (const comp of companions) {
    const compPath = path.join(localBinDir, `${comp}${ext}`);
    if (!isExecutableFile(compPath, platform)) {
      throw new Error(
        `Local dev binary found at ${primaryPath}, but required companion "${comp}" is missing or not executable at ${compPath}. Build the companion locally or remove the local dev override.`,
      );
    }
    companionPaths[comp] = compPath;
  }

  return {
    binaryPath: primaryPath,
    companionPaths,
    binDir: localBinDir,
    isLocalDev: true,
  };
}

export async function bootstrapBinaries({
  pluginRoot,
  manifest,
  binaryName,
  companions,
  env = process.env,
  platform = process.platform,
  arch = process.arch,
}) {
  const target = resolvePlatformArch(platform, arch);
  const activeCompanions = resolveCompanionsForOs(companions ?? [], target.osName);

  // 1. Read-only local dev override: zero network calls, zero writes in pluginRoot.
  const localOverride = findLocalDevOverride({
    pluginRoot,
    binaryName,
    companions: activeCompanions,
    ext: target.ext,
    platform,
  });

  const cacheInfo = resolveCacheDir({
    pluginName: manifest.name,
    env,
    platform,
  });

  if (localOverride) {
    return {
      ...localOverride,
      dataDir: cacheInfo.dataDir,
      cacheDir: cacheInfo.cacheDir,
    };
  }

  // 2. Writable version-matched cache resolution.
  const cacheDir = cacheInfo.cacheDir;
  fs.mkdirSync(cacheDir, { recursive: true });

  const allBinaryNames = [binaryName, ...activeCompanions];
  const assetEntries = allBinaryNames.map((name) => {
    const assetName = formatAssetName(name, manifest.version, target);
    return {
      name,
      assetName,
      targetPath: path.join(cacheDir, assetName),
    };
  });

  const missing = assetEntries.filter((entry) => !isExecutableFile(entry.targetPath, platform));

  if (missing.length > 0) {
    const overrideBase = sanitizeEnvPath(env.MCP_APP_KIT_RELEASE_BASE_URL);
    const baseUrl = overrideBase
      ? validateReleaseUrl(overrideBase, 'MCP_APP_KIT_RELEASE_BASE_URL', { allowQueryAndHash: false })
        .toString()
        .replace(/\/+$/, '')
      : `https://github.com/${manifest.repository.owner}/${manifest.repository.repo}/releases/download/v${manifest.version}`;

    const timeoutMs = resolveTimeoutMs(env);
    const hint = buildLocalHint({
      pluginRoot,
      binaryName,
      ext: target.ext,
      repo: manifest.repository,
      version: manifest.version,
    });

    const checksumsUrl = `${baseUrl}/checksums.txt`;
    logErr(`Downloading release checksums from ${checksumsUrl}`);
    const checksumsRes = await fetchOrThrow(checksumsUrl, { timeoutMs, hint });
    const checksumsText = await checksumsRes.text();
    const checksums = parseChecksums(checksumsText);

    for (const item of missing) {
      const expectedSha256 = checksums.get(item.assetName);
      if (!expectedSha256) {
        throw new Error(
          `Asset "${item.assetName}" is missing from ${checksumsUrl}. ${hint}`,
        );
      }

      const assetUrl = `${baseUrl}/${item.assetName}`;
      logErr(`Downloading ${item.assetName} into ${cacheDir}`);
      await downloadAndVerifyAsset({
        url: assetUrl,
        assetName: item.assetName,
        expectedSha256,
        cacheDir,
        targetPath: item.targetPath,
        timeoutMs,
        platform,
        hint,
      });
    }
  }

  // 3. Safe pruning of older cached versions strictly inside writable cacheDir.
  const activeFilenames = assetEntries.map((entry) => entry.assetName);
  pruneOldVersions(cacheDir, allBinaryNames, activeFilenames);

  const companionPaths = {};
  for (const entry of assetEntries.slice(1)) {
    companionPaths[entry.name] = entry.targetPath;
  }

  return {
    binaryPath: assetEntries[0].targetPath,
    companionPaths,
    binDir: cacheDir,
    isLocalDev: false,
    dataDir: cacheInfo.dataDir,
    cacheDir,
  };
}

export function buildForwardedArgs(parsedArgs, resolvedDataDir) {
  const finalArgs = [...parsedArgs.forwardedArgs];
  if (!parsedArgs.hasExplicitDataDir && resolvedDataDir) {
    finalArgs.push('--data-dir', resolvedDataDir);
  }
  return finalArgs;
}

export async function main(argv = process.argv.slice(2), env = process.env) {
  const pluginRoot = resolvePluginRoot(env, import.meta.url);
  const manifest = readPluginManifest(pluginRoot);
  const target = resolvePlatformArch(process.platform, process.arch);
  const launchConfig = readLaunchConfig(pluginRoot, target.osName);
  const parsedArgs = parseLauncherArgs(argv);

  const binaryName = launchConfig.binaryName || manifest.name;
  const companions = launchConfig.companions;

  const resolved = await bootstrapBinaries({
    pluginRoot,
    manifest,
    binaryName,
    companions,
    env,
  });

  const finalArgs = buildForwardedArgs(parsedArgs, resolved.dataDir);

  const childEnv = { ...env };
  if (isUnexpandedPlaceholder(childEnv.PLUGIN_DATA)) {
    delete childEnv.PLUGIN_DATA;
  }
  if (isUnexpandedPlaceholder(childEnv.PLUGIN_ROOT)) {
    childEnv.PLUGIN_ROOT = pluginRoot;
  }

  const currentPath = childEnv.PATH || childEnv.Path || '';
  if (process.platform === 'win32' && 'Path' in childEnv) {
    delete childEnv.Path;
  }
  childEnv.PATH = currentPath ? `${resolved.binDir}${path.delimiter}${currentPath}` : resolved.binDir;
  childEnv.MCP_APP_KIT_NODE_BIN = process.execPath;
  if (Object.keys(resolved.companionPaths).length > 0) {
    childEnv.MCP_APP_KIT_COMPANIONS = JSON.stringify(resolved.companionPaths);
  }

  const child = spawn(resolved.binaryPath, finalArgs, {
    stdio: ['inherit', 'inherit', 'inherit'],
    env: childEnv,
  });

  const forwardSignal = (signal) => {
    if (!child.killed) {
      try {
        child.kill(signal);
      } catch {
        // Child may have already exited.
      }
    }
  };

  for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) {
    process.on(sig, () => forwardSignal(sig));
  }

  await new Promise((resolve, reject) => {
    child.on('error', (err) => {
      reject(new Error(`Failed to spawn ${resolved.binaryPath}: ${err.message}`));
    });
    child.on('exit', (code, signal) => {
      if (signal) {
        process.kill(process.pid, signal);
        resolve();
        return;
      }
      process.exitCode = code ?? 1;
      resolve();
    });
  });
}

function isMainModule() {
  if (!process.argv[1]) return false;
  return safeRealpath(fileURLToPath(import.meta.url)) === safeRealpath(process.argv[1]);
}

if (isMainModule()) {
  main().catch((err) => {
    logErr(err && err.message ? err.message : String(err));
    process.exit(1);
  });
}
