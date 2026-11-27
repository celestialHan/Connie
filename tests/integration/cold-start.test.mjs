import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { access, chmod, cp, lstat, mkdir, mkdtemp, readFile, readdir, realpath, rename, rm, symlink, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { test } from 'node:test';

if (process.env.CONNIE_BIN !== undefined && !process.env.CONNIE_BIN.trim()) {
  throw new Error('CONNIE_BIN was explicitly set but is empty');
}

const exec = promisify(execFile);
const release = process.env.CONNIE_RELEASE_DIR;
const candidate = process.env.CONNIE_BIN ? resolve(process.env.CONNIE_BIN) : undefined;
const legacyRoot = release ? resolve(release) : fileURLToPath(new URL('../..', import.meta.url));
const skip = !release && !candidate && 'Set CONNIE_RELEASE_DIR or CONNIE_BIN to the candidate.';
const secret = 'SYNTHETIC-SECRET-D5-91';
const hash = value => createHash('sha256').update(value).digest('hex');

function closeServer(server) {
  return new Promise((resolve, reject) => {
    server.close(error => {
      if (error && error.code !== 'ERR_SERVER_NOT_RUNNING') reject(error);
      else resolve();
    });
    server.closeAllConnections();
  });
}

async function listener(t, port = 0) {
  const server = createServer((_, res) => {
    res.setHeader('Content-Type', 'application/json');
    res.end('{"ok":true}');
  });
  t.after(() => closeServer(server));
  const listening = once(server, 'listening');
  server.listen(port, '127.0.0.1');
  await listening;
  return { server, port: server.address().port };
}

async function fixture(t, { copyRelease = false } = {}) {
  const root = await mkdtemp(join(await realpath(tmpdir()), 'cu-'));
  const home = join(root, 'home');
  const path = join(root, 'path');
  const state = join(root, 'state');
  const bin = copyRelease ? join(root, 'release') : await realpath(legacyRoot);
  const command = candidate ?? join(bin, 'connie');
  const commandArgs = args => candidate ?
    [args[0], '--daemon-runtime=node', '--legacy-root', bin, ...args.slice(1)] : args;
  const env = { HOME: home, CONNIE_HOME: state, PATH: path };
  const opts = { env, cwd: root, timeout: 30_000, killSignal: 'SIGKILL' };
  t.after(async () => {
    try {
      const started = await lstat(join(state, 'run')).catch(error => {
        if (error.code !== 'ENOENT') throw error;
      });
      if (started) await exec(command, commandArgs(['stop', '--json']), opts);
    } finally {
      await rm(root, { recursive: true, force: true });
    }
  });
  await Promise.all([mkdir(home, { mode: 0o700 }), mkdir(path, { mode: 0o700 })]);
  await symlink(process.execPath, join(path, 'node'));
  if (copyRelease && release) await cp(legacyRoot, bin, { recursive: true });
  else if (copyRelease) {
    await mkdir(bin, { mode: 0o700 });
    for (const name of ['local', 'skills', 'contracts', 'node_modules']) {
      await cp(join(legacyRoot, name), join(bin, name), { recursive: true, dereference: true });
    }
  }
  const call = async (args, status = 0) => {
    const output = join(root, randomUUID() + '.json');
    await writeFile(output, '', { mode: 0o600, flag: 'wx' });
    let raw;
    try {
      raw = { ...await exec('/bin/sh', ['-c', 'output=$1; shift; umask 000; exec "$@" > "$output"',
        'connie-test', output, command, ...commandArgs(args), '--json'], opts), code: 0 };
    } catch (error) {
      raw = error;
    }
    const stdout = await readFile(output, 'utf8');
    await rm(output);
    assert.equal(raw.code, status, JSON.stringify({ args, stdout, stderr: raw.stderr, signal: raw.signal }));
    assert.equal(raw.stderr, '');
    assert(!stdout.includes(secret));
    const result = JSON.parse(stdout);
    assert.equal(result.command, args[0]);
    assert.equal(result.schema_version, 1);
    if (candidate && args[0] !== 'logs') assert.equal(result.runtime, 'node-transition');
    for (const field of ['checks', 'warnings', 'errors']) assert(Array.isArray(result[field]));
    return result;
  };
  return { root, home, state, path, bin, command, commandArgs, env, opts, call,
    identity: async () => JSON.parse(await readFile(join(state, 'config', 'identity.json'), 'utf8')) };
}

async function openPort(t) {
  const { server, port } = await listener(t);
  await closeServer(server);
  return port;
}

async function executable(file, text) {
  await writeFile(file, '#!/bin/sh\n' + text, { mode: 0o700 });
}

function client(port) {
  return async (route, token, status, fields) => {
    const response = await fetch('http://127.0.0.1:' + port + '/v1/collab' + route, {
      method: fields ? 'POST' : 'GET',
      headers: { Authorization: 'Bearer ' + token, 'Content-Type': 'application/json',
        ...(fields && { Origin: 'http://127.0.0.1:' + port }) },
      body: fields ? JSON.stringify({ ...fields, request_id: fields.request_id ?? randomUUID() }) : undefined,
      signal: AbortSignal.timeout(1800),
    });
    assert.equal(response.status, status, route);
    return response.json();
  };
}

test('candidate uses the isolated Stage A transition entry', { skip: !candidate }, async t => {
  const f = await fixture(t);
  assert.equal((await f.call(['status'], 6)).state, 'stopped');
});

test('U2/U3/U4, D5, S1/S3 and P1: isolated install, signing, reentry and stop', { skip }, async t => {
  const f = await fixture(t);
  const port = await openPort(t);
  const host = join(f.home, '.codex');
  await mkdir(host, { mode: 0o700 });
  await writeFile(join(host, 'auth.json'), secret, { mode: 0o600 });
  const first = await f.call(['up', '--port', String(port), '--no-skill-sync']);
  assert.equal(first.state, 'degraded');
  assert.equal(first.url, 'http://127.0.0.1:' + port + '/workbench/');
  assert.deepEqual(await readdir(host), ['auth.json']);
  const identity = await f.identity();
  const http = client(port);
  assert.notEqual(identity.user, identity.control);
  const cwd = join(f.state, 'data', 'workspace');
  const scope = { directories: [cwd], actions: ['edit'] };
  await http('/workbench/spaces', identity.user, 200);
  await http('/workbench/spaces', identity.control, 403);
  await http('/tokens', identity.user, 403, { role: 'worker', session_id: 'terminal', cwd, scope, create_request: 'create' });
  const worker = await http('/tokens', identity.control, 200,
    { role: 'worker', session_id: 'terminal', cwd, scope, create_request: 'create' });
  assert(worker.expires_at > Date.now());
  await http('/workbench/spaces', worker.token, 403);
  const space = await http('/spaces', worker.token, 201, { request_id: 'create', goal: 'release fixture', scope });
  assert(space.space_id);
  for (const route of ['/workbench/', '/workbench/workbench.css', '/workbench/workbench.js', '/observe/', '/observe/app.js', '/observe/app.css']) {
    const res = await fetch(first.url.replace('/workbench/', route), { signal: AbortSignal.timeout(1000) });
    assert.equal(res.status, 200);
    assert.match(res.headers.get('content-type'), /^text\//);
    assert.equal(res.headers.get('x-content-type-options'), 'nosniff');
    await res.arrayBuffer();
  }
  const duplicate = await f.call(['up']);
  assert.deepEqual(duplicate.checks.filter(check => check.pid), first.checks.filter(check => check.pid));
  assert.deepEqual(await f.identity(), identity);
  for (const folder of ['', 'config', 'data', 'router-home', 'run', 'logs']) {
    assert.equal((await lstat(join(f.state, folder))).mode & 0o777, 0o700);
  }
  for (const file of ['user.json', 'daemon.json', 'config/identity.json', 'config/server.json', 'config/cli.json',
    'run/instance.json', 'run/lifecycle.lock', 'logs/server.log', 'logs/daemon.log', 'data/server.db', 'data/daemon.db']) {
    assert.equal((await lstat(join(f.state, file))).mode & 0o777, 0o600, file);
  }
  const sensitive = [identity.user, identity.control, worker.token, secret];
  for (const file of ['server.log', 'daemon.log']) {
    const data = await readFile(join(f.state, 'logs', file), 'utf8');
    assert(sensitive.every(value => !data.includes(value)));
  }
  assert.equal((await f.call(['logs', '--component', 'daemon', '--tail', '1'])).entries.length, 1);
  assert.equal((await f.call(['doctor'])).state, 'degraded');
  await f.call(['stop']);
  await f.call(['stop']);
  assert.equal((await f.call(['status'], 6)).state, 'stopped');
  await assert.rejects(access(join(f.state, 'daemon.json')));
  await assert.rejects(access(join(f.state, 'run', 'instance.json')));
  assert(!(await readdir(join(f.state, 'run'))).some(item => item.startsWith('cc-')));
  await f.call(['up']);
  assert.deepEqual(await f.identity(), identity);
  const persisted = await http('/workbench/spaces/' + space.space_id, identity.user, 200);
  assert.equal(persisted.space.space_id, space.space_id);
});

test('D2: forged health does not authorize reuse or stop', { skip }, async t => {
  const f = await fixture(t);
  const { server, port } = await listener(t);
  const blocked = await f.call(['up', '--port', String(port)], 4);
  assert.match(blocked.errors.join(' '), /--port/);
  await f.call(['stop']);
  assert(server.listening);
  const different = await openPort(t);
  assert.equal((await f.call(['up', '--port', String(different)])).port, different);
  assert(server.listening);
});

test('D1: missing locked dependency and non-executable server are hard failures', { skip }, async t => {
  const f = await fixture(t, { copyRelease: true });
  const pino = join(f.bin, 'node_modules', 'pino');
  await rename(pino, pino + '.missing');
  try {
    for (const command of ['doctor', 'up']) assert.match((await f.call([command], 3)).errors.join(' '), /pino/);
  } finally { await rename(pino + '.missing', pino); }
  if (candidate) return; // Only the legacy launcher starts a separate Server executable.
  const binary = join(f.bin, 'bin', 'connie-server');
  await chmod(binary, 0o600);
  try {
    for (const command of ['doctor', 'up']) assert.match((await f.call([command], 3)).errors.join(' '), /connie-server/);
  } finally { await chmod(binary, 0o700); }
});

test('D3/D5: Agent probe timeout and isolated login state are soft, with fixed diagnostics', { skip }, async t => {
  const f = await fixture(t);
  const codex = join(f.path, 'codex');
  await executable(codex, `case "$*" in
    --version) echo 'codex-cli 0.171.0-alpha.13.2' ;;
    'app-server --help') echo --listen ;;
    'exec --help') echo --json ;;
    'exec resume --help') echo 'SESSION_ID --json' ;;
    'login --help') echo status ;;
    'login status') echo 'Not logged in ${secret}' >&2; exit 1 ;;
  esac`);
  const port = await openPort(t);
  const state = await f.call(['up', '--port', String(port)]);
  assert.equal(state.host_mode, 'real');
  assert.equal(state.host.router.login, 'not_logged_in');
  assert.equal(state.host.router.version, '0.171.0-alpha.13.2');
  const doctor = await f.call(['doctor']);
  assert.equal(doctor.state, 'degraded');
  assert.equal(doctor.codex.path, codex);
  assert.equal(doctor.codex.capabilities.app_server, true);
  await executable(codex, 'while :; do :; done');
  assert.equal((await f.call(['doctor'])).codex.reason, 'version_timeout');
});

test('D4: both databases report corruption and external write locking', { skip }, async t => {
  const { DatabaseSync } = await import('node:sqlite');
  const f = await fixture(t);
  const port = await openPort(t);
  await f.call(['up', '--port', String(port)]);
  await f.call(['stop']);
  for (const name of ['server', 'daemon']) {
    const path = join(f.state, 'data', name + '.db');
    await rename(path, path + '.saved');
    await writeFile(path, 'broken fixture', { mode: 0o600 });
    try { assert.match((await f.call(['doctor'], 3)).errors.join(' '), /damaged/); }
    finally { await rm(path); await rename(path + '.saved', path); }
    const db = new DatabaseSync(path);
    try {
      db.exec('PRAGMA journal_mode=DELETE; BEGIN IMMEDIATE');
      assert.equal((await f.call(['doctor'])).state, 'degraded');
      db.exec('ROLLBACK; BEGIN EXCLUSIVE');
      assert.match((await f.call(['doctor'], 3)).errors.join(' '), /locked/);
      assert.match((await f.call(['up'], 3)).errors.join(' '), /locked/);
    } finally { db.close(); }
  }
  await f.call(['up']);
});

test('P2/P3: individual component crashes recover without duplicating surviving Server', { skip }, async t => {
  const f = await fixture(t);
  const port = await openPort(t);
  const starting = await f.call(['up', '--port', String(port)]);
  const component = (state, name) => state.checks.find(check => check.name === name).pid;
  for (const name of ['daemon', 'server']) {
    const before = await f.call(['status']);
    const pid = component(before, name);
    process.kill(pid, 'SIGKILL');
    let status;
    for (let attempt = 0; attempt < 20; attempt++) {
      try { status = await f.call(['status'], 6); break; }
      catch { await delay(50); }
    }
    assert.equal(status?.state, 'unhealthy');
    const after = await f.call(['up']);
    assert.notEqual(component(after, name), pid);
    if (name === 'daemon') assert.equal(component(after, 'server'), component(starting, 'server'));
  }
  const sentinel = spawn(process.execPath, ['-e', 'setInterval(()=>{},100)'], { stdio: 'ignore' });
  const closed = new Promise(resolve => sentinel.once('close', resolve));
  try {
    await once(sentinel, 'spawn');
    await f.call(['stop']);
    const data = { schema_version: 1, version: starting.version, port,
      daemon: { pid: sentinel.pid, start: 'reused', generation: 'd'.repeat(64), command: 'f'.repeat(64) } };
    await writeFile(join(f.state, 'run', 'instance.json'), JSON.stringify(data), { mode: 0o600 });
    await f.call(['status'], 6);
    await f.call(['up']);
    process.kill(sentinel.pid, 0);
    await f.call(['stop']);
    process.kill(sentinel.pid, 0);
  } finally {
    sentinel.kill('SIGKILL');
    await closed;
  }
});

test('U4/P1: concurrent up gives one instance; foreground SIGTERM releases it', { skip }, async t => {
  const f = await fixture(t);
  const port = await openPort(t);
  const args = ['up', '--port', String(port), '--no-open', '--json'];
  const calls = await Promise.allSettled([exec(f.command, f.commandArgs(args), f.opts), exec(f.command, f.commandArgs(args), f.opts)]);
  assert(calls.some(call => call.status === 'fulfilled'));
  for (const call of calls) if (call.status === 'rejected') assert.equal(call.reason.code, 4);
  await f.call(['status']);
  await f.call(['stop']);
  const foreground = spawn(f.command, f.commandArgs([...args, '--foreground']), f.opts);
  const closed = new Promise(resolve => foreground.once('close', (code, signal) => resolve([code, signal])));
  try {
    await once(foreground, 'spawn');
    foreground.stderr.resume();
    const [chunk] = await once(foreground.stdout, 'data', { signal: AbortSignal.timeout(20_000) });
    assert.equal(JSON.parse(chunk).state, 'degraded');
    foreground.kill('SIGTERM');
    const exit = await Promise.race([closed, delay(15_000, 'shutdown timed out', { ref: false })]);
    assert.deepEqual(exit, [0, null]);
    await f.call(['status'], 6);
  } finally {
    foreground.kill('SIGKILL');
    foreground.stdout.destroy();
    foreground.stderr.destroy();
    await closed;
  }
});

test('U3: opener receives a token-free URL, and a hanging opener is bounded', { skip: skip || process.platform !== 'linux' }, async t => {
  const f = await fixture(t);
  const port = await openPort(t);
  f.env.DISPLAY = ':99';
  await executable(join(f.path, 'xdg-open'), 'printf "%s\\n" "$1" > "$HOME/opened"\nwhile :; do :; done');
  const { stdout, stderr } = await exec(f.command, f.commandArgs(['up', '--port', String(port)]), f.opts);
  assert.equal(stderr, '');
  assert.match(stdout, /Could not open a browser/);
  assert.equal((await readFile(join(f.home, 'opened'), 'utf8')).trim(), 'http://127.0.0.1:' + port + '/workbench/');
  assert.equal((await f.call(['status'])).state, 'degraded');
});

test('U3: a Server listener alone cannot satisfy Daemon readiness', { skip, timeout: 30_000 }, async t => {
  const f = await fixture(t, { copyRelease: true });
  const port = await openPort(t);
  await writeFile(join(f.bin, 'local', 'managed-daemon.mjs'), 'process.stdin.resume(); setInterval(() => {}, 500);\n');
  const failed = await f.call(['up', '--port', String(port)], 5);
  assert.match(failed.errors.join(' '), /Daemon IPC/);
  await f.call(['status'], 6);
  const { server: competitor } = await listener(t, port);
  await closeServer(competitor);
});

test('P4: a task and pending and decided approvals survive two cold restarts', { skip }, async t => {
  const f = await fixture(t);
  const port = await openPort(t);
  await f.call(['up', '--port', String(port)]);
  const identity = await f.identity();
  const http = client(port);
  const cwd = join(f.state, 'data', 'workspace');
  const scope = { directories: [cwd], actions: ['edit'] };
  const capabilities = {
    tools: ['codex'], bind_existing: true, input_busy: true, exclusive_turn: true,
    resume: true, orphan_reconcile: true, visible_spawn: true, ws_wakeup: false, http_fallback: true,
  };
  await http('/daemons/' + identity.daemon_id + '/capabilities', identity.control, 200, { capabilities });
  const create = await http('/tokens', identity.control, 200,
    { role: 'worker', session_id: 'terminal', cwd, scope, create_request: 'create' });
  const { space_id } = await http('/spaces', create.token, 201, { request_id: 'create', goal: 'durability', scope });
  const path = '/spaces/' + space_id;
  const worker = await http('/tokens', identity.control, 200,
    { role: 'worker', space_id, session_id: 'terminal', cwd, attach_proof_hash: hash('fixture-proof') });
  const { worker_id } = await http(path + '/attachments', worker.token, 201, {
    tool: 'codex', session_id: 'terminal', cwd, attach_proof: 'fixture-proof',
    capabilities: { bind_existing: true, input_busy: true, exclusive_turn: true },
  });
  const { work_id } = await http(path + '/wake', worker.token, 202, {});
  const { claim_id } = await http('/claims', identity.control, 200, { daemon_id: identity.daemon_id, work_id });
  await http('/claims/' + claim_id + '/events', identity.control, 200, {
    seq: 1, kind: 'started', evidence: { session_id: 'router-session' },
  });
  const router = await http('/tokens', identity.control, 200, { role: 'router', space_id, claim_id });
  const { task_id } = await http(path + '/tasks', router.token, 202, { worker_id, instruction: 'durability check', scope });
  const approvals = [];
  for (const state of ['pending', 'approved']) {
    const { spawn_id } = await http(path + '/spawns', router.token, 202, { role: 'reviewer', cwd, tool: 'codex', reason: state });
    const view = '/workbench' + path + '/spawns/' + spawn_id;
    const initial = await http(view, identity.user, 200);
    if (state === 'approved') await http('/workbench/approvals/' + spawn_id, identity.user, 200,
      { decision: 'approve', binding_hash: initial.binding_hash });
    approvals.push([view, await http(view, identity.user, 200)]);
  }
  const taskPath = '/workbench' + path + '/tasks/' + task_id;
  const task = await http(taskPath, identity.user, 200);
  for (let cycle = 0; cycle < 2; cycle++) {
    await f.call(['stop']);
    await f.call(['up']);
    assert.deepEqual(await f.identity(), identity);
    assert.deepEqual(await http(taskPath, identity.user, 200), task);
    await http(taskPath, router.token, 403);
    await http(taskPath, worker.token, 403);
    for (const [view, snapshot] of approvals) assert.deepEqual(await http(view, identity.user, 200), snapshot);
  }
});
