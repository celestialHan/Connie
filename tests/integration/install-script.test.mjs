import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import { constants } from 'node:fs';
import { access, mkdir, mkdtemp, readFile, readdir, realpath, rm, symlink, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { after, test } from 'node:test';

const exec = promisify(execFile);
const repo = fileURLToPath(new URL('../../', import.meta.url));
const installer = join(repo, 'scripts/install.sh');
const version = 'v0.1.0';
const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
const asset = `connie-${version}-${process.platform}-${arch}.tar.gz`;

const releaseDir = await mkdtemp(join(tmpdir(), 'connie-native-release-'));
after(() => rm(releaseDir, { recursive: true, force: true }));
let release;
async function fixture(t) {
  release ??= exec(join(repo, 'scripts/build-release.sh'), [process.platform + '/' + arch, version, releaseDir],
    { cwd: repo });
  await release;
  const root = await mkdtemp(join(await realpath(tmpdir()), 'connie-installer-test-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  const state = join(root, "user's Connie");
  const tools = join(root, 'path');
  await mkdir(tools);
  for (const name of ['sh', 'uname', 'awk', 'curl', 'mktemp', 'tar', 'gzip', 'cmp', 'sed',
    'chmod', 'mkdir', 'mv', 'rm', 'rmdir', 'cp', 'dirname']) {
    const { stdout } = await exec('sh', ['-c', 'command -v "$1"', 'sh', name]);
    await symlink(stdout.trim(), join(tools, name));
  }
  let checksumTool = 'sha256sum';
  let checksumPath;
  try {
    checksumPath = (await exec('sh', ['-c', 'command -v sha256sum'])).stdout.trim();
  } catch {
    checksumTool = 'shasum';
    checksumPath = (await exec('sh', ['-c', 'command -v shasum'])).stdout.trim();
  }
  await symlink(checksumPath, join(tools, checksumTool));
  const env = { HOME: root, CONNIE_HOME: state, CONNIE_VERSION: version, TMPDIR: root, PATH: tools };
  const archive = join(releaseDir, asset);
  const bytes = await readFile(archive);
  const hash = createHash('sha256').update(bytes).digest('hex');
  assert.equal(await readFile(archive + '.sha256', 'utf8'), `${hash}  ${asset}\n`);
  return { root, state, env, archive, bytes, hash };
}

async function mockRelease(t, f, { tampered = false } = {}) {
  const sums = `${'0'.repeat(64)}  connie-${version}-other-target.tar.gz\r\n${f.hash}  ${asset}\r\n`;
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
    if (!['EPERM', 'EACCES'].includes(error.code) || process.env.CI) throw error;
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
  const { stdout } = await exec('sh', ['-c', pathCommand + '\ncommand -v connie && connie version'], { env: f.env });
  assert.equal(stdout, entry + '\n' + version + '\n');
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
      CONNIE_ALLOW_INSECURE_LOOPBACK: allow };
    const result = await pipeInstaller(env);
    assert.equal(result.code, 2, base);
    assert.match(result.stderr, /CONNIE_RELEASE_BASE_URL must use HTTPS/, base);
  }
});

test('a duplicate installation preserves the installed binary', async t => {
  const f = await fixture(t);
  const args = [installer, f.archive, f.hash];
  const { stdout } = await exec('sh', args, { env: f.env });
  const entry = stdout.trim();
  assert.deepEqual((await readdir(dirname(entry))).sort(), ['SHA256SUMS', 'connie', 'release.json']);
  assert.equal((await exec(entry, ['version'], { env: f.env })).stdout.trim(), version);
  await assert.rejects(exec('sh', args, { env: f.env }), { code: 4 });
  assert.equal((await exec(entry, ['version'], { env: f.env })).stdout.trim(), version);
});

test('workflow, builder and WSL installer use the four native release targets', async () => {
  const [workflow, builder, powershell] = await Promise.all(
    ['.github/workflows/release.yml', 'scripts/build-release.sh', 'scripts/install.ps1']
      .map(file => readFile(join(repo, file), 'utf8')),
  );
  const targets = /for target in (.*); do/.exec(workflow)[1].split(' ');
  assert.deepEqual(targets, ['darwin/amd64', 'darwin/arm64', 'linux/amd64', 'linux/arm64']);
  assert.match(builder, /CGO_ENABLED=0/);
  assert.match(builder, /\.\/server\/cmd\/connie\)/);
  assert.match(powershell, /wsl\.exe --exec/);
  assert.match(powershell, /scripts\/install\.sh/);
});
