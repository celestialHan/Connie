import assert from 'node:assert/strict';
import { mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { runCLI } from './cli.mjs';
import { HttpError } from './http.mjs';

const user = 'user-secret-012345';
const worker = 'worker-secret-012345';
const router = 'router-secret-012345';
const create = 'create-secret-012345';
const binding = 'a'.repeat(64);
const approval = { spawn_id: 'spawn', space_id: 'space', role: 'reviewer', cwd: '/work',
  tool: 'codex', reason: 'second review', expires_at: 1780000000000, binding_hash: binding };

async function fixture(t) {
  const home = await mkdtemp(join(tmpdir(), 'connie-cli-l1-'));
  t.after(() => rm(home, { recursive: true, force: true }));
  const file = join(home, 'connection.json');
  await writeFile(file, JSON.stringify({ socketPath: join(home, 'control.sock') }), { mode: 0o600 });
  const artifact = join(home, 'artifact');
  await writeFile(artifact, 'draft');
  const scope = { directories: ['/work'], actions: ['edit'] };
  const session = { scope, tool: 'codex', session_id: 'session', cwd: '/work', capabilities: { exclusive_turn: true },
    attach_proof: 'private-proof', proof: 'process-proof', request_id: 'initial', worker_id: 'worker',
    space_id: 'space', task_id: 'task', seq: 1, evidence: { state: 'succeeded' }, spawn_ids: ['spawn'] };
  const calls = [];
  let rejectAttach = false;
  const transport = (_server, token) => ({
    async json(method, path, body) {
      calls.push({ method, path, token, body });
      const needed = path.includes('/approvals') ? user
        : /\/attachments|\/wake|\/reports|\/questions|\/detach|\/spawns\/spawn/.test(path) ||
          path === '/v1/collab/spaces' || path === '/v1/collab/spaces/space' ||
          path.endsWith('/tasks/task/artifacts') ? worker : router;
      if (token !== (path === '/v1/collab/spaces' ? create : needed)) throw new HttpError(403, 'unauthorized');
      if (path.endsWith('/approvals')) return { items: [approval] };
      if (path.endsWith('/approvals/spawn')) return { state: body.decision === 'approve' ? 'approved' : 'rejected' };
      if (path.endsWith('/attachments')) {
        if (rejectAttach) throw new HttpError(409, 'not_ready');
        return { worker_id: 'worker', space_id: 'space' };
      }
      if (path === '/v1/collab/spaces') return { space_id: 'space' };
      if (path.endsWith('/spawns/spawn')) return { worker_id: 'new-worker', launch_state: 'started' };
      if (path.endsWith('/spawns')) return { spawn_id: 'spawn', state: 'pending' };
      if (path === '/v1/collab/spaces/space') return { tasks: [{ task_id: 'task', result: { summary: 'done' } }] };
      return { state: 'accepted', authorization: user, note: token };
    },
    async request(method, path) {
      assert.equal(token, worker);
      calls.push({ method, path });
    },
  });
  async function invoke(args, role, settings = {}) {
    const { credentials = true, prepared = false, ...options } = settings;
    const env = { CONNIE_HOME: home, CONNIE_ROLE_HOME: join(home, 'role'), CONNIE_SERVER: 'https://test.invalid', CONNIE_CONNECTION_FILE: file,
      CONNIE_SPACE_ID: 'space', ...(credentials && role ? { ['CONNIE_' + role.toUpperCase() + '_TOKEN']: { user, worker: args[0] === 'collab' && args[1] === 'start' ? create : worker, router }[role] } : {}) };
    const output = [];
    const control = async (connection, token, command) => {
      assert.equal(connection.socketPath, join(home, 'control.sock'));
      assert.equal(token, user);
      calls.push({ control: command.op, command });
      if (command.op === 'prepare_worker') {
        assert.equal(command.proof, 'process-proof');
        env.CONNIE_WORKER_TOKEN = worker;
        return { state: 'prepared', worker_id: command.worker_id, request_id: command.request_id,
          space_id: command.worker_id ? 'space' : undefined };
      }
      return { state: command.op === 'intervene' ? 'accepted' : 'running', worker_id: command.worker_id };
    };
    const code = await runCLI([...args, '--json'], env, undefined, undefined, {
      transport, control, session: () => ({
        ...session, proof: prepared || role === 'worker' ? session.proof : undefined,
        control: async command => {
          if (command.op !== 'attach_worker') {
            return control({ socketPath: join(home, 'control.sock') }, user, command);
          }
          assert.equal(command.proof, 'process-proof');
          if (env.CONNIE_WORKER_TOKEN === create) env.CONNIE_WORKER_TOKEN = worker;
          const attached = await transport('', env.CONNIE_WORKER_TOKEN).json('POST',
            '/v1/collab/spaces/' + command.space_id + '/attachments', command);
          return { ...attached, state: 'attached' };
        },
      }), stopWatch: () => true,
      daemonHost: { start: async () => ({ connectionFile: file }), stop: async () => {} },
      print: raw => output.push(raw), ...options,
    });
    for (const raw of output) for (const secret of [user, worker, router, create, 'private-proof', 'process-proof']) {
      assert.ok(!raw.includes(secret), 'credential leaked');
    }
    return { code, values: output.map(JSON.parse), get last() { return this.values.at(-1); } };
  }
  return { home, artifact, calls, invoke, failAttach: value => { rejectAttach = value; } };
}

test('L1 CLI creates, attaches and wakes in order; attach failure preserves the original request', async t => {
  const f = await fixture(t);
  const start = ['collab', 'start', '--goal', 'ship'];
  const success = await f.invoke(start, 'worker', { transitionBinary: '/unused/connie' });
  assert.equal(success.code, 0);
  assert.deepEqual([success.last.space_id, success.last.worker_id, success.last.state], ['space', 'worker', 'wake_accepted']);
  const paths = () => f.calls.map(call => call.path?.split('/').at(-1));
  assert.deepEqual(paths(), ['spaces', 'attachments', 'wake']);
  f.calls.length = 0;
  f.failAttach(true);
  const failure = await f.invoke(start, 'worker');
  assert.equal(failure.code, 1);
  assert.equal(failure.last.stage, 'attach');
  assert.equal(failure.last.space_id, 'space');
  assert.equal(failure.last.request_id, 'initial');
  assert.deepEqual(paths(), ['spaces', 'attachments']);
  f.calls.length = 0;
  assert.equal((await f.invoke(start, 'worker')).code, 1);
  assert.deepEqual(paths(), []);
  f.failAttach(false);
  assert.equal((await f.invoke(['attach', '--space', 'space'], 'worker')).last.request_id, 'initial');
  assert.deepEqual(paths(), ['attachments', 'wake']);
});

test('L1 role commands and Skill enforce role boundaries; approvals show binding before explicit decision', async t => {
  const f = await fixture(t);
  const cases = {
    worker: [['collab','start','--goal','ship'], ['attach','--space','space'], ['detach'], ['report','progress'],
      ['report','result'], ['report','blocked'], ['artifact','add',f.artifact], ['ask-router','help'], ['context','--watch']],
    router: [['workers','list'], ['collab','log'], ['artifacts','list'], ['dispatch','--worker','worker','--instruction','go'],
      ['steer','--task','task','--instruction','go'], ['cancel','--task','task','--reason','stop'],
      ['decision','request','--question','ready?'], ['collab','finish','--summary','done'],
      ['worker','spawn','--role','reviewer','--cwd','/work','--tool','codex','--reason','review']],
    user: [['status'], ['daemon','start'], ['daemon','status'], ['daemon','stop'], ['skill','install'],
      ['approvals','list'], ['approvals','approve','spawn','--binding-hash',binding],
      ['approvals','reject','spawn','--binding-hash',binding],
      ['status','--worker','worker','--watch'], ['status','--worker','worker','--intervene']],
  };
  for (const [role, commands] of Object.entries(cases)) for (const args of commands) {
    const result = await f.invoke(args, role);
    assert.equal(result.code, 0, args.join(' ') + JSON.stringify(result.last));
    const writes = f.calls.filter(call => call.method === 'POST' || call.method === 'PUT' || call.control === 'intervene').length;
    const denied = await f.invoke(args, role === 'user' ? 'router' : 'user');
    assert.equal(denied.code, 1, args.join(' '));
    assert.equal(denied.last.status, 403, args.join(' '));
    assert.equal(f.calls.filter(call => call.method === 'POST' || call.method === 'PUT' || call.control === 'intervene').length, writes);
  }
  assert.match(await readFile(new URL('../skills/collab/SKILL.md', import.meta.url), 'utf8'), /grants no permissions/);
  assert.equal((await f.invoke(['cancel','--task','task','--reason','per Skill'], 'worker')).last.status, 403);
  const missing = await f.invoke(['approvals','approve','spawn'], 'user');
  assert.equal(missing.code, 1);
  const list = await f.invoke(['approvals','list'], 'user');
  assert.deepEqual(list.last.items, [approval]);
  const approved = await f.invoke(['approvals','approve','spawn','--binding-hash',binding], 'user');
  assert.deepEqual({ ...approval, state: 'reviewed' }, approved.values[0]);
  assert.equal(approved.last.state, 'approved');
  f.calls.length = 0;
  assert.equal((await f.invoke(['status','--worker','worker','--intervene'], 'user')).last.state, 'accepted');
  assert.deepEqual(f.calls.map(call => call.control), ['intervene']);
});

test('L1 login persists user-only device state and prepare_worker keeps the token out of replies', async t => {
  const f = await fixture(t);
  const login = await f.invoke(['login'], 'user');
  assert.equal(login.last.state, 'authenticated');
  assert.equal((await stat(join(f.home, 'user.json'))).mode & 0o777, 0o600);
  assert.equal((await f.invoke(['login'], 'worker')).last.status, 403);
  const context = await f.invoke(['context','--watch'], undefined, { prepared: true });
  assert.equal(context.code, 0);
  assert.deepEqual(context.last.workers, [{ worker_id: 'new-worker', state: 'started', visible_entry: 'status --worker new-worker' }]);
  assert.equal(f.calls.find(call => call.control === 'prepare_worker').command.worker_id, 'worker');
});

test('L1 classic daemon dispatch remains available with an injected host and no pino', async () => {
  const seen = [];
  await runCLI(['daemon','--server','https://test.invalid','--db','tmp.db','--artifacts','artifacts',
    '--executor-id','executor','--agent-id','agent','--token','old-fake','--adapter','fake','--once'], {},
  config => ({ cycle: async () => { seen.push(config.executorId); }, close: async () => { seen.push('closed'); } }),
  () => {});
  assert.deepEqual(seen, ['executor', 'closed']);
  assert.deepEqual(JSON.parse(await readFile(new URL('../package.json', import.meta.url))).bin, { connie: 'local/cli.mjs' });
});

test('L1 Router and Worker never load the user device session', async t => {
  const f = await fixture(t);
  await writeFile(join(f.home, 'user.json'), '{ malformed private-user-secret', { mode: 0o600 });
  assert.equal((await f.invoke(['workers', 'list'], 'router')).code, 0);
  assert.equal((await f.invoke(['context'], 'worker')).code, 0);
  assert.equal((await f.invoke(['context'], undefined)).last.status, 403);
});

test('transition short commands ignore the environment provider and label collaboration errors', async t => {
  const home = await mkdtemp(join(tmpdir(), 'connie-transition-cli-'));
  t.after(() => rm(home, { recursive: true, force: true }));
  const marker = join(home, 'loaded');
  const provider = join(home, 'provider.mjs');
  await writeFile(provider, `import { writeFileSync } from 'node:fs';
writeFileSync(${JSON.stringify(marker)}, 'loaded');
export function session() { throw new Error('unexpected provider'); }`);
  const env = { CONNIE_HOME: home, CONNIE_ROLE_HOME: home, CONNIE_SERVER: 'https://test.invalid',
    CONNIE_SESSION_PROVIDER: provider };
  for (const [args, stage, status] of [
    [['attach', '--mode', 'controlled', '--space', 'space'], 'attach', 403],
    [['attach', '--invalid'], 'arguments', 400],
  ]) {
    const output = [];
    const code = await runCLI([...args, '--json'], env, undefined, undefined, {
      transitionBinary: '/unused/connie', id: () => 'request', print: line => output.push(JSON.parse(line)),
    });
    assert.equal(code, 1);
    const metadata = status === 403 ? { space_id: 'space', request_id: 'request', next: 'attach' } : {};
    assert.deepEqual(output, [{ ...metadata, error: status === 403 ? 'unauthorized' : 'invalid_request',
      status, stage, runtime: 'node-transition' }]);
  }
  await assert.rejects(stat(marker), { code: 'ENOENT' });
});
