import assert from 'node:assert/strict';
import { PassThrough, Writable } from 'node:stream';
import { setImmediate as nextTick } from 'node:timers/promises';
import test from 'node:test';
import { contentHash } from '../contracts/hash.mjs';
import { AppServerAdapter } from './app-server-adapter.mjs';
import { AppServerTransport } from './app-server-transport.mjs';

// All evidence and frames in this file are synthetic. These issuers deliberately
// model verification against in-memory records and prove no actual capabilities.
const methods = ['initialize', 'initialized', 'thread/start', 'thread/resume',
  'turn/start', 'turn/interrupt', 'thread/turns/list', 'turn/completed'];
const rights = ['readThread', 'resumeThread', 'writeTurn', 'cancelTurn', 'createThread', 'manageLifecycle',
  'resume', 'create', 'bindCreated', 'start', 'interrupt', 'reconcile', 'observe'];

function syntheticIssuer(id, decide, switches) {
  const credentials = new WeakMap();
  const issuer = {
    issue(scope) {
      const credential = {};
      credentials.set(credential, scope);
      return credential;
    },
    verify(credential, scope) {
      if (credentials.get(credential) !== scope || switches.revoked?.has(id)) return;
      const claims = decide(scope);
      if (!claims) return;
      return { ...claims, issuer, scope, id, expiresAt: switches.expired?.has(id) ? 0 : Date.now() + 60000 };
    },
  };
  return issuer;
}

function fixture(t, { mode = 'bind_existing', limits, edit } = {}) {
  const writable = new PassThrough();
  const readable = new PassThrough();
  const connection = { readable, writable };
  const registration = { server: 'https://synthetic.invalid', executorId: 'exec', agentId: 'agent',
    nativeEnvironmentId: 'environment', endpoint: 'endpoint', version: '0.171.0' };
  const payload = { task_id: 'synthetic-task', target: { mode, executor_id: 'exec', agent_id: 'agent',
    ...(mode === 'bind_existing' && { threadId: 'saved' }) },
    instruction: 'Synthetic instruction π', input_artifacts: [], constraints: { workdir: '/synthetic', action_scope: ['read'] } };
  payload.content_hash = contentHash(payload);
  const dispatch = { type: 'dispatch', payload };
  const state = { methods, rights, readonly: ['thread/turns/list'], fresh: 'created',
    tasks: new Map([[payload.task_id, payload]]) };
  const scoped = decide => scope => {
    if (scope.connection !== connection || scope.registration.endpoint !== registration.endpoint) return;
    return decide(scope);
  };
  const providers = {
    capability: syntheticIssuer('capability', scoped(() => ({ runtimeId: 'synthetic-runtime',
      methods: state.methods, readOnlyMethods: state.readonly, isolationProfile: 'restricted-read-only/never' })), state),
    producerExit: syntheticIssuer('producer', scoped(() => ({ producerScope: 'environment' })), state),
    authority: syntheticIssuer('operator', scoped(scope => {
      const task = state.tasks.get(scope.taskId);
      if (!task || (scope.operation === 'bindCreated' && scope.threadId !== state.fresh)) return;
      return { dispatch: task, rights: state.rights, mapping: state.mapping, preparedInputs: state.inputs,
        ...(scope.operation === 'bindCreated' && { freshThreadId: state.fresh }) };
    }), state),
    exclusion: syntheticIssuer('exclusion', scoped(() => ({
      coverage: 'all-external-clients', leaseId: 'synthetic-lease', controlledEndpoint: 'endpoint',
    })), state),
  };
  const sent = [];
  writable.on('data', chunk => sent.push(JSON.parse(chunk.toString())));
  const host = new AppServerAdapter({ connection, registration, providers: edit ? edit(providers) : providers });
  t.after(() => host.closeAndDrain());
  const push = (...frames) => readable.write(frames.map(frame => JSON.stringify(frame) + '\n').join(''));
  const respond = (request, result) => push({ id: request.id, result });
  const context = (operation, threadId, turnId) => ({
    operation, threadId, turnId, connection, taskId: payload.task_id, registration: { ...registration },
  });
  const permit = (operation, threadId, turnId) => {
    const ctx = context(operation, threadId, turnId);
    const proof = host.authorize(ctx);
    assert.ok(proof);
    return { ...ctx, proof };
  };
  const next = method => {
    const request = sent.shift();
    assert.equal(request?.method, method);
    assert.equal(Object.hasOwn(request, 'jsonrpc'), false);
    return request;
  };
  const initialize = async () => {
    const pending = host.initialize(limits);
    respond(next('initialize'), { userAgent: 'synthetic' });
    assert.equal(await pending, host);
    assert.deepEqual(next('initialized'), { method: 'initialized', params: {} });
  };
  const open = async () => {
    const thread = payload.target.threadId ?? 'created';
    const operation = mode === 'bind_existing' ? 'resume' : 'create';
    const pending = host.openThread({ ...permit(operation, payload.target.threadId), dispatch });
    const request = next(mode === 'bind_existing' ? 'thread/resume' : 'thread/start');
    assert.deepEqual(request.params, mode === 'bind_existing' ? { threadId: thread, excludeTurns: true }
      : { cwd: '/synthetic', approvalPolicy: 'never' });
    respond(request, { thread: { id: thread } });
    assert.deepEqual(await pending, { connection, threadId: thread });
    return thread;
  };
  const launch = thread => host.startTurn({ ...permit('start', thread), dispatch, inputs: [] });
  const start = async thread => {
    const pending = launch(thread);
    const request = next('turn/start');
    assert.equal(request.params.threadId, thread);
    assert.deepEqual(request.params.input, [{ type: 'text', text: payload.instruction }]);
    assert.equal(request.params.approvalPolicy, 'never');
    assert.deepEqual(request.params.sandboxPolicy, {
      type: 'readOnly', access: { type: 'restricted', readableRoots: ['/synthetic'] },
    });
    respond(request, { turn: { id: 'actual-turn', status: 'inProgress' } });
    assert.deepEqual(await pending, { connection, threadId: thread, turnId: 'actual-turn', status: 'inProgress' });
  };
  return { host, connection, registration, state, dispatch, sent, push, respond, context, permit, next,
    initialize, open, launch, start, readable, writable };
}

