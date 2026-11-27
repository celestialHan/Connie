import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { EventEmitter } from 'node:events';
import { mkdtempSync, readFileSync, rmSync, symlinkSync, truncateSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { PassThrough, Readable } from 'node:stream';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { bindingHash, canonicalBytes, contentHash } from '../contracts/hash.mjs';
import { Artifacts, FILE_LIMIT, TASK_LIMIT, sha256 } from './artifacts.mjs';
import { runCLI } from './cli.mjs';
import { Daemon } from './daemon.mjs';
import { createLogger } from './logging.mjs';
import { FakeAdapter } from './fake.mjs';
import { artifactRoute } from './http.mjs';
import { checkEnvelope, CONTROL_LIMIT, decodeJSON } from './wire.mjs';

const read = name => JSON.parse(readFileSync(new URL(`../tests/fixtures/contracts/${name}.json`, import.meta.url)));
const messages = read('messages');
const base = messages.find(entry => entry.message.message_id === 'msg-dispatch-2').message;
const cli = fileURLToPath(new URL('./cli.mjs', import.meta.url));
const run = promisify(execFile);
const loopback = process.env.CONNIE_TEST_LOOPBACK === '1';

function mockSend(handler) {
  return (_, { method, path, headers }, onResponse) => {
    const request = new EventEmitter();
    request.destroy = error => {
      request.emit('error', error);
      request.emit('close');
    };
    request.end = body => {
      const incoming = Readable.from(body ? [body] : []);
      incoming.method = method;
      incoming.url = path;
      incoming.headers = Object.fromEntries(Object.entries(headers).map(([key, value]) => [key.toLowerCase(), value]));
      const response = new PassThrough();
      response.writeHead = (status, responseHeaders = {}) => {
        response.statusCode = status;
        response.headers = Object.fromEntries(Object.entries(responseHeaders).map(([key, value]) => [key.toLowerCase(), value]));
        onResponse(response);
        return response;
      };
      response.on('end', () => request.emit('close'));
      response.on('close', () => {
        if (!response.statusCode) request.destroy(new Error('mock connection reset'));
      });
      void handler(incoming, response);
    };
    return request;
  };
}

function dispatch(id, thread, inputs = []) {
  const message = structuredClone(base);
  message.message_id = `dispatch-${id}`;
  Object.assign(message.payload, {
    task_id: id, idempotency_key: `key-${id}`, input_artifacts: inputs,
  });
  if (thread) Object.assign(message.payload.target, { mode: 'bind_existing', threadId: thread });
  message.payload.content_hash = contentHash(message.payload);
  return message;
}

function cancel(dispatchMessage) {
  const { task_id, content_hash, target } = dispatchMessage.payload;
  return {
    version: 1, type: 'cancel_request', message_id: `cancel-${task_id}`,
    payload: { task_id, content_hash, target, reason: 'stop', idempotency_key: `cancel-key-${task_id}` },
  };
}

async function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'connie-local-test-'));
  const seen = [];
  const committed = new Map();
  const mock = { messages: [], seen, committed, routes: new Map(), instances: [], lines: [] };
  mock.log = createLogger(line => mock.lines.push(line));
  mock.logs = event => mock.lines.map(line => JSON.parse(line)).filter(log => log.event === event);
  const handler = async (req, res) => {
    try {
      const chunks = [];
      for await (const chunk of req) chunks.push(chunk);
      const bytes = Buffer.concat(chunks);
      assert.equal(req.headers.authorization, 'Bearer local-test');
      const reply = (status, data) => {
        res.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
        res.end(data === undefined ? undefined : JSON.stringify(data));
      };
      if (req.method === 'GET' && req.url === '/v1/poll?executor_id=pc-1&agent_id=codex-1') {
        return mock.poll ? mock.poll(req, res, reply) : reply(200, { messages: mock.messages });
      }
      if (req.method === 'POST' && req.url === '/v1/events') {
        assert.equal(req.headers['content-type'], 'application/json');
        const message = checkEnvelope(decodeJSON(bytes));
        seen.push(message);
        const { task_id, event_seq, last_event_seq } = message.payload;
        if (!committed.has(task_id)) committed.set(task_id, []);
        const events = committed.get(task_id);
        if (mock.beforeEvent?.(message, res, reply)) return;
        if (message.type === 'sync') {
          assert.ok(last_event_seq <= events.length && last_event_seq <= event_seq);
        } else if (event_seq <= events.length) {
          assert.deepEqual(message, events[event_seq - 1]);
        } else {
          assert.equal(event_seq, events.length + 1);
          events.push(message);
        }
        if (mock.afterEvent?.(message, res, reply)) return;
        return reply(200, { last_event_seq: events.length });
      }
      const route = mock.routes.get(`${req.method} ${req.url}`);
      if (route) return route(req, res, bytes, reply);
      return reply(404, { code: 'not_found', message: 'missing' });
    } catch (error) {
      mock.error = error;
      res.destroy();
    }
  };
  const server = loopback ? createServer(handler) : null;
  t.after(async () => {
    for (const daemon of mock.instances) {
      if (daemon.store.db.isOpen) await daemon.close();
    }
    if (server?.listening) await new Promise(resolve => server.close(resolve));
    rmSync(dir, { recursive: true, force: true });
    assert.ifError(mock.error);
  });
  if (server) await new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolve);
  });
  const config = {
    server: `http://127.0.0.1:${server?.address().port ?? 1}`, db: join(dir, 'db.sqlite'),
    artifacts: join(dir, 'artifacts'), token: 'local-test', executorId: 'pc-1', agentId: 'codex-1',
  };
  mock.config = config;
  mock.open = (outcome, adapter, nativeHost) => {
    const daemon = new Daemon({ ...config, outcome }, adapter, mock.log, nativeHost);
    if (!server) daemon.transport.send = mockSend(handler);
    mock.instances.push(daemon);
    return daemon;
  };
  mock.cli = async (outcome, once = true) => {
    const args = [
      'daemon', '--server', config.server, '--db', config.db, '--artifacts', config.artifacts,
      '--executor-id', config.executorId, '--agent-id', config.agentId, '--token', config.token,
      '--adapter', 'fake', ...(once ? ['--once'] : []),
    ];
    const env = outcome ? { CONNIE_FAKE_OUTCOME: outcome } : {};
    if (!server) return runCLI(args, env, parsed => {
      assert.deepEqual(parsed, { ...config, outcome });
      return mock.open(parsed.outcome);
    }, mock.log);
    return run(process.execPath, [cli, ...args], { env: { PATH: process.env.PATH, ...env } });
  };
  return mock;
}

const states = (mock, id) => mock.committed.get(id)?.map(e => e.payload.execution_state);

test('strict raw JSON and canonical fixtures', () => {
  for (const bad of [
    Buffer.from([0xff]), Buffer.from('\uFEFF{}'), Buffer.from('{"a":1,"\\u0061":2}'),
    Buffer.from('{"n":1e0}'), Buffer.from('{"n":1.0}'), Buffer.from('{"n":-0}'),
    Buffer.from('{"n":01}'), Buffer.from('{"n":9007199254740992}'), Buffer.from('{"u":"\\ud800"}'),
    Buffer.from('{"u":"\\udc00"}'), Buffer.from('{"n":1} []'), Buffer.from('[1,]'),
  ]) assert.throws(() => decodeJSON(bad));
  assert.deepEqual(decodeJSON(Buffer.from('{"u":"\\ud83d\\ude00","n":9007199254740991}')), { u: '😀', n: Number.MAX_SAFE_INTEGER });
  assert.throws(() => decodeJSON(Buffer.from(`{"messages":[{${' '.repeat(CONTROL_LIMIT)}}]}`), true), /too_large/);
  for (const { valid, message } of messages) {
    const verify = () => checkEnvelope(decodeJSON(Buffer.from(JSON.stringify(message))));
    if (valid) assert.doesNotThrow(verify, message.message_id);
    else assert.throws(verify, undefined, message.message_id);
  }
  for (const vector of read('hash-vectors')) {
    assert.equal(canonicalBytes(vector.projection).toString('hex'), vector.canonical_hex);
    const hash = vector.type === 'dispatch' ? contentHash : bindingHash;
    assert.equal(hash(vector.payload), vector.sha256);
  }
  assert.throws(() => checkEnvelope({ ...base, version: 2 }), /unsupported_version/);
});

