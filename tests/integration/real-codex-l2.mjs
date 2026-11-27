import { execFile } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { mkdtemp, realpath, writeFile } from 'node:fs/promises';
import { DatabaseSync } from 'node:sqlite';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { probeCodex } from '../../local/codex-capabilities.mjs';
import { inspect, readPrivate } from '../../local/manage-files.mjs';
import { Transport } from '../../local/http.mjs';
import { restartServerForL2 } from '../../local/manage.mjs';

const exec = promisify(execFile);
const cli = fileURLToPath(new URL('../../local/cli.mjs', import.meta.url));
const print = value => console.log(JSON.stringify(value));
const signal = new AbortController();
const report = (state, reason) => print({ level: 'L2', state, reason });
const skip = reason => { report('skipped', reason); process.exitCode = 77; };

async function management(home, ...args) {
  try {
    const { stdout } = await exec(process.execPath, [cli, ...args, '--json'], {
      env: { ...process.env, CONNIE_HOME: home }, timeout: 45000, maxBuffer: 256 * 1024,
    });
    return { code: 0, output: JSON.parse(stdout) };
  } catch (error) {
    let output;
    try { output = JSON.parse(error.stdout); } catch { /* Raw child output stays private. */ }
    return { code: Number.isInteger(error.code) ? error.code : 1, output };
  }
}

async function until(read, reason, maxMs = 180000, interval = 1000) {
  const limit = Date.now() + maxMs;
  while (Date.now() < limit) {
    signal.signal.throwIfAborted();
    const value = await read();
    if (value) return value;
    await delay(interval, undefined, { signal: signal.signal });
  }
  throw Error(reason);
}

function readDB(home, dbName, read) {
  const db = new DatabaseSync(join(home, 'data', dbName + '.db'), { readOnly: true });
  try { return read(db); } finally { db.close(); }
}

function workerEvidence(home, taskId) {
  return readDB(home, 'daemon', db => {
    const row = db.prepare("SELECT record FROM CollabHost WHERE json_extract(record,'$.task_id')=?").get(taskId);
    return row && JSON.parse(row.record);
  });
}

export function restartEvidence(db, claimId, epoch) {
  return db.prepare(`SELECT
    (SELECT count(*) FROM collab_event WHERE stream=? AND kind='started') AS starts,
    (SELECT count(*) FROM collab_event WHERE stream=? AND kind='reconcile'
      AND json_extract(data,'$.evidence.state')='running'
      AND json_extract(data,'$.evidence.server_epoch')=?) AS reconciled,
    (SELECT count(*) FROM collab_token WHERE json_extract(data,'$.claim_id')=?
      AND json_extract(data,'$.role')='worker' AND json_extract(data,'$.server_epoch')=?
      AND EXISTS (SELECT 1 FROM json_each(data,'$.commands') WHERE value='spaces/:space/tasks/:task/reports')) AS credentials`)
    .get('claim:' + claimId, 'claim:' + claimId, epoch, claimId, epoch);
}

const readRestartEvidence = (home, claimId, epoch) =>
  readDB(home, 'server', db => restartEvidence(db, claimId, epoch));

function routerEvidence(home, spaceId) {
  return readDB(home, 'daemon', db => {
    const entry = db.prepare('SELECT record FROM CollabRouter WHERE id=?').get(spaceId);
    const router = entry && JSON.parse(entry.record);
    const host = router && db.prepare('SELECT record FROM CollabHost WHERE id=?').get('router-session:' + router.session_id);
    return host && { claim_id: router.claim_id, session_id: router.session_id, ...JSON.parse(host.record) };
  });
}

function sameWorker(before, after) {
  return ['session_id', 'claim_id', 'turn_id', 'native_thread_id', 'host_pid', 'host_instance_id'].every(field =>
    before?.[field] && before[field] === after?.[field]);
}