const evidenceError = { code: 'native_evidence_unavailable', beforeWrite: true };
const terminal = (threadId, id, status = 'completed') => ({
  method: 'turn/completed', params: { threadId, turn: { id, status } },
});

const syntheticFinalText = 'Synthetic adapter final answer';
const finalMessage = (threadId, turnId, text = syntheticFinalText) => ({
  method: 'item/completed', params: { threadId, turnId,
    item: { id: 'final-item', type: 'agentMessage', phase: 'final_answer', text } },
});

test('default refusal before any send: missing, boolean, self-report, unverifiable capability or producer', async t => {
  for (const edit of [
    () => undefined,
    p => ({ ...p, capability: true }),
    p => ({ ...p, capability: { version: '0.171.0' } }),
    p => ({ ...p, capability: { issue: () => true, verify: () => true } }),
    p => ({ ...p, capability: { issue: () => ({}), verify: () => true } }),
    p => ({ ...p, producerExit: undefined }),
  ]) {
    const f = fixture(t, { edit });
    await assert.rejects(f.host.initialize(), evidenceError);
    assert.deepEqual(f.sent, []);
  }
  for (const fail of [
    f => { f.state.methods = ['initialize', 'initialized']; },
    f => { f.state.readonly = []; },
    f => { f.state.revoked = new Set(['producer']); },
  ]) {
    const f = fixture(t);
    fail(f);
    await assert.rejects(f.host.initialize(), evidenceError);
    assert.deepEqual(f.sent, []);
  }
});

