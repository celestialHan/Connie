import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import {
  bindingHash, canonicalBytes, confirmationProjection, contentHash, taskProjection,
} from '../../contracts/hash.mjs';

const json = (path) => JSON.parse(readFileSync(new URL(path, import.meta.url), 'utf8'));
const schema = json('../../contracts/v1.schema.json');
const collabModuleFiles = [
  'common.schema.json', 'space.schema.json', 'task.schema.json',
  'approval.schema.json', 'workbench.schema.json', 'index.schema.json',
];
const collabModules = new WeakMap();

function loadCollabModules() {
  const modules = new Map();
  for (const file of collabModuleFiles) {
    modules.set(file, json(`../../contracts/collab-v1/${file}`));
  }
  return modules;
}

function loadCollabContract() {
  const modules = loadCollabModules();
  const $defs = {};
  for (const [file, doc] of modules) {
    if (file === 'index.schema.json') continue;
    Object.assign($defs, doc.$defs);
  }
  const contract = { ...modules.get('index.schema.json'), $defs };
  collabModules.set(contract, modules);
  return contract;
}

function resolveRef(ref, root) {
  const hash = ref.indexOf('#');
  assert.ok(hash >= 0, `invalid $ref ${ref}`);
  const doc = ref.slice(0, hash);
  const pointer = ref.slice(hash + 1);
  assert.match(pointer, /^\/\$defs\/\w+$/);
  const name = pointer.slice('/$defs/'.length);
  if (!doc) {
    const def = root.$defs?.[name];
    assert.ok(def, `unresolved $ref ${ref}`);
    return def;
  }
  assert.match(doc, /^[a-z]+\.schema\.json$/);
  const def = collabModules.get(root)?.get(doc)?.$defs?.[name];
  assert.ok(def, `unresolved $ref ${ref}`);
  return def;
}

const fixtures = (name) => json(`../fixtures/contracts/${name}.json`);
const cases = fixtures('messages');
const valid = cases.filter(({ valid }) => valid).map(({ message }) => message);
const invalid = cases.filter(({ valid }) => !valid).map(({ message }) => message);
const types = ['dispatch', 'status', 'result', 'cancel_request', 'confirmation', 'artifact_manifest', 'sync'];
const terminal = ['succeeded', 'failed', 'cancelled'];

// Fixture-only checks for the exact keyword subset used by this draft.
const keywords = new Set([
  '$schema', 'title', '$defs', '$ref', 'type', 'properties', 'required',
  'additionalProperties', 'dependentRequired', 'minLength', 'maxLength',
  'minimum', 'maximum', 'pattern', 'items', 'const', 'enum', 'if', 'then',
  'else', 'not', 'allOf', 'anyOf', 'oneOf', '$id', 'description', 'x-http', 'minItems',
]);
function matches(value, rule, root = schema) {
  for (const key of Object.keys(rule)) assert.ok(keywords.has(key), key);
  const check = (subrule) => matches(value, subrule, root);
  if (rule.$ref) {
    if (!check(resolveRef(rule.$ref, root))) return false;
  }
  const object = value !== null && typeof value === 'object' && !Array.isArray(value);
  const kinds = { object, boolean: typeof value === 'boolean', array: Array.isArray(value), string: typeof value === 'string', integer: Number.isSafeInteger(value) };
  if (rule.type && !kinds[rule.type]) return false;
  if (Object.hasOwn(rule, 'const') && value !== rule.const) return false;
  if (rule.enum && !rule.enum.includes(value)) return false;
  if (rule.allOf && !rule.allOf.every(check)) return false;
  if (rule.anyOf && !rule.anyOf.some(check)) return false;
  if (rule.oneOf && rule.oneOf.filter(check).length !== 1) return false;
  if (rule.not && check(rule.not)) return false;
  if (rule.if) {
    const branch = check(rule.if) ? rule.then : rule.else;
    if (branch && !check(branch)) return false;
  }
  if (object) {
    if (rule.required?.some((key) => !Object.hasOwn(value, key))) return false;
    for (const [key, dependencies] of Object.entries(rule.dependentRequired ?? {})) {
      if (Object.hasOwn(value, key) && dependencies.some((dep) => !Object.hasOwn(value, dep))) return false;
    }
    for (const [key, child] of Object.entries(value)) {
      if (Object.hasOwn(rule.properties ?? {}, key)) {
        if (!matches(child, rule.properties[key], root)) return false;
      } else if (rule.additionalProperties === false) return false;
    }
  }
  if (typeof value === 'string') {
    const length = [...value].length;
    if (length < rule.minLength || length > rule.maxLength) return false;
    if (rule.pattern && !new RegExp(rule.pattern, 'u').test(value)) return false;
  }
  if (typeof value === 'number' && (value < rule.minimum || value > rule.maximum)) return false;
  return !Array.isArray(value) || (value.length >= (rule.minItems ?? 0) &&
    (!rule.items || value.every(item => matches(item, rule.items, root))));
}