test('CLI default success, ambiguous result ack on restart and immutable outbox', async t => {
  const mock = await fixture(t);
  mock.messages = [base];
  mock.afterEvent = (message, res) => {
    if (message.type !== 'result') return false;
    res.destroy();
    return true;
  };
  await assert.rejects(mock.cli(), loopback ? { code: 1 } : /mock connection reset/);
  const original = mock.committed.get('task-2').at(-1);
  assert.deepEqual(states(mock, 'task-2'), ['accepted', 'running', 'succeeded']);
  assert.equal(original.payload.threadId, `fake-thread:${sha256('task-2')}`);
  assert.equal(original.payload.turnId, `fake-turn:${sha256('task-2')}`);
  assert.equal(original.payload.summary, 'fake succeeded');
  mock.afterEvent = undefined;
  await mock.cli('failed');
  const sync = mock.seen.at(-1);
  assert.equal(sync.type, 'sync');
  assert.equal(sync.payload.last_event_seq, 2);
  assert.equal(sync.payload.result_ref, original.payload.idempotency_key);
  const row = mock.open().store.get('task-2');
  assert.deepEqual(row.outbox, []);
  assert.deepEqual(row.dispatch, base);
});

test('503 and lost sync ack replay original envelopes in order', async t => {
  const mock = await fixture(t);
  mock.messages = [dispatch('retry')];
  mock.beforeEvent = (message, _, reply) => {
    if (message.payload.event_seq !== 2) return false;
    reply(503, { code: 'unavailable', message: 'retry' });
    return true;
  };
  await assert.rejects(mock.cli(), /HTTP 503 unavailable/);
  const running = mock.seen.at(-1);
  mock.beforeEvent = undefined;
  mock.afterEvent = (message, res) => {
    if (message.type !== 'sync') return false;
    res.destroy();
    return true;
  };
  await assert.rejects(mock.cli(), loopback ? { code: 1 } : /mock connection reset/);
  const sync = mock.seen.at(-1);
  mock.afterEvent = undefined;
  await mock.cli();
  assert.deepEqual(mock.seen.slice(-3, -1), [sync, running]);
  const [retry] = mock.logs('outbox_retry');
  assert.equal(retry.http_status, 503);
  assert.equal(retry.message_id_hash, 'sha256:' + sha256(running.message_id));
  assert.ok(mock.logs('event_acknowledged').some(log => log.message_id_hash === retry.message_id_hash));
  assert.deepEqual(states(mock, 'retry'), ['accepted', 'running', 'succeeded']);
});

test('startup ambiguity remains unknown across restart and replay', async t => {
  const mock = await fixture(t);
  mock.messages = [dispatch('unknown', 'bound'), dispatch('waiting', 'bound')];
  await mock.cli('unknown');
  const row = mock.open().store.get('unknown');
  assert.equal(row.eligibility, 'claimed');
  await mock.cli();
  assert.deepEqual(states(mock, 'unknown'), ['accepted', 'unknown']);
  assert.ok(mock.logs('restart_unknown_no_auto_start').length >= 2);
  assert.equal(mock.committed.get('unknown')[1].payload.turnId, undefined);
  assert.deepEqual(states(mock, 'waiting'), ['accepted']);
});

test('crash boundaries distinguish a bare claim from persisted native completion', async t => {
  const mock = await fixture(t);
  const a = dispatch('bare');
  const b = dispatch('native');
  const broken = new FakeAdapter();
  let starts = 0;
  broken.start = row => {
    starts++;
    if (row.dispatch.payload.task_id === 'bare') throw new Error('test crash after durable claim');
    return FakeAdapter.prototype.start.call(broken, row);
  };
  const daemon = mock.open(undefined, broken);
  daemon.ingest([a, b]);
  daemon.observe = () => { throw new Error('test crash after durable native evidence'); };
  await assert.rejects(daemon.start(daemon.store.get('bare')), /claim/);
  await assert.rejects(daemon.start(daemon.store.get('native')), /native evidence/);
  daemon.close();
  mock.messages = [a, b, cancel(b)];
  await mock.cli('failed');
  assert.equal(starts, 2);
  assert.deepEqual(states(mock, 'bare'), ['accepted', 'unknown']);
  assert.deepEqual(states(mock, 'native'), ['accepted', 'running', 'succeeded']);
  assert.equal(mock.open().store.get('native').interruptRequested, undefined);
  assert.equal(mock.logs('cancel_terminal').length, 1);
});

test('batch cancel revokes start, held turn serializes and yields matched interrupt evidence', async t => {
  const mock = await fixture(t);
  const held = dispatch('held', 'same');
  const waiting = dispatch('waiting', 'same');
  const revoked = dispatch('revoked');
  mock.messages = [held, waiting, revoked, cancel(revoked)];
  await mock.cli('hold');
  assert.deepEqual(states(mock, 'held'), ['accepted', 'running']);
  assert.deepEqual(states(mock, 'waiting'), ['accepted']);
  assert.equal(mock.committed.get('revoked').at(-1).payload.evidence, 'start_revoked');
  assert.equal(mock.open().store.get('revoked').native, undefined);
  mock.messages = [cancel(held)];
  await mock.cli('failed');
  assert.deepEqual(states(mock, 'held'), ['accepted', 'running', 'cancelled']);
  const [running, interrupted] = mock.committed.get('held').slice(1).map(e => e.payload);
  assert.equal(interrupted.evidence, 'interrupted');
  assert.equal(interrupted.threadId, running.threadId);
  assert.equal(interrupted.turnId, running.turnId);
  assert.equal(mock.open().store.get('held').interruptRequested, true);
  assert.deepEqual(states(mock, 'waiting'), ['accepted', 'running', 'failed']);
  for (const name of ['result_start_revoked', 'interrupt_requested', 'interrupt_returned']) {
    assert.equal(mock.logs(name).length, 1);
  }
  assert.equal(mock.committed.get('waiting').at(-1).payload.error.code, 'turn_failed');
});

test('failed SQLite ACK commit preserves the original outbox across reopen and replay', async t => {
  const mock = await fixture(t);
  const daemon = mock.open();
  const task = dispatch('rollback-replay');
  daemon.ingest([task, cancel(task)]);
  const original = daemon.store.get('rollback-replay');
  const db = daemon.store.db;
  db.exec(`
    PRAGMA foreign_keys = ON;
    CREATE TEMP TABLE parent(id INTEGER PRIMARY KEY);
    CREATE TEMP TABLE child(parent INTEGER REFERENCES parent(id) DEFERRABLE INITIALLY DEFERRED);
    CREATE TEMP TRIGGER fail_ack AFTER UPDATE ON LocalExecution
      BEGIN INSERT INTO child VALUES (1); END;
  `);
  await assert.rejects(daemon.flush('rollback-replay'), /FOREIGN KEY/);
  assert.deepEqual(daemon.store.get('rollback-replay'), original);
  assert.equal(mock.logs('sqlite_stage_failed').at(-1).reason, 'sqlite_commit_failed');
  assert.equal(mock.logs('event_acknowledged').length, 0);
  daemon.close();

  const adapter = new FakeAdapter();
  adapter.start = () => assert.fail('revoked task became eligible');
  const reopened = mock.open(undefined, adapter);
  assert.deepEqual(reopened.store.get('rollback-replay'), original);
  await reopened.cycle();
  assert.equal(mock.seen.find(message => message.type === 'sync').payload.last_event_seq, 0);
  assert.deepEqual(mock.seen.filter(message => message.type !== 'sync'), original.outbox);
  const final = reopened.store.get('rollback-replay');
  assert.equal(final.ack, original.seq);
  assert.deepEqual(final.outbox, []);
  assert.equal(final.eligibility, 'revoked');
});

