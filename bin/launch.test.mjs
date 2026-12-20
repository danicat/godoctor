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

import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  buildForwardedArgs,
  formatAssetName,
  parseChecksums,
  parseGitHubRepo,
  parseLauncherArgs,
  resolveCacheDir,
  resolvePlatformArch,
  sanitizeEnvPath,
  sha256File,
} from './launch.mjs';

const LAUNCHER_SOURCE = path.resolve(path.dirname(fileURLToPath(import.meta.url)), 'launch.mjs');
const SYNC_LAUNCHER_SCRIPT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', 'scripts', 'sync-launcher.mjs');
const TARGET = resolvePlatformArch(process.platform, process.arch);

function sha256Buffer(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function makeTempDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix));
}

function chmodTreeReadOnly(rootDir) {
  if (process.platform === 'win32') return;
  const entries = fs.readdirSync(rootDir, { withFileTypes: true });
  for (const entry of entries) {
    const full = path.join(rootDir, entry.name);
    if (entry.isDirectory()) {
      chmodTreeReadOnly(full);
    } else {
      const mode = fs.statSync(full).mode & 0o777;
      fs.chmodSync(full, mode & ~0o222);
    }
  }
  const dirMode = fs.statSync(rootDir).mode & 0o777;
  fs.chmodSync(rootDir, dirMode & ~0o222);
}

function chmodTreeWritable(rootDir) {
  if (process.platform === 'win32') return;
  if (!fs.existsSync(rootDir)) return;
  const dirMode = fs.statSync(rootDir).mode & 0o777;
  fs.chmodSync(rootDir, dirMode | 0o700);
  const entries = fs.readdirSync(rootDir, { withFileTypes: true });
  for (const entry of entries) {
    const full = path.join(rootDir, entry.name);
    if (entry.isDirectory()) {
      chmodTreeWritable(full);
    } else {
      const mode = fs.statSync(full).mode & 0o777;
      fs.chmodSync(full, mode | 0o600);
    }
  }
}

function snapshotTree(rootDir) {
  const out = [];
  function walk(dir, rel) {
    const entries = fs.readdirSync(dir, { withFileTypes: true }).sort((a, b) => a.name.localeCompare(b.name));
    for (const entry of entries) {
      const full = path.join(dir, entry.name);
      const relPath = rel ? `${rel}/${entry.name}` : entry.name;
      if (entry.isDirectory()) {
        out.push(`D:${relPath}`);
        walk(full, relPath);
      } else {
        out.push(`F:${relPath}:${sha256File(full)}`);
      }
    }
  }
  walk(rootDir, '');
  return out;
}

const windowsBinaryCache = new Map();

function buildFixtureBinaryBytes(marker) {
  if (process.platform !== 'win32') {
    const script = `#!/usr/bin/env node
const payload = {
  marker: ${JSON.stringify(marker)},
  argv: process.argv.slice(2),
  execPath: process.argv[1],
  pluginData: process.env.PLUGIN_DATA ?? null,
  nodeBin: process.env.MCP_APP_KIT_NODE_BIN ?? null,
  companions: process.env.MCP_APP_KIT_COMPANIONS ? JSON.parse(process.env.MCP_APP_KIT_COMPANIONS) : null,
};
process.stdout.write(JSON.stringify(payload) + '\\n');
`;
    return Buffer.from(script, 'utf8');
  }

  if (windowsBinaryCache.has(marker)) {
    return windowsBinaryCache.get(marker);
  }

  const buildDir = makeTempDir('mcp-kit-win-bin-');
  try {
    const mainGo = `package main
import (
\t"encoding/json"
\t"os"
)
func main() {
\tvar comps any
\tif raw := os.Getenv("MCP_APP_KIT_COMPANIONS"); raw != "" {
\t\t_ = json.Unmarshal([]byte(raw), &comps)
\t}
\tvar pd any
\tif v, ok := os.LookupEnv("PLUGIN_DATA"); ok {
\t\tpd = v
\t}
\tvar nodeBin any
\tif v, ok := os.LookupEnv("MCP_APP_KIT_NODE_BIN"); ok {
\t\tnodeBin = v
\t}
\tout := map[string]any{
\t\t"marker":     ${JSON.stringify(marker)},
\t\t"argv":       os.Args[1:],
\t\t"execPath":   os.Args[0],
\t\t"pluginData": pd,
\t\t"nodeBin":    nodeBin,
\t\t"companions": comps,
\t}
\tb, _ := json.Marshal(out)
\tos.Stdout.Write(append(b, '\\n'))
}
`;
    fs.writeFileSync(path.join(buildDir, 'main.go'), mainGo, 'utf8');
    const outExe = path.join(buildDir, 'fixture.exe');
    execFileSync('go', ['build', '-o', outExe, path.join(buildDir, 'main.go')], {
      cwd: buildDir,
      stdio: 'pipe',
    });
    const bytes = fs.readFileSync(outExe);
    windowsBinaryCache.set(marker, bytes);
    return bytes;
  } finally {
    fs.rmSync(buildDir, { recursive: true, force: true });
  }
}

