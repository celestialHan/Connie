import assert from 'node:assert/strict';
import { PassThrough, Readable } from 'node:stream';
import { EventEmitter } from 'node:events';
import { receiveDaemonReply } from '../tests/integration/http-l1-daemon.mjs';
import { chmod, lstat, mkdtemp, mkdir, readFile, readdir, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { run } from './collab-cli.mjs';
import { CollabDaemon } from './collab-daemon.mjs';
import { userControlHandler, hash } from './daemon-control.mjs';
import { RealHost } from './real-codex-host.mjs';
import { steerNative } from './codex-native.mjs';
import { AppServerTransport } from './app-server-transport.mjs';
import { HttpError, Transport } from './http.mjs';
import { safeName } from './cooperative-control.mjs';
import { attachWorker } from './worker-session.mjs';

async function fixture(t, checkpoint, overrides = {}) {
  const root = await mkdtemp(join(tmpdir(), 'connie-collab-l1-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  const [cwd, home, routerCwd, userHome] = ['project', 'router-home', 'router-cwd', 'user'].map(dir => join(root, dir));
  await Promise.all([cwd, home, routerCwd, join(userHome, '.codex')].map(dir => mkdir(dir, { recursive: true })));
  const scope = { directories: [cwd], actions: ['edit'] };
  const calls = [], routerStarts = [], workerStarts = [], launches = [], inputs = [], interrupts = [], installed = [];
  const receipts = [], items = [], claims = new Map(), events = new Map(), requests = new Map();
  const proofs = new Map(), reservations = new Map(), routerProof = new Map();
  const proof = session_id => ({ session_id, cwd, lease: 'lease:' + session_id, attach_proof: 'proof:' + session_id,
    identity_verified: true, authorized: true, visible: true, intervenable: true, exclusive: true, input_busy: false, user_turn: false });
  proofs.set('terminal', proof('terminal'));
  const bridge = {
    capabilities: async () => ({ bind_existing: true, input_busy: true, exclusive_turn: true, orphan_reconcile: true }),
    inspect: async session => proofs.get(session),
    installCredential: async (session, lease, credential) => { installed.push({ session, lease, ...credential.env }); },
    reserve: async (session, lease, task) => {
      if (reservations.has(session) || proofs.get(session)?.lease !== lease || proofs.get(session)?.input_busy || proofs.get(session)?.user_turn) return false;
      reservations.set(session, task);
      return true;
    },
    start: async (session_id, lease, task) => {
      assert.equal(reservations.get(session_id), task.task_id);
      assert.equal(lease, proofs.get(session_id).lease);
      workerStarts.push(task);
      return { session_id, task_id: task.task_id, claim_id: task.claim_id, turn_id: 'turn:' + task.task_id };
    },
    release: async (session, task) => { if (reservations.get(session) === task) reservations.delete(session); },
    interrupt: async turn => { interrupts.push(turn); return { accepted: true }; },
    input: async (_session, _lease, input) => { inputs.push(input); },
    reconcile: async () => undefined,
  };
  const routerHost = {
    capabilities: async () => ({ resume: true, orphan_reconcile: true }),
    inspect: async id => routerProof.get(id),
    start: async spec => {
      routerStarts.push(spec);
      const handle = { claim_id: spec.claim_id, session_id: spec.session_id ?? 'router-session' };
      routerProof.set(spec.claim_id, { ...handle, owned: true, verified: true, state: 'running' });
      return handle;
    },
  };
  const visibleHost = {
    capabilities: async () => ({ visible_spawn: true, orphan_reconcile: true }),
    available: async () => true,
    inspect: async () => undefined,
    start: async spec => {
      launches.push(spec);
      proofs.set('spawn-session', proof('spawn-session'));
      return { launch_id: spec.launch_id, session_id: 'spawn-session', visible: true, intervenable: true };
    },
  };
  const now = 1_780_000_000_000;
  let userValid = true, epoch = 'test-epoch';
  let failEvent;
  let pages;
  const send = async (token, method, path, body, status) => {
    calls.push({ method, path });
    if (path === '/v1/collab/approvals') {
      if (token !== 'local-user' || !userValid) throw new HttpError(403, 'unauthorized');
      return { items: [] };
    }
    if (path.endsWith('/capabilities')) {
      assert.equal(body.capabilities.ws_wakeup, false);
      assert.equal(body.capabilities.http_fallback, true);
      return body.capabilities;
    }
    if (path.includes('/work?') && pages) return pages(path);
    if (path.includes('/work?after=')) {
      const after = Number(path.split('=').at(-1));
      return { items: items.filter(item => item.cursor > after ||
        ['task', 'wake', 'spawn'].includes(item.kind) && !claims.has(item.work_id)),
      server_epoch: epoch, next_cursor: Math.max(after, items.length), claims: [...claims.values()].filter(claim => claim.state !== 'completed') };
    }
    if (path === '/v1/collab/tokens') {
      assert.equal(token, 'control');
      return { token: body.role + ':' + (body.task_id ?? body.claim_id ?? body.session_id), expires_at: now + 1_800_000 };
    }
    if (path === '/v1/collab/spaces' && method === 'POST') {
      assert.equal(token, 'worker:terminal');
      assert.equal(body.request_id, 'first-request');
      assert.equal(status, 201);
      return { space_id: 'new-space', state: 'awaiting_attach' };
    }
    if (path.endsWith('/attachments')) {
      assert.equal(status, 201);
      assert.equal(token, 'worker:' + body.session_id);
      return { worker_id: 'worker:' + body.session_id, session_id: body.session_id, cwd: body.cwd, space_id: 'space',
        daemon_id: 'daemon', state: 'attached', tool: 'codex' };
    }
    if (token.startsWith('router:')) {
      const claim = claims.get(token.slice('router:'.length));
      if (claim?.state !== 'started' || [...claims.values()].findLast(row => row.kind === 'wake' && row.space_id === claim.space_id) !== claim) {
        throw new HttpError(403, 'unauthorized');
      }
      return { accepted: true };
    }
    assert.equal(token, 'control');
    if (path === '/v1/collab/claims') {
      const item = items.find(candidate => candidate.work_id === body.work_id);
      if (claims.has(item.work_id)) return claims.get(item.work_id);
      const claim = { work_id: item.work_id, claim_id: item.work_id, space_id: item.space_id, daemon_id: 'daemon',
        kind: item.kind, scope, state: 'claimed', session_id: body.session_id ?? item.session_id, task_id: item.task?.task_id,
        spawn_id: item.spawn_id, work: item };
      claims.set(item.work_id, claim);
      return claim;
    }
    if (path.endsWith('/consume')) {
      if (body.approval_ticket !== 'a'.repeat(64)) throw new HttpError(403, 'unauthorized');
      const claim = claims.get(body.claim_id);
      assert.ok(body.daemon_instance_id);
      const grant_outcome = claim.launch_id ? 'already_consumed' : 'granted';
      claim.launch_id ??= 'launch:' + claim.spawn_id;
      claim.daemon_instance_id ??= body.daemon_instance_id;
      return { spawn_id: claim.spawn_id, launch_id: claim.launch_id, claim_id: claim.claim_id, launch_state: 'claimed', grant_outcome };
    }
    if (path.endsWith('/receipts')) {
      receipts.push(body);
      return { work_id: body.work_id };
    }
    if (path.endsWith('/events')) {
      const failure = failEvent?.(body);
      if (failure) throw failure;
      const id = path.split('/').at(-2);
      const previous = requests.get(body.request_id);
      if (previous) {
        assert.deepEqual(previous, body);
        return { last_seq: body.seq };
      }
      requests.set(body.request_id, structuredClone(body));
      const stream = events.get(id) ?? [];
      assert.equal(body.seq, stream.length + 1);
      stream.push(body);
      events.set(id, stream);
      const claim = claims.get(id);
      claim.state = ({ started: 'started', stopped: 'completed', reconcile: body.evidence.state === 'running' ? 'started' : 'completed', unknown: 'unknown', bound: 'completed' })[body.kind];
      claim.session_id = body.evidence.session_id ?? claim.session_id;
      return { last_seq: body.seq };
    }
    throw new Error('unexpected route ' + path);
  };
  const options = { db: join(root, 'daemon.sqlite'), bridge, router: { host: routerHost, home, cwd: routerCwd, defaultHome: userHome },
    visibleHost, server: 'https://example.test', daemonId: 'daemon', controlToken: 'control', send, now: () => now, checkpoint, log: () => {}, ...overrides };
  let daemon = new CollabDaemon(options);
  t.after(() => daemon.close());
  return {
    get daemon() { return daemon; },
    send,
    another() { return new CollabDaemon({ ...options, db: join(root, 'another.sqlite') }); },
    expireUser() { userValid = false; },
    async reopen() { await daemon.close(); daemon = new CollabDaemon(options); },
    setPages(handler) { pages = handler; },
    failEvent(handler) { failEvent = handler; },
    restartServer() {
      epoch = 'new-epoch';
      for (const claim of claims.values()) if (claim.state === 'started') claim.state = 'unknown';
    },
    routerHost, receipts, cwd, home, root, routerCwd, scope, proof, proofs, bridge, claims, routerProof, reservations, calls, events,
    routerStarts, workerStarts, launches, inputs, interrupts, installed, now,
    notice(kind, work_id, extra = {}) {
      const item = { cursor: items.length + 1, kind, work_id, daemon_id: 'daemon', space_id: 'space', ...extra };
      items.push(item);
      return item;
    },
    attach(tool = 'codex') { return daemon.attach({ session_id: 'terminal', cwd, space_id: 'space', tool }, scope); },
    task(id = 'task') { return this.notice('task', id, { task: { task_id: id, space_id: 'space', worker_id: 'worker:terminal', scope, instruction: 'work' } }); },
  };
}

test('L1 Router isolation, explicit resume, and role-only process injection', async t => {
  const f = await fixture(t);
  await f.attach();
  f.notice('wake', 'wake-1');
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 1);
  const initial = f.routerStarts[0];
  assert.deepEqual(initial.args, ['app-server']);
  assert.equal(initial.replaceEnv, true);
  assert.deepEqual(initial.env, { CODEX_HOME: f.home, CONNIE_ROUTER_TOKEN: 'router:wake-1',
    CONNIE_SERVER: 'https://example.test', CONNIE_SPACE_ID: 'space', CONNIE_ROLE_HOME: join(f.home, 'connie-router'),
    CONNIE_SESSION: JSON.stringify({ scope: f.scope }) });
  assert.equal(initial.cwd, f.routerCwd);
  assert.equal(initial.visible, false);
  assert.deepEqual(await readdir(f.home), []);
  assert.equal(f.installed[0].CONNIE_WORKER_TOKEN, 'worker:terminal');
  f.routerProof.get('wake-1').state = 'stopped';
  await f.reopen();
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 1);
  assert.equal(f.events.get('wake-1').at(-1).kind, 'stopped');
  const assertRevoked = async () => {
    const before = [f.events.size, f.claims.size];
    for (const verb of ['tasks', 'spawns']) {
      await assert.rejects(f.send(initial.env.CONNIE_ROUTER_TOKEN, 'POST', '/v1/collab/spaces/space/' + verb, {}), { status: 403 });
    }
    assert.deepEqual([f.events.size, f.claims.size], before);
  };
  await assertRevoked();
  f.notice('wake', 'notification', { notification_only: true, session_id: 'router-session' });
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 1);
  f.notice('wake', 'wake-2', { session_id: 'router-session' });
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 2);
  assert.equal(f.routerStarts[1].session_id, 'router-session');
  await assertRevoked();
  await assert.rejects(initial.refresh(), { status: 403 });
  assert.equal((await f.routerStarts[1].refresh()).token, 'router:wake-2');
});