test('interrupt acknowledgement alone keeps the turn running', async t => {
  const mock = await fixture(t);
  const task = dispatch('held', 'bound');
  mock.messages = [task];
  await mock.cli('hold');
  const adapter = new FakeAdapter();
  adapter.interrupt = native => native;
  const daemon = mock.open(undefined, adapter);
  mock.messages = [cancel(task)];
  await daemon.cycle();
  assert.equal(daemon.store.get('held').interruptRequested, true);
  assert.deepEqual(states(mock, 'held'), ['accepted', 'running']);
  daemon.close();
  await mock.cli();
  assert.equal(mock.committed.get('held').at(-1).payload.evidence, 'interrupted');
});

test('reject whole invalid batch, conflicting dispatch and cancel without corrupting state', async t => {
  const mock = await fixture(t);
  const task = dispatch('a');
  const invalid = dispatch('b');
  invalid.payload.instruction = 'changed';
  mock.messages = [task, invalid];
  const daemon = mock.open();
  await assert.rejects(daemon.cycle(), /invalid_hash/);
  assert.deepEqual(daemon.store.rows(), []);
  const wrongCancel = cancel(task);
  wrongCancel.payload.target = { ...task.payload.target, mode: 'bind_existing', threadId: 'elsewhere' };
  assert.throws(() => daemon.ingest([task, wrongCancel]), /cancel target/);
  assert.deepEqual(daemon.store.rows(), []);
  daemon.ingest([task]);
  const conflict = structuredClone(task);
  conflict.payload.instruction = 'changed';
  conflict.payload.content_hash = contentHash(conflict.payload);
  assert.throws(() => daemon.ingest([conflict]), /hash_conflict/);
  assert.deepEqual(daemon.store.get('a').dispatch, task);
});

test('malformed raw poll body never creates a start claim', async t => {
  const mock = await fixture(t);
  mock.poll = (_, res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(`{"messages":[${JSON.stringify(base)}],"\\u006dessages":[]}`);
  };
  await assert.rejects(mock.cli(), /duplicate key/);
  assert.deepEqual(mock.open().store.rows(), []);
});

test('403 terminates continuous CLI and stops before execution', async t => {
  const mock = await fixture(t);
  mock.poll = (_, __, reply) => reply(403, { code: 'unauthorized', message: 'wrong scope' });
  await assert.rejects(mock.cli(undefined, false), /HTTP 403 unauthorized/);
  assert.equal(mock.logs('poll_started').length, 1);
  assert.equal(mock.logs('poll_failed')[0].http_status, 403);
  assert.equal(mock.logs('cli_error')[0].level, 'error');
  assert.equal(mock.logs('cli_retry').length, 0);
  assert.deepEqual(mock.open().store.rows(), []);
});

test('inputs are validated before start, dot paths encoded and duplicates counted once', async t => {
  const mock = await fixture(t);
  const bytes = Buffer.from('abc');
  const ref = { artifact_id: '..', hash: sha256(bytes) };
  const task = dispatch('.', undefined, [ref, ref]);
  mock.messages = [task];
  let good = false;
  let requests = 0;
  mock.routes.set('GET /v1/artifacts/%2E/%2E%2E', (_, res) => {
    requests++;
    res.writeHead(200, { 'Content-Type': 'text/plain', 'Content-Length': 3 });
    res.end(good ? bytes : Buffer.from('bad'));
  });
  const daemon = mock.open();
  await assert.rejects(daemon.cycle(), /invalid_hash/);
  assert.equal(daemon.store.get('.').eligibility, 'eligible');
  good = true;
  await daemon.cycle();
  assert.equal(requests, 2);
  const row = daemon.store.get('.');
  assert.deepEqual(readFileSync(join(mock.config.artifacts, row.inputs[0].file)), bytes);
  assert.equal(row.inputs.length, 1);
  assert.deepEqual(states(mock, '.'), ['accepted', 'running', 'succeeded']);
});

test('output staging rejects unsafe paths, media, duplicate IDs and size limits', async t => {
  const mock = await fixture(t);
  const artifacts = new Artifacts(mock.config.artifacts, undefined, mock.log);
  const task = dispatch('a');
  const out = { artifact_id: 'out', type: 'text/plain', file: 'file' };
  writeFileSync(join(mock.config.artifacts, 'file'), 'abc');
  symlinkSync('/nonexistent', join(mock.config.artifacts, 'link'));
  assert.throws(() => artifacts.stage(task, [], [{ ...out, file: '..' }]), /path/);
  assert.throws(() => artifacts.stage(task, [], [{ ...out, file: 'link' }]), /symlink/);
  assert.throws(() => artifacts.stage(task, [], [{ ...out, type: 'text/html' }]), /unsupported_media_type/);
  assert.throws(() => artifacts.stage(task, [{ artifact_id: 'out', size: 0 }], [out]), /conflict/);
  assert.throws(() => artifacts.stage(task, [{ artifact_id: 'in1', size: FILE_LIMIT }, { artifact_id: 'in2', size: FILE_LIMIT }], [out]), /too_large/);
  truncateSync(join(mock.config.artifacts, 'file'), FILE_LIMIT + 1);
  assert.throws(() => artifacts.stage(task, [], [out]), /too_large/);
  assert.equal(TASK_LIMIT, 2 * FILE_LIMIT);
  assert.deepEqual(mock.logs('artifact_output_rejected').map(log => log.reason),
    ['unsafe_path', 'unsafe_path', 'media_type', 'duplicate_id', 'quota_exceeded', 'size_limit']);
});

test('output publication retries stable manifest and verified bytes before committing result', async t => {
  const mock = await fixture(t);
  const task = dispatch('task/outputs');
  mock.messages = [task];
  const adapter = new FakeAdapter();
  adapter.start = row => ({
    ...FakeAdapter.prototype.start.call(adapter, row),
    outputs: [{ artifact_id: 'out/📁', type: 'text/markdown', file: 'report' }],
  });
  const daemon = mock.open(undefined, adapter);
  const file = join(mock.config.artifacts, 'report');
  const bytes = Buffer.from('SYNTHETIC_PRIVATE_FILE_BYTES\n');
  writeFileSync(file, bytes);
  const uploads = [];
  mock.routes.set('POST /v1/artifacts/manifest', (req, res, body) => {
    assert.equal(req.headers['content-type'], 'application/json');
    uploads.push(checkEnvelope(decodeJSON(body)));
    res.writeHead(204).end();
  });
  let puts = 0;
  mock.routes.set(`PUT ${artifactRoute('task/outputs', 'out/📁')}`, (req, res, body) => {
    assert.equal(req.headers['content-type'], 'application/octet-stream');
    assert.deepEqual(body, bytes);
    if (++puts === 1) res.destroy();
    else res.writeHead(204).end();
  });
  mock.beforeEvent = message => {
    if (message.type === 'result') assert.equal(puts, 2);
    return false;
  };
  await assert.rejects(daemon.cycle());
  assert.deepEqual(states(mock, 'task/outputs'), ['accepted', 'running']);
  daemon.close();
  writeFileSync(file, 'changed source after staging');
  await mock.cli();
  assert.deepEqual(uploads[0], uploads[1]);
  assert.equal(uploads[1].payload.hash, sha256(bytes));
  assert.equal(uploads[1].payload.size, bytes.length);
  assert.deepEqual(mock.committed.get('task/outputs').at(-1).payload.artifact_ids, ['out/📁']);
  assert.equal(mock.logs('artifact_output_staged').length, 1);
  const [rejection] = mock.logs('artifact_publish_rejected');
  assert.equal(rejection.message_id_hash, 'sha256:' + sha256(uploads[0].message_id));
  assert.equal(rejection.event_seq, 3);
  assert.equal(mock.logs('artifact_output_published')[0].message_id_hash, rejection.message_id_hash);
  assert.ok(!mock.lines.join('').includes(bytes.toString().trim()));
});

