import { execFile } from 'node:child_process';
import { randomUUID } from 'node:crypto';
import { mkdtemp, realpath, writeFile } from 'node:fs/promises';
import { DatabaseSync } from 'node:sqlite';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { setTimeout as delay } from 'node:timers/promises';
import { promisify } from 'node:util';
import { probeCodex } from '../local/codex-capabilities.mjs';
import { inspect, readPrivate } from '../local/manage-files.mjs';
import { Transport } from '../local/http.mjs';

const exec = promisify(execFile);
const cli = fileURLToPath(new URL('../local/cli.mjs', import.meta.url));
const print = value => console.log(JSON.stringify(value));
const signal = new AbortController();
for (const name of ['SIGINT', 'SIGTERM']) process.once(name, () => signal.abort());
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

async function until(read, reason, maxMs = 180000) {
  const limit = Date.now() + maxMs;
  while (Date.now() < limit) {
    signal.signal.throwIfAborted();
    const value = await read();
    if (value) return value;
    await delay(1000, undefined, { signal: signal.signal });
  }
  throw Error(reason);
}

async function main() {
  if (process.env.CONNIE_L2_SMOKE !== '1') return skip('set_CONNIE_L2_SMOKE_1_to_authorize_real_model_use');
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
    const user = readPrivate(join(home, 'user.json'));
    const http = new Transport(user.server, user.token);
    const prefix = '/v1/collab/workbench';
    const get = path => http.json('GET', prefix + path);
    const goalId = randomUUID();
    const goal = 'Smoke ' + goalId + '. Request approval to spawn a reviewer Worker at ' + cwd +
      '. After approval and attachment, dispatch a task to that Worker. Ask it to count the files with workspace_list and report the count. Do not dispatch to the initiating Worker. Reply to my workbench message by ID.';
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
    const message = await http.json('POST', prefix + route + '/messages',
      { request_id: randomUUID(), text: 'Please acknowledge this L2 message using the reply tool.' }, { status: 202 });
    const task = await until(async () => (await get(route + '/tasks')).items.find(row => row.worker_id === launched.worker_id &&
      row.host_mode === 'real' && row.state === 'succeeded' && row.execution_stopped === true && row.result_received === true),
    'real_worker_terminal_result_timeout');
    const details = await get(route + '/tasks/' + encodeURIComponent(task.task_id));
    if (!details.result?.summary) throw Error('worker_result_summary_missing');
    const reply = await until(async () => {
      const { items } = await get(route + '/log');
      const receipt = items.some(row => row.data?.work_id === message.delivery_id && row.data.delivery_state === 'delivered');
      return receipt && items.find(row => row.kind === 'reply' && row.data?.item_id === message.message_id);
    }, 'real_router_delivery_and_reply_timeout');
    const db = new DatabaseSync(join(home, 'data', 'daemon.db'), { readOnly: true });
    let native;
    try {
      const row = db.prepare("SELECT record FROM CollabHost WHERE json_extract(record, '$.task_id')=?").get(task.task_id);
      native = row && JSON.parse(row.record);
    } finally { db.close(); }
    if (!native?.verified || native.state !== 'succeeded' || !native.turn_id || !native.native_thread_id) throw Error('worker_native_terminal_evidence_missing');
    print({ level: 'L2', state: 'passed', host_mode: 'real', space_id: space.space_id, task_id: task.task_id,
      spawn_id: spawn.spawn_id, message_id: message.message_id, reply_id: reply.data.reply_id, turn_id: native.turn_id, worker_host_pid: native.host_pid,
      worker_host_instance_id: native.host_instance_id, host_check: 'native_terminal_event' });
  } finally {
    const stop = await management(home, 'stop');
    if (stop.code !== 0) throw Error('managed_stop_failed_' + stop.code);
  }
}

main().catch(error => {
  report('failed', /^[a-z0-9_]+$/.test(error.message) ? error.message : 'unexpected_error');
  process.exitCode = 1;
});