test('L1 attachment fails closed without identity, occupancy, exclusivity or safe real path', async t => {
  const f = await fixture(t);
  for (const key of ['identity_verified', 'input_busy', 'exclusive', 'lease']) {
    const value = f.proof('terminal');
    delete value[key];
    f.proofs.set('terminal', value);
    await assert.rejects(f.attach(), { status: 409 });
  }
  f.proofs.set('terminal', f.proof('terminal'));
  await assert.rejects(f.attach('claude_code'), { status: 409 });
  const outside = join(f.root, 'external');
  await mkdir(outside);
  const link = join(f.cwd, 'link');
  await symlink(outside, link);
  f.proofs.get('terminal').cwd = link;
  await assert.rejects(f.attach(), { status: 403 });
  assert.equal(f.installed.length, 0);
  f.proofs.set('terminal', f.proof('terminal'));
  await f.attach();
  assert.equal(f.installed.length, 1);
});

test('L1 busy and user turns queue work, interrupt ACK and mismatched stop retain lease', async t => {
  const f = await fixture(t);
  await f.attach();
  f.task();
  const proof = f.proofs.get('terminal');
  proof.input_busy = true;
  await f.daemon.cycle();
  proof.input_busy = false;
  proof.user_turn = true;
  await f.daemon.cycle();
  assert.equal(f.workerStarts.length, 0);
  proof.user_turn = false;
  await f.daemon.cycle();
  assert.deepEqual(f.workerStarts[0].env, { CONNIE_WORKER_TOKEN: 'worker:task' });
  f.task('next');
  await f.daemon.userInput('worker:terminal', 'user text');
  await f.daemon.intervene('worker:terminal');
  assert.equal(f.interrupts.length, 1);
  assert.equal(f.inputs.length, 0);
  await assert.rejects(f.daemon.complete('task', { ...f.interrupts[0], turn_id: 'wrong', state: 'cancelled' }), { status: 409 });
  await f.daemon.cycle();
  assert.equal(f.workerStarts.length, 1);
  assert.equal(f.reservations.get('terminal'), 'task');
  await f.daemon.complete('task', { ...f.interrupts[0], state: 'cancelled' });
  assert.equal(f.reservations.size, 0);
  await f.daemon.cycle();
  await f.daemon.complete('next', { task_id: 'next', session_id: 'terminal', turn_id: 'turn:next', claim_id: 'next', state: 'succeeded' });
  await f.daemon.cycle();
  assert.deepEqual(f.inputs, ['user text']);
});

for (const point of ['task-claimed','task-before-start','task-after-start','task-result-saved','before-ack','after-ack']) {
  test('L1 crash recovery at ' + point, async t => {
    let armed = false;
    const f = await fixture(t, stage => {
      if (armed && stage === point) { armed = false; throw new Error('crash'); }
    });
    await f.attach();
    f.task();
    const resultPhase = ['task-result-saved', 'before-ack', 'after-ack'].includes(point);
    if (resultPhase) {
      await f.daemon.cycle();
      armed = true;
      await assert.rejects(f.daemon.complete('task', { task_id: 'task', session_id: 'terminal', turn_id: 'turn:task',
        claim_id: 'task', state: 'succeeded' }), /crash/);
    } else {
      armed = true;
      await assert.rejects(f.daemon.cycle(), /crash/);
    }
    const launches = f.workerStarts.length;
    await f.reopen();
    await f.daemon.cycle();
    assert.equal(f.workerStarts.length, launches);
    assert.equal(f.events.get('task').at(-1).kind, resultPhase ? 'stopped' : 'unknown');
    assert.equal(f.events.get('task').filter(event => event.kind === 'stopped').length, resultPhase ? 1 : 0);
    assert.equal(f.reservations.has('terminal'), !resultPhase);
  });
}

test('L1 approval gates visible spawn, binding tampering and duplicate work never launch', async t => {
  const f = await fixture(t);
  const item = (id, extra) => {
    const fields = { spawn_id: id, state: 'approved', cwd: f.cwd, role: 'reviewer', tool: 'codex',
      launch_state: 'not_started', reason: '<review>', expires_at: f.now + 10_000, approval_ticket: 'a'.repeat(64), ...extra };
    fields.binding_hash ??= hash(JSON.stringify([id, 'space', 'daemon', fields.role, fields.cwd, fields.tool, fields.reason, fields.expires_at]));
    return f.notice('spawn', id, fields);
  };
  item('pending', { state: 'pending' });
  item('rejected', { state: 'rejected' });
  item('expired', { expires_at: f.now });
  item('missing', { approval_ticket: undefined });
  item('forged', { approval_ticket: 'b'.repeat(64) });
  item('wrong-binding', { binding_hash: '0'.repeat(64) });
  await f.daemon.cycle();
  assert.equal(f.launches.length, 0);
  item('valid', {});
  await f.daemon.cycle();
  assert.equal(f.launches.length, 1);
  assert.equal(f.launches[0].visible, true);
  assert.equal(f.launches[0].intervenable, true);
  assert.equal(f.events.get('valid').at(-1).kind, 'bound');
  assert.equal(f.installed.at(-1).CONNIE_WORKER_TOKEN, 'worker:spawn-session');
  await f.reopen();
  await f.daemon.cycle();
  assert.equal(f.launches.length, 1);
});