test('1 KiB multibyte task produces bounded fake IDs across SQLite restart', async t => {
  const mock = await fixture(t);
  const id = '界'.repeat(341) + 'a';
  const boundThread = 'existing-thread';
  const boundId = 'bound-task';
  const task = dispatch(id);
  task.message_id = 'long-task-dispatch';
  task.payload.idempotency_key = 'long-task-key';
  mock.messages = [task, dispatch(boundId, boundThread)];

  let daemon = mock.open('hold');
  await daemon.cycle();
  const { threadId, turnId } = daemon.store.get(id);
  assert.match(threadId, /^fake-thread:[0-9a-f]{64}$/);
  assert.match(turnId, /^fake-turn:[0-9a-f]{64}$/);
  assert.equal(daemon.store.get(boundId).threadId, boundThread);
  daemon.close();

  daemon = mock.open('hold');
  await daemon.cycle();
  assert.equal(daemon.store.get(id).threadId, threadId);
  assert.equal(daemon.store.get(id).turnId, turnId);
  assert.equal(daemon.adapter.thread(task.payload), threadId);
  assert.equal(daemon.adapter.turn(task.payload), turnId);
  assert.equal(daemon.store.get(boundId).threadId, boundThread);
});

test('ingest and artifact rejection logs omit secrets and retain bounded linkage', async t => {
  const mock = await fixture(t);
  const task = dispatch('redaction-task', 'redaction-thread', [
    { artifact_id: 'artifact', hash: sha256('expected') },
  ]);
  task.payload.instruction = 'SYNTHETIC_PRIVATE_INSTRUCTION';
  const daemon = mock.open();
  const oversized = structuredClone(task);
  oversized.payload.task_id = '界'.repeat(342);
  assert.throws(() => daemon.ingest([oversized]), /too_large/);
  assert.throws(() => daemon.ingest([task]), /invalid_hash/);
  const [large, mismatch] = mock.logs('ingest_rejected');
  assert.equal(large.reason, 'oversized_id');
  assert.equal(large.task_id_hash, undefined);
  assert.equal(large.message_id_hash, mismatch.message_id_hash);
  assert.equal(mismatch.reason, 'hash_mismatch');
  assert.equal(mismatch.task_id_hash, 'sha256:' + sha256(task.payload.task_id));
  task.payload.content_hash = contentHash(task.payload);
  mock.messages = [task];
  mock.routes.set('GET /v1/artifacts/redaction-task/artifact', (_, res) => {
    res.writeHead(404, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({ code: 'synthetic_private_api_code', message: 'SYNTHETIC_PRIVATE_API_MESSAGE' }));
  });
  await assert.rejects(daemon.cycle(), /HTTP 404/);
  const [artifact] = mock.logs('artifact_input_rejected');
  assert.equal(artifact.task_id_hash, mismatch.task_id_hash);
  assert.equal(artifact.message_id_hash, mismatch.message_id_hash);
  assert.equal(artifact.executor_id_hash, mismatch.executor_id_hash);
  assert.equal(artifact.agent_id_hash, mismatch.agent_id_hash);
  assert.equal(artifact.threadId_hash, mismatch.threadId_hash);
  assert.equal(artifact.event_seq, 1);
  assert.equal(artifact.http_status, 404);
  assert.doesNotMatch(mock.lines.join(''), /SYNTHETIC_PRIVATE|synthetic_private|local-test/);
});

test('sync conflict logs the same message linkage when retried', async t => {
  const mock = await fixture(t);
  mock.messages = [dispatch('sync-conflict')];
  let daemon = mock.open('hold');
  await daemon.cycle();
  daemon.close();
  daemon = mock.open();
  mock.beforeEvent = (message, _, reply) => {
    if (message.type !== 'sync') return false;
    reply(409, { code: 'conflict', message: 'SYNTHETIC_PRIVATE_CONFLICT' });
    return true;
  };
  await assert.rejects(daemon.cycle(), /HTTP 409/);
  const [conflict] = mock.logs('sync_conflict');
  assert.equal(conflict.reason, 'conflict');
  assert.equal(conflict.event_seq, 2);
  assert.match(conflict.threadId_hash, /^sha256:[0-9a-f]{64}$/);
  assert.match(conflict.turnId_hash, /^sha256:[0-9a-f]{64}$/);
  assert.doesNotMatch(mock.lines.join(''), /SYNTHETIC_PRIVATE_CONFLICT/);
  mock.beforeEvent = undefined;
  await daemon.cycle();
  assert.ok(mock.logs('event_acknowledged').some(log => log.message_id_hash === conflict.message_id_hash));
});

test('terminal completion during interrupt retains its result evidence', async t => {
  const mock = await fixture(t);
  const task = dispatch('terminal-race');
  mock.messages = [task];
  const adapter = new FakeAdapter('hold');
  adapter.interrupt = native => ({ ...native, terminal: 'succeeded' });
  const daemon = mock.open(undefined, adapter);
  await daemon.cycle();
  mock.messages = [cancel(task)];
  await daemon.cycle();
  assert.deepEqual(states(mock, 'terminal-race'), ['accepted', 'running', 'succeeded']);
  const [race] = mock.logs('interrupt_terminal_race');
  assert.equal(race.turnId_hash, 'sha256:' + sha256(daemon.store.get('terminal-race').turnId));
});

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

const syntheticFinalText = 'Synthetic native final answer';

function syntheticNative(mock) {
  const connection = {};
  const calls = [];
  const host = {
    connection, calls, settlesOnClose: true,
    registration: {
      server: mock.config.server, executorId: 'pc-1', agentId: 'codex-1',
      nativeEnvironmentId: 'synthetic-env', endpoint: 'synthetic-endpoint', version: 'synthetic-version',
    },
    authorize(context) {
      return { connection, endpoint: host.registration.endpoint, version: host.registration.version,
        exclusive: true, userAuthorized: true, interruptTurnId: context.turnId };
    },
    subscribe(notify, disconnected) {
      host.notify = notify;
      host.disconnected = disconnected;
    },
    async closeAndDrain() {},
    async openThread(context) {
      calls.push(context);
      return { connection, threadId: context.threadId ?? 'thread-' + context.taskId };
    },
    async startTurn(context) {
      calls.push(context);
      return { connection, threadId: context.threadId, turnId: 'turn-' + context.taskId };
    },
    async interrupt(context) {
      calls.push(context);
      return { connection, threadId: context.threadId, turnId: context.turnId, accepted: true };
    },
    async reconcile(context) {
      calls.push(context);
      return { connection, threadId: context.threadId, turnId: context.turnId, terminal: 'succeeded', verifiedText: syntheticFinalText };
    },
  };
  return host;
}

function editFact(daemon, id, fields) {
  return daemon.store.journal.transaction(tx => {
    tx.save(id, { ...tx.get(id), ...fields });
  });
}

function failNativeCommit(daemon, when) {
  daemon.store.db.exec(`
    PRAGMA foreign_keys = ON;
    CREATE TEMP TABLE native_parent(id INTEGER PRIMARY KEY);
    CREATE TEMP TABLE native_child(parent INTEGER REFERENCES native_parent(id) DEFERRABLE INITIALLY DEFERRED);
    CREATE TEMP TRIGGER fail_native AFTER UPDATE ON NativeFact WHEN ${when}
      BEGIN INSERT INTO native_child VALUES (1); END;
  `);
}