for (const type of types) {
  test(`${type} 的合法和非法 fixture`, () => {
    const good = valid.filter((message) => message.type === type);
    const bad = invalid.filter((message) => message.type === type);
    assert.ok(good.length && bad.length);
    for (const message of good) assert.ok(matches(message, schema), message.message_id);
    for (const message of bad) assert.equal(matches(message, schema), false, message.message_id);
  });
}

const byType = (type, n = 0) => valid.filter((message) => message.type === type)[n].payload;
const dispatch = byType('dispatch');
const confirmation = byType('confirmation');

test('固定 SHA-256 向量覆盖两种目标模式及确认绑定', () => {
  const vectors = fixtures('hash-vectors');
  assert.equal(vectors.length, 4);
  for (const { type, payload, projection, canonical_hex, sha256 } of vectors) {
    const task = type === 'dispatch';
    assert.deepEqual((task ? taskProjection : confirmationProjection)(payload), projection);
    assert.equal(canonicalBytes(projection).toString('hex'), canonical_hex);
    assert.equal((task ? contentHash : bindingHash)(payload), sha256);
    assert.equal(task ? payload.content_hash : payload.binding_hash, sha256);
  }
  assert.throws(() => canonicalBytes('\ud800'), TypeError);
  assert.notEqual(contentHash({ ...dispatch, instruction: dispatch.instruction.normalize('NFC') }), dispatch.content_hash);
  assert.equal(contentHash(Object.fromEntries(Object.entries(dispatch).reverse())), dispatch.content_hash);
});

function receive(prior, candidate) {
  if (candidate.content_hash !== contentHash(candidate)) return 'invalid_hash';
  if (!prior) return 'register';
  assert.equal(prior.task_id, candidate.task_id);
  return prior.content_hash === candidate.content_hash ? 'report_current' : 'hash_conflict';
}

test('同任务重放只报现状，同任务不同 hash 拒绝', () => {
  const changed = { ...dispatch, instruction: '新内容', idempotency_key: 'new-key' };
  assert.equal(receive(undefined, dispatch), 'register');
  assert.equal(receive(dispatch, { ...dispatch, idempotency_key: 'new-key' }), 'report_current');
  assert.equal(receive(dispatch, changed), 'invalid_hash');
  assert.equal(receive(dispatch, { ...changed, content_hash: contentHash(changed) }), 'hash_conflict');
});

function confirmationAllows(task, decision, originalExpiry, now, verified, consumed) {
  return verified && !consumed && decision.decision === 'approve'
    && decision.expires_at === originalExpiry && now < originalExpiry
    && decision.task_id === task.task_id
    && decision.content_hash === task.content_hash && task.content_hash === contentHash(task)
    && decision.binding_hash === bindingHash(decision)
    && decision.binding_hash === bindingHash({ ...task, expires_at: originalExpiry });
}

test('确认绑定目标、输入、任务与原期限，并依赖可信身份及一次消费', () => {
  const expires = confirmation.expires_at;
  const allows = (task, decision, now = expires - 1, verified = true, consumed = false) =>
    confirmationAllows(task, decision, expires, now, verified, consumed);
  assert.equal(allows(dispatch, confirmation), true);
  assert.equal(allows(dispatch, confirmation, expires), false);
  assert.equal(allows(dispatch, confirmation, expires - 1, false), false);
  assert.equal(allows(dispatch, confirmation, expires - 1, true, true), false);
  assert.equal(allows(dispatch, { ...confirmation, decision: 'deny' }), false);
  const renewed = { ...confirmation, expires_at: expires + 1 };
  assert.equal(allows(dispatch, { ...renewed, binding_hash: bindingHash(renewed) }), false);
  for (const change of [
    { task_id: 'new-task' },
    { instruction: '新指令' },
    { target: { ...dispatch.target, executor_id: 'other-pc' } },
    { target: { ...dispatch.target, agent_id: 'other-agent' } },
    { target: { ...dispatch.target, threadId: 'other-thread' } },
    { target: byType('dispatch', 1).target },
    { input_artifacts: [{ ...dispatch.input_artifacts[0], hash: 'c'.repeat(64) }] },
    { constraints: { ...dispatch.constraints, action_scope: ['read'] } },
  ]) {
    const task = { ...dispatch, ...change };
    assert.equal(allows({ ...task, content_hash: contentHash(task) }, confirmation), false);
  }
});

