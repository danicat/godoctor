import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

const execFileAsync = promisify(execFile);

import {
  buildAugmentedEnv,
  ensureBinary,
  isUnexpandedPlaceholder,
  parseChecksums,
  pruneOldBinaries,
  resolveCacheDir,
  resolvePlatform,
  sanitizeChildArgs,
  sanitizeChildEnv,
} from './launch.mjs';

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const REAL_LAUNCH_PATH = path.join(REPO_ROOT, 'bin', 'launch.mjs');
const REAL_PLUGIN_JSON_PATH = path.join(REPO_ROOT, 'plugin.json');

function sha256(buf) {
  return crypto.createHash('sha256').update(buf).digest('hex');
}

function makeTempDir(prefix = 'godoctor-launch-test-') {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix));
}

function chmodRecursive(targetPath, modeFn) {
  const stat = fs.lstatSync(targetPath);
  if (stat.isDirectory()) {
    // When making writable, chmod directory first so we can traverse children.
    if (modeFn.isRestore) {
      fs.chmodSync(targetPath, modeFn(stat));
    }
    for (const entry of fs.readdirSync(targetPath)) {
      chmodRecursive(path.join(targetPath, entry), modeFn);
    }
    if (!modeFn.isRestore) {
      fs.chmodSync(targetPath, modeFn(stat));
    }
  } else if (stat.isFile()) {
    fs.chmodSync(targetPath, modeFn(stat));
  }
}

function stripWriteRecursive(rootDir) {
  const fn = (stat) => stat.mode & ~0o222;
  fn.isRestore = false;
  chmodRecursive(rootDir, fn);
}

function restoreWriteRecursive(rootDir) {
  const fn = (stat) => stat.mode | (stat.isDirectory() ? 0o700 : 0o600);
  fn.isRestore = true;
  chmodRecursive(rootDir, fn);
}

async function startMockReleaseServer(routes) {
  const hits = [];
  const server = http.createServer((req, res) => {
    hits.push(req.url);
    const handler = routes[req.url];
    if (!handler) {
      res.writeHead(404, { 'Content-Type': 'text/plain' });
      res.end('Not Found');
      return;
    }
    if (typeof handler === 'function') {
      handler(req, res);
      return;
    }
    res.writeHead(handler.status ?? 200, { 'Content-Type': handler.contentType ?? 'application/octet-stream' });
    res.end(handler.body);
  });

  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const { port } = server.address();
  return {
    baseUrl: `http://127.0.0.1:${port}`,
    hits,
    close: () => new Promise((resolve) => server.close(resolve)),
  };
}

describe('isUnexpandedPlaceholder', () => {
  it('detects blank values and strings containing ${ or }', () => {
    assert.equal(isUnexpandedPlaceholder(undefined), true);
    assert.equal(isUnexpandedPlaceholder(null), true);
    assert.equal(isUnexpandedPlaceholder(''), true);
    assert.equal(isUnexpandedPlaceholder('   '), true);
    assert.equal(isUnexpandedPlaceholder('${PLUGIN_DATA}'), true);
    assert.equal(isUnexpandedPlaceholder('${PLUGIN_DATA}/sub'), true);
    assert.equal(isUnexpandedPlaceholder('${GODOCTOR_DATA_DIR}'), true);
    assert.equal(isUnexpandedPlaceholder('partial}brace'), true);
    assert.equal(isUnexpandedPlaceholder('/tmp/godoctor-data'), false);
    assert.equal(isUnexpandedPlaceholder('C:\\Users\\Alice\\AppData\\Local\\godoctor'), false);
  });
});