test('native same connection rolls back facts, projection and envelopes and rejects transaction misuse', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  daemon.ingest([dispatch('atomic', 'native-thread')]);
  const { journal, db } = daemon.store;
  const original = daemon.store.get('atomic');
  let escaped;
  assert.throws(() => journal.transaction(async () => {}), /synchronous/);
  assert.throws(() => journal.transaction(tx => {
    escaped = tx;
    tx.save('atomic', { ...tx.get('atomic'), claimed: 'resume' });
    assert.equal(db.prepare('SELECT owner_thread FROM NativeFact WHERE task_id = ?').get('atomic').owner_thread, 'native-thread');
    // biome-ignore lint/suspicious/noThenProperty: Exercise the transaction guard against thenables.
    return { then() {} };
  }), /thenable/);
  assert.throws(() => escaped.get('atomic'), /inactive/);
  assert.throws(() => journal.transaction(() => journal.transaction(() => {})), /non-nested/);
  assert.deepEqual(daemon.store.get('atomic'), original);
  assert.equal(daemon.store.nativeGet('atomic').claimed, undefined);

  failNativeCommit(daemon, "json_extract(NEW.record, '$.claimed') IS NOT NULL");
  await assert.rejects(daemon.startNative('atomic'), /FOREIGN KEY/);
  assert.deepEqual(host.calls, []);
  assert.equal(daemon.store.quarantined, true);
  assert.deepEqual(daemon.store.get('atomic'), original);
  assert.equal(daemon.store.nativeGet('atomic').claimed, undefined);
});

test('native ambiguous crash boundaries reopen without resubmission and replay original terminal envelope', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  let daemon = mock.open(undefined, undefined, host);
  for (const id of ['before-send', 'sent-no-reply', 'reply-no-commit', 'before-ack']) {
    daemon.ingest([dispatch(id, 'thread-' + id)]);
  }
  editFact(daemon, 'before-send', { claimed: 'resume' });
  host.openThread = async context => {
    host.calls.push(context);
    if (context.taskId === 'sent-no-reply') throw new Error('synthetic lost reply');
    failNativeCommit(daemon, "NEW.thread_id IS NOT NULL");
    return { connection: host.connection, threadId: context.threadId };
  };
  await assert.rejects(daemon.startNative('sent-no-reply'), /synthetic lost reply/);
  await assert.rejects(daemon.startNative('reply-no-commit'), /FOREIGN KEY/);
  assert.equal(daemon.store.nativeGet('reply-no-commit').threadId, undefined);
  await daemon.close();

  const second = syntheticNative(mock);
  daemon = mock.open(undefined, undefined, second);
  for (const id of ['before-send', 'sent-no-reply', 'reply-no-commit']) {
    assert.equal(daemon.store.get(id).state, 'unknown');
    await daemon.startNative(id);
  }
  assert.deepEqual(second.calls, []);
  await daemon.startNative('before-ack');
  const frame = { connection: second.connection, threadId: 'thread-before-ack', turnId: 'turn-before-ack', terminal: 'succeeded', verifiedText: syntheticFinalText };
  const { verifiedText, ...missingText } = frame;
  const running = daemon.store.get('before-ack');
  assert.equal(second.notify(missingText), false);
  assert.deepEqual(daemon.store.get('before-ack'), running);
  assert.equal(second.notify(frame), true);
  assert.equal(second.notify(frame), false);
  const original = daemon.store.get('before-ack').outbox;
  assert.equal(original.length, 3);
  assert.equal(original.at(-1).payload.summary, verifiedText);
  await daemon.close();

  const third = syntheticNative(mock);
  daemon = mock.open(undefined, undefined, third);
  assert.equal(daemon.store.nativeGet('before-ack').verifiedText, verifiedText);
  assert.deepEqual(daemon.store.get('before-ack').outbox, original);
  await daemon.cycle();
  assert.deepEqual(mock.seen.filter(message => message.payload.task_id === 'before-ack' && message.type !== 'sync'), original);
  assert.deepEqual(third.calls, []);
});

test('native poll continues during bounded starts, protects actual thread ownership and prioritizes cancel', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const pendingRead = deferred();
  host.reconcile = async context => {
    host.calls.push(context);
    if (context.taskId === 'other') await pendingRead.promise;
    return { connection: host.connection, threadId: context.threadId, turnId: context.turnId };
  };
  const entered = deferred();
  const pending = deferred();
  const start = host.startTurn;
  host.startTurn = async context => {
    if (context.taskId !== 'pending') return start(context);
    entered.resolve();
    return pending.promise;
  };
  host.closeAndDrain = async () => {
    pending.resolve({ connection: host.connection, threadId: 'shared', turnId: 'exact-turn' });
    pendingRead.resolve();
  };
  const daemon = mock.open(undefined, undefined, host);
  const task = dispatch('pending', 'shared');
  const peer = dispatch('same', 'shared');
  const other = dispatch('other', 'separate');
  const revoked = dispatch('revoked-native');
  // The two start slots admit pending and other before the same-thread peer.
  mock.messages = [task, other, peer, revoked, cancel(revoked)];
  await daemon.cycle();
  await entered.promise;
  await daemon.operations.get(JSON.stringify(['start', 'other']));
  mock.messages = [task, cancel(task), cancel(task)];
  await daemon.cycle();
  assert.equal(host.calls.filter(call => call.operation === 'reconcile' && call.taskId === 'other').length, 1);
  assert.equal(daemon.store.get('pending').state, 'accepted');
  assert.deepEqual(daemon.store.get('pending').cancel, cancel(task));
  assert.equal(daemon.store.get('same').eligibility, 'eligible');
  assert.equal(daemon.store.get('other').state, 'running');
  assert.equal(daemon.store.get('revoked-native').state, 'cancelled');
  assert.equal(host.notify({ connection: {}, threadId: 'shared', turnId: 'exact-turn', terminal: 'failed' }), false);
  pending.resolve({ connection: host.connection, threadId: 'shared', turnId: 'exact-turn' });
  await daemon.operations.get(JSON.stringify(['start', 'pending']));
  await daemon.cycle();
  await daemon.operations.get(JSON.stringify(['interrupt', 'pending']));
  assert.equal(host.calls.filter(call => call.operation === 'reconcile' && call.taskId === 'other').length, 1);
  pendingRead.resolve();
  await Promise.all([...daemon.operations.values()]);
  const interrupt = host.calls.find(call => call.operation === 'interrupt');
  assert.equal(interrupt.turnId, 'exact-turn');
  assert.equal(daemon.store.nativeGet('pending').interruptAcknowledged, true);
  assert.equal(daemon.store.get('pending').state, 'running');
  assert.equal(host.notify({ connection: host.connection, threadId: 'shared', turnId: 'wrong', terminal: 'failed' }), false);
  assert.equal(host.notify({ connection: host.connection, threadId: 'shared', turnId: 'exact-turn', terminal: 'succeeded', verifiedText: syntheticFinalText }), true);
  assert.equal(daemon.store.get('pending').state, 'succeeded');
});

function trackNativeQueue(daemon) {
  const peaks = { interrupt: 0, read: 0, start: 0, total: 0 };
  const launch = daemon.launchNative.bind(daemon);
  daemon.launchNative = (...args) => {
    const operation = launch(...args);
    const entries = [...daemon.operations.keys()].map(key => JSON.parse(key));
    for (const kind of ['interrupt', 'read', 'start']) {
      peaks[kind] = Math.max(peaks[kind], entries.filter(([queued]) => queued === kind).length);
    }
    peaks.total = Math.max(peaks.total, entries.length);
    return operation;
  };
  return peaks;
}