test('L1 Router capacity queues a fourth flow until a slot is stopped', async t => {
  const f = await fixture(t);
  for (let i = 0; i < 4; i++) f.notice('wake', 'wake-' + i, { space_id: 'space-' + i });
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 3);
  const proof = f.routerProof.get('wake-0');
  proof.state = 'stopped';
  await f.daemon.routerStopped('wake-0', proof);
  await f.daemon.cycle();
  assert.equal(f.routerStarts.length, 4);
  assert.equal(f.routerStarts.at(-1).space_id, 'space-3');
});

test('L1 spawn receipt loss after launch never consumes or launches again', async t => {
  let armed = true;
  const f = await fixture(t, stage => {
    if (armed && stage === 'spawn-after-start') { armed = false; throw new Error('crash'); }
  });
  const expires_at = f.now + 10_000;
  f.notice('spawn', 'lost-spawn', { spawn_id: 'lost-spawn', role: 'reviewer', tool: 'codex', cwd: f.cwd,
    reason: 'review', state: 'approved', launch_state: 'not_started', expires_at, approval_ticket: 'a'.repeat(64),
    binding_hash: hash(JSON.stringify(['lost-spawn', 'space', 'daemon', 'reviewer', f.cwd, 'codex', 'review', expires_at])) });
  await assert.rejects(f.daemon.cycle(), /crash/);
  await f.reopen();
  await f.daemon.cycle();
  assert.equal(f.launches.length, 1);
  assert.equal(f.calls.filter(call => call.path.endsWith('/consume')).length, 1);
  assert.equal(f.events.get('lost-spawn').at(-1).kind, 'unknown');
});

async function mockUserClient(daemon, runDir) {
  let handler;
  await daemon.startUserControl({ runDir, userBearerHash: hash('local-user'), listen: async (_dir, handle) => {
    handler = userControlHandler(handle);
    return { close: async () => {} };
  } });
  return async (token, command) => {
    const req = Readable.from([Buffer.from(JSON.stringify(command))]);
    Object.assign(req, { method: 'POST', url: '/control', headers: { authorization: 'Bearer ' + token } });
    let status, body;
    await handler(req, { writeHead: code => { status = code; }, end: raw => { body = JSON.parse(raw); } });
    if (status !== 200) throw new HttpError(status, body.code);
    return body;
  };
}

test('L1 local HTTP control client queries Worker and requests authenticated intervention', async t => {
  const f = await fixture(t);
  await f.attach();
  f.task();
  await f.daemon.cycle();
  const call = await mockUserClient(f.daemon, f.root);
  const status = await call('local-user', { op: 'status', worker_id: 'worker:terminal' });
  assert.deepEqual(status.workers[0].tasks, [{ task_id: 'task', state: 'running' }]);
  assert.equal(status.workers[0].intervenable, true);
  assert.deepEqual(await call('local-user', { op: 'intervene', worker_id: 'worker:terminal' }),
    { state: 'accepted', worker_id: 'worker:terminal' });
  assert.equal(f.interrupts.length, 1);
  assert.equal(f.reservations.get('terminal'), 'task');
  assert.ok(!f.calls.some(call => call.path.endsWith('/cancel')));
  for (const credential of ['router-forged', 'worker-forged', 'control', 'fake']) {
    await assert.rejects(call(credential, { op: 'intervene', worker_id: 'worker:terminal' }), { status: 403 });
  }
  for (const op of ['dispatch', 'report', 'finish', 'spawn', 'approve', 'tokens', 'consume']) {
    await assert.rejects(call('local-user', { op }), { status: 403 });
  }
  f.expireUser();
  await assert.rejects(call('local-user', { op: 'status' }), { status: 403 });
  assert.equal(f.interrupts.length, 1);
});

test('L1 Worker preparation requires process-bound proof and replies without role credentials', async t => {
  const f = await fixture(t);
  await f.attach();
  let claimed = false;
  const tokens = [];
  f.bridge.claimCLI = async (proof, binding) => {
    if (proof !== 'session-verified' || claimed || binding.worker_id !== 'worker:terminal') return;
    claimed = true;
    return { verified: true, worker_id: 'worker:terminal', session_id: 'terminal',
      inject: async ({ env }) => {
        assert.deepEqual(Object.keys(env), ['CONNIE_WORKER_TOKEN']);
        tokens.push(env.CONNIE_WORKER_TOKEN);
        return true;
      },
    };
  };
  const call = await mockUserClient(f.daemon, f.root);
  const request = { op: 'prepare_worker', worker_id: 'worker:terminal' };
  await assert.rejects(call('local-user', request), { status: 403 });
  await assert.rejects(call('local-user', { ...request, proof: 'forged' }), { status: 403 });
  assert.deepEqual(tokens, []);
  const result = await call('local-user', { ...request, proof: 'session-verified' });
  assert.deepEqual(result, { state: 'prepared', space_id: 'space', worker_id: 'worker:terminal' });
  assert.deepEqual(tokens, ['worker:terminal']);
  assert.ok(!JSON.stringify(result).includes('CONNIE_WORKER_TOKEN'));
  await assert.rejects(call('local-user', { ...request, proof: 'session-verified' }), { status: 403 });
  assert.equal(tokens.length, 1);
});


test('L1 current-session proof binds preparation for a single create request', async t => {
  const f = await fixture(t);
  let result;
  f.bridge.claimCLI = async (proof, binding) => {
    if (proof !== 'launch-proof' || binding.request_id !== 'first-request') return;
    return { verified: true, session_id: 'terminal', request_id: 'first-request', cwd: f.cwd, scope: f.scope,
      inject: async ({ env }) => {
        result = await f.send(env.CONNIE_WORKER_TOKEN, 'POST', '/v1/collab/spaces',
          { request_id: 'first-request', scope: f.scope, goal: 'test' }, 201);
        return true;
      },
    };
  };
  const call = await mockUserClient(f.daemon, f.root);
  await assert.rejects(call('local-user', { op: 'prepare_worker', request_id: 'modified', proof: 'launch-proof' }),
    { status: 403 });
  assert.equal(result, undefined);
  assert.deepEqual(await call('local-user', { op: 'prepare_worker', request_id: 'first-request', proof: 'launch-proof' }),
    { state: 'prepared', request_id: 'first-request' });
  assert.deepEqual(result, { space_id: 'new-space', state: 'awaiting_attach' });
});

test('L1 two SQLite Daemons share a spawn ticket with a single global start', async t => {
  const logs = [];
  const f = await fixture(t, undefined, { log: event => logs.push(event) });
  const other = f.another();
  t.after(() => other.close());
  assert.notEqual(f.daemon.daemonInstanceId, other.daemonInstanceId);
  const item = { spawn_id: 'shared', role: 'reviewer', tool: 'codex', cwd: f.cwd, reason: 'review',
    state: 'approved', launch_state: 'not_started', expires_at: f.now + 1000, approval_ticket: 'a'.repeat(64) };
  item.binding_hash = hash(JSON.stringify([item.spawn_id, 'space', 'daemon', item.role, item.cwd, item.tool, item.reason, item.expires_at]));
  f.notice('spawn', 'shared', item);
  await Promise.all([f.daemon.cycle(), other.cycle()]);
  assert.equal(f.launches.length, 1);
  assert.equal(f.calls.filter(row => row.path.endsWith('/consume')).length, 2);
  assert.ok(logs.some(event => event.operation === 'consume' && event.reason === 'already_consumed'));
  assert.equal(logs.filter(event => event.operation === 'consume' && event.stage === 'execute').length, 2);
  assert.ok(!JSON.stringify(logs).includes(item.approval_ticket));
  assert.deepEqual([f.daemon, other].map(daemon => daemon.store.get('CollabLaunch', 'shared').state).sort(),
    ['completed', 'skipped']);
  const instance = f.daemon.daemonInstanceId;
  await f.reopen();
  await Promise.all([f.daemon.cycle(), other.cycle()]);
  assert.equal(f.daemon.daemonInstanceId, instance);
  assert.equal(f.launches.length, 1);
});