test('an initialize-shaped response cannot replace independently current runtime evidence', async t => {
  const f = fixture(t);
  const pending = f.host.initialize();
  const request = f.next('initialize');
  f.state.methods = ['initialize'];
  f.respond(request, { userAgent: '0.171.0', methods, readOnly: true });
  await assert.rejects(pending, { code: 'native_evidence_lost', beforeWrite: false });
  assert.deepEqual(f.sent, []);
  assert.equal(f.host.authorize(f.context('resume', 'saved')), undefined);
});

test('bind uses the exact saved thread, create requires controlled intent and fresh response binding', async t => {
  for (const mode of ['bind_existing', 'create_managed']) {
    const f = fixture(t, { mode });
    await f.initialize();
    assert.equal(f.host.authorize(f.context(mode === 'bind_existing' ? 'create' : 'resume')), undefined);
    const thread = await f.open();
    await f.start(thread);
  }
  const f = fixture(t, { mode: 'create_managed' });
  await f.initialize();
  const pending = f.host.openThread({ ...f.permit('create'), dispatch: f.dispatch });
  f.respond(f.next('thread/start'), { thread: { id: 'unverified-created-thread' } });
  await assert.rejects(pending, { code: 'native_mapping_unverified', beforeWrite: false });
  assert.equal(f.host.authorize(f.context('start', 'unverified-created-thread')), undefined);
});

test('permissions, expiry, registration drift and exact dispatch are checked when consuming a permit', async t => {
  for (const mutate of [
    f => { f.state.revoked = new Set(['operator']); },
    f => { f.state.expired = new Set(['operator']); },
    f => { f.state.revoked = new Set(['exclusion']); },
    f => { f.registration.endpoint = 'other-endpoint'; },
    f => { f.connection.writable = new PassThrough(); },
  ]) {
    const f = fixture(t);
    await f.initialize();
    const permit = f.permit('resume', 'saved');
    mutate(f);
    await assert.rejects(f.host.openThread({ ...permit, dispatch: f.dispatch }), evidenceError);
    assert.deepEqual(f.sent, []);
  }
  const f = fixture(t);
  await f.initialize();
  const permit = f.permit('resume', 'saved');
  await assert.rejects(f.host.openThread({ ...permit, proof: { ...permit.proof }, dispatch: f.dispatch }), evidenceError);
  const altered = structuredClone(f.dispatch);
  altered.payload.constraints.action_scope = ['write'];
  altered.payload.content_hash = contentHash(altered.payload);
  await assert.rejects(f.host.openThread({ ...permit, dispatch: altered }), evidenceError);
  await assert.rejects(f.host.openThread({ ...permit, dispatch: f.dispatch }), evidenceError);
  assert.deepEqual(f.sent, []);
});

test('wrong request IDs cannot complete RPCs and wrong thread or turn responses cannot bind', async t => {
  const f = fixture(t);
  await f.initialize();
  const pending = f.host.openThread({ ...f.permit('resume', 'saved'), dispatch: f.dispatch });
  const request = f.next('thread/resume');
  let settled = false;
  void pending.then(() => { settled = true; }, () => { settled = true; });
  f.push({ id: request.id + 50, result: { thread: { id: 'saved' } } });
  await nextTick();
  assert.equal(settled, false);
  f.respond(request, { thread: { id: 'wrong-thread' } });
  await assert.rejects(pending, { code: 'native_mapping_unverified' });

  const g = fixture(t);
  await g.initialize();
  await g.open();
  const turn = g.launch('saved');
  g.respond(g.next('turn/start'), { turn: { id: '', status: 'inProgress' } });
  await assert.rejects(turn, { code: 'native_mapping_unverified' });
});