describe('resolveCacheDir', () => {
  it('enforces exact precedence: --data-dir > PLUGIN_DATA > GODOCTOR_DATA_DIR > OS cache', () => {
    assert.equal(
      resolveCacheDir({
        argv: ['mcp', '--data-dir', '/tmp/arg-data'],
        env: { PLUGIN_DATA: '/tmp/env-data', GODOCTOR_DATA_DIR: '/tmp/gd-data' },
      }),
      path.join('/tmp/arg-data', 'bin'),
    );
    assert.equal(
      resolveCacheDir({
        argv: ['mcp', '--data-dir=/tmp/eq-data'],
        env: { PLUGIN_DATA: '/tmp/env-data', GODOCTOR_DATA_DIR: '/tmp/gd-data' },
      }),
      path.join('/tmp/eq-data', 'bin'),
    );
    // Legacy underscore spelling is NOT supported.
    assert.equal(
      resolveCacheDir({
        argv: ['mcp', '--data_dir', '/tmp/underscore-data'],
        env: { PLUGIN_DATA: '/tmp/env-data' },
      }),
      path.join('/tmp/env-data', 'bin'),
    );
  });

  it('falls through unexpanded placeholders across --data-dir, PLUGIN_DATA, and GODOCTOR_DATA_DIR', () => {
    assert.equal(
      resolveCacheDir({
        argv: ['mcp', '--data-dir', '${PLUGIN_DATA}'],
        env: { PLUGIN_DATA: '/var/lib/plugin-data', GODOCTOR_DATA_DIR: '/var/lib/gd-data' },
      }),
      path.join('/var/lib/plugin-data', 'bin'),
    );
    assert.equal(
      resolveCacheDir({
        argv: ['mcp', '--data-dir=${PLUGIN_DATA}'],
        env: { PLUGIN_DATA: '${PLUGIN_DATA}', GODOCTOR_DATA_DIR: '/var/lib/gd-data' },
      }),
      path.join('/var/lib/gd-data', 'bin'),
    );
    assert.equal(
      resolveCacheDir({
        argv: ['mcp'],
        env: { PLUGIN_DATA: '   ', GODOCTOR_DATA_DIR: '/var/lib/gd-data' },
      }),
      path.join('/var/lib/gd-data', 'bin'),
    );
  });

  it('falls back to OS user cache directories and never uses os.tmpdir()', () => {
    const macDir = resolveCacheDir({
      argv: ['mcp', '--data-dir', '${PLUGIN_DATA}'],
      env: { PLUGIN_DATA: '${PLUGIN_DATA}', GODOCTOR_DATA_DIR: '${GODOCTOR_DATA_DIR}' },
      platform: 'darwin',
      homeDir: '/Users/alice',
    });
    assert.equal(macDir, path.join('/Users/alice', 'Library', 'Caches', 'godoctor', 'bin'));
    assert.ok(!macDir.startsWith(os.tmpdir()));

    const linuxDefault = resolveCacheDir({
      argv: [],
      env: { XDG_CACHE_HOME: '${XDG_CACHE_HOME}' },
      platform: 'linux',
      homeDir: '/home/alice',
    });
    assert.equal(linuxDefault, path.join('/home/alice', '.cache', 'godoctor', 'bin'));
    assert.ok(!linuxDefault.startsWith(os.tmpdir()));

    const linuxXdg = resolveCacheDir({
      argv: [],
      env: { XDG_CACHE_HOME: '/custom/cache' },
      platform: 'linux',
      homeDir: '/home/alice',
    });
    assert.equal(linuxXdg, path.join('/custom/cache', 'godoctor', 'bin'));

    const winDir = resolveCacheDir({
      argv: [],
      env: { LOCALAPPDATA: 'C:\\Users\\Alice\\AppData\\Local' },
      platform: 'win32',
      homeDir: 'C:\\Users\\Alice',
    });
    assert.equal(winDir, path.join('C:\\Users\\Alice\\AppData\\Local', 'godoctor', 'Cache', 'bin'));

    const winFallback = resolveCacheDir({
      argv: [],
      env: { LOCALAPPDATA: '${LOCALAPPDATA}' },
      platform: 'win32',
      homeDir: 'C:\\Users\\Alice',
    });
    assert.equal(
      winFallback,
      path.join('C:\\Users\\Alice', 'AppData', 'Local', 'godoctor', 'Cache', 'bin'),
    );
  });
});

