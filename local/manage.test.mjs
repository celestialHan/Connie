import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { Server } from 'node:net';
import { homedir, tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { runCLI } from './cli.mjs';
import { directory, privateFile, skills, writeJSON } from './manage-files.mjs';

const dev = fileURLToPath(new URL('..', import.meta.url));

function fixture(t) {
  const root = mkdtempSync(join(realpathSync(tmpdir()), 'connie-test-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const home = join(root, 'home');
  mkdirSync(home, { mode: 0o700 });
  return { root, home, env: { HOME: home, CONNIE_HOME: join(root, 'state'), PATH: '/usr/bin:/bin' } };
}

function statusFixture(state, pid) {
  directory(state, true);
  const run = join(state, 'run');
  directory(run, true);
  writeJSON(join(run, 'instance.json'), {
    schema_version: 1, version: 'dev', port: 8787,
    server: { pid, start: 'old-start', generation: 'd'.repeat(64), command: 'a'.repeat(64), key: 'b'.repeat(64), config_hash: 'c'.repeat(64) },
    daemon: { pid, start: 'old-start', generation: 'd'.repeat(64), command: 'a'.repeat(64) },
  });
}

async function run(env, ...args) {
  let stdout = '';
  const code = await runCLI([...args, '--json'], env, undefined, undefined, { stdout: { write: value => { stdout += value; } } });
  const result = JSON.parse(stdout);
  assert.equal(result.schema_version, 1);
  assert.equal(result.command, args[0]);
  for (const key of ['checks', 'warnings', 'errors']) assert(Array.isArray(result[key]));
  return { code, result, stdout };
}

test('management JSON, stopped status and argument errors exclude input values', async t => {
  const { env } = fixture(t);
  assert.equal((await run(env, 'status')).code, 6);
  assert.equal((await run(env, 'status')).result.state, 'stopped');
  assert.equal((await run(env, 'stop')).code, 0);
  const secret = 'SYNTHETIC-AUTH-91';
  for (const args of [['up', '--port', secret], ['logs', '--component', secret], ['logs', '--tail', '-1'],
    ['status', '--unknown'], ['doctor', '--json'], ['up', '--force-skill', '--no-skill-sync']]) {
    const { code, stdout } = await run(env, ...args);
    assert.equal(code, 2);
    assert(!stdout.includes(secret));
  }
  assert.deepEqual((await run(env, 'logs')).result.entries, []);
});

test('stale records cannot treat a live, unrelated PID as an instance', async t => {
  const { env } = fixture(t);
  const child = spawn(process.execPath, ['-e', 'setInterval(() => {}, 500)'], { stdio: 'ignore' });
  await once(child, 'spawn');
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) {
      const exit = once(child, 'exit');
      child.kill();
      await exit;
    }
  });
  statusFixture(env.CONNIE_HOME, child.pid);
  const { code, result } = await run(env, 'status');
  assert.equal(code, 6);
  assert.equal(result.state, 'stopped');
  assert(result.checks.every(check => check.pid === undefined));
  process.kill(child.pid, 0);
  let binary;
  try { binary = statSync(join(dev, 'bin', 'connie-server')); } catch { /* Standalone unit test. */ }
  if (binary) {
    assert.equal((await run(env, 'stop')).code, 0);
    assert.equal((await run(env, 'stop')).code, 0);
    process.kill(child.pid, 0);
    assert(!readdirSync(join(env.CONNIE_HOME, 'run')).includes('instance.json'));
  }
});

test('logs are private, filter secrets, and honor component and tail', async t => {
  const { env } = fixture(t);
  directory(env.CONNIE_HOME, true);
  const logs = join(env.CONNIE_HOME, 'logs');
  directory(logs, true);
  const secret = 'SYNTHETIC-AUTH-91';
  writeFileSync(join(logs, 'server.log'),
    JSON.stringify({ event: 'http.listening', time: '2026-11-26T00:00:00Z', authorization: 'Bearer ' + secret }) + '\n',
    { mode: 0o600 });
  writeFileSync(join(logs, 'daemon.log'), secret + '\n' + JSON.stringify({ event: 'daemon.ready',
    time: '2026-11-26T00:00:01Z', reason: secret }) + '\n', { mode: 0o600 });
  const { result, stdout } = await run(env, 'logs', '--tail', '1');
  assert.deepEqual(result.entries.map(entry => entry.event), ['daemon.ready']);
  assert(!stdout.includes(secret));
  assert.equal((await run(env, 'logs', '--component', 'server')).result.entries[0].event, 'http.listening');
});