test('early terminal waits for actual reply association and the caller continuation, duplicates are suppressed', async t => {
  const f = fixture(t);
  await f.initialize();
  await f.open();
  let persisted = false;
  const frames = [];
  f.host.subscribe(frame => { frames.push({ frame, persisted }); return true; }, () => {});
  const pending = f.launch('saved');
  const request = f.next('turn/start');
  const actual = terminal('saved', 'actual-turn');
  f.push(terminal('other-thread', 'actual-turn'), terminal('saved', 'other-turn'),
    finalMessage('other-thread', 'actual-turn', 'Wrong thread'),
    finalMessage('saved', 'other-turn', 'Wrong turn'),
    finalMessage('saved', 'actual-turn'), actual, actual,
    { id: request.id, result: { turn: { id: 'actual-turn', status: 'inProgress' } } });
  assert.equal((await pending).turnId, 'actual-turn');
  assert.deepEqual(frames, []);
  persisted = true;
  await nextTick();
  f.push(actual, terminal('saved', 'actual-turn', 'failed'));
  await nextTick();
  assert.deepEqual(frames, [{ persisted: true,
    frame: { connection: f.connection, threadId: 'saved', turnId: 'actual-turn', terminal: 'succeeded',
      verifiedText: syntheticFinalText } }]);
});

test('conflicting early terminals for the correlated ID and revocation in flight produce no terminal', async t => {
  for (const conflict of [true, false]) {
    const f = fixture(t);
    await f.initialize();
    await f.open();
    const frames = [];
    f.host.subscribe(frame => frames.push(frame), () => {});
    const pending = f.launch('saved');
    const request = f.next('turn/start');
    f.push(terminal('saved', 'actual-turn'));
    if (conflict) f.push(terminal('saved', 'actual-turn', 'failed'));
    else f.state.revoked = new Set(['operator']);
    f.respond(request, { turn: { id: 'actual-turn', status: 'inProgress' } });
    await assert.rejects(pending, { code: conflict ? 'native_mapping_unverified' : 'native_evidence_lost' });
    await nextTick();
    assert.deepEqual(frames, []);
  }
});

test('one verified connection isolates concurrent tasks and caps unassociated terminal buffering', async t => {
  const f = fixture(t);
  await f.initialize();
  await f.open();
  const second = structuredClone(f.dispatch);
  second.payload.task_id = 'other-task';
  second.payload.target.threadId = 'other-thread';
  second.payload.content_hash = contentHash(second.payload);
  f.state.tasks.set(second.payload.task_id, second.payload);
  const permit = operation => {
    const ctx = { ...f.context(operation, 'other-thread'), taskId: second.payload.task_id };
    const proof = f.host.authorize(ctx);
    assert.ok(proof);
    return { ...ctx, proof, dispatch: second, inputs: [] };
  };
  const opening = f.host.openThread(permit('resume'));
  f.respond(f.next('thread/resume'), { thread: { id: 'other-thread' } });
  await opening;

  const frames = [];
  f.host.subscribe(frame => { frames.push(frame); return true; }, () => {});
  const first = f.launch('saved');
  const firstRequest = f.next('turn/start');
  const other = f.host.startTurn(permit('start'));
  const otherRequest = f.next('turn/start');
  f.push(...Array.from({ length: 8 }, (_, i) => terminal('saved', 'noise-' + i)),
    terminal('saved', 'first-turn'), finalMessage('saved', 'first-turn'),
    terminal('other-thread', 'second-turn'), finalMessage('other-thread', 'second-turn'));
  f.respond(otherRequest, { turn: { id: 'second-turn', status: 'inProgress' } });
  f.respond(firstRequest, { turn: { id: 'first-turn', status: 'inProgress' } });
  assert.deepEqual((await Promise.all([first, other])).map(frame => frame.turnId), ['first-turn', 'second-turn']);
  await nextTick();
  assert.deepEqual(frames.map(frame => frame.threadId), ['other-thread']);
  f.push(terminal('saved', 'first-turn'));
  await nextTick();
  assert.deepEqual(frames.map(frame => frame.threadId), ['other-thread']);
  f.push(finalMessage('saved', 'first-turn'));
  await nextTick();
  assert.deepEqual(frames.map(frame => [frame.threadId, frame.turnId, frame.verifiedText]), [
    ['other-thread', 'second-turn', syntheticFinalText], ['saved', 'first-turn', syntheticFinalText],
  ]);

  const flood = fixture(t);
  await flood.initialize();
  await flood.open();
  const flooded = flood.launch('saved');
  const rejected = assert.rejects(flooded, { code: 'disconnected' });
  flood.push(...Array.from({ length: 33 }, () => terminal('saved', 'noise')));
  await rejected;
});