describe('sanitizeChildArgs and sanitizeChildEnv', () => {
  it('drops --data-dir with unexpanded placeholders or blanks while keeping valid flags', () => {
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--data-dir', '${PLUGIN_DATA}', '--verbose']),
      ['mcp', '--verbose'],
    );
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--data-dir=${PLUGIN_DATA}', '--verbose']),
      ['mcp', '--verbose'],
    );
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--data-dir', '   ', '--data-dir=']),
      ['mcp'],
    );
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--data-dir', '/tmp/valid-data', '--verbose']),
      ['mcp', '--data-dir', '/tmp/valid-data', '--verbose'],
    );
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--data-dir=/tmp/valid-data']),
      ['mcp', '--data-dir=/tmp/valid-data'],
    );
    assert.deepEqual(
      sanitizeChildArgs(['mcp', '--', '--data-dir', '${PLUGIN_DATA}']),
      ['mcp', '--', '--data-dir', '${PLUGIN_DATA}'],
    );
  });

  it('strips unexpanded PLUGIN_DATA and GODOCTOR_DATA_DIR from child env', () => {
    const cleaned = sanitizeChildEnv({
      PLUGIN_DATA: '${PLUGIN_DATA}',
      GODOCTOR_DATA_DIR: '${GODOCTOR_DATA_DIR}',
      KEEP: 'yes',
    });
    assert.equal('PLUGIN_DATA' in cleaned, false);
    assert.equal('GODOCTOR_DATA_DIR' in cleaned, false);
    assert.equal(cleaned.KEEP, 'yes');

    const preserved = sanitizeChildEnv({
      PLUGIN_DATA: '/var/lib/godoctor',
      GODOCTOR_DATA_DIR: '   ',
      KEEP: 'yes',
    });
    assert.equal(preserved.PLUGIN_DATA, '/var/lib/godoctor');
    assert.equal('GODOCTOR_DATA_DIR' in preserved, false);
    assert.equal(preserved.KEEP, 'yes');
  });
});

describe('buildAugmentedEnv', () => {
  it('prepends deduplicated Go and Homebrew bin paths on Unix', () => {
    const result = buildAugmentedEnv(
      { PATH: '/usr/local/bin:/usr/bin:/bin:/opt/homebrew/bin', FOO: 'bar' },
      { platform: 'darwin', homeDir: '/Users/dev' },
    );
    assert.equal(result.FOO, 'bar');
    assert.deepEqual(result.PATH.split(':'), [
      '/Users/dev/go/bin',
      '/Users/dev/homebrew/bin',
      '/opt/homebrew/bin',
      '/usr/local/go/bin',
      '/usr/local/bin',
      '/usr/bin',
      '/bin',
    ]);
  });

  it('leaves PATH untouched on Windows while sanitizing unexpanded data-dir env vars', () => {
    const result = buildAugmentedEnv(
      {
        PATH: 'C:\\Windows\\System32;C:\\Go\\bin',
        PLUGIN_DATA: '${PLUGIN_DATA}',
        GODOCTOR_DATA_DIR: 'C:\\Users\\dev\\godoctor',
      },
      { platform: 'win32', homeDir: 'C:\\Users\\dev' },
    );
    assert.equal(result.PATH, 'C:\\Windows\\System32;C:\\Go\\bin');
    assert.equal('PLUGIN_DATA' in result, false);
    assert.equal(result.GODOCTOR_DATA_DIR, 'C:\\Users\\dev\\godoctor');
  });
});

describe('parseChecksums', () => {
  it('parses sha256sum lines including binary markers, comments, and ./ prefixes', () => {
    const hashA = 'a'.repeat(64);
    const hashB = 'B'.repeat(64);
    const text = [
      '# Release checksums',
      '',
      `${hashA}  godoctor-darwin-arm64`,
      `${hashB} *./godoctor-windows-amd64.exe`,
      'not-a-valid-line',
    ].join('\n');

    const map = parseChecksums(text);
    assert.equal(map.size, 2);
    assert.equal(map.get('godoctor-darwin-arm64'), hashA);
    assert.equal(map.get('godoctor-windows-amd64.exe'), 'b'.repeat(64));
  });
});