test('private writes survive umask 000 and reject links', t => {
  const { root } = fixture(t);
  const umask = process.umask(0);
  try {
    const path = join(root, 'private');
    directory(path, true);
    writeJSON(join(path, 'secret'), { sample: 'fixture' });
    assert.equal(statSync(path).mode & 0o777, 0o700);
    assert.equal(statSync(join(path, 'secret')).mode & 0o777, 0o600);
    symlinkSync(join(path, 'secret'), join(path, 'link'));
    assert.throws(() => privateFile(join(path, 'link')));
  } finally { process.umask(umask); }
});

test('Skill sync is idempotent, protects local changes, and keeps backups', t => {
  const { home, root } = fixture(t);
  assert.deepEqual(skills(home, 'v1'), []);
  for (const host of ['.codex', '.cursor']) mkdirSync(join(home, host), { mode: 0o700 });
  const auth = join(home, '.codex', 'auth.json');
  symlinkSync('/path/that/does/not/exist', auth);
  assert(skills(home, 'v1', { preview: true }).every(result => result.state === 'pending'));
  assert.deepEqual(readdirSync(join(home, '.cursor')), []);
  assert(skills(home, 'v1').every(result => result.state === 'synced'));
  const target = join(home, '.codex', 'skills', 'connie-collab');
  const skill = join(target, 'SKILL.md');
  const outside = join(root, 'sentinel');
  writeFileSync(outside, 'outside');
  const mtime = statSync(skill).mtimeMs;
  assert(skills(home, 'v1').every(result => result.state === 'current'));
  assert.equal(statSync(skill).mtimeMs, mtime);
  assert(skills(home, 'v2').every(result => result.state === 'synced'));
  writeFileSync(skill, 'user changes');
  assert.equal(skills(home, 'v2')[0].state, 'modified');
  assert.equal(readFileSync(skill, 'utf8'), 'user changes');
  assert.equal(skills(home, 'v2', { force: true })[0].state, 'synced');
  const backup = readdirSync(target).find(entry => entry.startsWith('backup-'));
  assert.equal(readFileSync(join(target, backup, 'SKILL.md'), 'utf8'), 'user changes');
  mkdirSync(join(home, '.claude'), { mode: 0o700 });
  symlinkSync(root, join(home, '.claude', 'skills'));
  assert.equal(skills(home, 'v2', { force: true })[2].state, 'unsafe_or_unwritable');
  rmSync(skill);
  symlinkSync(outside, skill);
  assert.equal(skills(home, 'v2', { force: true })[0].state, 'unsafe_or_unwritable');
  assert.equal(readFileSync(outside, 'utf8'), 'outside');
  assert.notEqual(home, homedir());
});

test('offline package launcher returns code 3 when Node is missing', t => {
  const { root } = fixture(t);
  const command = join(dev, 'scripts', 'connie');
  assert.throws(() => execFileSync(command, ['doctor', '--json'], { env: { PATH: root } }), error => {
    assert.equal(error.status, 3);
    assert.equal(JSON.parse(error.stdout.toString()).command, 'doctor');
    return true;
  });
});

test('SQLite health checks inspect data pages and preserve the original database', async t => {
  const { root } = fixture(t);
  const { DatabaseSync } = await import('node:sqlite');
  const { checkSQLite } = await import('./sqlite-health.mjs');
  const path = join(root, 'normal.db');
  const db = new DatabaseSync(path);
  db.exec("PRAGMA page_size=512; CREATE TABLE payload(v); INSERT INTO payload VALUES ('example');");
  const { rootpage } = db.prepare("SELECT rootpage FROM sqlite_schema WHERE name = 'payload'").get();
  db.close();
  const original = readFileSync(path);
  assert.doesNotThrow(() => checkSQLite(path));
  assert.deepEqual(readFileSync(path), original);
  const broken = Buffer.from(original);
  broken[(rootpage - 1) * 512] = 0;
  const damaged = join(root, 'damaged.db');
  writeFileSync(damaged, broken);
  assert.throws(() => checkSQLite(damaged), /damaged|malformed|corrupt/i);
  assert.deepEqual(readFileSync(damaged), broken);
  assert.deepEqual(readdirSync(root).sort(), ['damaged.db', 'home', 'normal.db']);
});

test('stop uses the management channel before any Darwin-style PID fallback', async () => {
  const { stopOwnedProcess } = await import('./manage.mjs');
  let owned = true;
  const sent = [];
  const base = { isOwned: () => owned, signalOwned: signal => sent.push(signal), wait: exited => exited() };
  await stopOwnedProcess('daemon', { ...base, requestShutdown: async () => { owned = false; return true; } });
  assert.deepEqual(sent, []);
  owned = true;
  await assert.rejects(stopOwnedProcess('daemon', { ...base, requestShutdown: async () => { throw Error(); } }),
    /shutdown could not be confirmed/);
  assert.deepEqual(sent, []);
  await stopOwnedProcess('daemon', { ...base, requestShutdown: async () => { owned = false; return false; } });
  assert.deepEqual(sent, []);
  owned = true;
  await stopOwnedProcess('daemon', { ...base, requestShutdown: async () => false,
    signalOwned: signal => { sent.push(signal); owned = false; } });
  assert.deepEqual(sent, ['SIGTERM']);
});

