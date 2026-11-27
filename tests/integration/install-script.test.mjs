import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import { constants } from 'node:fs';
import { access, chmod, cp, mkdir, mkdtemp, readFile, readdir, realpath, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { test } from 'node:test';

const exec = promisify(execFile);
const repo = fileURLToPath(new URL('../../', import.meta.url));
const installer = join(repo, 'scripts/install.sh');
const version = 'v0.1.0';
const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
const asset = `connie-${version}-${process.platform}-${arch}.tar.gz`;

async function fixture(t) {
  const root = await mkdtemp(join(await realpath(tmpdir()), 'connie-installer-test-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  const stage = join(root, 'stage');
  const state = join(root, "user's Connie");
  const env = {
    ...process.env,
    CONNIE_HOME: state,
    CONNIE_VERSION: version,
    TMPDIR: root,
    PATH: dirname(process.execPath) + ':' + process.env.PATH,
  };
  await mkdir(stage);
  for (const directory of ['local', 'contracts', 'skills/collab']) {
    await cp(join(repo, directory), join(stage, directory), { recursive: true });
  }
  for (const [source, target] of [
    ['scripts/connie', 'connie'],
    ['scripts/install.sh', 'install.sh'],
    ['scripts/release-manifest.mjs', 'release-manifest.mjs'],
    ['tests/integration/real-codex-l2.mjs', 'tests/integration/real-codex-l2.mjs'],
    ['package.json', 'package.json'],
    ['package-lock.json', 'package-lock.json'],
  ]) {
    await mkdir(dirname(join(stage, target)), { recursive: true });
    await cp(join(repo, source), join(stage, target));
  }
  await chmod(join(stage, 'connie'), 0o755);
  await mkdir(join(stage, 'bin'));
  await writeFile(join(stage, 'bin/connie-server'), 'fixture', { mode: 0o755 });
  await mkdir(join(stage, 'node_modules/pino'), { recursive: true });
  await writeFile(join(stage, 'node_modules/pino/package.json'), '{}');
  await writeFile(join(stage, 'release.json'), JSON.stringify({
    schema_version: 1,
    version,
    target: process.platform + '/' + arch,
  }));
  await exec(process.execPath, [join(stage, 'release-manifest.mjs'), 'create', stage]);
  const archive = join(root, asset);
  await exec('tar', ['-czf', archive, '-C', stage, '.']);
  const bytes = await readFile(archive);
  const hash = createHash('sha256').update(bytes).digest('hex');
  return { root, state, env, archive, bytes, hash };
}

async function mockRelease(t, f, { tampered = false } = {}) {
  const sums = `${'0'.repeat(64)}  connie-${version}-windows-amd64.zip\r\n${f.hash}  ${asset}\r\n`;
  const bytes = tampered ? Buffer.concat([f.bytes, Buffer.from('tampered')]) : f.bytes;
  const paths = [];
  const server = createServer((req, res) => {
    paths.push(req.url);
    if (req.url === '/download/SHA256SUMS.txt') {
      res.end(sums);
    } else if (req.url === '/download/' + asset) {
      res.end(bytes);
    } else {
      res.writeHead(404).end();
    }
  });
  const ready = once(server, 'listening');
  f.env.CONNIE_ALLOW_INSECURE_LOOPBACK = '1';
  server.listen(0, '127.0.0.1');
  try {
    await ready;
  } catch (error) {
    if (error.code !== 'EPERM' || process.env.CI) throw error;
    t.diagnostic('Loopback listen denied by the sandbox. Using a fixture curl command for the two downloads.');
    const files = join(f.root, 'download');
    await mkdir(files);
    await writeFile(join(files, 'SHA256SUMS.txt'), sums);
    await writeFile(join(files, asset), bytes);
    const tools = join(f.root, 'tools');
    await mkdir(tools);
    await writeFile(join(tools, 'curl'), `#!/bin/sh
set -eu
while [ "$#" -gt 3 ]; do shift; done
case "$1" in
  http://127.0.0.1:12345/download/SHA256SUMS.txt|http://127.0.0.1:12345/download/${asset}) ;;
  *) exit 2 ;;
esac
[ "$2" = -o ]
cp "$CONNIE_TEST_DOWNLOADS/\${1##*/}" "$3"
`, { mode: 0o755 });
    f.env.PATH = tools + ':' + f.env.PATH;
    f.env.CONNIE_TEST_DOWNLOADS = files;
    f.env.CONNIE_RELEASE_BASE_URL = 'http://127.0.0.1:12345/download/';
    return;
  }
  t.after(() => new Promise((resolve, reject) => {
    server.close(err => err ? reject(err) : resolve());
    server.closeAllConnections();
  }));
  f.env.CONNIE_RELEASE_BASE_URL = 'http://127.0.0.1:' + server.address().port + '/download/';
  return paths;
}

async function pipeInstaller(env) {
  const child = spawn('sh', [], { env });
  const stdout = [];
  const stderr = [];
  child.stdout.on('data', data => stdout.push(data));
  child.stderr.on('data', data => stderr.push(data));
  const done = once(child, 'close');
  child.stdin.end(await readFile(installer));
  const [code] = await done;
  return { code, stdout: Buffer.concat(stdout).toString(), stderr: Buffer.concat(stderr).toString() };
}

test('sh via stdin installs the matching latest GitHub asset and prints a usable PATH', async t => {
  const f = await fixture(t);
  delete f.env.CONNIE_VERSION;
  const paths = await mockRelease(t, f);
  const result = await pipeInstaller(f.env);
  assert.equal(result.code, 0, result.stderr);
  if (paths) assert.deepEqual(paths, ['/download/SHA256SUMS.txt', '/download/' + asset]);
  const entry = join(f.state, 'bin', version, 'connie');
  await access(entry, constants.X_OK);
  assert.match(result.stdout, /connie up/);
  const pathCommand = result.stdout.split('\n').find(line => line.startsWith('  export PATH='));
  const { stdout } = await exec('sh', ['-c', pathCommand + '\ncommand -v connie'], { env: f.env });
  assert.equal(stdout.trim(), entry);
  assert.equal((await readdir(f.root)).some(name => name.startsWith('connie-download-')), false);
});

test('a tampered pinned release is rejected and temporary downloads are removed', async t => {
  const f = await fixture(t);
  const paths = await mockRelease(t, f, { tampered: true });
  const result = await pipeInstaller(f.env);
  assert.equal(result.code, 3);
  assert.match(result.stderr, /SHA256 mismatch/);
  if (paths) assert.deepEqual(paths, ['/download/SHA256SUMS.txt', '/download/' + asset]);
  await assert.rejects(access(f.state), { code: 'ENOENT' });
  assert.equal((await readdir(f.root)).some(name => name.startsWith('connie-download-')), false);
});

test('local archive installs with both the original default and explicit installation root', async t => {
  const f = await fixture(t);
  const custom = join(f.root, 'custom');
  for (const [args, destination] of [[[], join(f.state, 'bin')], [[custom], custom]]) {
    const { stdout, stderr } = await exec('sh', [installer, f.archive, f.hash, ...args], { env: f.env });
    const entry = join(destination, version, 'connie');
    assert.equal(stderr, '');
    assert.equal(stdout, entry + '\n');
    await access(entry, constants.X_OK);
  }
});

const rejectedBases = [
  [undefined, 'http://127.0.0.1:12345/download'],
  [undefined, 'http://localhost/download'],
  [undefined, 'http://[::1]:12345/download'],
  [undefined, 'http://example.invalid/download'],
  ['1', 'http://example.invalid/download'],
  ['1', 'http://127.0.0.1.example.invalid/download'],
  ['1', 'http://localhost@example.invalid/download'],
  ['1', 'http://127.1/download'],
  [undefined, 'file:///tmp/releases'],
  ['1', 'file:///tmp/releases'],
];

test('shell installer rejects insecure release bases before downloading', async () => {
  for (const [allow, base] of rejectedBases) {
    const env = { ...process.env, CONNIE_VERSION: version, CONNIE_RELEASE_BASE_URL: base,
      CONNIE_ALLOW_INSECURE_LOOPBACK: allow, PATH: dirname(process.execPath) + ':' + process.env.PATH };
    const result = await pipeInstaller(env);
    assert.equal(result.code, 2, base);
    assert.match(result.stderr, /CONNIE_RELEASE_BASE_URL must use HTTPS/, base);
  }
});

test('PowerShell installer rejects insecure release bases before invoking WSL', async t => {
  const powershell = process.platform === 'win32' ? 'powershell.exe' : 'pwsh';
  try {
    await exec(powershell, ['-NoProfile', '-Command', 'exit 0']);
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
    t.skip('PowerShell is unavailable');
    return;
  }
  for (const [allow, base] of rejectedBases) {
    const env = { ...process.env, CONNIE_VERSION: version, CONNIE_RELEASE_BASE_URL: base,
      CONNIE_ALLOW_INSECURE_LOOPBACK: allow };
    await assert.rejects(exec(powershell, ['-NoProfile', '-File', join(repo, 'scripts/install.ps1')], { env }),
      error => error.code === 1 && /CONNIE_RELEASE_BASE_URL must use HTTPS/.test(error.stderr), base);
  }
});

test('WSL retry reuses only a matching, verified installation', async t => {
  const f = await fixture(t);
  const args = [installer, f.archive, f.hash];
  const env = { ...f.env, CONNIE_RESUME_WSL_INSTALL: '1' };
  const { stdout } = await exec('sh', args, { env });
  assert.equal((await exec('sh', args, { env })).stdout, stdout);
  await assert.rejects(exec('sh', args, { env: { ...env, CONNIE_RESUME_WSL_INSTALL: '0' } }), { code: 4 });
  await writeFile(stdout.trim(), 'changed');
  await assert.rejects(exec('sh', args, { env }), { code: 4 });
  assert.equal(await readFile(stdout.trim(), 'utf8'), 'changed');
});

test('workflow and installers agree on targets, asset names, checksums and GitHub routes', async () => {
  const [workflow, builder, shell, powershell, cmd, manifest] = await Promise.all(
    ['.github/workflows/release.yml', 'scripts/build-release.sh', 'scripts/install.sh', 'scripts/install.ps1',
      'scripts/connie.cmd', 'scripts/release-manifest.mjs'].map(file => readFile(join(repo, file), 'utf8')),
  );
  const targets = workflow.match(/for target in (.+); do/)[1].split(' ');
  assert.deepEqual(targets, ['darwin/amd64', 'darwin/arm64', 'linux/amd64', 'linux/arm64', 'windows/amd64', 'windows/arm64']);
  for (const target of targets) assert(builder.includes(target), target);
  assert.match(builder, /connie-\$version-windows-\$\{target#\*\/\}\.zip/);
  assert.match(builder, /python3 -m zipfile -c "\$name" connie\.cmd install\.sh connie-wsl\.tar\.gz connie-wsl\.tar\.gz\.sha256/);
  assert.match(cmd, /wsl\.exe --exec \/bin\/sh -l "@CONNIE_LINUX_ENTRY@"/);
  assert.match(powershell, /"connie-\$release\$suffix"/);
  assert.match(powershell, /"-windows-\$arch\.zip"/);
  assert.match(powershell, /Get-FileHash .* -Algorithm SHA256/);
  assert.match(powershell, /\{64\}\) {2}\(connie-/);
  assert.match(shell, /\{64\}\) {2}\(connie-/);
  assert.match(manifest, /digest\(path\) \+ '  ' \+ path/);
  assert.match(workflow, /cat \.\/\*\.sha256 > SHA256SUMS\.txt/);
  assert.match(workflow, /GH_REPO: \$\{\{ github.repository \}\}/);
  assert.match(workflow, /gh release create "\$TAG" \.\/\*\.tar\.gz \.\/\*\.zip \.\/\*\.sha256 SHA256SUMS\.txt/);
  for (const script of [shell, powershell]) {
    for (const value of ['https://github.com/$repo/releases/$route', 'latest/download', 'download/$release',
      'SHA256SUMS.txt', 'CONNIE_VERSION', 'CONNIE_REPO', 'CONNIE_RELEASE_BASE_URL']) {
      assert(script.includes(value), value);
    }
  }
});