test('interrupt requires a fresh exact permit, empty ACK is nonterminal, native interrupted is terminal', async t => {
  const f = fixture(t);
  await f.initialize();
  await f.open();
  await f.start('saved');
  const frames = [];
  f.host.subscribe(frame => { frames.push(frame); return true; }, () => {});
  assert.equal(f.host.authorize(f.context('interrupt', 'saved', 'wrong-turn')), undefined);
  const stale = f.permit('interrupt', 'saved', 'actual-turn');
  const exact = f.permit('interrupt', 'saved', 'actual-turn');
  await assert.rejects(f.host.interrupt(stale), evidenceError);
  assert.equal(exact.proof.interruptTurnId, 'actual-turn');
  const pending = f.host.interrupt(exact);
  const request = f.next('turn/interrupt');
  assert.deepEqual(request.params, { threadId: 'saved', turnId: 'actual-turn' });
  f.respond(request, {});
  assert.deepEqual(await pending, { connection: f.connection, threadId: 'saved', turnId: 'actual-turn', accepted: true });
  await assert.rejects(f.host.interrupt(exact), evidenceError);
  assert.deepEqual(frames, []);
  f.push(terminal('saved', 'actual-turn', 'interrupted'));
  await nextTick();
  assert.equal(frames[0].terminal, 'cancelled');
});

test('reconcile requires a trusted exact mapping and reads at most four 16-record pages', async t => {
  const f = fixture(t);
  await f.initialize();
  assert.equal(f.host.authorize(f.context('reconcile', 'saved', 'actual-turn')), undefined);
  assert.deepEqual(f.sent, []);
  f.state.mapping = { threadId: 'saved', turnId: 'actual-turn' };
  const pending = f.host.reconcile(f.permit('reconcile', 'saved', 'actual-turn'));
  for (let page = 0; page < 4; page++) {
    if (page) await nextTick();
    const request = f.next('thread/turns/list');
    assert.deepEqual(request.params, { threadId: 'saved', limit: 16, sortDirection: 'desc', itemsView: 'notLoaded',
      ...(page && { cursor: 'page-' + page }) });
    f.respond(request, { data: Array.from({ length: 16 }, (_, i) => ({ id: 'other-' + i, status: 'completed' })),
      nextCursor: 'page-' + (page + 1) });
  }
  assert.equal(await pending, undefined);
  assert.deepEqual(f.sent, []);
  const exact = f.host.reconcile(f.permit('reconcile', 'saved', 'actual-turn'));
  f.respond(f.next('thread/turns/list'), { data: [{ id: 'actual-turn', status: 'failed' }] });
  assert.equal((await exact).terminal, 'failed');
});

test('disconnect is one connection callback, settles pending, and carries no terminal or reconnect', async t => {
  const f = fixture(t);
  await f.initialize();
  await f.open();
  const seen = [];
  f.host.subscribe(frame => seen.push(frame), connection => seen.push(connection));
  const pending = f.launch('saved');
  f.next('turn/start');
  const rejected = assert.rejects(pending, { code: 'disconnected', beforeWrite: false });
  f.readable.end();
  await rejected;
  assert.deepEqual(seen, [f.connection]);
  await assert.rejects(f.host.initialize(), evidenceError);
});