test('stopped doctor degrades when the isolated Worker login fails while Router is signed in', async t => {
  try { statSync(join(dev, 'bin', 'connie-server')); }
  catch { return t.skip('build bin/connie-server for management CLI checks'); }
  const { env, root } = fixture(t);
  const binary = join(root, 'codex');
  env.CONNIE_CODEX_BIN = binary;
  directory(env.CONNIE_HOME, true);
  for (const name of ['router-home', 'worker-home']) directory(join(env.CONNIE_HOME, name), true);
  writeFileSync(binary, `#!/bin/sh
case "$*" in
  '--version') echo 'codex-cli 0.171.0' ;;
  'app-server --help') echo --listen ;;
  'login --help') echo status ;;
  'login status')
    case "$CODEX_HOME" in
      */router-home) echo 'Logged in' ;;
      *) echo 'Not logged in'; exit 1 ;;
    esac ;;
esac
`, { mode: 0o700 });

  // The state decision is independent of the actual loopback bind.
  t.mock.method(Server.prototype, 'listen', function (_port, host, ready) {
    assert.equal(host, '127.0.0.1');
    ready();
    return this;
  });
  t.mock.method(Server.prototype, 'close', function (closed) { closed(); return this; });
  const { code, result } = await run(env, 'doctor');
  assert.equal(code, 0, JSON.stringify(result.errors));
  assert.equal(result.codex.login, 'logged_in');
  assert.equal(result.worker_codex.login, 'not_logged_in');
  assert.equal(result.state, 'degraded');
  assert.ok(result.warnings.some(warning => warning.includes('Codex Worker: isolated_home_not_logged_in')));
});

test('Server startup and readiness failures preserve the daemon-only manifest', async t => {
  const { runUp } = await import('./manage.mjs');
  for (const phase of ['startup', 'readiness']) {
    await t.test(phase, async t => {
      const { root } = fixture(t);
      const generation = 'a'.repeat(64);
      const child = spawn(process.execPath, ['-e', 'setInterval(() => {}, 500)', generation], { stdio: 'ignore' });
      await once(child, 'spawn');
      t.after(async () => {
        const exit = once(child, 'exit');
        child.kill();
        await exit;
      });
      const manifestFile = join(root, 'instance.json');
      const daemon = { pid: child.pid, generation, start: 'start-marker', command: 'b'.repeat(64) };
      const original = { schema_version: 1, version: 'dev', port: 8787, host_mode: 'mock', backend: 'app-server', daemon };
      writeJSON(manifestFile, original);
      t.mock.method(Server.prototype, 'listen', function (_port, _host, ready) { ready(); return this; });
      t.mock.method(Server.prototype, 'close', function (closed) { closed(); return this; });
      const terminated = [];
      const instance = {
        version: 'dev',
        manifestFile,
        async lock() { return () => {}; },
        load() { this.manifest = JSON.parse(readFileSync(manifestFile, 'utf8')); },
        sqlite() {},
        configIdentity() {},
        optional() {},
        health() { return false; },
        daemonReady() { return this.manifest.daemon?.pid === child.pid; },
        async start(name) {
          assert.equal(name, 'server');
          if (phase === 'startup') throw new Error('Server could not start');
          this.manifest.server = { ...daemon, generation: 'c'.repeat(64) };
          writeJSON(manifestFile, this.manifest);
        },
        terminate(name) { terminated.push(name); },
        clearChannel() { assert.fail('the surviving Daemon must keep its control channel'); },
      };
      await assert.rejects(runUp(instance, { mock: true }, { checks: [] }, new AbortController().signal),
        phase === 'startup' ? /could not start/ : /authenticated health checks/);
      assert.deepEqual(terminated, ['server']);
      assert.deepEqual(JSON.parse(readFileSync(manifestFile, 'utf8')), original);
      assert.equal(statSync(manifestFile).mode & 0o777, 0o600);
      process.kill(child.pid, 0);
    });
  }
});

test('transition management output identifies its runtime in text and JSON', async t => {
  const { env } = fixture(t);
  for (const args of [['status'], ['status', '--json'], ['status', '--invalid', '--json']]) {
    let stdout = '';
    await runCLI(args, env, undefined, undefined, {
      transitionBinary: '/unused/connie', stdout: { write: value => { stdout += value; } },
    });
    if (args.includes('--json')) assert.equal(JSON.parse(stdout).runtime, 'node-transition');
    else assert.match(stdout, /^runtime=node-transition$/m);
  }
});