test('L1 lost queued input receipt stays unknown and never replays without evidence', async t => {
  const f = await fixture(t, undefined, { hostTimeout: 25 });
  await f.attach();
  f.task();
  await f.daemon.cycle();
  await f.daemon.userInput('worker:terminal', 'private-input', 'input-once');
  f.bridge.input = async () => { f.inputs.push('delivered'); return new Promise(() => {}); };
  await f.daemon.complete('task', { task_id: 'task', session_id: 'terminal', claim_id: 'task', turn_id: 'turn:task', state: 'succeeded' });
  await f.daemon.cycle();
  assert.equal(f.daemon.store.get('CollabQueue', 'input-once').state, 'unknown');
  await f.reopen();
  f.task('blocked-behind-input');
  await f.daemon.cycle();
  assert.deepEqual(f.inputs, ['delivered']);
  assert.equal(f.workerStarts.length, 1);
  f.bridge.reconcileInput = async (session_id, input_id) => ({ verified: true, session_id, input_id, state: 'delivered' });
  await f.reopen();
  await f.daemon.cycle();
  assert.equal(f.daemon.store.get('CollabQueue', 'input-once').state, 'delivered');
  assert.equal(f.workerStarts.length, 2);
  assert.deepEqual(f.inputs, ['delivered']);
});

test('L1 a silent host cancel keeps exclusivity and allows close; logs redact payloads', async t => {
  const records = [];
  const f = await fixture(t, undefined, { hostTimeout: 25, log: event => records.push(event) });
  await f.attach();
  f.task('private-task-id');
  await f.daemon.cycle();
  f.bridge.interrupt = async () => new Promise(() => {});
  await f.daemon.intervene('worker:terminal');
  assert.equal(f.daemon.store.get('CollabQueue', 'private-task-id').state, 'unknown');
  assert.equal(f.reservations.get('terminal'), 'private-task-id');
  await f.reopen();
  for (const op of ['recover', 'claim', 'start', 'cancel', 'report']) {
    assert.ok(records.some(record => record.operation === op));
  }
  assert.ok(records.some(record => record.reason === 'host_timeout'));
  for (const record of records) assert.equal(typeof record.elapsed_ms, 'number');
  const raw = JSON.stringify(records);
  for (const text of ['private-task-id', f.cwd, 'worker:terminal', 'Authorization', 'approval_ticket']) {
    assert.ok(!raw.includes(text));
  }
});

test('L1 IPC ignores a late reply from a timed-out command', async () => {
  const ipc = Object.assign(new EventEmitter(), { connected: true, exitCode: null, signalCode: null });
  const sent = [];
  ipc.send = command => { sent.push(command); };
  await assert.rejects(receiveDaemonReply(ipc, { op: 'tick' }, 10), /reply timeout/);
  const next = receiveDaemonReply(ipc, { op: 'stop' });
  assert.notEqual(sent[0].request_id, sent[1].request_id);
  ipc.emit('message', { request_id: sent[0].request_id, ok: 'stale' });
  ipc.emit('message', { request_id: sent[1].request_id, ok: 'current' });
  assert.equal((await next).ok, 'current');
  assert.equal(ipc.listenerCount('message'), 0);
});

test('L1 live Router refresh fails after verified stop and claim rollover', async t => {
  const f = await fixture(t);
  f.notice('wake', 'current');
  await f.daemon.cycle();
  const original = f.routerStarts[0];
  assert.equal((await original.refresh()).token, 'router:current');
  const evidence = f.routerProof.get('current');
  evidence.state = 'stopped';
  await f.daemon.routerStopped('current', evidence);
  const before = f.calls.filter(call => call.path.endsWith('/tokens')).length;
  await assert.rejects(original.refresh(), { status: 403 });
  assert.equal(f.calls.filter(call => call.path.endsWith('/tokens')).length, before);
  f.notice('wake', 'replacement', { session_id: evidence.session_id });
  await f.daemon.cycle();
  await assert.rejects(original.refresh(), { status: 403 });
  assert.equal((await f.routerStarts[1].refresh()).token, 'router:replacement');
});

test('L1 authenticated attach_worker registers binding before wake and injects only Worker credentials', async t => {
  const f = await fixture(t);
  const injected = [];
  f.bridge.claimCLI = async (proof, binding) => {
    if (proof !== 'verified-host-proof') return;
    return { ...binding, verified: true, cwd: f.cwd, scope: f.scope, session_id: 'terminal',
      inject: async ({ env }) => { injected.push(env); return true; } };
  };
  const call = await mockUserClient(f.daemon, f.root);
  const command = { op: 'attach_worker', space_id: 'space', request_id: 'mount' };
  await assert.rejects(call('local-user', { ...command, proof: 'invalid' }), { status: 403 });
  assert.equal(f.daemon.store.rows('CollabWorker').length, 0);
  const attached = await call('local-user', { ...command, proof: 'verified-host-proof' });
  assert.deepEqual(attached, { space_id: 'space', worker_id: 'worker:terminal', state: 'attached' });
  assert.equal(f.daemon.store.get('CollabWorker', attached.worker_id).session_id, 'terminal');
  assert.deepEqual(injected, [{ CONNIE_WORKER_TOKEN: 'worker:terminal', CONNIE_SPACE_ID: 'space',
    CONNIE_WORKER_ID: 'worker:terminal' }]);
  assert.ok(!JSON.stringify(attached).includes('TOKEN'));
});

test('controlled reattach requests a fresh credential and pins native renewal to its epoch', async t => {
  const { cwd, scope } = await fixture(t);
  const calls = [];
  let attachedCredential;
  let refresh;
  const control = {
    daemonId: 'daemon',
    async role(role, fields, options) {
      calls.push({ role, fields, options });
      return { token: options?.refresh ? 'fresh' : 'renewed' };
    },
    async asRole(credential) {
      attachedCredential = credential;
      return { worker_id: 'worker', daemon_id: 'daemon', space_id: 'space', session_id: 'terminal', cwd, membership_epoch: 2 };
    },
  };
  const bridge = {
    async inspect() {
      return { identity_verified: true, authorized: true, session_id: 'terminal', cwd, visible: true,
        intervenable: true, exclusive: true, input_busy: false, user_turn: false, lease: 'lease', attach_proof: 'proof' };
    },
    async installCredential(_session, _lease, credential) { refresh = credential.refresh; },
  };
  await attachWorker(control, bridge, { space_id: 'space', session_id: 'terminal', tool: 'codex', cwd, membership_epoch: 1 }, scope, 'attach');
  assert.equal(attachedCredential.token, 'fresh');
  assert.equal(calls[0].fields.membership_epoch, undefined);
  assert.deepEqual(await refresh(), { token: 'renewed' });
  assert.equal(calls[1].fields.membership_epoch, 2);
});

test('L1 silent release backs off per Worker while healthy work and input drain continue', async t => {
  const records = [];
  let now = 1_780_000_000_000;
  const f = await fixture(t, undefined, { db: ':memory:', now: () => now, hostTimeout: 25, log: event => records.push(event) });
  await f.attach();
  f.proofs.set('healthy', f.proof('healthy'));
  await f.daemon.attach({ session_id: 'healthy', cwd: f.cwd, space_id: 'space', tool: 'codex' }, f.scope);
  f.task('private-release-task');
  await f.daemon.cycle();
  let attempts = 0;
  const release = f.bridge.release;
  f.bridge.release = async (session, task) => {
    if (session !== 'terminal') return release(session, task);
    attempts++;
    return new Promise(() => {});
  };
  const pending = f.daemon.store.get('CollabQueue', 'private-release-task');
  await f.daemon.complete(pending.task_id, { ...pending, state: 'succeeded' });
  f.task('blocked-on-release');
  f.notice('task', 'healthy-task', { task: {
    task_id: 'healthy-task', space_id: 'space', worker_id: 'worker:healthy', scope: f.scope, instruction: 'work',
  } });
  const polls = () => f.calls.filter(call => call.path.includes('/work?after=')).length;
  const before = polls();
  await f.daemon.cycle();
  assert.equal(attempts, 1);
  const healthy = f.daemon.store.get('CollabQueue', 'healthy-task');
  assert.equal(healthy.state, 'running');
  await f.daemon.queue.userInput(f.daemon.store.get('CollabWorker', 'worker:healthy'), 'queued input', 'healthy-input');
  await f.daemon.complete(healthy.task_id, { ...healthy, state: 'succeeded' });
  now += 1000;
  await f.daemon.cycle();
  await f.daemon.cycle();
  assert.equal(polls() - before, 3);
  assert.equal(attempts, 2);
  assert.deepEqual(f.workerStarts.map(task => task.task_id), ['private-release-task', 'healthy-task']);
  assert.equal(f.daemon.store.get('CollabQueue', 'private-release-task').release_pending, true);
  assert.equal(f.reservations.get('terminal'), 'private-release-task');
  assert.deepEqual(f.inputs, ['queued input']);
  const retries = records.filter(record => record.operation === 'release');
  assert.equal(retries.length, 2);
  for (const record of retries) {
    assert.equal(record.reason, 'host_timeout');
    assert.equal(record.task_id_hash, hash('private-release-task'));
  }
  for (const secret of ['private-release-task', f.cwd, 'worker:terminal', 'queued input', 'approval_ticket']) {
    assert.ok(!JSON.stringify(records).includes(secret));
  }
});

