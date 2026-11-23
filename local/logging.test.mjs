import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Writable } from 'node:stream';
import { test } from 'node:test';
import { runCLI } from './cli.mjs';
import { createLogger } from './logging.mjs';
import { Store } from './store.mjs';

const synthetic = {
  bearer: 'SYNTH_BEARER',
  password: 'SYNTH_PASSWORD',
  encrypt_key: 'SYNTH_ENCRYPT_KEY',
  signature: 'SYNTH_SIGNATURE',
  card: 'SYNTH_CARD',
  instruction: 'SYNTH_INSTRUCTION',
  input: 'SYNTH_INPUT',
  file: 'SYNTH_FILE_BYTES',
  config: 'SYNTH_CONFIG_SECRET',
  url: 'https://SYNTH_USERNAME:SYNTH_URL_PASSWORD@example.invalid/',
};
const fingerprint = value => 'sha256:' + createHash('sha256').update(value).digest('hex');
const argv = [
  'daemon', '--server', 'http://example.invalid', '--db', 'unused.sqlite', '--artifacts', 'unused',
  '--executor-id', 'executor', '--agent-id', 'agent', '--token', synthetic.bearer, '--adapter', 'fake',
];

test('logger projects only bounded linkage and static diagnostics from secret-bearing errors', () => {
  const lines = [];
  const log = createLogger(line => lines.push(line));
  const context = {
    ...synthetic, Authorization: 'Bearer ' + synthetic.bearer, task_id: 'task-1',
    message_id: 'SYNTH_MESSAGE', executor_id: 'SYNTH_EXECUTOR', agent_id: 'SYNTH_UNKNOWN_PRIVATE_ID',
    threadId: synthetic.url, turnId: 'SYNTH_TURN', event_seq: 7,
  };
  const error = Object.assign(new Error(JSON.stringify(context)), { code: synthetic.config, cause: context });
  log('warn', 'ingest_rejected', context, error);
  log('warn', 'ingest_rejected', { task_id: '界'.repeat(342), event_seq: Infinity }, error);
  const records = lines.map(line => {
    const { time, ...record } = JSON.parse(line);
    assert.equal(new Date(time).toISOString(), time);
    return record;
  });
  const diagnostics = { level: 'warn', event: 'ingest_rejected', component: 'local', reason: 'operation_failed' };
  const ids = {};
  for (const key of ['task_id', 'message_id', 'executor_id', 'agent_id', 'threadId', 'turnId']) {
    ids[`${key}_hash`] = fingerprint(context[key]);
  }
  assert.deepEqual(records[0], { ...diagnostics, ...ids, event_seq: 7 });
  assert.equal(records[0].task_id_hash, 'sha256:7afaa346b4bf92bf9dc21e9ae809887412a86beb766842e99df7fee6573a4781');
  assert.deepEqual(records[1], diagnostics);
  assert.doesNotMatch(lines.join(''), /SYNTH_|task-1|Authorization|example\.invalid/);
  assert.ok(lines.every(line => line.endsWith('\n')));
});

test('logger hashes original Unicode bytes and bounds IDs by UTF-8 byte length', () => {
  const lines = [];
  const log = createLogger(line => lines.push(line));
  const composed = '\u00e9';
  const decomposed = 'e\u0301';
  const boundary = '界'.repeat(341) + 'x';
  log('info', 'SYNTH_UNSAFE_EVENT', {
    task_id: composed, message_id: decomposed, executor_id: boundary,
    agent_id: boundary + 'x', threadId: '\ud800', turnId: '', event_seq: 0,
  });
  const record = JSON.parse(lines[0]);
  assert.equal(record.event, 'unknown_event');
  assert.ok(!Object.hasOwn(record, 'event_seq'));
  for (const [key, value] of Object.entries({ task_id: composed, message_id: decomposed, executor_id: boundary })) {
    assert.ok(!Object.hasOwn(record, key));
    assert.equal(record[`${key}_hash`], fingerprint(value));
    assert.ok(!lines[0].includes(value));
  }
  assert.notEqual(record.task_id_hash, record.message_id_hash);
  for (const key of ['agent_id', 'threadId', 'turnId']) {
    assert.ok(!Object.hasOwn(record, key));
    assert.ok(!Object.hasOwn(record, `${key}_hash`));
  }
});

test('CLI logs startup, sanitized configuration and cycle errors, and exit', async () => {
  const lines = [];
  const log = createLogger(line => lines.push(line));
  const configErrorArgs = argv.slice();
  configErrorArgs[2] = synthetic.url;
  await assert.rejects(runCLI(configErrorArgs, {}, () => assert.fail('invalid URL reached daemon'), log),
    /HTTP\(S\) origin/);
  const error = new Error('cycle failure ' + JSON.stringify(synthetic));
  let closed = false;
  await assert.rejects(runCLI([...argv, '--once'], {}, () => ({
    cycle() { throw error; },
    close() { closed = true; },
  }), log), error);
  assert.ok(closed);
  const records = lines.map(line => JSON.parse(line));
  assert.deepEqual(records.map(({ level, event }) => [level, event]), [
    ['info', 'cli_startup'], ['error', 'cli_error'], ['error', 'cli_exit'],
    ['info', 'cli_startup'], ['error', 'cli_error'], ['error', 'cli_exit'],
  ]);
  for (const record of records.filter(record => record.event !== 'cli_startup')) {
    assert.equal(record.executor_id_hash, fingerprint('executor'));
    assert.equal(record.agent_id_hash, fingerprint('agent'));
  }
  assert.doesNotMatch(lines.join(''), /SYNTH_|example\.invalid/);
});

