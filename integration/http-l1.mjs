import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { mkdtemp, mkdir, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { runCLI } from '../local/cli.mjs';
import { bounded, daemonRPC, exited, interruptDaemon, stop, stopProcess } from './http-l1-daemon.mjs';
import { callUserControl, hash, route } from '../local/daemon-control.mjs';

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
  const binary = join(root, 'connie-server');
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
    await writeFile(config, JSON.stringify({
      mock: true, fixture_bearer: fixture,
      executors: [{ executor_id: 'pc', bearer: executor, agent_ids: ['codex'] }],
      mock_sources: [], artifact_media_types: ['text/plain'],
      collab_credentials: [
        { bearer_hash: hash(user), role: 'user', subject: 'owner' },
        { bearer_hash: hash(control), role: 'daemon', subject: 'controller', daemon_id: 'daemon', owner_id: 'owner', scope },
      ],
    }), { mode: 0o600 });
    await writeFile(join(runDir, 'host.json'), JSON.stringify({ cwd, routerHome, routerCwd, control, scope, proof }), { mode: 0o600 });
    await writeFile(host, `export { start, stop } from ${JSON.stringify(new URL('./http-l1-daemon.mjs', import.meta.url).href)};\n`);

    async function http(path, token, method = 'GET', body) {
      const response = await fetch(origin + path, {
        method, signal: AbortSignal.any([interrupted.signal, AbortSignal.timeout(8000)]),
        headers: { ...(token && { Authorization: 'Bearer ' + token }), ...(body && { 'Content-Type': 'application/json' }) },
        body: body && JSON.stringify(body),
      });
      const text = await response.text();
      return { status: response.status, body: text ? JSON.parse(text) : null };
    }
    async function expectHTTP(status, path, token, method, body) {
      const reply = await http(path, token, method, body);
      assert.equal(reply.status, status, `${method ?? 'GET'} ${path} returned ${reply.status}`);
      return reply.body;
    }
    async function launchServer() {
      server = spawn(binary, ['-listen', '127.0.0.1:' + port, '-db', serverDB,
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
    phase('offline Go build');
    await execute('go', ['build', '-mod=readonly', '-o', binary, './server/cmd/connie-server'], go);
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
    const work = await expectHTTP(200, route('daemons', 'daemon', 'work'), control);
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
    const getSpawn = item => expectHTTP(200, spacePath + '/spawns/' + item.spawn_id, workerToken);
    assert.equal((await getSpawn(approved)).launch_state, 'started');
    assert.ok((await getSpawn(approved)).worker_id);
    assert.equal((await getSpawn(rejected)).launch_state, 'not_started');
    assert.equal((await getSpawn(pending)).launch_state, 'not_started');
    const { task_id } = await cli(['dispatch', '--worker', worker_id, '--instruction', 'mock task'], routerEnv);
    await tick();
    assert.equal((await expectHTTP(200, spacePath, router)).tasks.find(task => task.task_id === task_id).state, 'running');
    assert.deepEqual(await actionLog(), ['router', 'spawn', 'task']);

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

    phase('Server and Daemon restart');
    await cli(['daemon', 'stop']);
    await stopProcess(server);
    await launchServer();
    await cli(['daemon', 'start']);
    await tick();
    assert.deepEqual(await actionLog(), beforeRestart);
    assert.equal((await getSpawn(pending)).state, 'pending');
    assert.equal((await getSpawn(pending)).launch_state, 'not_started');
    assert.equal((await getSpawn(rejected)).state, 'rejected');
    const view = await expectHTTP(200, spacePath, workerToken);
    assert.equal(view.space.state, 'unknown');
    assert.equal(view.tasks.find(task => task.task_id === inFlightId).state, 'unknown');
    await cli(['daemon', 'stop']);
  };
  try {
    await bounded(workflow(), 'overall harness deadline (90 seconds)', 90_000);
  } catch (error) {
    interrupted.abort();
    throw new Error(stage + ': ' + (error.stderr || error.message));
  } finally {
    try {
      const cleanup = await Promise.allSettled([stop(), stopProcess(server)]);
      if (cleanup.some(result => result.status === 'rejected' && !interrupted.signal.aborted)) {
        throw new Error('HTTP L1 child cleanup failed');
      }
    } finally {
      process.removeListener('SIGINT', onSignal);
      process.removeListener('SIGTERM', onSignal);
      await rm(root, { recursive: true, force: true });
    }
  }
  console.log('HTTP L1 passed: real Go and Node processes, mock hosts, role boundaries, legacy auth, spawn and restart.');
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