function automaticStart({ cause, state, claimed, authorized, cancelRequested }) {
  return cause === 'dispatch' && state === 'accepted' && !claimed && authorized && !cancelRequested;
}

test('unknown、回放、对账及已认领启动都禁止自动 start', () => {
  const ready = { cause: 'dispatch', state: 'accepted', claimed: false, authorized: true, cancelRequested: false };
  assert.equal(automaticStart(ready), true);
  for (const change of [
    { state: 'unknown' }, { cause: 'sync' }, { cause: 'replay' },
    { claimed: true }, { authorized: false }, { cancelRequested: true },
  ]) assert.equal(automaticStart({ ...ready, ...change }), false);
});

function applyReport(prior, report) {
  if (prior.threadId && report.threadId !== prior.threadId) return prior;
  if (prior.turnId && report.turnId !== prior.turnId) return prior;
  if (report.event_seq <= prior.event_seq || terminal.includes(prior.execution_state)) return prior;
  return { ...prior, ...report };
}

test('停止请求和 interrupt 回执不改变执行状态，终态按匹配的 turn 证据收敛', () => {
  const running = byType('status');
  const requested = { ...running, cancel_requested: true };
  assert.equal(requested.execution_state, 'running');
  const completed = byType('result');
  const interrupted = byType('result', 1);
  assert.equal(applyReport(requested, { ...interrupted, turnId: 'unrelated' }), requested);
  assert.equal(applyReport(requested, { ...completed, event_seq: 1 }), requested);
  const settled = applyReport(requested, completed);
  assert.equal(settled.execution_state, 'succeeded');
  assert.equal(applyReport(settled, { ...interrupted, event_seq: 4 }), settled);
  assert.equal(applyReport(requested, interrupted).execution_state, 'cancelled');
  assert.equal(byType('result', 3).evidence, 'start_revoked');
});


test('collab-v1 modules are valid JSON and every $ref resolves', () => {
  const modules = loadCollabModules();
  assert.deepEqual([...modules.keys()], collabModuleFiles);
  const seen = new Set();
  const walk = (value, refs) => {
    if (value == null || typeof value !== 'object') return;
    if (Array.isArray(value)) {
      for (const item of value) walk(item, refs);
      return;
    }
    for (const [key, child] of Object.entries(value)) {
      if (key === '$ref' && typeof child === 'string') refs.push(child);
      else walk(child, refs);
    }
  };
  for (const [file, doc] of modules) {
    assert.equal(doc.$schema, 'https://json-schema.org/draft/2020-12/schema');
    const refs = [];
    walk(doc, refs);
    assert.ok(refs.length);
    for (const ref of refs) {
      const hash = ref.indexOf('#');
      assert.ok(hash >= 0, ref);
      const target = ref.slice(0, hash);
      const pointer = ref.slice(hash + 1);
      assert.match(pointer, /^\/\$defs\/\w+$/);
      const name = pointer.slice('/$defs/'.length);
      if (!target) {
        assert.ok(file !== 'index.schema.json', ref);
        assert.ok(doc.$defs[name], `${file} ${ref}`);
      } else {
        assert.match(target, /^[a-z]+\.schema\.json$/);
        assert.ok(modules.get(target)?.$defs?.[name], `${file} ${ref}`);
      }
    }
    if (file === 'index.schema.json') {
      assert.equal(doc.$defs, undefined);
      continue;
    }
    for (const name of Object.keys(doc.$defs)) {
      assert.equal(seen.has(name), false, name);
      seen.add(name);
    }
  }
  assert.equal(seen.size, 90);
});