test('transport limits byte framing, incomplete buffers, pending work, backpressure and timeout', async t => {
  for (const [chunk, code] of [
    [Buffer.alloc(65, 65), 'frame_limit'],
    [Buffer.from([0xff, 10]), 'invalid_frame'],
    [Buffer.from('{"id":1'), 'partial_frame'],
  ]) {
    const readable = new PassThrough();
    const writable = new PassThrough();
    const rpc = new AppServerTransport({ readable, writable }, () => {}, () => {}, { frameBytes: 64, maxPending: 1 });
    t.after(() => rpc.close());
    const pending = rpc.request('example', {});
    await assert.rejects(rpc.request('example', {}), { code: 'pending_limit', beforeWrite: true });
    const rejected = assert.rejects(pending, { code, beforeWrite: false });
    readable.end(chunk);
    await rejected;
  }

  const readable = new PassThrough();
  const writable = new Writable({ highWaterMark: 1, write(_chunk, _encoding, _done) {} });
  const rpc = new AppServerTransport({ readable, writable }, () => {}, () => {}, { timeoutMs: 25 });
  t.after(() => rpc.close());
  const pending = rpc.request('example', {});
  const timedOut = assert.rejects(pending, { code: 'rpc_timeout', beforeWrite: false });
  await assert.rejects(rpc.request('example', {}), { code: 'backpressure', beforeWrite: true });
  await timedOut;
});

test('split UTF-8 decodes incrementally and server approval requests never satisfy a pending call', async t => {
  const readable = new PassThrough();
  const writable = new PassThrough();
  const frames = [];
  const rpc = new AppServerTransport({ readable, writable }, (method, params) => frames.push({ method, params }), () => {});
  t.after(() => rpc.close());
  const wire = Buffer.from('{"method":"notice","params":"π"}\n');
  const split = wire.indexOf(Buffer.from('π')) + 1;
  readable.write(wire.subarray(0, split));
  assert.deepEqual(frames, []);
  readable.write(wire.subarray(split));
  assert.deepEqual(frames, [{ method: 'notice', params: 'π' }]);
  const pending = rpc.request('turn/start', {});
  readable.write('{"id":1,"method":"item/commandExecution/requestApproval","result":{}}\n');
  await assert.rejects(pending, { code: 'server_request', beforeWrite: false });
});

test('closeAndDrain suppresses scheduled deliveries and settles callbacks, listeners and pending RPCs', async t => {
  const f = fixture(t);
  await f.initialize();
  await f.open();
  await f.start('saved');
  const seen = [];
  f.host.subscribe(frame => seen.push(frame), connection => seen.push(connection));
  const pending = f.host.reconcile(f.permit('reconcile', 'saved', 'actual-turn'));
  f.next('thread/turns/list');
  const rejected = assert.rejects(pending, { code: 'disconnected', beforeWrite: false });
  f.push(terminal('saved', 'actual-turn'));
  await f.host.closeAndDrain();
  await rejected;
  await nextTick();
  assert.deepEqual(seen, []);
  for (const event of ['data', 'end', 'close', 'error']) assert.equal(f.readable.listenerCount(event), 0);
  for (const event of ['finish', 'close', 'error']) assert.equal(f.writable.listenerCount(event), 0);
});

test('the managed transport handles only explicitly delegated server requests', async () => {
  const readable = new PassThrough();
  const writable = new PassThrough();
  const received = [];
  writable.on('data', chunk => received.push(JSON.parse(chunk.toString())));
  const rpc = new AppServerTransport({ readable, writable }, undefined, undefined, {
    onRequest: (method, params) => {
      if (method !== 'item/tool/call') throw Error('approval denied');
      return { success: params.tool === 'workers' };
    },
  });
  try {
    readable.write('{"id":"tool-1","method":"item/tool/call","params":{"tool":"workers"}}\n');
    readable.write('{"id":"approval-1","method":"item/commandExecution/requestApproval","params":{}}\n');
    await nextTick();
    assert.deepEqual(received, [
      { id: 'approval-1', error: { code: -32601, message: 'Request denied' } },
      { id: 'tool-1', result: { success: true } },
    ]);
    assert.equal(rpc.closed, false);
  } finally { rpc.close(); }
});