test('Outbox quarantines a conflict and isolates transient backoff across claims in both spaces', async t => {
  const h = await fixture(t);
  const { store } = h.daemon;
  const stage = (claim_id, space_id, seq) => {
    const id = claim_id + ':' + seq;
    if (!h.claims.has(claim_id)) h.claims.set(claim_id, { claim_id, space_id, daemon_id: 'daemon', kind: 'wake', state: 'completed' });
    if (!h.events.has(claim_id)) h.events.set(claim_id, []);
    store.save('CollabOutbox', id, { id, claim_id, space_id, payload: { seq, kind: 'started', evidence: { session_id: claim_id } } });
  };
  stage('poison', 'space-a', 1);
  stage('retry', 'space-a', 1);
  stage('retry', 'space-a', 2);
  stage('same-space', 'space-a', 1);
  stage('other-space', 'space-b', 1);
  const sent = [];
  h.failEvent(body => {
    sent.push(body.request_id);
    if (body.request_id === 'poison:1') return new HttpError(409, 'event_conflict');
    if (body.request_id === 'retry:1') return new HttpError(409, 'not_ready');
  });
  await h.daemon.cycle();
  await h.daemon.cycle();
  assert.deepEqual(sent, ['poison:1', 'retry:1', 'same-space:1', 'other-space:1']);
  assert.equal(store.get('CollabOutbox', 'poison:1').state, 'quarantined');
  assert.equal(store.get('CollabOutbox', 'retry:1').state, 'retry');
  assert.equal(store.get('CollabOutbox', 'retry:2').state, undefined);
  assert.equal(store.get('CollabOutbox', 'other-space:1'), undefined);
});

test('normal polling reconciles a new epoch without repeating a Router or Worker start', async t => {
  const h = await fixture(t);
  await h.attach();
  h.notice('wake', 'router-claim');
  h.task();
  await h.daemon.cycle();
  h.bridge.reconcile = async () => ({ verified: true, task_id: 'task', session_id: 'terminal', turn_id: 'turn:task',
    claim_id: 'task', state: 'running' });
  const refresh = [];
  h.bridge.refreshCredential = async (session, turn) => refresh.push([session, turn]);
  h.routerHost.refreshCredential = async (session, binding) => refresh.push([session, binding.claim_id]);
  h.restartServer();
  await h.daemon.cycle();
  assert.equal(h.claims.get('task').state, 'started');
  assert.equal(h.claims.get('router-claim').state, 'started');
  assert.deepEqual(refresh, [['terminal', 'turn:task'], ['router-session', 'router-claim']]);
  assert.equal(h.daemon.store.get('CollabOutbox', 'cursor').server_epoch, 'new-epoch');
  assert.equal(h.routerStarts.length, 1);
  assert.equal(h.workerStarts.length, 1);
});

test('steer unsupported or rejected is reported durably and ambiguous delivery is never resent', async t => {
  const h = await fixture(t);
  await h.attach();
  h.task();
  await h.daemon.cycle();
  h.notice('steer', 'missing', { task_id: 'task', instruction: 'first' });
  await h.daemon.cycle();
  assert.equal(h.receipts[0].delivery_state, 'unsupported');
  await h.reopen();
  const calls = [];
  h.bridge.steer = async (_session, _turn, _text, id) => {
    calls.push(id);
    if (id === 'rejected') return false;
    throw Error('lost receipt');
  };
  h.bridge.reconcile = async () => ({ verified: true, task_id: 'task', session_id: 'terminal', turn_id: 'turn:task',
    claim_id: 'task', state: 'running' });
  h.notice('steer', 'rejected', { task_id: 'task', instruction: 'second' });
  h.notice('steer', 'unknown', { task_id: 'task', instruction: 'third' });
  await h.daemon.cycle();
  await h.daemon.cycle();
  assert.deepEqual(calls, ['rejected', 'unknown']);
  assert.deepEqual(h.receipts.map(receipt => [receipt.work_id, receipt.delivery_state]),
    [['missing', 'unsupported'], ['rejected', 'failed'], ['unknown', 'unknown']]);
  h.bridge.reconcileInput = async () => ({ verified: true, state: 'delivered', work_id: 'unknown',
    session_id: 'terminal', turn_id: 'turn:task', receipt_id: 'recovered-receipt' });
  await h.daemon.cycle();
  assert.equal(h.receipts.at(-1).receipt_id, 'recovered-receipt');
});

test('Daemon delivers each work page before fetching the next and replays a failed scan without duplicates', async t => {
  const h = await fixture(t);
  await h.attach();
  h.notice('wake', 'router-claim');
  await h.daemon.cycle();
  const deliveries = [];
  const deliver = async (session_id, item) => {
    deliveries.push([session_id, item.work_id, item.text.length]);
    return { work_id: item.work_id, state: 'delivered', session_id, receipt_id: 'receipt:' + item.work_id };
  };
  h.routerHost.deliver = h.bridge.deliver = deliver;
  const records = Array.from({ length: 13 }, (_, i) => ({ work_id: 'record-' + i, space_id: 'space', daemon_id: 'daemon',
    kind: i === 12 ? 'reply' : 'message', worker_id: i === 12 ? 'worker:terminal' : undefined,
    target_role: i === 12 ? 'worker' : 'router', delivery_state: 'queued', cursor: i + 2,
    text: 'x'.repeat(i === 5 ? 400_000 : 100_000) }));
  const large = Buffer.from(JSON.stringify(records[5]));
  const size = 96 * 1024;
  let interruptScan = true;
  h.setPages(path => {
    const cursor = new URL(path, 'https://example.test').searchParams;
    const page = { server_epoch: 'test-epoch', claims: [], items: [], next_cursor: 1 };
    if (cursor.get('after') === '14') return { ...page, next_cursor: 14 };
    const next = cursor.get('cursor');
    if (next === '2' && interruptScan) {
      assert.deepEqual(deliveries.map(([, id]) => id), ['record-0', 'record-1']);
      assert.deepEqual(h.receipts.map(receipt => receipt.work_id), ['record-0', 'record-1']);
      interruptScan = false;
      throw new HttpError(503, 'unavailable');
    }
    if (next?.startsWith('chunk-')) {
      const offset = Number(next.slice(6));
      const end = Math.min(large.length, offset + size);
      return { server_epoch: page.server_epoch, chunk: large.subarray(offset, end).toString('base64'),
        length: large.length, digest: hash(large), next_page_cursor: end < large.length ? 'chunk-' + end : null };
    }
    const index = next ? Number(next) : 0;
    page.items = records.slice(index, index + 2).map(item => item === records[5] ? { work_id: item.work_id, detail_cursor: 'chunk-0' } : item);
    page.has_more = index + 2 < records.length;
    if (page.has_more) page.next_page_cursor = String(index + 2);
    else page.next_cursor = 14;
    assert.ok(Buffer.byteLength(JSON.stringify(page)) <= 256 * 1024);
    return page;
  });
  await assert.rejects(h.daemon.cycle(), { status: 503 });
  assert.equal(h.daemon.store.get('CollabOutbox', 'cursor').cursor, 1);
  assert.equal(h.daemon.store.get('CollabInbox', records[0].work_id).delivery_state, 'delivered');
  assert.equal(deliveries.length, 2);
  await h.daemon.cycle();
  await h.daemon.cycle();
  assert.deepEqual(deliveries, records.map((item, i) => [i === 12 ? 'terminal' : 'router-session', item.work_id, item.text.length]));
  assert.deepEqual(h.receipts.map(receipt => receipt.work_id), records.map(item => item.work_id));
});