function createPluginFixture({
  rootDir,
  name = 'demo-plugin',
  version = '0.1.0',
  repository = 'https://github.com/example/demo-plugin.git',
  launchConfig = null,
}) {
  const binDir = path.join(rootDir, 'bin');
  fs.mkdirSync(binDir, { recursive: true });
  // Strictly standard plugin.json fields only.
  fs.writeFileSync(
    path.join(rootDir, 'plugin.json'),
    JSON.stringify({ name, version, repository }, null, 2) + '\n',
    'utf8',
  );
  fs.copyFileSync(LAUNCHER_SOURCE, path.join(binDir, 'launch.mjs'));
  if (process.platform !== 'win32') {
    fs.chmodSync(path.join(binDir, 'launch.mjs'), 0o755);
  }
  if (launchConfig !== null) {
    fs.writeFileSync(
      path.join(binDir, 'launch.config.json'),
      JSON.stringify(launchConfig, null, 2) + '\n',
      'utf8',
    );
  }
  return path.join(binDir, 'launch.mjs');
}

async function startAssetServer(assets, { delayMs = 0, checksumOverrides = null } = {}) {
  const requests = [];
  const checksumLines = [];
  for (const [filename, content] of Object.entries(assets)) {
    const hash = checksumOverrides && checksumOverrides[filename]
      ? checksumOverrides[filename]
      : sha256Buffer(content);
    checksumLines.push(`${hash}  ${filename}`);
  }
  const files = {
    ...assets,
    'checksums.txt': Buffer.from(checksumLines.join('\n') + '\n', 'utf8'),
  };

  const server = http.createServer(async (req, res) => {
    const cleanPath = (req.url || '/').split('?')[0].replace(/^\/+/, '');
    requests.push(cleanPath);
    if (delayMs > 0) {
      await new Promise((r) => setTimeout(r, delayMs));
    }
    if (Object.prototype.hasOwnProperty.call(files, cleanPath)) {
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
      res.end(files[cleanPath]);
      return;
    }
    res.writeHead(404, { 'Content-Type': 'text/plain' });
    res.end('Not found');
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const addr = server.address();
  const baseUrl = `http://127.0.0.1:${addr.port}`;

  return {
    baseUrl,
    requests,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

function runLauncher(launcherPath, args, envOverrides) {
  return new Promise((resolve, reject) => {
    const env = {
      PATH: process.env.PATH || process.env.Path || '',
      ...envOverrides,
    };
    const child = spawn(process.execPath, [launcherPath, ...args], {
      env,
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d.toString('utf8'); });
    child.stderr.on('data', (d) => { stderr += d.toString('utf8'); });
    child.on('error', reject);
    child.on('exit', (code, signal) => {
      resolve({ code, signal, stdout, stderr });
    });
  });
}

describe('launch.mjs unit helpers', () => {
  it('parses GitHub repository formats cleanly', () => {
    assert.deepEqual(parseGitHubRepo('https://github.com/org/repo.git'), { owner: 'org', repo: 'repo' });
    assert.deepEqual(parseGitHubRepo('https://github.com/org/repo/'), { owner: 'org', repo: 'repo' });
    assert.deepEqual(parseGitHubRepo({ url: 'git+https://github.com/org/repo.git' }), { owner: 'org', repo: 'repo' });
    assert.deepEqual(parseGitHubRepo('git@github.com:org/repo.git'), { owner: 'org', repo: 'repo' });
    assert.deepEqual(parseGitHubRepo('org/repo'), { owner: 'org', repo: 'repo' });
    assert.throws(() => parseGitHubRepo('not-a-repo'), /valid GitHub repository/i);
  });

  it('resolves OS user cache directories across platforms when PLUGIN_DATA is unset or unexpanded', () => {
    const darwinRes = resolveCacheDir({
      pluginName: 'my-app',
      platform: 'darwin',
      env: { HOME: '/Users/tester', PLUGIN_DATA: '${PLUGIN_DATA}' },
    });
    assert.equal(darwinRes.cacheDir, path.resolve('/Users/tester/Library/Caches/my-app/bin'));
    assert.equal(darwinRes.dataDir, '');

    const linuxRes = resolveCacheDir({
      pluginName: 'my-app',
      platform: 'linux',
      env: { HOME: '/home/tester', XDG_CACHE_HOME: '/home/tester/.xdg-cache' },
    });
    assert.equal(linuxRes.cacheDir, path.resolve('/home/tester/.xdg-cache/my-app/bin'));
    assert.equal(linuxRes.dataDir, '');

    const winRes = resolveCacheDir({
      pluginName: 'my-app',
      platform: 'win32',
      env: { USERPROFILE: '/Users/tester', LOCALAPPDATA: '/Users/tester/LocalAppData', PLUGIN_DATA: '' },
    });
    assert.equal(winRes.cacheDir, path.resolve('/Users/tester/LocalAppData/my-app/Cache/bin'));
    assert.equal(winRes.dataDir, '');
  });

  it('strips unexpanded --data-dir placeholders, appends resolved data dir, and does not parse --companion', () => {
    assert.equal(sanitizeEnvPath('${PLUGIN_ROOT}'), '');
    assert.equal(sanitizeEnvPath('${PLUGIN_DATA}'), '');
    assert.equal(sanitizeEnvPath('/valid/path'), '/valid/path');

    const parsed = parseLauncherArgs([
      '--companion', 'helper-a',
      '--companion=helper-b',
      '--data-dir', '${PLUGIN_DATA}',
      '--data-dir=${OTHER_PLACEHOLDER}',
      '--flag', 'value',
    ]);
    assert.deepEqual(parsed.forwardedArgs, [
      '--companion', 'helper-a',
      '--companion=helper-b',
      '--flag', 'value',
    ]);
    assert.equal(parsed.hasExplicitDataDir, false);
    assert.deepEqual(buildForwardedArgs(parsed, '/resolved/data'), [
      '--companion', 'helper-a',
      '--companion=helper-b',
      '--flag', 'value',
      '--data-dir', '/resolved/data',
    ]);
    assert.deepEqual(buildForwardedArgs(parsed, ''), [
      '--companion', 'helper-a',
      '--companion=helper-b',
      '--flag', 'value',
    ]);

    const explicit = parseLauncherArgs(['--data-dir', '/explicit/dir', '--flag', 'value']);
    assert.equal(explicit.hasExplicitDataDir, true);
    assert.deepEqual(buildForwardedArgs(explicit, '/resolved/data'), [
      '--data-dir', '/explicit/dir',
      '--flag', 'value',
    ]);
  });

  it('parses checksums.txt in sha256sum format', () => {
    const hashA = 'a'.repeat(64);
    const hashB = 'b'.repeat(64);
    const parsed = parseChecksums(`${hashA}  foo-v1.0.0-linux-amd64\n${hashB} *./bar.exe\n`);
    assert.equal(parsed.get('foo-v1.0.0-linux-amd64'), hashA);
    assert.equal(parsed.get('bar.exe'), hashB);
  });

  it('resolves windows/arm64 cleanly and lists windows/arm64 in unsupported-platform errors', () => {
    assert.deepEqual(resolvePlatformArch('win32', 'arm64'), {
      osName: 'windows',
      archName: 'arm64',
      ext: '.exe',
    });
    assert.throws(
      () => resolvePlatformArch('freebsd', 'x64'),
      (err) => {
        assert.match(err.message, /Unsupported platform\/architecture: freebsd\/x64/);
        assert.match(err.message, /windows\/arm64/);
        return true;
      },
    );
    assert.throws(
      () => resolvePlatformArch('linux', 'ia32'),
      (err) => {
        assert.match(err.message, /Unsupported platform\/architecture: linux\/ia32/);
        assert.match(err.message, /windows\/arm64/);
        return true;
      },
    );
  });
});

describe('launch.mjs integration suite', () => {
  it('1 & 2. bootstraps cleanly from read-only PLUGIN_ROOT into PLUGIN_DATA/bin and reuses cache offline', async () => {
    const workDir = makeTempDir('mcp-kit-ro-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');
    const assetName = formatAssetName('demo-plugin', '0.1.0', TARGET);
    const binBytes = buildFixtureBinaryBytes('remote-v0.1.0');
    const server = await startAssetServer({ [assetName]: binBytes });

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const beforeSnapshot = snapshotTree(pluginRoot);
      chmodTreeReadOnly(pluginRoot);

      // First launch: cache miss -> downloads into PLUGIN_DATA/bin
      const res1 = await runLauncher(launcherPath, ['--mode', 'stdio'], {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });

      assert.equal(res1.code, 0, `Expected exit 0, got ${res1.code}. stderr:\n${res1.stderr}`);
      const out1 = JSON.parse(res1.stdout);
      assert.equal(out1.marker, 'remote-v0.1.0');
      assert.deepEqual(out1.argv, ['--mode', 'stdio', '--data-dir', pluginData]);

      const cachedPath = path.join(pluginData, 'bin', assetName);
      assert.ok(fs.existsSync(cachedPath), 'Expected cached binary inside PLUGIN_DATA/bin');
      assert.equal(sha256File(cachedPath), sha256Buffer(binBytes));
      assert.deepEqual(snapshotTree(pluginRoot), beforeSnapshot, 'PLUGIN_ROOT must remain completely untouched');

      // Test 2: Shut down server and verify offline cache-hit reuse
      await server.close();
      const res2 = await runLauncher(launcherPath, ['--offline'], {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });
      assert.equal(res2.code, 0, `Expected offline cache hit exit 0, got ${res2.code}. stderr:\n${res2.stderr}`);
      const out2 = JSON.parse(res2.stdout);
      assert.equal(out2.marker, 'remote-v0.1.0');
      assert.deepEqual(out2.argv, ['--offline', '--data-dir', pluginData]);
    } finally {
      await server.close().catch(() => {});
      chmodTreeWritable(pluginRoot);
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('3. uses read-only local dev override with zero network calls and never mutates PLUGIN_ROOT/bin', async () => {
    const workDir = makeTempDir('mcp-kit-local-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');
    const server = await startAssetServer({});

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const localBinPath = path.join(pluginRoot, 'bin', `demo-plugin${TARGET.ext}`);
      fs.writeFileSync(localBinPath, buildFixtureBinaryBytes('local-dev-build'));
      if (process.platform !== 'win32') {
        fs.chmodSync(localBinPath, 0o755);
      }

      const beforeSnapshot = snapshotTree(pluginRoot);
      chmodTreeReadOnly(pluginRoot);

      const res = await runLauncher(launcherPath, ['--dev'], {
        PLUGIN_ROOT: '${PLUGIN_ROOT}', // Also verifies unexpanded PLUGIN_ROOT fallback!
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });

      assert.equal(res.code, 0, `Expected exit 0, got ${res.code}. stderr:\n${res.stderr}`);
      const out = JSON.parse(res.stdout);
      assert.equal(out.marker, 'local-dev-build');
      assert.equal(server.requests.length, 0, 'Local dev override must perform ZERO network requests');
      assert.deepEqual(snapshotTree(pluginRoot), beforeSnapshot, 'PLUGIN_ROOT/bin must not be modified');
    } finally {
      await server.close();
      chmodTreeWritable(pluginRoot);
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('4. handles unset PLUGIN_DATA and unexpanded literal "${PLUGIN_DATA}" using OS user cache dir', async () => {
    const workDir = makeTempDir('mcp-kit-oscache-');
    const pluginRoot = path.join(workDir, 'plugin');
    const isolatedHome = path.join(workDir, 'isolated-home');
    const isolatedXdg = path.join(workDir, 'isolated-xdg');
    const isolatedLocalAppData = path.join(workDir, 'isolated-localappdata');
    fs.mkdirSync(isolatedHome, { recursive: true });
    fs.mkdirSync(isolatedXdg, { recursive: true });
    fs.mkdirSync(isolatedLocalAppData, { recursive: true });

    const assetName = formatAssetName('demo-plugin', '0.1.0', TARGET);
    const binBytes = buildFixtureBinaryBytes('os-cache-v0.1.0');
    const server = await startAssetServer({ [assetName]: binBytes });

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      chmodTreeReadOnly(pluginRoot);

      const baseEnv = {
        HOME: isolatedHome,
        USERPROFILE: isolatedHome,
        XDG_CACHE_HOME: isolatedXdg,
        LOCALAPPDATA: isolatedLocalAppData,
        PLUGIN_ROOT: pluginRoot,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      };

      const expectedCacheDir = resolveCacheDir({
        pluginName: 'demo-plugin',
        env: baseEnv,
        platform: process.platform,
      }).cacheDir;

      // Subcase A: PLUGIN_DATA completely unset
      const resUnset = await runLauncher(launcherPath, ['--ping'], baseEnv);
      assert.equal(resUnset.code, 0, `Unset PLUGIN_DATA failed: ${resUnset.stderr}`);
      const outUnset = JSON.parse(resUnset.stdout);
      assert.equal(outUnset.marker, 'os-cache-v0.1.0');
      assert.deepEqual(outUnset.argv, ['--ping']);
      assert.ok(fs.existsSync(path.join(expectedCacheDir, assetName)), `Expected cached binary at ${expectedCacheDir}`);

      // Subcase B: PLUGIN_DATA="${PLUGIN_DATA}" AND unexpanded --data-dir CLI args
      const resLiteral = await runLauncher(
        launcherPath,
        ['--data-dir', '${PLUGIN_DATA}', '--data-dir=${PLUGIN_DATA}', '--ok'],
        { ...baseEnv, PLUGIN_DATA: '${PLUGIN_DATA}' },
      );
      assert.equal(resLiteral.code, 0, `Literal PLUGIN_DATA failed: ${resLiteral.stderr}`);
      const outLiteral = JSON.parse(resLiteral.stdout);
      assert.deepEqual(outLiteral.argv, ['--ok']);
      assert.equal(outLiteral.pluginData, null, 'Unexpanded PLUGIN_DATA must be stripped from child env');

      // Subcase C: valid PLUGIN_DATA strips unexpanded --data-dir placeholders and appends --data-dir <validDataDir>
      const validDataDir = path.join(workDir, 'valid-data');
      const resReplaced = await runLauncher(
        launcherPath,
        ['--data-dir', '${PLUGIN_DATA}', '--data-dir=${PLUGIN_DATA}', '--check'],
        { ...baseEnv, PLUGIN_DATA: validDataDir },
      );
      assert.equal(resReplaced.code, 0, `Replaced --data-dir failed: ${resReplaced.stderr}`);
      const outReplaced = JSON.parse(resReplaced.stdout);
      assert.deepEqual(outReplaced.argv, ['--check', '--data-dir', validDataDir]);
    } finally {
      await server.close();
      chmodTreeWritable(pluginRoot);
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('5. fails fast on SHA-256 checksum mismatch and removes temporary download file', async () => {
    const workDir = makeTempDir('mcp-kit-badsum-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');
    const assetName = formatAssetName('demo-plugin', '0.1.0', TARGET);
    const binBytes = buildFixtureBinaryBytes('tampered-binary');
    const server = await startAssetServer(
      { [assetName]: binBytes },
      { checksumOverrides: { [assetName]: '0'.repeat(64) } },
    );

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const res = await runLauncher(launcherPath, [], {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });

      assert.notEqual(res.code, 0, 'Checksum mismatch must exit non-zero');
      assert.match(res.stderr, /SHA-256 checksum mismatch/i);
      assert.match(res.stderr, new RegExp(server.baseUrl.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
      assert.equal(res.stdout, '', 'Launcher must never log to stdout');

      const cacheBinDir = path.join(pluginData, 'bin');
      const leftovers = fs.existsSync(cacheBinDir) ? fs.readdirSync(cacheBinDir) : [];
      assert.deepEqual(leftovers, [], `Expected zero leftover files in cache dir, found: ${leftovers.join(', ')}`);
    } finally {
      await server.close();
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('6. survives concurrent first-launch cache-miss race cleanly', async () => {
    const workDir = makeTempDir('mcp-kit-race-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');
    const assetName = formatAssetName('demo-plugin', '0.1.0', TARGET);
    const binBytes = buildFixtureBinaryBytes('race-v0.1.0');
    const server = await startAssetServer({ [assetName]: binBytes }, { delayMs: 60 });

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const env = {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      };

      const [resA, resB] = await Promise.all([
        runLauncher(launcherPath, ['--worker', 'A'], env),
        runLauncher(launcherPath, ['--worker', 'B'], env),
      ]);

      assert.equal(resA.code, 0, `Worker A failed: ${resA.stderr}`);
      assert.equal(resB.code, 0, `Worker B failed: ${resB.stderr}`);
      assert.equal(JSON.parse(resA.stdout).marker, 'race-v0.1.0');
      assert.equal(JSON.parse(resB.stdout).marker, 'race-v0.1.0');

      const cacheFiles = fs.readdirSync(path.join(pluginData, 'bin'));
      assert.deepEqual(cacheFiles, [assetName], `Expected only target binary in cache, got: ${cacheFiles.join(', ')}`);
      assert.equal(sha256File(path.join(pluginData, 'bin', assetName)), sha256Buffer(binBytes));
    } finally {
      await server.close();
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('7. bootstraps companion binaries strictly via bin/launch.config.json and forwards --companion flags verbatim', async () => {
    const workDir = makeTempDir('mcp-kit-companions-');
    const pluginRootA = path.join(workDir, 'plugin-no-cfg');
    const pluginRootB = path.join(workDir, 'plugin-cfg');
    const dataA = path.join(workDir, 'data-no-cfg');
    const dataB = path.join(workDir, 'data-cfg');

    const assets = {
      [formatAssetName('demo-plugin', '0.1.0', TARGET)]: buildFixtureBinaryBytes('main-default'),
      [formatAssetName('custom-main', '0.1.0', TARGET)]: buildFixtureBinaryBytes('main-cfg'),
      [formatAssetName('helper-a', '0.1.0', TARGET)]: buildFixtureBinaryBytes('helper-a'),
      [formatAssetName('helper-c', '0.1.0', TARGET)]: buildFixtureBinaryBytes('helper-c'),
    };
    const server = await startAssetServer(assets);

    try {
      // Subcase A: --companion is NOT a launcher flag; forwarded verbatim and no companions downloaded.
      const launcherA = createPluginFixture({ rootDir: pluginRootA });
      const manifestA = JSON.parse(fs.readFileSync(path.join(pluginRootA, 'plugin.json'), 'utf8'));
      assert.deepEqual(Object.keys(manifestA).sort(), ['name', 'repository', 'version']);

      const resA = await runLauncher(
        launcherA,
        ['--companion', 'helper-a', '--companion=helper-b', '--app-flag', '42'],
        {
          PLUGIN_ROOT: pluginRootA,
          PLUGIN_DATA: dataA,
          MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
        },
      );
      assert.equal(resA.code, 0, `Default launch failed: ${resA.stderr}`);
      const outA = JSON.parse(resA.stdout);
      assert.equal(outA.marker, 'main-default');
      assert.deepEqual(outA.argv, ['--companion', 'helper-a', '--companion=helper-b', '--app-flag', '42', '--data-dir', dataA]);
      assert.equal(outA.companions, null, '--companion CLI flag must not trigger companion downloads');

      // Subcase B: bin/launch.config.json (binaryName + companions) under read-only PLUGIN_ROOT.
      const launcherB = createPluginFixture({
        rootDir: pluginRootB,
        launchConfig: {
          binaryName: 'custom-main',
          companions: ['helper-a', { name: 'helper-c', cmd: './cmd/helper-c' }],
        },
      });
      const manifestB = JSON.parse(fs.readFileSync(path.join(pluginRootB, 'plugin.json'), 'utf8'));
      assert.deepEqual(Object.keys(manifestB).sort(), ['name', 'repository', 'version']);
      chmodTreeReadOnly(pluginRootB);

      const resB = await runLauncher(launcherB, ['--via-config'], {
        PLUGIN_ROOT: pluginRootB,
        PLUGIN_DATA: dataB,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });
      assert.equal(resB.code, 0, `Config companion launch failed: ${resB.stderr}`);
      const outB = JSON.parse(resB.stdout);
      assert.equal(outB.marker, 'main-cfg');
      assert.deepEqual(outB.argv, ['--via-config', '--data-dir', dataB]);
      assert.ok(fs.existsSync(outB.companions['helper-a']));
      assert.ok(fs.existsSync(outB.companions['helper-c']));
    } finally {
      await server.close();
      chmodTreeWritable(pluginRootB);
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('8. prunes older versions strictly inside writable cache and never touches PLUGIN_ROOT/bin', async () => {
    const workDir = makeTempDir('mcp-kit-prune-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');
    const cacheBinDir = path.join(pluginData, 'bin');
    fs.mkdirSync(cacheBinDir, { recursive: true });

    const oldAsset = formatAssetName('demo-plugin', '0.0.1', TARGET);
    const activeAsset = formatAssetName('demo-plugin', '0.1.0', TARGET);
    const unrelatedFile = 'unrelated-tool-v0.0.1';
    fs.writeFileSync(path.join(cacheBinDir, oldAsset), 'old-binary');
    fs.writeFileSync(path.join(cacheBinDir, unrelatedFile), 'keep-me');

    const server = await startAssetServer({
      [activeAsset]: buildFixtureBinaryBytes('active-v0.1.0'),
    });

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const pluginRootOld = path.join(pluginRoot, 'bin', oldAsset);
      fs.writeFileSync(pluginRootOld, 'do-not-delete-from-plugin-root');
      chmodTreeReadOnly(pluginRoot);

      const res = await runLauncher(launcherPath, [], {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_RELEASE_BASE_URL: server.baseUrl,
      });
      assert.equal(res.code, 0, `Pruning launch failed: ${res.stderr}`);

      assert.ok(!fs.existsSync(path.join(cacheBinDir, oldAsset)), 'Old version in writable cache must be pruned');
      assert.ok(fs.existsSync(path.join(cacheBinDir, activeAsset)), 'Active version in writable cache must remain');
      assert.ok(fs.existsSync(path.join(cacheBinDir, unrelatedFile)), 'Unrelated files in cache must not be pruned');
      assert.ok(fs.existsSync(pluginRootOld), 'Files inside PLUGIN_ROOT/bin must never be pruned');
    } finally {
      await server.close();
      chmodTreeWritable(pluginRoot);
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });

  it('9. exports MCP_APP_KIT_NODE_BIN equal to process.execPath in the child process environment', async () => {
    const workDir = makeTempDir('mcp-kit-node-bin-');
    const pluginRoot = path.join(workDir, 'plugin');
    const pluginData = path.join(workDir, 'data');

    try {
      const launcherPath = createPluginFixture({ rootDir: pluginRoot });
      const localBinPath = path.join(pluginRoot, 'bin', `demo-plugin${TARGET.ext}`);
      fs.writeFileSync(localBinPath, buildFixtureBinaryBytes('node-bin-check'));
      if (process.platform !== 'win32') {
        fs.chmodSync(localBinPath, 0o755);
      }

      const res = await runLauncher(launcherPath, [], {
        PLUGIN_ROOT: pluginRoot,
        PLUGIN_DATA: pluginData,
        MCP_APP_KIT_NODE_BIN: '/stale/node/path',
      });

      assert.equal(res.code, 0, `Expected exit 0, got ${res.code}. stderr:\n${res.stderr}`);
      const out = JSON.parse(res.stdout);
      assert.equal(out.marker, 'node-bin-check');
      assert.equal(out.nodeBin, process.execPath);
    } finally {
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });
});

function runSyncLauncher(args) {
  return new Promise((resolve, reject) => {
    const child = spawn(process.execPath, [SYNC_LAUNCHER_SCRIPT, ...args], {
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => { stdout += d.toString('utf8'); });
    child.stderr.on('data', (d) => { stderr += d.toString('utf8'); });
    child.on('error', reject);
    child.on('exit', (code, signal) => {
      resolve({ code, signal, stdout, stderr });
    });
  });
}

describe('sync-launcher.mjs CLI', { skip: !fs.existsSync(SYNC_LAUNCHER_SCRIPT) }, () => {
  it('accepts both a plugin directory and a direct file path for --check and fails cleanly on drift', async () => {
    const workDir = makeTempDir('mcp-kit-sync-check-');
    const pluginDir = path.join(workDir, 'plugin');
    const emptyDir = path.join(workDir, 'empty-plugin');
    fs.mkdirSync(pluginDir, { recursive: true });
    fs.mkdirSync(emptyDir, { recursive: true });

    try {
      const syncRes = await runSyncLauncher([pluginDir]);
      assert.equal(syncRes.code, 0, `sync failed: ${syncRes.stderr}`);

      const launcherFile = path.join(pluginDir, 'bin', 'launch.mjs');
      assert.ok(fs.existsSync(launcherFile));

      // --check with plugin directory
      const checkDirOk = await runSyncLauncher(['--check', pluginDir]);
      assert.equal(checkDirOk.code, 0, `--check <plugin-dir> failed: ${checkDirOk.stderr}`);
      assert.match(checkDirOk.stdout, /^OK:/);
      assert.ok(checkDirOk.stdout.includes(launcherFile));

      // --check with direct file path
      const checkFileOk = await runSyncLauncher(['--check', launcherFile]);
      assert.equal(checkFileOk.code, 0, `--check <file-path> failed: ${checkFileOk.stderr}`);
      assert.match(checkFileOk.stdout, /^OK:/);
      assert.ok(checkFileOk.stdout.includes(launcherFile));

      // --check with directory missing bin/launch.mjs fails cleanly (no EISDIR)
      const checkMissingDir = await runSyncLauncher(['--check', emptyDir]);
      assert.equal(checkMissingDir.code, 1);
      assert.match(checkMissingDir.stderr, /Target launcher file not found/);
      assert.doesNotMatch(checkMissingDir.stderr, /EISDIR/);

      // Introduce drift and verify both directory and file forms fail cleanly
      fs.appendFileSync(launcherFile, '\n// drifted\n', 'utf8');

      const checkDirDrift = await runSyncLauncher(['--check', pluginDir]);
      assert.equal(checkDirDrift.code, 1);
      assert.match(checkDirDrift.stderr, /Launcher drift detected/);
      assert.doesNotMatch(checkDirDrift.stderr, /EISDIR/);

      const checkFileDrift = await runSyncLauncher(['--check', launcherFile]);
      assert.equal(checkFileDrift.code, 1);
      assert.match(checkFileDrift.stderr, /Launcher drift detected/);
    } finally {
      fs.rmSync(workDir, { recursive: true, force: true });
    }
  });
});
