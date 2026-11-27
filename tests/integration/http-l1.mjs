import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { lstat, mkdtemp, mkdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { runCLI } from '../../local/cli.mjs';
import { bounded, daemonRPC, exited, interruptDaemon, stop, stopProcess } from './http-l1-daemon.mjs';
import { callUserControl, hash, route } from '../../local/daemon-control.mjs';

const execute = promisify(execFile);

async function loopbackPort() {
  const probe = createServer();
  await new Promise((resolve, reject) => {
    probe.once('error', reject);
    probe.listen(0, '127.0.0.1', resolve);
  });
  const port = probe.address().port;
  await new Promise((resolve, reject) => probe.close(error => error ? reject(error) : resolve()));
  return port;
}

async function harness() {
  console.error('[HTTP L1] loopback probe');
  await bounded(loopbackPort(), 'loopback probe timed out', 3000);
  let port, origin;
  const root = await realpath(await mkdtemp(join(tmpdir(), 'connie-http-l1-')));
  const runDir = join(root, 'cli');
  const daemonId = 'local-' + 'a'.repeat(24);
  const cwd = join(root, 'project');
  const routerHome = join(root, 'router-home');
  const routerCwd = join(root, 'router-cwd');
  const scope = { directories: [cwd], actions: ['edit'] };
  const [user, control, executor, fixture, proof] = Array.from({ length: 5 }, randomUUID);
  const interrupted = new AbortController();
  const onSignal = () => {
    interrupted.abort();
    interruptDaemon();
    server?.kill('SIGTERM');
  };
  const go = {
    signal: interrupted.signal,
    env: { ...process.env, GOPROXY: 'off', GOTOOLCHAIN: 'local', GOCACHE: join(root, 'gocache') },
    timeout: 75_000, killSignal: 'SIGKILL',
  };
  const serverDB = join(root, 'server.db');
  const binary = process.env.CONNIE_BIN ? resolve(process.env.CONNIE_BIN) : join(root, 'connie');
  const config = join(root, 'config.json');
  const host = join(root, 'host.mjs');
  const rootPath = '/v1/collab';
  let server;
  let stage = 'setup';
  const phase = name => { stage = name; console.error('[HTTP L1] ' + name); };
  process.once('SIGINT', onSignal);
  process.once('SIGTERM', onSignal);
  const workflow = async () => {
    phase('setup');
    await Promise.all([runDir, cwd, routerHome, routerCwd].map(path => mkdir(path, { mode: 0o700 })));
    await mkdir(join(runDir, 'run'), { mode: 0o700 });
    await writeFile(config, JSON.stringify({
      mock: true, fixture_bearer: fixture,
      executors: [{ executor_id: 'pc', bearer: executor, agent_ids: ['codex'] }],
      mock_sources: [], artifact_media_types: ['text/plain'],
      collab_credentials: [
        { bearer_hash: hash(user), role: 'user', subject: 'owner' },
        { bearer_hash: hash(control), role: 'daemon', subject: 'controller', daemon_id: daemonId, owner_id: 'owner', scope },
      ],
    }), { mode: 0o600 });
    await writeFile(join(runDir, 'host.json'), JSON.stringify({ cwd, routerHome, routerCwd, control, scope, proof, daemonId }), { mode: 0o600 });
    await writeFile(host, `export { start, stop } from ${JSON.stringify(new URL('./http-l1-daemon.mjs', import.meta.url).href)};\n`);

    async function http(path, token, method = 'GET', body) {
      const response = await fetch(origin + path, {
        method, signal: AbortSignal.any([interrupted.signal, AbortSignal.timeout(8000)]),
        headers: { ...(token && { Authorization: 'Bearer ' + token }), ...(body && { 'Content-Type': 'application/json', Origin: origin }) },
        body: body && JSON.stringify(body),
      });
      const text = await response.text();
      return { status: response.status, bytes: Buffer.byteLength(text), body: text ? JSON.parse(text) : null };
    }
    async function expectHTTP(status, path, token, method, body) {
      const reply = await http(path, token, method, body);
      assert.equal(reply.status, status, `${method ?? 'GET'} ${path} returned ${reply.status}`);
      return reply.body;
    }
    async function launchServer() {
      server = spawn(binary, ['server', 'run', '-listen', '127.0.0.1:' + port, '-db', serverDB,
        '-artifacts', join(root, 'artifacts'), '-config', config], { stdio: ['ignore', 'ignore', 'pipe'] });
      const proc = server;
      let spawnError;
      proc.once('error', error => { spawnError = error; });
      proc.stderr.pipe(process.stderr, { end: false });
      const deadline = Date.now() + 8000;
      while (Date.now() < deadline) {
        interrupted.signal.throwIfAborted();
        if (spawnError) throw spawnError;
        if (exited(proc)) throw new Error('Go Server exited before HTTP readiness');
        const ready = await fetch(origin + '/healthz', {
          signal: AbortSignal.any([interrupted.signal, AbortSignal.timeout(500)]),
        }).then(async response => response.ok && (await response.json()).ok === true, () => false);
        if (ready) return;
        await delay(100, undefined, { signal: interrupted.signal });
      }
      throw new Error('Go healthz readiness timeout');
    }
    if (!process.env.CONNIE_BIN) {
      phase('offline Go build');
      await execute('go', ['build', '-mod=readonly', '-o', binary, './server/cmd/connie'], go);
    }
    phase('Go Server');
    port = await loopbackPort();
    interrupted.signal.throwIfAborted();
    origin = 'http://127.0.0.1:' + port;
    await launchServer();
    const env = { CONNIE_HOME: runDir, CONNIE_SERVER: origin, CONNIE_USER_TOKEN: user, CONNIE_DAEMON_HOST: host };
    async function cli(args, additions = {}, options = {}, expectedExit = 0) {
      const outputs = [];
      const code = await bounded(runCLI([...args, '--json'], { ...env, ...additions }, undefined, undefined,
        { ...options, print: line => outputs.push(JSON.parse(line)) }), args.join(' ') + ' timed out', 12_000);
      assert.equal(code, expectedExit, args.join(' ') + ': ' + JSON.stringify(outputs.at(-1)));
      return outputs.at(-1);
    }
    const issue = fields => expectHTTP(200, rootPath + '/tokens', control, 'POST', { request_id: randomUUID(), ...fields });
    const tick = () => daemonRPC({ op: 'tick' });
    phase('Node Daemon and control socket');
    await cli(['login']);
    await cli(['daemon', 'start']);
    await tick();
    assert.equal((await cli(['daemon', 'status'])).state, 'running');
    phase('CLI create, attach and wake');
    const session_id = 'mock-terminal';
    const request_id = 'create-space';
    const create = await issue({ role: 'worker', session_id, cwd, scope, create_request: request_id });
    const workerHome = join(root, 'worker-state');
    const entryEnv = { CONNIE_SERVER: origin, CONNIE_ROLE_HOME: workerHome, CONNIE_WORKER_TOKEN: create.token };
    const createOutput = [];
    const rc = await bounded(runCLI(['collab', 'start', '--goal', 'L1 synthetic goal', '--json'], entryEnv, undefined, undefined, {
      print: raw => createOutput.push(JSON.parse(raw)),
      session: () => ({ session_id, request_id, scope, proof, control: async command => {
        const pointer = JSON.parse(await readFile(join(runDir, 'daemon.json'), 'utf8'));
        const connection = JSON.parse(await readFile(pointer.connectionFile, 'utf8'));
        const attached = await callUserControl(connection, user, command);
        Object.assign(entryEnv, JSON.parse(await readFile(join(runDir, 'worker-env.json'), 'utf8')));
        return attached;
      } }),
    }), 'collab start timed out', 12_000);
    assert.equal(rc, 0, JSON.stringify(createOutput.at(-1)));
    const { space_id, worker_id, state } = createOutput.at(-1);
    assert.equal(state, 'wake_accepted');
    const workerToken = entryEnv.CONNIE_WORKER_TOKEN;
    const spacePath = route('spaces', space_id);
    await tick();
    const work = await expectHTTP(200, route('daemons', daemonId, 'work'), control);
    const wake = work.claims.find(claim => claim.kind === 'wake');
    assert.equal(wake.state, 'started');
    const injectedRouter = async () => JSON.parse(await readFile(join(runDir, 'router-env.json'), 'utf8'));
    const routerEnv = await injectedRouter();
    const router = routerEnv.CONNIE_ROUTER_TOKEN;
    assert.equal(routerEnv.CONNIE_SPACE_ID, space_id);
    assert.equal(routerEnv.CONNIE_USER_TOKEN, undefined);
    assert.equal((await expectHTTP(200, spacePath, workerToken)).space.state, 'running');
    const fallback = await expectHTTP(409, rootPath + '/wake', workerToken);
    assert.equal(fallback.ws_wakeup, false);
    assert.equal(fallback.http_fallback, true);

    phase('role matrix and legacy authorization');
    const counts = () => {
      const db = new DatabaseSync(serverDB, { readOnly: true });
      try {
        return ['collab_space', 'collab_worker', 'collab_task', 'collab_spawn', 'collab_event', 'collab_request']
          .map(table => db.prepare('SELECT count(*) AS count FROM ' + table).get().count);
      } finally { db.close(); }
    };
    const before = counts();
    assert.deepEqual(before.slice(0, 4), [1, 1, 0, 0]);
    for (const [token, path, body] of [
      [user, spacePath + '/tasks', { worker_id, instruction: 'denied', scope }],
      [workerToken, spacePath + '/spawns', { role: 'reviewer', cwd, tool: 'codex', reason: 'denied' }],
      [router, rootPath + '/approvals/denied', { decision: 'approve', binding_hash: '0'.repeat(64) }],
    ]) assert.deepEqual(await expectHTTP(403, path, token, 'POST', { request_id: randomUUID(), ...body }),
      { code: 'unauthorized', message: 'request is outside the verified scope' });
    assert.deepEqual(counts(), before);
    const poll = '/v1/poll?executor_id=pc&agent_id=codex';
    assert.deepEqual(await expectHTTP(200, poll, executor), { messages: [] });
    await expectHTTP(401, poll, user);
    await expectHTTP(403, '/v1/poll?executor_id=wrong&agent_id=codex', executor);
    await expectHTTP(401, '/fixture/feishu', executor, 'POST', {});
    await expectHTTP(400, '/fixture/feishu', fixture, 'POST', {});

    phase('spawn and task');
    const spawnRequest = reason => cli(['worker', 'spawn', '--role', 'reviewer', '--cwd', cwd,
      '--tool', 'codex', '--reason', reason], routerEnv);
    const pending = await spawnRequest('leave pending for restart');
    const rejected = await spawnRequest('reject this');
    const approved = await spawnRequest('approve this');
    const actionLog = async () => (await readFile(join(runDir, 'actions.ndjson'), 'utf8')).trim().split('\n').map(line => JSON.parse(line).kind);
    await tick();
    assert.deepEqual(await actionLog(), ['router']);
    const approvals = (await cli(['approvals', 'list'])).items;
    const decide = (item, choice) => cli(['approvals', choice, item.spawn_id, '--binding-hash',
      approvals.find(row => row.spawn_id === item.spawn_id).binding_hash]);
    assert.equal((await decide(rejected, 'reject')).state, 'rejected');
    assert.equal((await decide(approved, 'approve')).state, 'approved');
    await tick();
    await tick();
    const getSpawn = (item, token = workerToken) => expectHTTP(200, spacePath + '/spawns/' + item.spawn_id, token);
    assert.equal((await getSpawn(approved)).launch_state, 'started');
    assert.ok((await getSpawn(approved)).worker_id);
    assert.equal((await getSpawn(rejected)).launch_state, 'not_started');
    assert.equal((await getSpawn(pending)).launch_state, 'not_started');
    const { task_id } = await cli(['dispatch', '--worker', worker_id, '--instruction', 'mock task'], routerEnv);
    await tick();
    assert.equal((await expectHTTP(200, spacePath, router)).tasks.find(task => task.task_id === task_id).state, 'running');
    assert.deepEqual(await actionLog(), ['router', 'spawn', 'task']);

    const taskEnv = async () => JSON.parse(await readFile(join(runDir, 'task-env.json'), 'utf8'));
    const taskPath = spacePath + '/tasks/' + task_id;
    const report = async (path, bearer, turn, req) => expectHTTP(200, path + '/reports', bearer, 'POST', {
      request_id: req, seq: 1, kind: 'result', summary: 'verified summary', evidence: { ...turn, state: 'succeeded' },
    });
    const taskProof = (await daemonRPC({ op: 'inspect', task_id })).turn;
    const steer = await expectHTTP(202, taskPath + '/steer', router, 'POST', { request_id: 'steer-unsupported', instruction: 'steer' });
    await tick();
    const readLog = space => expectHTTP(200, rootPath + '/workbench/spaces/' + space + '/log', user);
    const receipt = (log, id) => log.items.findLast(event => event.kind === 'delivery_receipt' && event.data.work_id === id)?.data;
    assert.equal(receipt(await readLog(space_id), steer.work_id).delivery_state, 'unsupported');
    await report(taskPath, (await taskEnv()).CONNIE_WORKER_TOKEN, taskProof, 'summary-before-stop');
    assert.equal((await expectHTTP(200, spacePath, workerToken)).tasks.find(task => task.task_id === task_id).state, 'running');
    await daemonRPC({ op: 'complete', task_id });
    assert.equal((await expectHTTP(200, spacePath, workerToken)).tasks.find(task => task.task_id === task_id).state, 'succeeded');
    phase('Router stop and claim rollover');
    await daemonRPC({ op: 'router_stopped', claim_id: wake.claim_id });
    const assertOldDenied = async () => {
      const before = counts();
      for (const [path, body] of [
        [spacePath + '/tasks', { worker_id, instruction: 'revoked', scope }],
        [spacePath + '/spawns', { role: 'reviewer', cwd, tool: 'codex', reason: 'revoked' }],
      ]) assert.deepEqual(await expectHTTP(403, path, router, 'POST', { request_id: randomUUID(), ...body }),
        { code: 'unauthorized', message: 'request is outside the verified scope' });
      for (const command of [
        ['dispatch', '--worker', worker_id, '--instruction', 'revoked'],
        ['worker', 'spawn', '--role', 'reviewer', '--cwd', cwd, '--tool', 'codex', '--reason', 'revoked'],
      ]) assert.equal((await cli(command, routerEnv, {}, 1)).status, 403);
      assert.deepEqual(counts(), before);
    };
    await assertOldDenied();
    await expectHTTP(202, spacePath + '/wake', workerToken, 'POST', { request_id: 'explicit-rewake' });
    await tick();
    await assertOldDenied();
    const newRouterEnv = await injectedRouter();
    assert.notEqual(newRouterEnv.CONNIE_ROUTER_TOKEN, router);
    const { task_id: inFlightId } = await cli(['dispatch', '--worker', worker_id, '--instruction', 'interrupted task'], newRouterEnv);
    await tick();
    const beforeRestart = await actionLog();
    assert.deepEqual(beforeRestart, ['router', 'spawn', 'task', 'router', 'task']);

    phase('Server-only restart, automatic polling and credential rotation');
    const workPath = route('daemons', daemonId, 'work');
    const oldEpoch = (await expectHTTP(200, workPath, control)).server_epoch;
    const oldTaskToken = (await taskEnv()).CONNIE_WORKER_TOKEN;
    const running = await daemonRPC({ op: 'inspect', task_id: inFlightId });
    await daemonRPC({ op: 'poll', holdProof: true });
    await stopProcess(server);
    await launchServer();
    const epoch = (await expectHTTP(200, workPath, control)).server_epoch;
    assert.notEqual(epoch, oldEpoch);
    const inFlightPath = spacePath + '/tasks/' + inFlightId;
    await expectHTTP(403, spacePath, workerToken);
    const unknown = await expectHTTP(200, spacePath, user);
    assert.equal(unknown.space.state, 'unknown');
    assert.equal(unknown.tasks.find(task => task.task_id === inFlightId).state, 'unknown');
    const oldWorker = await http(inFlightPath + '/reports', oldTaskToken, 'POST', {
      request_id: 'old-task-denied', seq: 1, kind: 'result', evidence: { ...running.turn, state: 'succeeded' },
    });
    assert.equal(oldWorker.status, 403);
    await expectHTTP(403, spacePath + '/workers', newRouterEnv.CONNIE_ROUTER_TOKEN);
    await daemonRPC({ op: 'release-proof' });
    const waitFor = async check => {
      const deadline = Date.now() + 15_000;
      while (Date.now() < deadline) {
        if (await check()) return;
        await delay(100);
      }
      assert.fail('background poll failed to converge');
    };
    await waitFor(async () => {
      const view = await expectHTTP(200, spacePath, user);
      return view.space.state === 'running' && view.tasks.find(task => task.task_id === inFlightId).state === 'running' &&
        (await injectedRouter()).CONNIE_ROUTER_TOKEN !== newRouterEnv.CONNIE_ROUTER_TOKEN &&
        (await taskEnv()).CONNIE_WORKER_TOKEN !== oldTaskToken;
    });
    const recovered = await daemonRPC({ op: 'inspect', task_id: inFlightId });
    assert.equal(recovered.pid, running.pid);
    assert.deepEqual(recovered.turn, running.turn);
    assert.deepEqual(await actionLog(), beforeRestart);
    assert.equal((await getSpawn(pending, user)).state, 'pending');
    assert.equal((await getSpawn(rejected, user)).state, 'rejected');
    const recoveredTaskToken = (await taskEnv()).CONNIE_WORKER_TOKEN;
    const revivedRouterToken = (await injectedRouter()).CONNIE_ROUTER_TOKEN;
    await expectHTTP(200, spacePath + '/workers', revivedRouterToken);

    phase('Permanent Outbox conflict and stopped-before-summary across two spaces');
    const secondSession = 'mock-second-terminal', secondRequest = 'second-space';
    const secondCreate = await issue({ role: 'worker', session_id: secondSession, cwd, scope, create_request: secondRequest });
    const second = await expectHTTP(201, rootPath + '/spaces', secondCreate.token, 'POST',
      { request_id: secondRequest, goal: 'second space', scope });
    const secondWorker = await daemonRPC({ op: 'attach', worker: { session_id: secondSession, space_id: second.space_id } });
    const secondToken = await issue({ role: 'worker', space_id: second.space_id, session_id: secondSession, cwd,
      attach_proof_hash: hash('local-test-proof') });
    const secondPath = route('spaces', second.space_id);
    await expectHTTP(202, secondPath + '/wake', secondToken.token, 'POST', { request_id: 'second-wake' });
    await waitFor(async () => (await injectedRouter()).CONNIE_SPACE_ID === second.space_id);
    const secondRouter = (await injectedRouter()).CONNIE_ROUTER_TOKEN;
    const secondTask = await expectHTTP(202, secondPath + '/tasks', secondRouter, 'POST',
      { request_id: 'second-task', worker_id: secondWorker.worker_id, scope, instruction: 'second task' });
    const secondId = secondTask.task_id;
    const secondTaskPath = secondPath + '/tasks/' + secondId;
    await waitFor(async () => (await expectHTTP(200, secondTaskPath, user)).task.state === 'running');
    const secondProof = (await daemonRPC({ op: 'inspect', task_id: secondId })).turn;
    const secondReportToken = (await taskEnv()).CONNIE_WORKER_TOKEN;
    await daemonRPC({ op: 'poison', claim_id: taskProof.claim_id });
    await daemonRPC({ op: 'complete', task_id: secondId });
    assert.equal((await daemonRPC({ op: 'inspect' })).quarantine, 'quarantined');
    assert.equal((await expectHTTP(200, secondTaskPath, user)).task.state, 'succeeded');
    await report(secondTaskPath, secondReportToken, secondProof, 'summary-after-stop');
    assert.equal((await expectHTTP(200, secondTaskPath, user)).result.summary, 'verified summary');
    await daemonRPC({ op: 'complete', task_id: inFlightId });
    await report(inFlightPath, recoveredTaskToken, recovered.turn, 'recovered-task-summary');

    phase('Workbench deliveries, reply correlation and work backlog above 1 MiB');
    const workbench = rootPath + '/workbench/spaces/' + second.space_id;
    const question = await expectHTTP(202, secondPath + '/questions', secondToken.token, 'POST',
      { request_id: 'second-question', text: 'question in the second space' });
    const reply = await expectHTTP(202, workbench + '/inbox/' + question.work_id + '/replies', user, 'POST',
      { request_id: 'workbench-reply', text: 'reply to the Worker' });
    const ids = new Set();
    for (let i = 0; i < 12; i++) {
      const msg = await expectHTTP(202, workbench + '/messages', user, 'POST',
        { request_id: 'paged-message-' + i, text: 'x'.repeat(i === 1 ? 400_000 : 100_000) });
      ids.add(msg.delivery_id);
    }
    let page = await http(workPath + '?after=0', control), pageCount = 0;
    const observed = new Set();
    do {
      assert.equal(page.status, 200);
      assert.ok(page.bytes <= 256 * 1024);
      assert.ok(++pageCount < 40);
      for (const item of page.body.items) if (ids.has(item.work_id)) {
        assert.ok(!observed.has(item.work_id));
        observed.add(item.work_id);
      }
      if (!page.body.next_page_cursor) break;
      page = await http(workPath + '?cursor=' + encodeURIComponent(page.body.next_page_cursor), control);
    // biome-ignore lint/correctness/noConstantCondition: Each page decides whether to stop before fetching the next.
    } while (true);
    assert.deepEqual(observed, ids);
    await waitFor(async () => {
      const { deliveries } = await daemonRPC({ op: 'inspect' });
      return deliveries.filter(item => ids.has(item.work_id)).length === ids.size &&
        deliveries.some(item => item.work_id === reply.delivery_id && item.session_id === secondSession);
    });
    await waitFor(async () => {
      const log = await readLog(second.space_id);
      return [...ids, reply.delivery_id].every(id => receipt(log, id)?.delivery_state === 'delivered');
    });
    const log = await readLog(second.space_id);
    for (const id of ids) assert.equal(receipt(log, id)?.delivery_state, 'delivered');
    assert.equal(receipt(log, reply.delivery_id)?.reply_id, reply.reply_id);
    const answer = await cli(['reply', '--message', [...ids][0], '--text', 'Router answer'], {
      CONNIE_ROUTER_TOKEN: secondRouter, CONNIE_SPACE_ID: second.space_id,
    });
    assert.equal(answer.item_id, [...ids][0]);
    assert.ok((await readLog(second.space_id)).items.some(event => event.kind === 'reply' && event.data.reply_id === answer.reply_id));

    phase('Cooperative CLI and authenticated Daemon registration');
    const pointerPath = join(runDir, 'daemon.json');
    const pointer = JSON.parse(await readFile(pointerPath, 'utf8'));
    await writeFile(pointerPath, JSON.stringify({ ...pointer, daemon_id: daemonId, cooperative_attach_v1: true }));
    const attached = await cli(['attach', '--space', second.space_id, '--cwd', cwd, '--name', '自主验收']);
    const sameSession = ['--session', attached.session_id];
    const bindingPath = join(runDir, 'sessions', daemonId, attached.session_id, 'binding.json');
    assert.equal((await lstat(bindingPath)).mode & 0o777, 0o600);
    const beforeCooperative = await actionLog();
    const dispatch = await expectHTTP(202, secondPath + '/tasks', secondRouter, 'POST', {
      request_id: randomUUID(), worker_id: attached.worker_id, scope, instruction: 'cooperative task',
    });
    assert.equal(dispatch.delivery_state, 'waiting_for_claim');
    const inbox = await cli(['inbox', ...sameSession]);
    assert.equal(inbox.items[0].data.task.task_id, dispatch.task_id);
    const selfClaim = await cli(['claim', dispatch.task_id, ...sameSession]);
    assert.equal(selfClaim.turn_id, undefined);
    const ask = await cli(['ask-router', '请确认执行顺序', ...sameSession]);
    await cli(['reply', '--message', ask.question_id, '--text', '确认'], {
      CONNIE_ROUTER_TOKEN: secondRouter, CONNIE_SPACE_ID: second.space_id,
    });
    assert.ok((await cli(['inbox', ...sameSession])).items.some(item => item.data.item_id === ask.question_id));
    await cli(['report', 'progress', '--task', dispatch.task_id, '--summary', 'working', ...sameSession]);
    assert.equal((await cli(['detach', ...sameSession])).state, 'detaching');
    await cli(['report', 'result', '--task', dispatch.task_id, '--outcome', 'succeeded', '--summary', 'checked', ...sameSession]);
    assert.equal((await cli(['detach', ...sameSession])).state, 'detached');
    const projected = (await expectHTTP(200, workbench + '/tasks/' + dispatch.task_id, user)).task;
    assert.equal(projected.completion_basis, 'self_report');
    assert.notEqual(projected.execution_stopped, true);
    assert.equal(JSON.parse(await readFile(bindingPath, 'utf8')).credential, undefined);
    assert.deepEqual(await actionLog(), beforeCooperative);

    phase('Server and Daemon restart with no surviving host evidence');
    const orphan = await expectHTTP(202, secondPath + '/tasks', secondRouter, 'POST',
      { request_id: 'leave-orphan', worker_id: secondWorker.worker_id, scope, instruction: 'stop both processes' });
    const orphanPath = secondPath + '/tasks/' + orphan.task_id;
    await waitFor(async () => (await expectHTTP(200, orphanPath, user)).task.state === 'running');
    const actions = await actionLog();
    await cli(['daemon', 'stop']);
    await stopProcess(server);
    await launchServer();
    await cli(['daemon', 'start']);
    await tick();
    assert.equal((await expectHTTP(200, orphanPath, user)).task.state, 'unknown');
    assert.deepEqual(await actionLog(), actions);
    await cli(['daemon', 'stop']);
  };
  try {
    await bounded(workflow(), 'overall harness deadline (150 seconds)', 150_000);
  } catch (error) {
    interrupted.abort();
    throw new Error(stage + ': ' + (error.stderr || error.message));
  } finally {
    try {
      const cleanup = await Promise.allSettled([stop(), stopProcess(server)]);
      if (cleanup.some(result => result.status === 'rejected' && !interrupted.signal.aborted)) {
        // biome-ignore lint/correctness/noUnsafeFinally: Report a cleanup failure even when the workflow threw.
        throw new Error('HTTP L1 child cleanup failed');
      }
    } finally {
      process.removeListener('SIGINT', onSignal);
      process.removeListener('SIGTERM', onSignal);
      await rm(root, { recursive: true, force: true });
    }
  }
  console.log('HTTP L1 passed: real Go and Node processes, mock hosts, completion races, Outbox isolation, Server-only recovery, delivery and pagination.');
}

if (import.meta.main) {
  if (process.env.CONNIE_TEST_LOOPBACK !== '1') {
    console.error('BLOCKED: HTTP L1 requires explicit loopback permission (CONNIE_TEST_LOOPBACK=1).');
    process.exitCode = 1;
  } else {
    harness().catch(error => {
      console.error('HTTP L1 failed: ' + error.message);
      process.exitCode = 1;
    });
  }
}