test('a multi-page work scan skips historical records and checks outbox state by claim', async t => {
  const h = await fixture(t, undefined, { hostTick: async () => {} });
  const store = h.daemon.store;
  const pages = 5;
  store.transaction(() => {
    for (let i = 0; i < 100; i++) {
      const id = 'history-' + i;
      for (const table of ['CollabQueue', 'CollabRouter', 'CollabLaunch']) {
        store.save(table, id, { id, state: 'completed', session_id: id });
      }
      store.save('CollabOutbox', id, { id, claim_id: id, state: 'quarantined', payload: { kind: 'reconcile' } });
    }
    for (let i = 0; i < pages; i++) {
      const id = 'current-' + i;
      store.save('CollabQueue', id, { id, state: 'unknown', claim_id: id });
      store.save('CollabOutbox', id, { id, claim_id: id, next_attempt_at: Number.MAX_SAFE_INTEGER,
        payload: { kind: 'reconcile' } });
    }
  });
  const rows = store.rows.bind(store);
  store.rows = table => {
    assert.ok(!['CollabQueue', 'CollabRouter', 'CollabLaunch', 'CollabOutbox'].includes(table), table);
    return rows(table);
  };
  let seen = 0;
  h.setPages(() => {
    const id = 'current-' + seen++;
    return {
      items: [], claims: [{ claim_id: id, task_id: id, kind: 'task', state: 'unknown', daemon_id: 'daemon' }],
      server_epoch: 'test-epoch', next_cursor: seen, has_more: seen < pages, next_page_cursor: String(seen),
    };
  });
  await h.daemon.cycle();
  assert.equal(seen, pages);
  assert.equal(store.get('CollabOutbox', 'cursor').cursor, pages);
  assert.equal(store.get('CollabOutbox', 'current-4').payload.kind, 'reconcile');
  assert.equal(store.get('CollabQueue', 'current-4').state, 'unknown');
});

test('managed shutdown requires the local user verifier and does not depend on Server reachability', async t => {
  const f = await fixture(t);
  let handle;
  let stopped = 0;
  const userBearerHash = hash('local-user');
  await f.daemon.startUserControl({
    runDir: f.root, userBearerHash, shutdown: () => { stopped++; },
    listen: async (_dir, callback) => { handle = callback; return { close: async () => {} }; },
  });
  await assert.rejects(handle('not-the-user', { op: 'shutdown' }), error => error.status === 403);
  await assert.rejects(handle('local-user', { op: 'shutdown', pid: '123' }), error => error.status === 403);
  assert.equal(stopped, 0);
  const before = f.calls.length;
  const reply = await handle('local-user', { op: 'shutdown' });
  assert.equal(reply.state, 'stopping');
  assert.equal(f.calls.length, before);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(stopped, 1);
});

test('Real Host restores a pending native result from SQLite and marks it accepted after reporting', async t => {
  const f = await fixture(t);
  await f.attach();
  f.task();
  await f.daemon.cycle();
  const row = f.daemon.store.get('CollabQueue', 'task');
  const session = { id: row.session_id, thread: 'native-thread', instance: 'native-host', native: { pid: 999 } };
  const turn = { session, id: row.turn_id, task: { task_id: row.task_id, claim_id: row.claim_id },
    terminal: 'succeeded', summary: 'Durable Worker result' };
  session.active = turn;
  const oldHost = new RealHost({ store: f.daemon.store });
  oldHost.finish(session, turn);
  assert.equal(oldHost.read('task:' + row.claim_id).report_state, 'pending');

  await f.reopen();
  const restartHost = () => new RealHost({ origin: 'https://example.test', workerHome: f.home });
  const host = restartHost();
  const reports = [];
  t.mock.method(Transport.prototype, 'json', async function (method, path, body) {
    assert.equal(method, 'POST');
    assert.equal(path, '/v1/collab/spaces/space/tasks/task/reports');
    assert.equal(this.token, 'worker:task');
    reports.push(body);
    if (reports.length === 1) throw new HttpError(503, 'unavailable');
    return { last_seq: 1 };
  });
  host.restorePendingResults(f.daemon.store, row => f.daemon.recoverResultCredential(row));
  await host.pump();
  assert.equal(host.read('task:' + row.claim_id).report_state, 'pending');

  await f.reopen();
  const retry = restartHost();
  retry.restorePendingResults(f.daemon.store, row => f.daemon.recoverResultCredential(row));
  await retry.pump();
  await retry.pump();
  assert.equal(reports.length, 2);
  assert.deepEqual(reports[1], reports[0]);
  assert.equal(reports[1].summary, turn.summary);
  assert.equal(reports[1].evidence.turn_id, row.turn_id);
  assert.equal(retry.read('task:' + row.claim_id).report_state, 'accepted');
});

test('App-server steer rejection persists a failed receipt and reports host_rejected', async t => {
  const f = await fixture(t);
  const readable = new PassThrough();
  const writable = new PassThrough();
  const rpc = new AppServerTransport({ readable, writable });
  t.after(() => rpc.close());
  writable.on('data', data => {
    const { id, method, params } = JSON.parse(data);
    assert.equal(method, 'turn/steer');
    assert.equal(params.expectedTurnId, 'turn:task');
    readable.write(JSON.stringify({ id, error: { code: -32000, message: 'rejected' } }) + '\n');
  });
  const native = { steer: (...args) => steerNative(rpc, ...args) };
  const host = new RealHost({ store: f.daemon.store });
  // Use the production transport and native steer mapping through the Daemon receipt path.
  f.bridge.steer = (...args) => host.steer(...args);
  await f.attach();
  f.task();
  await f.daemon.cycle();
  const row = f.daemon.store.get('CollabQueue', 'task');
  host.sessions.set(row.session_id, { role: 'worker', native, thread: 'thread', active: { id: row.turn_id } });
  f.notice('steer', 'steer-rejected', { task_id: 'task', instruction: 'Adjust', delivery_state: 'queued' });
  await f.daemon.cycle();
  assert.equal(host.reconcileInput(row.session_id, 'steer-rejected', row.turn_id)?.state, 'failed');
  assert.deepEqual(f.receipts.map(({ work_id, delivery_state, delivery_reason }) =>
    [work_id, delivery_state, delivery_reason]), [['steer-rejected', 'failed', 'host_rejected']]);
});

test('cooperative display names normalize canonical equivalents before validation', () => {
  assert.equal(safeName('  Cafe\u0301 각  '), safeName('Café 각'));
  assert.equal(safeName('a\u0315\u0300'), 'à\u0315');
  assert.equal(safeName('e\u0301'.repeat(64)), 'é'.repeat(64));
  assert.equal(safeName('a' + '\u0301'.repeat(40)), 'á' + '\u0301'.repeat(39));
  assert.throws(() => safeName('Name\t'), { code: 'invalid_display_name' });
});

