import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { fork } from 'node:child_process';
import { once } from 'node:events';
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { CollabDaemon } from '../../local/collab-daemon.mjs';

const self = fileURLToPath(import.meta.url);
const caps = { bind_existing: true, input_busy: true, exclusive_turn: true, orphan_reconcile: true };
let child;

export async function bounded(action, label, ms = 10_000) {
  const abort = new AbortController();
  try {
    return await Promise.race([action, delay(ms, undefined, { signal: abort.signal }).then(() => { throw new Error(label); })]);
  } finally { abort.abort(); }
}

export function exited(proc) {
  return proc.exitCode !== null || proc.signalCode !== null;
}

export async function stopProcess(proc) {
  if (!proc?.pid || exited(proc)) return;
  const exit = once(proc, 'exit');
  proc.kill('SIGTERM');
  try { await bounded(exit, 'child shutdown timed out', 3000); }
  catch { proc.kill('SIGKILL'); await bounded(exit, 'child kill timed out', 3000); }
}

export function receiveDaemonReply(proc, command, timeout = 8000) {
  if (!proc?.connected || exited(proc)) return Promise.reject(new Error('Daemon IPC unavailable'));
  const request_id = randomUUID();
  return new Promise((resolve, reject) => {
    const settle = (error, reply) => {
      clearTimeout(timer);
      proc.off('message', onMessage);
      proc.off('exit', onExit);
      proc.off('disconnect', onExit);
      proc.off('error', onError);
      if (error) reject(error);
      else resolve(reply);
    };
    const onMessage = reply => { if (reply?.request_id === request_id) settle(null, reply); };
    const onExit = () => settle(new Error('Daemon exited or disconnected before reply'));
    const onError = error => settle(error);
    const timer = setTimeout(() => settle(new Error('Daemon IPC reply timeout')), timeout);
    proc.on('message', onMessage);
    proc.once('exit', onExit);
    proc.once('disconnect', onExit);
    proc.once('error', onError);
    try { proc.send({ ...command, request_id }, error => { if (error) settle(error); }); }
    catch (error) { settle(error); }
  });
}

export async function start({ runDir, userBearerHash, server }) {
  if (child) throw new Error('Daemon already started');
  child = fork(self, [], { execArgv: [], stdio: ['ignore', 'ignore', 'inherit', 'ipc'] });
  try {
    const ready = await receiveDaemonReply(child, { runDir, userBearerHash, server });
    if (!ready.connectionFile) throw new Error('Daemon failed to start: ' + ready.error);
    return ready;
  } catch (error) {
    const proc = child;
    child = undefined;
    await stopProcess(proc);
    throw error;
  }
}

export async function stop() {
  const proc = child;
  child = undefined;
  if (!proc?.pid || exited(proc)) return;
  try {
    await rpc(proc, { op: 'stop' });
    const exit = once(proc, 'exit');
    proc.disconnect();
    await bounded(exit, 'Daemon shutdown timeout');
  } finally { await stopProcess(proc); }
}

async function rpc(proc, command) {
  const result = await receiveDaemonReply(proc, command);
  if (result.error) throw new Error('Daemon mock failed: ' + result.error);
  return result;
}

export function daemonRPC(command) { return rpc(child, command); }
export function interruptDaemon() { child?.kill('SIGTERM'); }