test('native poll admits exact unknown recovery and start during four persistent interrupt denials', async t => {
  const mock = await fixture(t);
  const initial = syntheticNative(mock);
  const denied = Array.from({ length: 4 }, (_, i) => dispatch('denied-' + i));
  const recover = dispatch('recover-fair', 'exact-recovery-thread');
  let daemon = mock.open(undefined, undefined, initial);
  daemon.ingest([...denied, recover]);
  for (const id of [...denied.map(task => task.payload.task_id), 'recover-fair']) await daemon.startNative(id);
  await daemon.close();

  const host = syntheticNative(mock);
  daemon = mock.open(undefined, undefined, host);
  assert.equal(daemon.store.get('recover-fair').state, 'unknown');
  const attempts = [];
  const authorize = host.authorize;
  host.authorize = context => {
    attempts.push(context);
    if (context.operation === 'interrupt' ||
        (context.operation === 'reconcile' && context.taskId !== 'recover-fair')) return;
    return authorize(context);
  };
  const peaks = trackNativeQueue(daemon);
  mock.messages = [...denied.map(cancel), dispatch('start-fair')];
  for (let poll = 0; poll < 4; poll++) {
    await daemon.cycle();
    await Promise.all([...daemon.operations.values()]);
  }
  for (const task of denied) {
    const id = task.payload.task_id;
    assert.equal(attempts.filter(call => call.operation === 'interrupt' && call.taskId === id).length, 2);
    assert.equal(daemon.store.nativeGet(id).interruptClaimed, undefined);
  }
  const reads = host.calls.filter(call => call.operation === 'reconcile');
  assert.deepEqual(reads.map(call => [call.taskId, call.threadId, call.turnId]),
    [['recover-fair', 'exact-recovery-thread', 'turn-recover-fair']]);
  assert.equal(attempts.filter(call => call.operation === 'reconcile' && call.taskId === 'recover-fair').length, 1);
  assert.deepEqual(attempts.filter(call => call.taskId === 'start-fair' && call.operation !== 'reconcile')
    .map(call => call.operation), ['create', 'create', 'start', 'start']);
  assert.deepEqual(host.calls.filter(call => call.operation === 'start').map(call => call.taskId), ['start-fair']);
  assert.equal(host.calls.filter(call => call.operation === 'interrupt').length, 0);
  assert.equal(daemon.store.get('recover-fair').state, 'succeeded');
  assert.equal(daemon.store.get('start-fair').state, 'running');
  assert.deepEqual(peaks, { interrupt: 4, read: 2, start: 1, total: 7 });
});

test('native cancel rotor authorizes the ninth exact interrupt amid eight persistent denials', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const tasks = Array.from({ length: 9 }, (_, i) => dispatch('interrupt-' + i));
  daemon.ingest(tasks);
  for (const task of tasks) await daemon.startNative(task.payload.task_id);
  host.calls.length = 0;
  const attempts = [];
  const authorize = host.authorize;
  host.authorize = context => {
    if (context.operation !== 'interrupt') return;
    attempts.push(context);
    if (context.taskId === 'interrupt-8') return authorize(context);
  };
  const peaks = trackNativeQueue(daemon);
  mock.messages = tasks.map(cancel);
  for (let poll = 0; poll < 6; poll++) {
    await daemon.cycle();
    await Promise.all([...daemon.operations.values()]);
    assert.equal(attempts.filter(call => call.taskId === 'interrupt-8').length, poll < 2 ? 0 : 1);
  }
  assert.deepEqual(attempts.slice(0, 9).map(call => call.taskId), tasks.map(task => task.payload.task_id));
  for (const task of tasks.slice(0, 8)) {
    assert.equal(attempts.filter(call => call.taskId === task.payload.task_id).length, 2);
    assert.equal(daemon.store.nativeGet(task.payload.task_id).interruptClaimed, undefined);
  }
  assert.deepEqual(host.calls.map(call => [call.operation, call.taskId, call.threadId, call.turnId]),
    [['interrupt', 'interrupt-8', 'thread-interrupt-8', 'turn-interrupt-8']]);
  assert.equal(host.calls[0].connection, host.connection);
  assert.equal(daemon.store.nativeGet('interrupt-8').interruptAcknowledged, true);
  assert.deepEqual(peaks, { interrupt: 4, read: 2, start: 0, total: 6 });
});

test('native poll reserves all lanes through in-flight dedup and changing eligibility', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const busy = Array.from({ length: 6 }, (_, i) => dispatch('busy-' + i));
  daemon.ingest(busy);
  for (const task of busy) await daemon.startNative(task.payload.task_id);
  host.calls.length = 0;
  const reads = [deferred(), deferred()];
  const interrupts = Array.from({ length: 4 }, deferred);
  const starts = [deferred(), deferred()];
  host.closeAndDrain = async () => {
    for (const wait of [...reads, ...interrupts, ...starts]) wait.resolve();
  };
  const read = host.reconcile;
  host.reconcile = async context => {
    const frame = await read(context);
    if (context.taskId === 'busy-0') await reads[0].promise;
    if (context.taskId === 'busy-1') await reads[1].promise;
    return { ...frame, terminal: undefined };
  };
  const interrupt = host.interrupt;
  host.interrupt = async context => {
    const frame = await interrupt(context);
    await interrupts[Number(context.taskId.at(-1))]?.promise;
    return frame;
  };
  const start = host.startTurn;
  host.startTurn = async context => {
    const frame = await start(context);
    await starts[Number(context.taskId.at(-1))]?.promise;
    return frame;
  };
  const peaks = trackNativeQueue(daemon);
  const entries = () => [...daemon.operations.keys()].map(key => JSON.parse(key));
  const pending = (kind, id) => daemon.operations.get(JSON.stringify([kind, id]));
  const ids = operation => host.calls.filter(call => call.operation === operation).map(call => call.taskId);
  mock.messages = [...busy.slice(0, 4).map(cancel), dispatch('start-0'), dispatch('start-1'), dispatch('start-2')];
  await daemon.cycle();
  assert.deepEqual(entries(), [
    ['interrupt', 'busy-0'], ['interrupt', 'busy-1'], ['interrupt', 'busy-2'], ['interrupt', 'busy-3'],
    ['read', 'busy-0'], ['read', 'busy-1'], ['start', 'start-0'], ['start', 'start-1'],
  ]);
  assert.equal(host.notify({ connection: host.connection, threadId: 'thread-busy-0',
    turnId: 'turn-busy-0', terminal: 'succeeded', verifiedText: syntheticFinalText }), true);
  mock.messages = [cancel(busy[4]), dispatch('start-3')];
  await daemon.cycle();
  assert.equal(daemon.operations.size, 8);
  assert.deepEqual(ids('interrupt'), ['busy-0', 'busy-1', 'busy-2', 'busy-3']);
  assert.deepEqual(ids('reconcile'), ['busy-0', 'busy-1']);
  assert.deepEqual(ids('start'), ['start-0', 'start-1']);

  interrupts[0].resolve();
  reads[0].resolve();
  starts[0].resolve();
  await Promise.all([pending('interrupt', 'busy-0'), pending('read', 'busy-0'), pending('start', 'start-0')]);
  daemon.scheduleNative('busy-4', 'interrupt');
  assert.equal(pending('interrupt', 'busy-4'), undefined);
  const inFlightRead = pending('read', 'busy-1');
  daemon.scheduleNative('busy-1', 'read');
  assert.equal(pending('read', 'busy-1'), inFlightRead);
  assert.equal(daemon.operations.size, 5);
  const held = new Set([pending('interrupt', 'busy-1'), pending('interrupt', 'busy-2'),
    pending('interrupt', 'busy-3'), inFlightRead, pending('start', 'start-1')]);
  mock.messages = [];
  for (let poll = 0; poll < 8; poll++) {
    await daemon.cycle();
    await Promise.all([...daemon.operations.values()].filter(operation => !held.has(operation)));
    if (poll === 0) {
      assert.equal(ids('interrupt').at(-1), 'busy-4');
      assert.equal(ids('reconcile').at(-1), 'busy-2');
      assert.equal(ids('start').at(-1), 'start-2');
    }
  }
  assert.deepEqual(ids('interrupt'), ['busy-0', 'busy-1', 'busy-2', 'busy-3', 'busy-4']);
  assert.deepEqual(ids('start'), ['start-0', 'start-1', 'start-2', 'start-3']);
  assert.equal(ids('reconcile').filter(id => id === 'busy-0').length, 1);
  assert.equal(ids('reconcile').filter(id => id === 'busy-1').length, 1);
  assert.ok(ids('reconcile').filter(id => id === 'busy-2').length > 1);
  assert.equal(daemon.store.get('busy-2').state, 'running');
  assert.equal(daemon.store.get('start-3').state, 'running');
  assert.deepEqual(peaks, { interrupt: 4, read: 2, start: 2, total: 8 });
});