describe('pruneOldBinaries', () => {
  it('removes older godoctor-v* binaries while keeping the active binary and unrelated files', () => {
    const dir = makeTempDir('godoctor-prune-');
    try {
      fs.writeFileSync(path.join(dir, 'godoctor-v0.32.0-darwin-arm64'), 'old1');
      fs.writeFileSync(path.join(dir, 'godoctor-v0.33.0-darwin-arm64'), 'old2');
      fs.writeFileSync(path.join(dir, 'godoctor-v0.34.0-darwin-arm64'), 'current');
      fs.writeFileSync(path.join(dir, 'keep-me.txt'), 'note');

      const pruned = pruneOldBinaries(dir, 'godoctor-v0.34.0-darwin-arm64');
      assert.deepEqual(pruned.sort(), [
        'godoctor-v0.32.0-darwin-arm64',
        'godoctor-v0.33.0-darwin-arm64',
      ]);
      assert.deepEqual(fs.readdirSync(dir).sort(), [
        'godoctor-v0.34.0-darwin-arm64',
        'keep-me.txt',
      ]);
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
    }
  });

  it('ignores ENOENT, EBUSY, and EPERM during unlink', () => {
    const errors = {
      'godoctor-v0.1.0-linux-amd64': Object.assign(new Error('gone'), { code: 'ENOENT' }),
      'godoctor-v0.2.0-linux-amd64': Object.assign(new Error('busy'), { code: 'EBUSY' }),
      'godoctor-v0.3.0-linux-amd64': Object.assign(new Error('perm'), { code: 'EPERM' }),
    };

    const pruned = pruneOldBinaries('/fake/cache', 'godoctor-v0.34.0-linux-amd64', {
      readdirSync: () => [
        'godoctor-v0.1.0-linux-amd64',
        'godoctor-v0.2.0-linux-amd64',
        'godoctor-v0.3.0-linux-amd64',
        'godoctor-v0.4.0-linux-amd64',
        'godoctor-v0.34.0-linux-amd64',
      ],
      unlinkSync: (fullPath) => {
        const base = path.basename(fullPath);
        if (errors[base]) throw errors[base];
      },
    });

    assert.deepEqual(pruned, ['godoctor-v0.4.0-linux-amd64']);
  });
});