test('collab-v1 fixture, role routes and HTTP fallback', () => {
  const contract = loadCollabContract();
  const fixture = fixtures('collab-v1');
  assert.ok(matches(fixture, contract, contract));
  assert.equal(fixture.wake.ws_wakeup, false);
  assert.equal(fixture.wake.http_fallback, true);
  assert.equal(fixture.spawn.state, 'pending');
  assert.equal(fixture.spawn.launch_state, 'not_started');
  const paths = contract['x-http'].map(operation => operation.method + ' ' + operation.path);
  assert.equal(paths.length, 53);
  assert.equal(new Set(paths).size, paths.length);
  for (const operation of contract['x-http']) {
    assert.ok(operation.path.startsWith('/v1/collab/'));
    if (operation.method === 'POST') {
      const body = contract.$defs[operation.request.$ref.split('/').at(-1)];
      const variants = body.oneOf ?? [body];
      assert.ok(variants.every(variant => variant.required.includes('request_id')));
    }
  }
  assert.deepEqual(contract['x-http'].find(x => x.path === '/v1/collab/approvals').roles, ['user']);
  const invalid = structuredClone(fixture);
  invalid.spawn.state = 'running';
  assert.equal(matches(invalid, contract, contract), false);
});

test('collab-v1 declares all workbench routes with user-only roles', () => {
  const contract = loadCollabContract();
  const prefix = '/v1/collab/workbench';
  const routes = contract['x-http'].filter(route => route.path.startsWith(prefix + '/'));
  const space = '/spaces/{space_id}';
  const expected = [
    'GET /spaces', 'GET ' + space, 'GET ' + space + '/log', 'GET ' + space + '/workers',
    'GET ' + space + '/artifacts', 'GET ' + space + '/tasks', 'GET ' + space + '/tasks/{task_id}',
    'GET ' + space + '/spawns/{spawn_id}', 'POST ' + space + '/messages',
    'POST ' + space + '/inbox/{item_id}/replies', 'GET /approvals', 'POST /approvals/{spawn_id}',
  ];
  assert.deepEqual(routes.map(route => route.method + ' ' + route.path.slice(prefix.length)).sort(), expected.sort());
  for (const route of routes) {
    assert.deepEqual(route.roles, ['user']);
    const legacy = contract['x-http'].find(item => item.method === route.method &&
      item.path === '/v1/collab' + route.path.slice(prefix.length));
    assert.deepEqual(route.request, legacy.request);
    assert.deepEqual(route.response, legacy.responseByRole?.user ?? legacy.response);
    assert.equal(route.status, legacy.status);
  }
});

test('collab-v1 instance-bound spawn grant and expired ticket view', () => {
  const contract = loadCollabContract();
  const sample = fixtures('collab-v1');
  const { daemon_instance_id, ...missingInstance } = sample.consume;
  assert.ok(daemon_instance_id);
  assert.equal(matches(missingInstance, contract.$defs.consume, contract), false);
  for (const grant_outcome of ['granted', 'already_consumed', 'unknown']) {
    assert.ok(matches({ ...sample.launch, grant_outcome }, contract.$defs.launch_record, contract));
  }
  assert.equal(matches({ ...sample.launch, grant_outcome: 'claimed' }, contract.$defs.launch_record, contract), false);
  assert.equal(sample.approved_spawn.state, 'approved');
  assert.equal(sample.approved_spawn.ticket_state, 'expired');
});

test('cooperative member and self-report fixtures preserve the proof boundary', () => {
  const contract = loadCollabContract();
  const { cooperative_member: member, cooperative_report: report } = fixtures('collab-v1');
  const defs = contract.$defs;
  assert.ok(matches(member, defs.cooperative_member, contract));
  assert.ok(matches(report, defs.cooperative_report, contract));
  for (const field of ['attach_proof', 'verified', 'turn_id']) {
    assert.equal(matches({ ...report, evidence: { ...report.evidence, [field]: 'forged' } }, defs.cooperative_report, contract), false);
  }
  const bad = { ...member, capabilities: { ...member.capabilities, exclusive_turn: true } };
  assert.equal(matches(bad, defs.cooperative_member, contract), false);
  const token = { request_id: 'issue', role: 'worker', attach_mode: 'cooperative', space_id: member.space_id,
    session_id: member.session_id, membership_epoch: member.membership_epoch, registration_hash: 'a'.repeat(64) };
  assert.ok(matches(token, defs.issue_token, contract));
  assert.equal(matches({ ...token, task_id: 'task-a' }, defs.issue_token, contract), false);
  assert.equal(matches({ ...token, attach_proof_hash: 'a'.repeat(64) }, defs.issue_token, contract), false);
  assert.equal(matches({ request_id: 'attach', session_id: 'native', tool: 'codex', cwd: '/workspace/project',
    capabilities: { bind_existing: true, input_busy: true, exclusive_turn: true } }, defs.attach, contract), false);
});