test('native early terminal is exact, projects on notify and survives shutdown drain', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  daemon.ingest([dispatch('early'), dispatch('closing')]);
  const start = host.startTurn;
  host.startTurn = async context => {
    const reply = await start(context);
    if (context.taskId === 'early') {
      host.notify({ ...reply, turnId: 'wrong', terminal: 'failed' });
      host.notify({ ...reply, terminal: 'succeeded', verifiedText: syntheticFinalText });
    }
    return reply;
  };
  await daemon.startNative('early');
  assert.deepEqual(daemon.store.get('early').outbox.map(e => e.payload.execution_state), ['accepted', 'running', 'succeeded']);
  await daemon.startNative('closing');
  const closingFrame = { connection: host.connection, threadId: 'thread-closing', turnId: 'turn-closing', terminal: 'failed' };
  host.closeAndDrain = async () => {
    await Promise.resolve();
    assert.equal(daemon.store.db.isOpen, true);
    assert.equal(host.notify(closingFrame), true);
    assert.equal(daemon.store.get('closing').outbox.at(-1).payload.execution_state, 'failed');
  };
  await daemon.close();
  assert.equal(daemon.store.db.isOpen, false);
  assert.equal(host.notify(closingFrame), false);
  const reopened = mock.open(undefined, undefined, syntheticNative(mock));
  assert.equal(reopened.store.get('closing').artifactStatus, 'not_connected');
  assert.equal(reopened.store.get('closing').state, 'failed');
});

test('native authorization defaults to deny and normal poll retries authorization for one exact interrupt', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const authorize = host.authorize;
  const daemon = mock.open(undefined, undefined, host);
  const task = dispatch('deny', 'bound-native');
  daemon.ingest([task]);
  for (const override of [{ userAuthorized: false }, { exclusive: false }, { version: 'wrong' }, { connection: {} }]) {
    host.authorize = context => ({ ...authorize(context), ...override });
    await daemon.startNative('deny');
  }
  host.registration.endpoint = 'drifted';
  host.authorize = authorize;
  await daemon.startNative('deny');
  assert.deepEqual(host.calls, []);
  host.registration.endpoint = 'synthetic-endpoint';

  await daemon.startNative('deny');
  mock.messages = [cancel(task)];
  host.authorize = context => context.operation === 'interrupt'
    ? { ...authorize(context), interruptTurnId: 'different-turn' } : undefined;
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(host.calls.some(call => call.operation === 'interrupt'), false);
  assert.deepEqual(daemon.store.get('deny').cancel, cancel(task));
  assert.equal(daemon.store.nativeGet('deny').interruptClaimed, undefined);
  const permits = [];
  host.authorize = context => {
    if (context.operation !== 'interrupt') return;
    const proof = authorize(context);
    permits.push(proof);
    return proof;
  };
  for (let i = 0; i < 2; i++) {
    await daemon.cycle();
    await Promise.all([...daemon.operations.values()]);
  }
  const interrupts = host.calls.filter(call => call.operation === 'interrupt');
  assert.equal(permits.length, 1);
  assert.equal(interrupts.length, 1);
  assert.equal(interrupts[0].proof, permits[0]);
  assert.equal(interrupts[0].connection, host.connection);
  assert.equal(interrupts[0].threadId, 'bound-native');
  assert.equal(interrupts[0].turnId, 'turn-deny');
  assert.equal(daemon.store.nativeGet('deny').interruptAcknowledged, true);
  assert.equal(daemon.store.get('deny').state, 'running');
});

test('native normal poll reconciles only exact mapped turns after reopen', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  let daemon = mock.open(undefined, undefined, host);
  daemon.ingest([dispatch('recover', 'bound-native'), dispatch('no-turn', 'owned-without-turn')]);
  await daemon.startNative('recover');
  editFact(daemon, 'no-turn', { claimed: 'resume', threadId: 'owned-without-turn', turnClaimed: true });
  await daemon.close();

  const drifted = syntheticNative(mock);
  drifted.registration.endpoint = 'another-registration';
  assert.throws(() => mock.open(undefined, undefined, drifted), /registration drift/);
  const reopened = syntheticNative(mock);
  daemon = mock.open(undefined, undefined, reopened);
  assert.equal(daemon.store.get('recover').state, 'unknown');
  assert.equal(daemon.store.journal.transaction(tx => tx.threadOwner('bound-native')), 'recover');
  const before = daemon.store.get('recover').seq;
  const authorizeRead = reopened.authorize;
  const proofs = [];
  reopened.authorize = context => {
    assert.equal(context.operation, 'reconcile');
    assert.equal(context.taskId, 'recover');
    assert.equal(context.connection, reopened.connection);
    assert.equal(context.threadId, 'bound-native');
    assert.equal(context.turnId, 'turn-recover');
    const proof = { ...authorizeRead(context), exclusive: proofs.length > 0 };
    proofs.push(proof);
    return proof;
  };
  const read = reopened.reconcile;
  reopened.reconcile = async context => ({ ...await read(context), turnId: 'wrong' });
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.deepEqual(reopened.calls, []);
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(daemon.store.get('recover').seq, before);
  reopened.reconcile = read;
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(daemon.store.get('recover').state, 'succeeded');
  assert.equal(daemon.store.journal.transaction(tx => tx.threadOwner('bound-native')), undefined);
  assert.equal(daemon.store.journal.transaction(tx => tx.threadOwner('owned-without-turn')), 'no-turn');
  assert.equal(daemon.store.get('no-turn').state, 'unknown');
  const final = daemon.store.get('recover');
  assert.equal(reopened.notify({ connection: reopened.connection, threadId: 'bound-native',
    turnId: 'turn-recover', terminal: 'succeeded', verifiedText: syntheticFinalText }), false);
  await daemon.cycle();
  assert.equal(daemon.store.get('recover').seq, final.seq);
  assert.equal(daemon.store.get('recover').resultRef, final.resultRef);
  assert.equal(proofs.length, 3);
  assert.deepEqual(reopened.calls.map(call => call.operation), ['reconcile', 'reconcile']);
  assert.equal(reopened.calls[0].proof, proofs[1]);
  assert.equal(reopened.calls[1].proof, proofs[2]);
});

test('native normal poll reads running without notification and stops reading after disconnect', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  mock.messages = [dispatch('silent'), dispatch('disconnect')];
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  const before = daemon.store.get('silent').seq;
  const read = host.reconcile;
  host.reconcile = async context => {
    assert.equal(daemon.store.get(context.taskId).state, 'running');
    if (context.taskId === 'silent') return read(context);
    host.calls.push(context);
  };
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(daemon.store.get('silent').state, 'succeeded');
  assert.equal(daemon.store.get('silent').seq, before + 1);
  assert.equal(daemon.store.get('disconnect').state, 'running');
  host.disconnected(host.connection);
  assert.equal(daemon.store.get('disconnect').state, 'unknown');
  const calls = host.calls.length;
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(host.calls.length, calls);
});