test('default logger survives an asynchronous stderr EPIPE', () => {
  const child = spawnSync(process.execPath, ['--input-type=module', '-e', `
    import fs from 'node:fs';
    import { Writable } from 'node:stream';
    import { createLogger } from ${JSON.stringify(new URL('./logging.mjs', import.meta.url).href)};
    const stderr = new Writable({
      write(chunk, encoding, done) {
        setImmediate(() => done(Object.assign(new Error('synthetic pipe failure'), { code: 'EPIPE' })));
      },
    });
    Object.defineProperty(process, 'stderr', { value: stderr });
    // The default destination writes to fd 2 directly. Route its async write
    // through the same failing fixture without redirecting the child's stdout.
    const write = fs.write;
    fs.write = (fd, ...args) => {
      if (fd !== 2) return write(fd, ...args);
      stderr.once('error', () => {});
      stderr.write(args[0], error => args.at(-1)(error, 0));
    };
    const log = createLogger();
    log('info', 'cli_startup');
    for (let i = 0; i < 1000; i++) log('warn', 'poll_failed');
    log('info', 'poll_started');
    if (log.health().droppedBuffer === 0 || log.health().droppedBackpressure !== 1) {
      throw new Error('expected bounded destination to shed records');
    }
    setImmediate(async () => {
      if (log.health().streamErrors !== 1) throw new Error('expected one stream failure');
      await log.shutdown();
      process.stdout.write('business survived');
    });
  `], { encoding: 'utf8', timeout: 5000 });
  assert.ifError(child.error);
  assert.equal(child.status, 0, child.stderr);
  assert.equal(child.stdout, 'business survived');
  assert.equal(child.stderr, '');
});

test('slow stream resumes after drain and shutdown tears down on deadline', async () => {
  let release;
  const stream = new Writable({ highWaterMark: 1, write(_chunk, _encoding, done) { release = done; } });
  const log = createLogger(stream);
  log('info', 'poll_started');
  log('error', 'poll_failed');
  assert.equal(log.health().saturations, 1);
  assert.equal(log.health().droppedBackpressure, 1);
  const drained = once(stream, 'drain');
  release();
  await drained;
  assert.equal(log.health().saturated, false);
  log('info', 'poll_received');
  const closed = once(stream, 'close');
  const shutdown = log.shutdown();
  assert.equal(log.shutdown(), shutdown);
  await shutdown;
  await closed;
  assert.equal(log.health().shutdownTimeouts, 1);
  assert.ok(stream.destroyed);
});

test('synchronous writer and asynchronous stream failures stay outside business operations', async () => {
  const log = createLogger(() => { throw new Error('SYNTH_WRITE'); });
  assert.doesNotThrow(() => log('info', 'poll_started'));
  assert.equal(log.health().writeErrors, 1);
  await log.shutdown();
  const stream = new Writable({
    write(_chunk, _encoding, done) { setImmediate(() => done(new Error('SYNTH_ASYNC_WRITE'))); },
  });
  const asyncLog = createLogger(stream);
  const closed = new Promise(resolve => stream.once('close', resolve));
  asyncLog('info', 'poll_started');
  await closed;
  asyncLog('info', 'poll_received');
  assert.equal(asyncLog.health().streamErrors, 1);
  assert.equal(asyncLog.health().droppedUnavailable, 1);
});

test('SQLite reports actual open, begin, commit, rollback and close outcomes', t => {
  const records = [];
  const log = createLogger(line => records.push(JSON.parse(line)));
  const directory = mkdtempSync(join(tmpdir(), 'connie-sqlite-log-'));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  assert.throws(() => new Store(directory, log));
  const store = new Store(':memory:', log);
  try {
    store.db.exec('BEGIN');
    assert.throws(() => store.transaction(() => assert.fail('begin failed before work')), /transaction/);
    store.db.exec('ROLLBACK');
    store.db.exec(`
      PRAGMA foreign_keys = ON;
      CREATE TABLE parent(id INTEGER PRIMARY KEY);
      CREATE TABLE child(parent INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED);
    `);
    assert.throws(() => store.transaction(() => store.db.exec('INSERT INTO child VALUES (1)')), /FOREIGN KEY/);
    assert.equal(store.db.prepare('SELECT count(*) AS count FROM child').get().count, 0);
    const original = new Error('SYNTH_ORIGINAL_BUSINESS_ERROR');
    assert.throws(() => store.transaction(() => {
      store.db.exec('ROLLBACK');
      throw original;
    }), error => error === original);
    const close = store.db.close.bind(store.db);
    store.db.close = () => { throw new Error('SYNTH_CLOSE_ERROR'); };
    assert.throws(() => store.close(), /SYNTH_CLOSE_ERROR/);
    store.db.close = close;
  } finally {
    store.close();
  }
  assert.deepEqual(records.map(({ phase, reason }) => [phase, reason]), [
    ['open', 'sqlite_open_failed'], ['open', undefined], ['begin', 'sqlite_begin_failed'],
    ['begin', undefined], ['commit', 'sqlite_commit_failed'], ['rollback', undefined],
    ['begin', undefined], ['rollback', 'sqlite_rollback_failed'],
    ['close', 'sqlite_close_failed'], ['close', undefined],
  ]);
});