test('cooperative CLI isolates private bindings and replays durable requests across process failures', async t => {
  const server = 'http://127.0.0.1:8765';
  const instance = 'local-' + 'a'.repeat(24);
  const members = new Map();
  let transientRequest;
  const wireCalls = [], daemonCalls = [];
  let epoch = 'epoch-1', lostAttach = true, lostClaim = true, lostFinal = true;
  let denyRenewal = false, replayError, inboxItems, nextID = 0;
  let deniedRenewals = 0;
  const tokenFor = (session, task) => 'worker-secret-' + session + '-' + (task ?? 'member') + '-' + epoch;
  let f;
  f = await fixture(t, undefined, {
    server, daemonId: instance,
    bridge: { capabilities: async () => ({}) },
    send: async (token, method, path, body) => {
      daemonCalls.push({ method, path });
      if (path.endsWith('/approvals')) {
        assert.equal(token, 'local-user');
        return { items: [] };
      }
      assert.equal(token, 'control');
      if (path.endsWith('/capabilities')) return { ...body.capabilities, cooperative_attach_v1: true };
      if (path.includes('/work?')) return { items: [], claims: [], next_cursor: 0, server_epoch: epoch };
      const member = members.get(body.session_id);
      if (path.endsWith('/cooperative-registrations')) {
        assert.deepEqual(Object.keys(body).sort(), ['cwd', 'display_name', 'registration_hash', 'request_id', 'session_id']);
        if (member?.state === 'attached') {
          assert.equal(body.request_id, member.request_id);
          assert.equal(body.registration_hash, member.registration_hash);
          return member;
        }
        const current = { ...body, worker_id: 'worker:' + body.session_id, space_id: 'space',
          attach_mode: 'cooperative', state: 'attached', membership_epoch: (member?.membership_epoch ?? 0) + 1,
          execution_eligible: true, router_state: 'unavailable' };
        members.set(body.session_id, current);
        return current;
      }
      assert.equal(body.registration_hash, member.registration_hash);
      assert.equal(body.membership_epoch, member.membership_epoch);
      if (path.endsWith('/cooperative-membership')) return member;
      if (path.endsWith('/cooperative-prepare')) {
        if (body.cwd) {
          assert.equal(body.cwd, f.cwd);
          return { state: 'verified' };
        }
        return { scope: f.scope, grant: f.scope, cwd: f.cwd };
      }
      assert.equal(path, '/v1/collab/tokens');
      assert.equal(body.attach_mode, 'cooperative');
      assert.equal(Object.hasOwn(body, 'attach_proof_hash'), false);
      if (body.task_id) assert.equal(body.claim_id, 'claim-a');
      return { token: tokenFor(body.session_id, body.task_id), expires_at: Date.now() + 1800_000, server_epoch: epoch };
    },
  });
  const runDir = join(f.root, 'run');
  const connectionDir = join(runDir, 'cc-private');
  await mkdir(runDir, { mode: 0o700 });
  await mkdir(connectionDir, { mode: 0o700 });
  const connectionFile = join(connectionDir, 'connection.json');
  const socketPath = join(connectionDir, 'control.sock');
  for (const [path, value] of [[connectionFile, { socketPath }],
    [join(f.root, 'user.json'), { server, token: 'local-user' }],
    [join(f.root, 'daemon.json'), { server, daemon_id: instance, cooperative_attach_v1: true, connectionFile }]]) {
    await writeFile(path, JSON.stringify(value), { mode: 0o600 });
  }
  const bindingPath = session => join(f.root, 'sessions', instance, session, 'binding.json');
  await f.daemon.cycle();
  let ipc = await mockUserClient(f.daemon, runDir);
  let claimRequest, finalRequest;
  const options = {
    env: { CONNIE_HOME: f.root },
    id: () => 'req-' + ++nextID,
    // This sandbox blocks Unix listeners. Real discovery still verifies the private files.
    inspectSocket: path => {
      assert.equal(path, socketPath);
      return { isSocket: () => true, mode: 0o700, uid: process.getuid() };
    },
    control: async (_connection, token, command) => {
      if (denyRenewal && command.op === 'renew_cooperative') {
        deniedRenewals++;
        throw new HttpError(403, 'forbidden');
      }
      const reply = await ipc(token, command);
      if (command.op === 'attach_cooperative' && lostAttach) {
        lostAttach = false;
        throw Error('registration response lost');
      }
      return reply;
    },
    transport: (origin, token) => ({
      async json(method, path, body) {
        assert.equal(origin, server);
        wireCalls.push({ method, path, body });
        const kind = path.split('/').at(-1);
        if (!token.endsWith(epoch)) {
          throw Object.assign(new HttpError(403, 'unauthorized'), { server_epoch: epoch });
        }
        if (path.includes('/inbox?')) {
          const after = Number(new URL(path, server).searchParams.get('after'));
          if (inboxItems) {
            const remaining = inboxItems.filter(item => item.cursor > after);
            const size = remaining[0]?.kind === 'reply' ? 20 : after < 10 ? 30 : 50;
            const items = remaining.slice(0, size);
            return { items, cursor: items.at(-1)?.cursor ?? after, has_more: remaining.length > items.length };
          }
          const items = token === tokenFor('cs_first') && after < 2 ?
            [{ cursor: after + 1, kind: 'task', data: { work_id: ['item-a', 'item-b'][after], task_id: 'task-a' } }] : [];
          return { items, cursor: items[0]?.cursor ?? after, has_more: false };
        }
        if (kind === 'ack') {
          const item_id = path.split('/').at(-2);
          if (item_id === 'wrong_id') throw new HttpError(403, 'forbidden');
          return { state: 'read', item_id };
        }
        if (kind === 'claims') {
          assert.equal(token, tokenFor('cs_first'));
          if (lostClaim) {
            lostClaim = false;
            claimRequest = body;
            throw Error('claim response lost');
          }
          assert.deepEqual(body, claimRequest);
          return { claim_id: 'claim-a', task_id: 'task-a', session_id: 'cs_first', execution_mode: 'cooperative', state: 'running' };
        }
        if (kind === 'questions') {
          assert.equal(token, tokenFor('cs_first'));
          if (body.text === 'oversize') throw new HttpError(413, 'too_large');
          if (body.text === 'replay' && replayError) throw replayError;
          if (body.text === 'reject-once') {
            if (!transientRequest) {
              transientRequest = body;
              throw new HttpError(429, 'too_many_requests');
            }
            assert.deepEqual(body, transientRequest);
          }
          return { work_id: 'question-a', text: body.text };
        }
        if (kind === 'reports') {
          assert.equal(token, tokenFor('cs_first', 'task-a'));
          if (body.kind === 'result') {
            assert.deepEqual(Object.keys(body.evidence).sort(),
              ['claim_id', 'membership_epoch', 'session_id', 'source', 'state', 'task_id', 'work_finished']);
            assert.equal(body.evidence.source, 'self_report');
            if (lostFinal) {
              lostFinal = false;
              finalRequest = body;
              throw Error('result response lost');
            }
            assert.deepEqual(body, finalRequest);
          }
          return { last_seq: body.seq };
        }
        if (kind === 'detach') {
          const member = members.get('cs_first');
          member.state = 'detached';
          return { state: member.state, worker_id: member.worker_id, membership_epoch: member.membership_epoch };
        }
        assert.fail(path);
      },
    }),
  };
  const cli = async (args, status = 0, env = {}) => {
    const output = [];
    assert.equal(await run([...args, '--json'], { ...options, env: { ...options.env, ...env }, print: raw => output.push(raw) }), status, output.join(''));
    assert.equal(output.length, 1);
    assert.doesNotMatch(output[0], /worker-secret|registration_hash|registration_secret|local-user/);
    return JSON.parse(output[0]);
  };
  const attach = sid => ['attach', '--space', 'space', '--name', '协作 Cafe\u0301', '--cwd', f.cwd, '--session', sid];
  const cmd = (name, ...args) => [name, ...args, '--session', 'cs_first'];
  const readBinding = async sid => JSON.parse(await readFile(bindingPath(sid), 'utf8'));
  assert.equal((await cli(['inbox'], 1)).error, 'session_required');
  assert.equal((await cli(attach('cs_first'), 1, { CONNIE_SERVER: 'https://evil.invalid' })).status, 403);
  assert.equal(daemonCalls.filter(call => call.path.endsWith('/approvals')).length, 0);
  await cli(attach('cs_first'), 1);
  const pending = await readBinding('cs_first');
  assert.equal(pending.state, 'pending_attach');
  assert.equal((await lstat(bindingPath('cs_first'))).mode & 0o777, 0o600);
  assert.equal((await lstat(join(f.root, 'sessions', instance, 'cs_first'))).mode & 0o777, 0o700);
  await f.reopen();
  await f.daemon.cycle();
  ipc = await mockUserClient(f.daemon, runDir);
  const [first, repeated] = await Promise.all([cli(attach('cs_first')), cli(attach('cs_first'))]);
  const second = await cli(attach('cs_second'));
  assert.equal(first.worker_id, repeated.worker_id);
  assert.notEqual(first.worker_id, second.worker_id);
  assert.equal(first.display_name, '协作 Café');
  assert.equal((await cli(attach('cs_first').map(arg => arg.normalize('NFC')))).worker_id, first.worker_id);
  assert.equal(first.router_state, 'unavailable');
  assert.notEqual((await readBinding('cs_first')).credential.token, (await readBinding('cs_second')).credential.token);
  const inboxIDs = async () => (await cli(cmd('inbox'))).items.map(item => item.data.work_id);
  assert.deepEqual(await inboxIDs(), ['item-a']);
  assert.deepEqual(await inboxIDs(), ['item-a', 'item-b']);
  assert.deepEqual(await inboxIDs(), ['item-a', 'item-b']);
  assert.equal((await readBinding('cs_first')).inbox_cursor, 0);
  assert.deepEqual((await cli(['inbox'], 0, { CONNIE_COLLAB_BINDING: bindingPath('cs_second') })).items, []);
  assert.equal((await cli(attach('cs_first').map(item => item === '协作 Cafe\u0301' ? 'invalid\nname' : item), 1)).error, 'invalid_display_name');
  await chmod(bindingPath('cs_second'), 0o644);
  await cli(['inbox', '--session', 'cs_second'], 1);
  await chmod(bindingPath('cs_second'), 0o600);
  const otherPath = bindingPath('cs_second') + '.safe';
  await writeFile(otherPath, JSON.stringify(await readBinding('cs_second')), { mode: 0o600 });
  await rm(bindingPath('cs_second'));
  await symlink(otherPath, bindingPath('cs_second'));
  await cli(['inbox', '--session', 'cs_second'], 1);

  const expireCredential = async () => {
    const binding = await readBinding('cs_first');
    binding.credential.expires_at = 0;
    await writeFile(bindingPath('cs_first'), JSON.stringify(binding));
  };
  await t.test('failed preflight renewal leaves no pending write and ACK can proceed', async () => {
    await expireCredential();
    denyRenewal = true;
    const before = wireCalls.length;
    assert.equal((await cli(cmd('ask-router', 'not sent'), 1)).status, 403);
    assert.equal(wireCalls.length, before);
    assert.equal((await readBinding('cs_first')).pending, undefined);
    denyRenewal = false;
    assert.equal((await cli(cmd('inbox', '--ack', 'item-b'))).state, 'read');
  });
  await t.test('unknown writes keep their request ID across renewal and HTTP auth failures', async () => {
    const replay = cmd('ask-router', 'replay');
    replayError = Error('socket closed before reply');
    await cli(replay, 1);
    const original = (await readBinding('cs_first')).pending;
    assert.equal(original.request_id, wireCalls.at(-1).body.request_id);
    await expireCredential();
    denyRenewal = true;
    const before = wireCalls.length;
    assert.equal((await cli(replay, 1)).status, 403);
    assert.equal(wireCalls.length, before);
    assert.deepEqual((await readBinding('cs_first')).pending, original);
    denyRenewal = false;
    for (const status of [401, 403]) {
      replayError = new HttpError(status, 'unauthorized');
      assert.equal((await cli(replay, 1)).status, status);
      assert.equal(wireCalls.at(-1).body.request_id, original.request_id);
      assert.deepEqual((await readBinding('cs_first')).pending, original);
    }
    replayError = undefined;
    assert.equal((await cli(replay)).work_id, 'question-a');
    assert.equal(wireCalls.at(-1).body.request_id, original.request_id);
    assert.equal((await readBinding('cs_first')).pending, undefined);
  });

  await t.test('first write leaves no pending request when epoch renewal fails after HTTP rejection', async () => {
    epoch = 'epoch-after-restart';
    denyRenewal = true;
    const before = wireCalls.length;
    const renewalsBefore = deniedRenewals;
    try {
      const result = await cli(cmd('ask-router', 'rejected before renewal'), 1);
      assert.equal(result.status, 403);
      assert.equal(wireCalls.length, before + 1);
      assert.equal(deniedRenewals, renewalsBefore + 1);
      assert.equal((await readBinding('cs_first')).pending, undefined);
    } finally {
      denyRenewal = false;
    }
    assert.equal((await cli(cmd('ask-router', 'after renewal recovers'))).work_id, 'question-a');
  });

  await cli(cmd('claim', 'task-a'), 1);
  assert.equal((await readBinding('cs_first')).pending.operation, 'claim');
  const claim = await cli(cmd('claim', 'task-a'));
  assert.equal(claim.claim_id, 'claim-a');
  assert.equal((await cli(cmd('ask-router', 'oversize'), 1)).error, 'too_large');
  assert.equal((await readBinding('cs_first')).pending, undefined);
  assert.deepEqual(await inboxIDs(), ['item-a']);
  assert.equal((await readBinding('cs_first')).inbox_cursor, 0);
  await t.test('first forbidden ACK leaves no pending request and correct ACK succeeds', async () => {
    const result = await cli(cmd('inbox', '--ack', 'wrong_id'), 1);
    assert.equal(result.status, 403);
    assert.equal((await readBinding('cs_first')).pending, undefined);
    assert.equal((await cli(cmd('inbox', '--ack', 'item-a'))).state, 'read');
  });
  assert.equal((await readBinding('cs_first')).inbox_cursor, 2);
  assert.deepEqual(await inboxIDs(), []);
  await t.test('inbox stops at 50 unacknowledged items and resumes after ACK', async () => {
    inboxItems = Array.from({ length: 65 }, (_, i) => ({
      cursor: i + 3, kind: 'task', data: { work_id: 'backlog-' + i },
    }));
    assert.equal((await cli(cmd('inbox'))).items.length, 30);
    const full = await cli(cmd('inbox'));
    assert.deepEqual(full.items, inboxItems.slice(0, 50));
    assert.equal(full.cursor, 52);
    assert.equal(full.has_more, true);
    const before = wireCalls.length;
    assert.deepEqual(await cli(cmd('inbox')), { ...full, replayed: true });
    assert.equal(wireCalls.length, before);
    assert.equal((await readBinding('cs_first')).inbox_cursor, 2);
    await cli(cmd('inbox', '--ack', 'backlog-0'));
    const next = await cli(cmd('inbox'));
    assert.deepEqual(next.items, inboxItems.slice(1, 51));
    assert.equal(next.cursor, 53);
    assert.equal(next.has_more, true);
    inboxItems = undefined;
  });
  await t.test('inbox caps UTF-8 cache bytes and resumes from the last retained cursor', async () => {
    const session = 'cs_large';
    const inbox = (...args) => cli(['inbox', '--session', session, ...args]);
    await cli(attach(session));
    inboxItems = Array.from({ length: 45 }, (_, i) => ({
      cursor: i + 3, kind: 'reply', data: { work_id: 'large-' + i, text: '回'.repeat(3_000) },
    }));
    assert.equal((await inbox()).items.length, 20);
    const full = await inbox();
    assert.ok(full.items.length > 20 && full.items.length < 40);
    assert.deepEqual(full.items, inboxItems.slice(0, full.items.length));
    assert.equal(full.has_more, true);
    assert.ok(Buffer.byteLength(JSON.stringify((await readBinding(session)).inbox_page.items)) <= 256 * 1024);
    const before = wireCalls.length;
    assert.deepEqual(await inbox(), { ...full, replayed: true });
    assert.equal(wireCalls.length, before);
    await inbox('--ack', 'large-0');
    const next = await inbox();
    assert.deepEqual(next.items, inboxItems.slice(1, full.items.length + 1));
    assert.equal(new URL(wireCalls.at(-1).path, server).searchParams.get('after'), String(full.cursor));
    inboxItems = undefined;
  });
  assert.equal((await cli(cmd('ask-router', '需要确认'))).work_id, 'question-a');
  assert.equal((await cli(cmd('ask-router', 'reject-once'), 1)).status, 429);
  assert.equal((await cli(cmd('ask-router', 'different'), 1)).error, 'pending_operation');
  assert.equal((await cli(cmd('ask-router', 'reject-once'))).work_id, 'question-a');
  assert.equal((await cli(cmd('report', 'progress', '--task', 'task-a', '--summary', 'working'))).last_seq, 1);
  epoch = 'epoch-2';
  const final = cmd('report', 'result', '--task', 'task-a', '--outcome', 'succeeded', '--summary', 'done');
  await cli(final, 1);
  assert.equal((await readBinding('cs_first')).pending.body.seq, 2);
  assert.equal((await cli(final)).last_seq, 2);
  assert.equal((await cli(final)).last_seq, 2);
  assert.equal((await cli(cmd('detach'))).state, 'detached');
  assert.equal((await cli(cmd('detach'))).state, 'detached');
  assert.equal((await readBinding('cs_first')).registration_secret, undefined);
  assert.equal((await readBinding('cs_first')).credential, undefined);
  await cli(attach('cs_first'));
  assert.equal((await readBinding('cs_first')).membership_epoch, 2);
  assert.notEqual((await readBinding('cs_first')).registration_secret, pending.registration_secret);
  assert.deepEqual(f.workerStarts, []);
  assert.deepEqual(f.installed, []);
  assert.ok(wireCalls.some(call => call.path.includes('/reports')));
});