test('native queue closed before its microtask skips database work and interrupt claim', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const task = dispatch('queued-close');
  daemon.ingest([task]);
  await daemon.startNative('queued-close');
  daemon.ingest([cancel(task), dispatch('queued-start')]);
  daemon.scheduleNative('queued-close', 'interrupt');
  daemon.scheduleNative('queued-close', 'read');
  daemon.scheduleNative('queued-start', 'start');
  assert.equal(daemon.operations.size, 3);
  const nativeGet = daemon.store.nativeGet.bind(daemon.store);
  const get = daemon.store.get.bind(daemon.store);
  let reads = 0;
  let stages = 0;
  const download = daemon.artifacts.download.bind(daemon.artifacts);
  daemon.store.nativeGet = id => { reads++; return nativeGet(id); };
  daemon.store.get = id => { reads++; return get(id); };
  daemon.artifacts.download = (...args) => { stages++; return download(...args); };
  const draining = deferred();
  host.closeAndDrain = () => draining.promise;
  const closing = daemon.close();
  try {
    await Promise.all([...daemon.operations.values()]);
    assert.equal(daemon.store.db.isOpen, true);
    assert.equal(reads, 0);
    assert.equal(stages, 0);
    assert.equal(nativeGet('queued-close').interruptClaimed, undefined);
    assert.equal(nativeGet('queued-start').claimed, undefined);
    assert.deepEqual(host.calls.map(call => call.operation), ['create', 'start']);
  } finally {
    draining.resolve();
    await closing;
  }
  assert.equal(daemon.store.db.isOpen, false);
});

test('native interrupt rechecks terminal and closing changes during authorization', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const done = dispatch('during-auth-terminal');
  const closing = dispatch('during-auth-close');
  daemon.ingest([done, closing]);
  await daemon.startNative('during-auth-terminal');
  await daemon.startNative('during-auth-close');
  const authorize = host.authorize;
  host.authorize = context => {
    if (context.operation !== 'interrupt') return;
    if (context.taskId === 'during-auth-terminal') {
      assert.equal(host.notify({ connection: host.connection, threadId: context.threadId,
        turnId: context.turnId, terminal: 'succeeded', verifiedText: syntheticFinalText }), true);
    } else {
      void daemon.close();
    }
    return authorize(context);
  };
  mock.messages = [cancel(done)];
  await daemon.cycle();
  await Promise.all([...daemon.operations.values()]);
  assert.equal(daemon.store.get('during-auth-terminal').state, 'succeeded');
  assert.equal(daemon.store.nativeGet('during-auth-terminal').interruptClaimed, undefined);
  mock.messages = [cancel(closing)];
  await daemon.cycle();
  await daemon.close();
  assert.equal(daemon.store.db.isOpen, false);
  assert.equal(host.calls.some(call => call.operation === 'interrupt'), false);
  const reopened = mock.open(undefined, undefined, syntheticNative(mock));
  assert.deepEqual(reopened.store.get('during-auth-close').cancel, cancel(closing));
  assert.equal(reopened.store.nativeGet('during-auth-close').interruptClaimed, undefined);
});

test('native interrupt possible send survives synchronous throw, repeated polls and reopen', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const task = dispatch('lost-interrupt-ack');
  daemon.ingest([task]);
  await daemon.startNative('lost-interrupt-ack');
  const authorize = host.authorize;
  host.authorize = context => context.operation === 'interrupt' ? authorize(context) : undefined;
  host.interrupt = context => {
    host.calls.push(context);
    throw new Error('synthetic possible send before ACK');
  };
  mock.messages = [cancel(task)];
  for (let i = 0; i < 2; i++) {
    await daemon.cycle();
    await Promise.all([...daemon.operations.values()]);
  }
  assert.equal(host.calls.filter(call => call.operation === 'interrupt').length, 1);
  assert.equal(daemon.store.nativeGet('lost-interrupt-ack').interruptClaimed, true);
  assert.equal(daemon.store.nativeGet('lost-interrupt-ack').interruptAcknowledged, undefined);
  await daemon.close();
  const second = syntheticNative(mock);
  const reopened = mock.open(undefined, undefined, second);
  await reopened.cycle();
  await Promise.all([...reopened.operations.values()]);
  assert.deepEqual(second.calls.map(call => call.operation), ['reconcile']);
  assert.equal(reopened.store.nativeGet('lost-interrupt-ack').interruptClaimed, true);
  assert.equal(reopened.store.nativeGet('lost-interrupt-ack').interruptAcknowledged, undefined);
});

test('native interrupt claim COMMIT failure prevents the corresponding interrupt RPC', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  const task = dispatch('interrupt-commit');
  daemon.ingest([task]);
  await daemon.startNative('interrupt-commit');
  daemon.ingest([cancel(task)]);
  const before = daemon.store.get('interrupt-commit');
  failNativeCommit(daemon, "json_extract(NEW.record, '$.interruptClaimed') = 1");
  await assert.rejects(daemon.interruptNative('interrupt-commit'), /FOREIGN KEY/);
  assert.deepEqual(host.calls.map(call => call.operation), ['create', 'start']);
  assert.equal(daemon.store.quarantined, true);
  assert.deepEqual(daemon.store.get('interrupt-commit'), before);
  assert.equal(daemon.store.nativeGet('interrupt-commit').interruptClaimed, undefined);
});

test('native sync and flush share one channel and terminal COMMIT failure preserves running evidence', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const daemon = mock.open(undefined, undefined, host);
  daemon.ingest([dispatch('channel')]);
  await daemon.startNative('channel');
  const entered = deferred();
  const release = deferred();
  const send = daemon.transport.json.bind(daemon.transport);
  const requests = [];
  daemon.transport.json = async (method, path, message) => {
    requests.push(message.type);
    if (message.type === 'sync') {
      entered.resolve();
      await release.promise;
    }
    return send(method, path, message);
  };
  const syncing = daemon.sync('channel');
  await entered.promise;
  const flushing = daemon.flush('channel');
  const duplicate = daemon.flush('channel');
  assert.deepEqual(requests, ['sync']);
  release.resolve();
  await Promise.all([syncing, flushing, duplicate]);
  assert.deepEqual(requests, ['sync', 'status', 'status']);

  const original = daemon.store.get('channel');
  failNativeCommit(daemon, "json_extract(NEW.record, '$.terminal') IS NOT NULL");
  assert.equal(host.notify({ connection: host.connection, threadId: 'thread-channel', turnId: 'turn-channel', terminal: 'succeeded', verifiedText: syntheticFinalText }), false);
  assert.deepEqual(daemon.store.get('channel'), original);
  assert.equal(daemon.store.nativeGet('channel').terminal, undefined);
  assert.equal(daemon.store.quarantined, true);
});

test('native once drains outstanding I/O and retains the committed claim for restart', async t => {
  const mock = await fixture(t);
  const host = syntheticNative(mock);
  const entered = deferred();
  const pending = deferred();
  let daemon;
  const task = dispatch('once-native', 'once-thread');
  mock.messages = [task];
  host.openThread = async context => {
    host.calls.push(context);
    entered.resolve();
    return pending.promise;
  };
  host.closeAndDrain = async () => {
    await entered.promise;
    assert.equal(daemon.store.db.isOpen, true);
    pending.resolve({ connection: host.connection, threadId: 'once-thread' });
  };
  const config = mock.config;
  await runCLI([
    'daemon', '--server', config.server, '--db', config.db, '--artifacts', config.artifacts,
    '--executor-id', config.executorId, '--agent-id', config.agentId, '--token', config.token,
    '--adapter', 'fake', '--once',
  ], {}, () => {
    daemon = mock.open(undefined, undefined, host);
    return daemon;
  }, mock.log);
  assert.equal(daemon.store.db.isOpen, false);
  const restarted = syntheticNative(mock);
  const reopened = mock.open(undefined, undefined, restarted);
  assert.equal(reopened.store.nativeGet('once-native').claimed, 'resume');
  assert.equal(reopened.store.journal.transaction(tx => tx.threadOwner('once-thread')), 'once-native');
  assert.equal(reopened.store.get('once-native').state, 'unknown');
  mock.messages = [task, dispatch('blocked-by-unknown', 'once-thread')];
  await reopened.cycle();
  await Promise.all([...reopened.operations.values()]);
  assert.deepEqual(restarted.calls, []);
  assert.equal(reopened.store.get('blocked-by-unknown').eligibility, 'eligible');
});