describe('ensureBinary download, verification, and rename races', () => {
  it('refuses unverified bytes and leaves zero temp files on checksum mismatch', async () => {
    const tmpRoot = makeTempDir('godoctor-root-');
    const tmpData = makeTempDir('godoctor-data-');
    const { goOs, goArch, ext } = resolvePlatform();
    const assetName = `godoctor-${goOs}-${goArch}${ext}`;
    const badBytes = Buffer.from('#!/bin/sh\necho tampered\n');
    const wrongHash = '0'.repeat(64);

    fs.writeFileSync(
      path.join(tmpRoot, 'plugin.json'),
      JSON.stringify({
        name: 'godoctor',
        version: '0.34.0',
        repository: 'https://github.com/danicat/godoctor',
      }),
    );

    const server = await startMockReleaseServer({
      '/checksums.txt': { body: `${wrongHash}  ${assetName}\n`, contentType: 'text/plain' },
      [`/${assetName}`]: { body: badBytes },
    });

    const stderrChunks = [];
    const stderr = { write: (s) => stderrChunks.push(s) };

    try {
      await assert.rejects(
        () =>
          ensureBinary({
            pluginRoot: tmpRoot,
            argv: ['mcp', '--data-dir', tmpData],
            env: {},
            releaseBaseUrl: server.baseUrl,
            stderr,
          }),
        (err) => {
          assert.match(err.message, /SHA-256 checksum mismatch/);
          assert.match(err.message, /make build/);
          return true;
        },
      );

      const cacheBin = path.join(tmpData, 'bin');
      const remaining = fs.existsSync(cacheBin) ? fs.readdirSync(cacheBin) : [];
      assert.deepEqual(remaining, [], 'no unverified binary or temp files should remain');
    } finally {
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpData, { recursive: true, force: true });
    }
  });

  it('recovers cleanly from concurrent rename races (EEXIST/EPERM/EBUSY) when target matches SHA-256', async () => {
    const tmpRoot = makeTempDir('godoctor-race-root-');
    const tmpData = makeTempDir('godoctor-race-data-');
    const { goOs, goArch, ext } = resolvePlatform();
    const assetName = `godoctor-${goOs}-${goArch}${ext}`;
    const validBytes = Buffer.from('#!/bin/sh\necho verified\n');
    const validHash = sha256(validBytes);

    fs.writeFileSync(
      path.join(tmpRoot, 'plugin.json'),
      JSON.stringify({
        name: 'godoctor',
        version: '0.34.0',
        repository: 'https://github.com/danicat/godoctor',
      }),
    );

    const server = await startMockReleaseServer({
      '/checksums.txt': { body: `${validHash}  ${assetName}\n`, contentType: 'text/plain' },
      [`/${assetName}`]: { body: validBytes },
    });

    try {
      for (const raceCode of ['EEXIST', 'EPERM', 'EBUSY']) {
        const cacheSub = path.join(tmpData, raceCode);
        const resolvedPath = await ensureBinary({
          pluginRoot: tmpRoot,
          argv: ['mcp', '--data-dir', cacheSub],
          env: {},
          releaseBaseUrl: server.baseUrl,
          stderr: { write: () => {} },
          renameImpl: (_tmpPath, targetPath) => {
            // Simulate a concurrent process winning the rename first with the exact same verified bytes.
            fs.writeFileSync(targetPath, validBytes, { mode: 0o755 });
            throw Object.assign(new Error(`simulated ${raceCode}`), { code: raceCode });
          },
        });

        assert.equal(resolvedPath, path.join(cacheSub, 'bin', `godoctor-v0.34.0-${goOs}-${goArch}${ext}`));
        const entries = fs.readdirSync(path.join(cacheSub, 'bin'));
        assert.deepEqual(
          entries,
          [`godoctor-v0.34.0-${goOs}-${goArch}${ext}`],
          `temp file must be cleaned up after ${raceCode} recovery`,
        );
      }
    } finally {
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpData, { recursive: true, force: true });
    }
  });

  it('fails fast with HTTP status, URL, and local build hint on download error', async () => {
    const tmpRoot = makeTempDir('godoctor-404-root-');
    const tmpData = makeTempDir('godoctor-404-data-');
    fs.writeFileSync(
      path.join(tmpRoot, 'plugin.json'),
      JSON.stringify({
        name: 'godoctor',
        version: '0.34.0',
        repository: 'https://github.com/danicat/godoctor',
      }),
    );
    const server = await startMockReleaseServer({});

    try {
      await assert.rejects(
        () =>
          ensureBinary({
            pluginRoot: tmpRoot,
            argv: ['mcp', '--data-dir', tmpData],
            env: {},
            releaseBaseUrl: server.baseUrl,
            stderr: { write: () => {} },
          }),
        (err) => {
          assert.match(err.message, /HTTP 404/);
          assert.match(err.message, /checksums\.txt/);
          assert.match(err.message, /make build/);
          return true;
        },
      );
    } finally {
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpData, { recursive: true, force: true });
    }
  });
});