async function daemonProcess() {
  process.umask(0o077);
  const [{ runDir, userBearerHash, server, request_id }] = await once(process, 'message');
  const config = JSON.parse(await readFile(join(runDir, 'host.json'), 'utf8'));
  const record = kind => writeFile(join(runDir, 'actions.ndjson'), JSON.stringify({ kind }) + '\n', { flag: 'a' });
  const inspect = async session_id => ({
    session_id, cwd: config.cwd, identity_verified: true, authorized: true, visible: true,
    intervenable: true, exclusive: true, input_busy: false, user_turn: false,
    lease: 'local-test-lease', attach_proof: 'local-test-proof',
  });
  const deliveries = [];
  const turns = new Map();
  let holdProof = false;
  const deliver = async (session_id, item) => {
    deliveries.push({ session_id, work_id: item.work_id, length: item.text?.length ?? 0 });
    return { session_id, work_id: item.work_id, receipt_id: 'mock:' + item.work_id, state: 'delivered' };
  };
  const saveTaskCredential = env => writeFile(join(runDir, 'task-env.json'), JSON.stringify(env), { mode: 0o600 });
  const proofUses = new Set();
  const bridge = {
    claimCLI: async (proof, binding) => {
      if (proof !== config.proof || !binding.space_id || proofUses.has(binding.request_id)) return;
      proofUses.add(binding.request_id);
      return { ...binding, verified: true, session_id: 'mock-terminal', cwd: config.cwd, scope: config.scope,
        inject: async ({ env }) => {
          await writeFile(join(runDir, 'worker-env.json'), JSON.stringify(env), { mode: 0o600 });
          return true;
        } };
    },
    capabilities: async () => caps, inspect, installCredential: async () => {},
    reserve: async () => true, release: async () => {}, interrupt: async () => {},
    input: async () => {}, deliver,
    reconcile: async (_session, task) => holdProof ? undefined : turns.get(task),
    refreshCredential: async (_session, _turn, credential) => saveTaskCredential({ CONNIE_WORKER_TOKEN: credential.token }),
    start: async (session_id, _lease, task) => {
      await record('task');
      const turn = { session_id, task_id: task.task_id, claim_id: task.claim_id, turn_id: 'mock-turn:' + task.task_id };
      turns.set(task.task_id, { ...turn, verified: true, state: 'running' });
      await saveTaskCredential(task.env);
      return turn;
    },
  };
  const routerClaims = new Map();
  const polling = new AbortController();
  const router = {
    home: config.routerHome, cwd: config.routerCwd,
    host: {
      capabilities: async () => ({ resume: true, orphan_reconcile: true }),
      inspect: async claim => holdProof ? undefined : routerClaims.get(claim), deliver,
      refreshCredential: async (_session, credential) => {
        const path = join(runDir, 'router-env.json');
        const env = JSON.parse(await readFile(path, 'utf8'));
        await writeFile(path, JSON.stringify({ ...env, CONNIE_ROUTER_TOKEN: credential.token }), { mode: 0o600 });
      },
      start: async spec => {
        assert.equal(spec.visible, false);
        await record('router');
        await writeFile(join(runDir, 'router-env.json'), JSON.stringify(spec.env), { mode: 0o600 });
        const evidence = { claim_id: spec.claim_id, session_id: 'mock-router', owned: true, verified: true, state: 'running' };
        routerClaims.set(spec.claim_id, evidence);
        return evidence;
      },
    },
  };
  const visibleHost = {
    capabilities: async () => ({ visible_spawn: true, orphan_reconcile: true }),
    available: async () => true, inspect: async () => undefined,
    start: async spec => {
      assert.equal(spec.visible && spec.intervenable, true);
      await record('spawn');
      return { launch_id: spec.launch_id, session_id: 'mock-spawn', visible: true, intervenable: true };
    },
  };
  const daemon = new CollabDaemon({ db: join(runDir, 'daemon.db'), server, daemonId: config.daemonId, controlToken: config.control,
    bridge, router, visibleHost });
  try {
    const ready = await daemon.startUserControl({ runDir: join(runDir, 'run'), userBearerHash });
    process.send({ request_id, connectionFile: ready.connectionFile });
  } catch (error) {
    console.error('HTTP L1 Daemon readiness failed:', error.code ?? error.status ?? error.name);
    process.send({ request_id, error: error.code ?? error.status ?? error.name });
    await daemon.close();
    process.disconnect();
    return;
  }
  process.on('message', async command => {
    try {
      let result;
      if (command.op === 'stop') {
        polling.abort();
        await daemon.close();
      }
      if (command.op === 'release-proof') holdProof = false;
      if (command.op === 'poll') {
        holdProof = command.holdProof === true;
        void daemon.run(polling.signal).catch(error => {
          if (!polling.signal.aborted) console.error('background poll failed', error.code ?? error.name);
        });
      }
      if (command.op === 'inspect') {
        const poison = daemon.store.get('CollabOutbox', 'integration-poison');
        result = { pid: process.pid, deliveries, turn: turns.get(command.task_id), quarantine: poison?.state };
      }
      if (command.op === 'attach') result = await daemon.attach({ ...command.worker, cwd: config.cwd, tool: 'codex' }, config.scope);
      if (command.op === 'poison') {
        const id = 'integration-poison';
        daemon.store.save('CollabOutbox', id, { id, claim_id: command.claim_id,
          payload: { seq: 1, kind: 'stopped', evidence: {} } });
      }
      if (command.op === 'tick') await daemon.cycle();
      if (command.op === 'complete') {
        const turn = turns.get(command.task_id);
        assert.equal(turn?.task_id, command.task_id);
        const stopped = { ...turn, state: 'succeeded' };
        await daemon.complete(command.task_id, stopped);
        turns.set(command.task_id, stopped);
      }
      if (command.op === 'router_stopped') {
        const evidence = routerClaims.get(command.claim_id);
        evidence.state = 'stopped';
        await daemon.routerStopped(command.claim_id, evidence);
      }
      process.send({ request_id: command.request_id, ok: true, ...result });
    } catch (error) {
      const reason = error.code ?? error.status ?? error.name;
      console.error('HTTP L1 Daemon operation failed:', command.op, reason);
      process.send({ request_id: command.request_id, error: reason });
    }
  });
}

if (import.meta.main) {
  if (process.env.CONNIE_TEST_LOOPBACK !== '1' || !process.send) {
    console.error('BLOCKED: HTTP L1 Daemon requires the authorized harness IPC.');
    process.exitCode = 1;
  } else {
    daemonProcess().catch(error => {
      console.error('HTTP L1 Daemon failed:', error.code ?? error.status ?? error.name);
      process.exitCode = 1;
      if (process.connected) process.disconnect();
    });
  }
}