async function main() {
  if (process.env.CONNIE_L2_SMOKE !== '1') return skip('set_CONNIE_L2_SMOKE_1_to_authorize_real_model_use');
  const args = process.argv.slice(2);
  if (args.length && (args.length !== 2 || args[0] !== '--case' || args[1] !== 'server-only-restart')) {
    throw Error('unknown_l2_case');
  }
  const restart = args.length > 0;
  if (!process.env.CONNIE_HOME) return skip('dedicated_CONNIE_HOME_required');
  const home = resolve(process.env.CONNIE_HOME);
  if (!inspect(home) || await realpath(home) !== home) return skip('dedicated_CONNIE_HOME_must_exist');
  if (inspect(join(home, 'run', 'instance.json'))) return skip('dedicated_instance_must_be_stopped');
  const [router, worker] = await Promise.all(['router-home', 'worker-home'].map(name =>
    probeCodex({ env: process.env, home: join(home, name) })));
  print({ level: 'L2', host_mode: 'real', router, worker });
  if (router.login !== 'logged_in' || worker.login !== 'logged_in') return skip('isolated_router_and_worker_login_required');
  const port = process.env.CONNIE_L2_PORT ?? '18787';
  const up = await management(home, 'up', '--port', port, '--no-open', '--no-skill-sync');
  if (up.code !== 0) {
    if (up.output?.errors?.some(error => error.includes('Cannot bind a loopback listener'))) return skip('loopback_listener_unavailable');
    throw Error('managed_start_failed_' + up.code);
  }
  try {
    if (up.output?.host_mode !== 'real' || up.output.host?.state !== 'ready') {
      return skip(up.output?.host?.reason ?? 'real_host_unavailable');
    }
    print({ host_mode: up.output.host_mode, url: up.output.url, processes: up.output.checks.filter(check => check.pid) });
    const cwd = await mkdtemp(join(home, 'data', 'workspace', 'l2-'));
    await writeFile(join(cwd, 'fixture.txt'), 'Connie L2 synthetic file\n', { mode: 0o600 });
    const { server: origin } = readPrivate(join(home, 'user.json'));
    const manifest = readPrivate(join(home, 'run', 'instance.json'));
    const prefix = '/v1/collab/workbench';
    const workbench = async (path, body) => {
      const response = await fetch(origin + prefix + path, {
        method: body ? 'POST' : 'GET',
        headers: body ? { Origin: origin, 'Content-Type': 'application/json' } : {},
        body: body && JSON.stringify(body),
        signal: AbortSignal.any([signal.signal, AbortSignal.timeout(2500)]),
      });
      if (response.status !== (body ? 202 : 200)) throw Error('workbench_http_' + response.status);
      return response.json();
    };
    const get = path => workbench(path);
    const goalId = randomUUID();
    const restartGoal = restart ? ' Keep the Router session open. Ask the Worker to check the file list again in a separate tool call before reporting.' : '';
    const goal = 'Smoke ' + goalId + '. Request approval to spawn a reviewer Worker at ' + cwd +
      '. After approval and attachment, dispatch a task to that Worker. Ask it to count the files with workspace_list and report the count. Do not dispatch to the initiating Worker. Reply to my workbench message by ID.' + restartGoal;
    const opened = await management(home, 'session', 'open', '--tool', 'codex', '--cwd', cwd);
    if (opened.code !== 0 || opened.output?.visible !== true) throw Error('visible_bootstrap_failed');
    print({ action: 'enter_in_worker_terminal', command: 'start ' + goal });
    const space = await until(async () => (await get('/spaces')).items.find(row => row.goal === goal), 'router_space_timeout');
    const route = '/spaces/' + encodeURIComponent(space.space_id);
    const spawn = await until(async () => (await get('/approvals')).items.find(row => row.space_id === space.space_id),
      'real_router_spawn_request_timeout');
    print({ action: 'review_and_approve_in_workbench', spawn_id: spawn.spawn_id, binding_hash: spawn.binding_hash });
    const launched = await until(async () => {
      const view = await get(route + '/spawns/' + encodeURIComponent(spawn.spawn_id));
      const row = view.spawn ?? view;
      return row.worker_id && row;
    }, 'approved_worker_launch_timeout');
    print({ action: 'enter_delegate_in_approved_worker_terminal', worker_id: launched.worker_id });
    let restarted;
    if (restart) {
      const identity = readPrivate(join(home, 'config', 'identity.json'));
      const control = new Transport(origin, identity.control);
      const epoch = async () => (await control.json('GET',
        '/v1/collab/daemons/' + encodeURIComponent(identity.daemon_id) + '/work?limit=1')).server_epoch;
      const beforeEpoch = await epoch();
      const before = await until(async () => {
        const { items } = await get(route + '/tasks');
        const running = items.find(row => row.worker_id === launched.worker_id && row.host_mode === 'real' && row.state === 'running');
        const native = running && workerEvidence(home, running.task_id);
        return native?.state === 'running' && native;
      }, 'in_flight_native_worker_required', 180000, 100);
      const routerBefore = routerEvidence(home, space.space_id);
      if (!routerBefore?.host_pid || routerBefore.state !== 'running' ||
          readRestartEvidence(home, routerBefore.claim_id, beforeEpoch).starts !== 1) {
        throw Error('initial_router_start_evidence_missing');
      }
      const initial = readRestartEvidence(home, before.claim_id, beforeEpoch);
      if (initial.starts !== 1) throw Error('initial_worker_start_evidence_missing');
      const processes = await restartServerForL2({ ...process.env, CONNIE_HOME: home }, manifest, signal.signal);
      const afterEpoch = await epoch();
      if (!afterEpoch || afterEpoch === beforeEpoch || processes.daemon !== manifest.daemon.pid ||
          processes.server === manifest.server.pid) throw Error('server_only_restart_identity_mismatch');
      await until(() => {
        const evidence = readRestartEvidence(home, before.claim_id, afterEpoch);
        if (evidence.starts !== initial.starts || !sameWorker(before, workerEvidence(home, before.task_id))) {
          throw Error('worker_restarted');
        }
        const routerAfter = routerEvidence(home, space.space_id);
        const routerClaim = readRestartEvidence(home, routerBefore.claim_id, afterEpoch);
        if (routerClaim.starts !== 1 || ['claim_id', 'session_id', 'thread', 'host_pid', 'host_instance_id'].some(field =>
          routerAfter?.[field] !== routerBefore[field])) throw Error('router_restarted');
        return evidence.reconciled && evidence.credentials && routerClaim.reconciled;
      }, 'running_reconciliation_and_resigning_timeout', 30000, 100);
      restarted = { before, beforeEpoch, afterEpoch, processes, router: routerBefore };
    }
    const message = await workbench(route + '/messages',
      { request_id: randomUUID(), text: 'Please acknowledge this L2 message using the reply tool.' });
    const task = await until(async () => (await get(route + '/tasks')).items.find(row => row.worker_id === launched.worker_id &&
      (!restarted || row.task_id === restarted.before.task_id) && row.host_mode === 'real' && row.state === 'succeeded' && row.execution_stopped === true && row.result_received === true),
    'real_worker_terminal_result_timeout');
    const details = await get(route + '/tasks/' + encodeURIComponent(task.task_id));
    if (!details.result?.summary) throw Error('worker_result_summary_missing');
    const reply = await until(async () => {
      const { items } = await get(route + '/log');
      const receipt = items.some(row => row.data?.work_id === message.delivery_id && row.data.delivery_state === 'delivered');
      return receipt && items.find(row => row.kind === 'reply' && row.data?.item_id === message.message_id);
    }, 'real_router_delivery_and_reply_timeout');
    const native = await until(() => {
      const evidence = workerEvidence(home, task.task_id);
      return evidence?.report_state === 'accepted' && evidence;
    }, 'worker_report_ack_timeout', 15000, 100);
    if (!native?.verified || native.state !== 'succeeded' || !native.turn_id || !native.native_thread_id) throw Error('worker_native_terminal_evidence_missing');
    if (restarted && (!sameWorker(restarted.before, native) ||
        readRestartEvidence(home, native.claim_id, restarted.afterEpoch).starts !== 1)) throw Error('worker_restart_terminal_mismatch');
    print({ level: 'L2', state: 'passed', ...(restarted && { case: 'server-only-restart',
      old_server_epoch: restarted.beforeEpoch, server_epoch: restarted.afterEpoch,
      old_server_pid: manifest.server.pid, server_pid: restarted.processes.server, daemon_pid: restarted.processes.daemon,
      worker_start_count: 1, router_start_count: 1, router_host_pid: restarted.router.host_pid,
      router_host_instance_id: restarted.router.host_instance_id }), host_mode: 'real', space_id: space.space_id, task_id: task.task_id,
      spawn_id: spawn.spawn_id, message_id: message.message_id, reply_id: reply.data.reply_id, turn_id: native.turn_id, worker_host_pid: native.host_pid,
      worker_host_instance_id: native.host_instance_id, host_check: 'native_terminal_event' });
  } finally {
    const stop = await management(home, 'stop');
    // biome-ignore lint/correctness/noUnsafeFinally: Report failure to stop the managed process.
    if (stop.code !== 0) throw Error('managed_stop_failed_' + stop.code);
  }
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  for (const name of ['SIGINT', 'SIGTERM']) process.once(name, () => signal.abort());
  main().catch(error => {
    report('failed', /^[a-z0-9_]+$/.test(error.message) ? error.message : 'unexpected_error');
    process.exitCode = 1;
  });
}