describe('read-only PLUGIN_ROOT smoke tests', () => {
  it('(a) runs local dev binary in read-only PLUGIN_ROOT/bin/ with zero network traffic and zero writes', async () => {
    if (process.platform === 'win32') return;

    const tmpRoot = makeTempDir('godoctor-ro-local-root-');
    const tmpData = makeTempDir('godoctor-ro-local-data-');
    const server = await startMockReleaseServer({});

    try {
      fs.mkdirSync(path.join(tmpRoot, 'bin'), { recursive: true });
      fs.copyFileSync(REAL_PLUGIN_JSON_PATH, path.join(tmpRoot, 'plugin.json'));
      fs.copyFileSync(REAL_LAUNCH_PATH, path.join(tmpRoot, 'bin', 'launch.mjs'));

      const localStub = path.join(tmpRoot, 'bin', 'godoctor');
      fs.writeFileSync(
        localStub,
        '#!/bin/sh\nprintf \'{"source":"local-dev","args":"%s"}\\n\' "$*"\n',
        { mode: 0o755 },
      );
      fs.chmodSync(localStub, 0o755);

      stripWriteRecursive(tmpRoot);

      const { stdout } = await execFileAsync(
        process.execPath,
        [path.join(tmpRoot, 'bin', 'launch.mjs'), 'mcp', '--data-dir', tmpData],
        {
          env: {
            ...process.env,
            PLUGIN_DATA: tmpData,
            GODOCTOR_DATA_DIR: tmpData,
            GODOCTOR_RELEASE_BASE_URL: server.baseUrl,
          },
          encoding: 'utf8',
        },
      );

      const payload = JSON.parse(stdout.trim());
      assert.equal(payload.source, 'local-dev');
      assert.equal(payload.args, `mcp --data-dir ${tmpData}`);
      assert.equal(server.hits.length, 0, 'local dev override must not hit network');
      assert.deepEqual(fs.readdirSync(tmpData), [], 'local dev override must not write to PLUGIN_DATA');
    } finally {
      restoreWriteRecursive(tmpRoot);
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpData, { recursive: true, force: true });
    }
  });

  it('(b) downloads into PLUGIN_DATA/bin under read-only PLUGIN_ROOT, hits cache on re-run, and prunes old versions', async () => {
    if (process.platform === 'win32') return;

    const tmpRoot = makeTempDir('godoctor-ro-dl-root-');
    const tmpData = makeTempDir('godoctor-ro-dl-data-');
    const manifest = JSON.parse(fs.readFileSync(REAL_PLUGIN_JSON_PATH, 'utf8'));
    const version = manifest.version.replace(/^v/, '');
    const { goOs, goArch, ext } = resolvePlatform();
    const assetName = `godoctor-${goOs}-${goArch}${ext}`;
    const expectedCachedName = `godoctor-v${version}-${goOs}-${goArch}${ext}`;
    const oldCachedName = `godoctor-v0.0.1-${goOs}-${goArch}${ext}`;

    const stubScript = Buffer.from(
      '#!/bin/sh\nprintf \'{"source":"downloaded","path":"%s","args":"%s"}\\n\' "$PATH" "$*"\n',
      'utf8',
    );
    const stubHash = sha256(stubScript);

    const server = await startMockReleaseServer({
      '/checksums.txt': { body: `${stubHash}  ${assetName}\n`, contentType: 'text/plain' },
      [`/${assetName}`]: { body: stubScript },
    });

    try {
      fs.mkdirSync(path.join(tmpRoot, 'bin'), { recursive: true });
      fs.copyFileSync(REAL_PLUGIN_JSON_PATH, path.join(tmpRoot, 'plugin.json'));
      fs.copyFileSync(REAL_LAUNCH_PATH, path.join(tmpRoot, 'bin', 'launch.mjs'));

      // Pre-populate an older version in PLUGIN_DATA/bin to verify pruning.
      fs.mkdirSync(path.join(tmpData, 'bin'), { recursive: true });
      fs.writeFileSync(path.join(tmpData, 'bin', oldCachedName), 'stale-binary', { mode: 0o755 });

      stripWriteRecursive(tmpRoot);

      const childEnv = {
        ...process.env,
        PATH: '/usr/bin:/bin',
        PLUGIN_DATA: tmpData,
        GODOCTOR_DATA_DIR: tmpData,
        GODOCTOR_PLUGIN_ROOT: tmpRoot,
        GODOCTOR_RELEASE_BASE_URL: server.baseUrl,
      };
      const launchArgs = [path.join(tmpRoot, 'bin', 'launch.mjs'), 'mcp', '--data-dir', tmpData];

      // Run 1: downloads, verifies, installs into PLUGIN_DATA/bin, prunes old binary.
      const { stdout: stdout1, stderr: stderr1 } = await execFileAsync(process.execPath, launchArgs, {
        env: childEnv,
        encoding: 'utf8',
      });

      const parsed1 = JSON.parse(stdout1.trim());
      assert.equal(parsed1.source, 'downloaded');
      assert.equal(parsed1.args, `mcp --data-dir ${tmpData}`);
      assert.ok(parsed1.path.includes(path.join(os.homedir(), 'go', 'bin')));
      assert.ok(parsed1.path.includes('/opt/homebrew/bin'));
      assert.match(stderr1, /Downloading GoDoctor/);

      assert.deepEqual(server.hits, ['/checksums.txt', `/${assetName}`]);
      assert.deepEqual(fs.readdirSync(path.join(tmpData, 'bin')), [expectedCachedName]);
      assert.deepEqual(fs.readdirSync(path.join(tmpRoot, 'bin')), ['launch.mjs']);

      // Run 2: cache hit without any additional network traffic.
      const { stdout: stdout2 } = await execFileAsync(process.execPath, launchArgs, {
        env: childEnv,
        encoding: 'utf8',
      });
      const parsed2 = JSON.parse(stdout2.trim());
      assert.equal(parsed2.source, 'downloaded');
      assert.equal(server.hits.length, 2, 'second launch must hit cache without network requests');
    } finally {
      restoreWriteRecursive(tmpRoot);
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpData, { recursive: true, force: true });
    }
  });

  it('(c) falls back to OS cache dir and strips unexpanded ${PLUGIN_DATA} from spawned args and env', async () => {
    if (process.platform === 'win32') return;

    const tmpRoot = makeTempDir('godoctor-ro-ph-root-');
    const tmpHome = makeTempDir('godoctor-ro-ph-home-');
    const tmpCwd = makeTempDir('godoctor-ro-ph-cwd-');
    const manifest = JSON.parse(fs.readFileSync(REAL_PLUGIN_JSON_PATH, 'utf8'));
    const version = manifest.version.replace(/^v/, '');
    const { goOs, goArch, ext } = resolvePlatform();
    const assetName = `godoctor-${goOs}-${goArch}${ext}`;
    const expectedCachedName = `godoctor-v${version}-${goOs}-${goArch}${ext}`;

    const stubScript = Buffer.from(
      '#!/bin/sh\nprintf \'{"args":"%s","pluginData":"%s","gdData":"%s"}\\n\' "$*" "${PLUGIN_DATA:-}" "${GODOCTOR_DATA_DIR:-}"\n',
      'utf8',
    );
    const stubHash = sha256(stubScript);

    const server = await startMockReleaseServer({
      '/checksums.txt': { body: `${stubHash}  ${assetName}\n`, contentType: 'text/plain' },
      [`/${assetName}`]: { body: stubScript },
    });

    try {
      fs.mkdirSync(path.join(tmpRoot, 'bin'), { recursive: true });
      fs.copyFileSync(REAL_PLUGIN_JSON_PATH, path.join(tmpRoot, 'plugin.json'));
      fs.copyFileSync(REAL_LAUNCH_PATH, path.join(tmpRoot, 'bin', 'launch.mjs'));
      stripWriteRecursive(tmpRoot);

      const childEnv = {
        ...process.env,
        HOME: tmpHome,
        XDG_CACHE_HOME: '',
        PLUGIN_DATA: '${PLUGIN_DATA}',
        GODOCTOR_DATA_DIR: '${GODOCTOR_DATA_DIR}',
        GODOCTOR_RELEASE_BASE_URL: server.baseUrl,
      };
      const launchArgs = [
        path.join(tmpRoot, 'bin', 'launch.mjs'),
        'mcp',
        '--data-dir',
        '${PLUGIN_DATA}',
      ];

      const { stdout } = await execFileAsync(process.execPath, launchArgs, {
        cwd: tmpCwd,
        env: childEnv,
        encoding: 'utf8',
      });

      const parsed = JSON.parse(stdout.trim());
      assert.equal(parsed.args, 'mcp');
      assert.equal(parsed.pluginData, '');
      assert.equal(parsed.gdData, '');

      const expectedCacheBin = resolveCacheDir({
        argv: [],
        env: {},
        platform: process.platform,
        homeDir: tmpHome,
      });
      assert.deepEqual(fs.readdirSync(expectedCacheBin), [expectedCachedName]);
      assert.deepEqual(
        fs.readdirSync(tmpCwd),
        [],
        'must never create a literal ${PLUGIN_DATA} directory in CWD',
      );
    } finally {
      restoreWriteRecursive(tmpRoot);
      await server.close();
      fs.rmSync(tmpRoot, { recursive: true, force: true });
      fs.rmSync(tmpHome, { recursive: true, force: true });
      fs.rmSync(tmpCwd, { recursive: true, force: true });
    }
  });
});
