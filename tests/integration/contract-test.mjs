import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { test } from 'node:test';
import {
  bindingHash, canonicalBytes, confirmationProjection, contentHash, taskProjection,
} from './canonical-hash.mjs';

const json = (path) => JSON.parse(readFileSync(new URL(path, import.meta.url), 'utf8'));
const schema = json('../../contracts/v1.schema.json');
const collabDirectory = new URL('../../contracts/collab-v1/', import.meta.url);
const collabResources = new Map();

function assertAbsoluteURI(uri) {
  assert.match(uri, /^[a-z][a-z0-9+.-]*:[a-z0-9._~:/?\[\]@!$&'()*+,;=%-]*$/i,
    `expected an absolute URI, got ${uri}`);
  assert.doesNotMatch(uri, /%(?![a-f0-9]{2})/i, `invalid URI escape in ${uri}`);
  assert.ok(URL.canParse(uri), `invalid URI ${uri}`);
}

for (const file of readdirSync(collabDirectory).filter(name => name.endsWith('.schema.json'))) {
  const resource = json(new URL(file, collabDirectory));
  const id = resource.$id;
  assert.equal(typeof id, 'string', `missing $id in ${file}`);
  assertAbsoluteURI(id);
  assert.ok(!collabResources.has(id), `duplicate $id ${id}`);
  collabResources.set(id, resource);
}
const contract = collabResources.get('urn:connie:collab:v1');
assert.ok(contract, 'missing collab-v1 entry resource');

// The contracts use fragment-only JSON Pointers and absolute resource IDs.
function resolveRef(ref, source) {
  const context = `$ref in ${source.$id ?? 'the F1 envelope'}`;
  assert.ok(typeof ref === 'string' && ref.trim().length > 0, `${context} must be a non-empty string`);
  const hash = ref.indexOf('#');
  assert.ok(hash >= 0, `missing JSON Pointer in ${context}: ${ref}`);
  const id = ref.slice(0, hash);
  if (id) assertAbsoluteURI(id);
  const resource = id ? collabResources.get(id) : source;
  assert.ok(resource, `unregistered resource in ${context}: ${ref}`);

  const fragment = ref.slice(hash + 1);
  assert.match(fragment, /^[a-z0-9._~:/?@!$&'()*+,;=%-]+$/i, `invalid URI fragment: ${ref}`);
  const pointer = decodeURIComponent(fragment);
  assert.match(pointer, /^\//, `expected a JSON Pointer: ${ref}`);
  let rule = resource;
  for (const token of pointer.slice(1).split('/')) {
    assert.doesNotMatch(token, /~(?![01])/, `invalid JSON Pointer escape: ${ref}`);
    const key = token.replaceAll('~1', '/').replaceAll('~0', '~');
    assert.ok(rule && typeof rule === 'object' && Object.hasOwn(rule, key) &&
      (!Array.isArray(rule) || /^(0|[1-9][0-9]*)$/.test(key)), `unresolved ${context}: ${ref}`);
    rule = rule[key];
  }
  assert.ok(typeof rule === 'boolean' || (rule && typeof rule === 'object' && !Array.isArray(rule)),
    `expected a schema at ${ref}`);
  return [rule, resource];
}

function validateRefs(node, resource) {
  if (node === null || typeof node !== 'object') return;
  for (const [key, child] of Object.entries(node)) {
    if (key === '$ref') resolveRef(child, resource);
    else validateRefs(child, resource);
  }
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
  'else', 'not', 'allOf', 'anyOf', 'oneOf', '$id', 'description', 'x-http', 'minItems', 'maxItems',
  'propertyNames', 'minProperties', 'maxProperties',
]);
function matches(value, rule, resource = rule) {
  if (typeof rule === 'boolean') return rule;
  for (const key of Object.keys(rule)) assert.ok(keywords.has(key), key);
  const check = (subrule) => matches(value, subrule, resource);
  if (Object.hasOwn(rule, '$ref') && !matches(value, ...resolveRef(rule.$ref, resource))) return false;
  const object = value !== null && typeof value === 'object' && !Array.isArray(value);
  const kinds = { object, boolean: typeof value === 'boolean', array: Array.isArray(value), string: typeof value === 'string', integer: Number.isSafeInteger(value) };
  const types = Array.isArray(rule.type) ? rule.type : [rule.type];
  if (rule.type && !types.some(type => type === 'null' ? value === null : kinds[type])) return false;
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
    const size = Object.keys(value).length;
    if (size < rule.minProperties || size > rule.maxProperties) return false;
    if (rule.required?.some((key) => !Object.hasOwn(value, key))) return false;
    for (const [key, dependencies] of Object.entries(rule.dependentRequired ?? {})) {
      if (Object.hasOwn(value, key) && dependencies.some((dep) => !Object.hasOwn(value, dep))) return false;
    }
    for (const [key, child] of Object.entries(value)) {
      if (rule.propertyNames && !matches(key, rule.propertyNames, resource)) return false;
      if (Object.hasOwn(rule.properties ?? {}, key)) {
        if (!matches(child, rule.properties[key], resource)) return false;
      } else if (rule.additionalProperties === false) return false;
      else if (rule.additionalProperties && !matches(child, rule.additionalProperties, resource)) return false;
    }
  }
  if (typeof value === 'string') {
    const length = [...value].length;
    if (length < rule.minLength || length > rule.maxLength) return false;
    if (rule.pattern && !new RegExp(rule.pattern, 'u').test(value)) return false;
  }
  if (typeof value === 'number' && (value < rule.minimum || value > rule.maximum)) return false;
  return !Array.isArray(value) || (value.length >= (rule.minItems ?? 0) &&
    value.length <= (rule.maxItems ?? Infinity) &&
    (!rule.items || value.every(item => matches(item, rule.items, resource))));
}

test('IM origin extends new user messages and preserves plain Workbench input', () => {
  const route = contract['x-http'].find(item => item.path === '/v1/collab/spaces/{space_id}/messages');
  const request = { request_id: 'one', text: '看看这个告警' };
  const origin = {
    channel: 'feishu', chat_id: 'oc_channel', chat_type: 'group', message_id: 'om_input',
    sender_id: 'ou_sender', sender_display_name: '林乔', parent_id: 'om_alert',
    quote: { message_id: 'om_alert', status: 'available', text_excerpt: '告警内容' },
    mentions: [{ key: '@_user_2', id: 'ou_colleague' }],
  };
  assert.ok(matches(request, route.request, contract));
  assert.ok(matches({ ...request, origin }, route.request, contract));
  assert.ok(matches({ ...request, origin: { channel: 'test_chat', chat_type: 'direct', chat_id: 'room:1', message_id: 'message:1', sender_id: 'user:1' } }, route.request, contract));
  assert.equal(matches({ ...request, origin: { ...origin, sender_email: 'private@example.test' } }, route.request, contract), false);
  assert.equal(matches({ ...request, origin: { ...origin, mentions: Array(51).fill(origin.mentions[0]) } }, route.request, contract), false);
  const { parent_id, ...missingParent } = origin;
  assert.equal(matches({ ...request, origin: missingParent }, route.request, contract), false);
});

test('IM settings require a scoped binding and expose only public bot fields', () => {
  const route = contract['x-http'].find(item => item.method === 'POST' && item.path === '/v1/collab/workbench/spaces/{space_id}/im');
  const binding = { provider: 'test_chat', bot_id: 'bot:1', chat_id: 'room:1', allowed_senders: { 'user:1': '' } };
  assert.ok(matches({ ...binding, request_id: 'select-feishu' }, route.request, contract));
  assert.ok(matches({ provider: 'none', request_id: 'disable-feishu' }, route.request, contract));
  assert.equal(matches({ ...binding, request_id: 'bad', allowed_senders: { '': 'missing ID' } }, route.request, contract), false);
  assert.equal(matches({ ...binding, request_id: 'bad', allowed_senders: {} }, route.request, contract), false);
  assert.equal(matches({ ...binding, request_id: 'bad', app_secret: 'private' }, route.request, contract), false);
  const view = { binding, channels: [{ id: 'test_chat', display_name: '测试渠道', reactions: false }],
    bots: [{ provider: 'test_chat', id: 'bot:1', display_name: '值班机器人' }] };
  assert.ok(matches(view, route.response, contract));
  assert.ok(matches({ ...view, binding: null }, route.response, contract));
  view.bots[0].app_secret = 'private';
  assert.equal(matches(view, route.response, contract), false);
});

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
  const seen = new Set();
  assert.equal(contract.$defs, undefined);
  for (const resource of collabResources.values()) {
    assert.equal(resource.$schema, 'https://json-schema.org/draft/2020-12/schema');
    validateRefs(resource, resource);
    for (const name of Object.keys(resource.$defs ?? {})) {
      assert.ok(!seen.has(name), `duplicate definition ${name}`);
      seen.add(name);
    }
  }
  assert.equal(seen.size, 120);
});

test('collab-v1 rejects a relative file $ref under a URN $id', () => {
  const route = { response: { $ref: 'space.schema.json#/$defs/space' } };
  assert.throws(() => validateRefs({ 'x-http': [route] }, contract), /expected an absolute URI/);
});

test('collab-v1 rejects non-string and empty $ref values', () => {
  for (const ref of [42, {}, null, '', ' ']) {
    const route = { response: { $ref: ref } };
    assert.throws(() => validateRefs({ 'x-http': [route] }, contract), /must be a non-empty string/);
  }
});

test('collab-v1 fixture, role routes and HTTP fallback', () => {
  const fixture = fixtures('collab-v1');
  assert.ok(matches(fixture, contract));
  assert.equal(fixture.wake.ws_wakeup, false);
  assert.equal(fixture.wake.http_fallback, true);
  assert.equal(fixture.spawn.state, 'pending');
  assert.equal(fixture.spawn.launch_state, 'not_started');
  const paths = contract['x-http'].map(operation => operation.method + ' ' + operation.path);
  assert.equal(paths.length, 86);
  assert.equal(new Set(paths).size, paths.length);
  for (const operation of contract['x-http']) {
    assert.ok(operation.path.startsWith('/v1/collab/'));
    if (operation.method === 'POST') {
      const [body, resource] = resolveRef(operation.request.$ref, contract);
      const variants = body.oneOf ?? [body];
      assert.ok(variants.every(variant => {
        const request = variant.$ref ? resolveRef(variant.$ref, resource)[0] : variant;
        return request.required.includes('request_id');
      }));
    }
  }
  assert.deepEqual(contract['x-http'].find(x => x.path === '/v1/collab/approvals').roles, ['user']);
  const workerApproval = contract['x-http'].find(x => x.path.endsWith('/worker-command-approvals'));
  assert.deepEqual(workerApproval.roles, ['daemon']);
  const worker = '/v1/collab/spaces/{space_id}/workers/{worker_id}';
  assert.deepEqual(contract['x-http'].find(x => x.path === worker + '/messages').roles, ['router']);
  assert.deepEqual(contract['x-http'].find(x => x.path === worker + '/inbox/{item_id}').roles, ['worker']);
  for (const suffix of ['', '/{item_id}', '/{item_id}/ack']) {
    const routerInbox = '/v1/collab/spaces/{space_id}/inbox' + suffix;
    const routerRoute = contract['x-http'].find(x => x.path === routerInbox);
    const workerRoute = contract['x-http'].find(x => x.path === worker + '/inbox' + suffix);
    assert.deepEqual(routerRoute.roles, ['router']);
    assert.equal(routerRoute.method, workerRoute.method);
    assert.deepEqual(routerRoute.response, workerRoute.response);
  }
  const invalid = structuredClone(fixture);
  invalid.spawn.state = 'running';
  assert.equal(matches(invalid, contract), false);
});

test('collab-v1 declares project creation and daemon WebSocket upgrade', () => {
  const routes = contract['x-http'];
  const create = routes.find(route => route.method === 'POST' && route.path === '/v1/collab/spaces');
  assert.deepEqual(create.roles, ['worker', 'user']);
  assert.equal(create.status, 201);
  assert.equal(create.response.$ref, 'urn:connie:collab:v1:space#/$defs/space');
  assert.equal(create.responseByRole.user.$ref, 'urn:connie:collab:v1:workbench#/$defs/user_space');
  const [body, resource] = resolveRef(create.request.$ref, contract);
  assert.deepEqual(body.required, ['request_id', 'name']);
  assert.ok(matches({ request_id: 'create-project', name: 'Create a project' }, body, resource));
  assert.equal(matches({ request_id: 'create-project', goal: 'Create a project' }, body, resource), false);

  const connect = routes.find(route => route.path === '/v1/collab/daemons/{daemon_id}/connect');
  assert.equal(connect.method, 'GET');
  assert.deepEqual(connect.roles, ['daemon']);
  assert.equal(connect.status, 101);
});

test('project rename accepts a name and returns a public project on both routes', () => {
  const request = { request_id: 'rename-project', name: '项目 A' };
  const project = { space_id: 'space-a', project_id: 'space-a', name: '项目 A', state: 'ready' };
  for (const prefix of ['', '/workbench']) {
    const rename = contract['x-http'].find(item => item.path === '/v1/collab' + prefix + '/spaces/{space_id}/rename');
    assert.equal(rename.method, 'POST');
    assert.deepEqual(rename.roles, ['user']);
    assert.equal(rename.status, 200);
    const [body, resource] = resolveRef(rename.request.$ref, contract);
    assert.deepEqual(body.required, ['request_id', 'name']);
    assert.equal(body.properties.name.$ref, 'urn:connie:collab:v1:common#/$defs/text');
    assert.ok(matches(request, body, resource));
    assert.equal(matches({ request_id: request.request_id, goal: request.name }, body, resource), false);
    assert.ok(matches(project, rename.response, contract));
    assert.equal(matches({ ...project, goal: project.name }, rename.response, contract), false);
  }
});

test('collab-v1 declares all workbench routes with user-only roles', () => {
  const prefix = '/v1/collab/workbench';
  const routes = contract['x-http'].filter(route => route.path.startsWith(prefix + '/'));
  const space = '/spaces/{space_id}';
  const expected = [
    'GET /spaces', 'POST /spaces', 'GET ' + space, 'GET ' + space + '/log', 'GET ' + space + '/workers',
    'POST ' + space + '/rename', 'POST ' + space + '/router/rename', 'POST ' + space + '/workers/{worker_id}/rename', 'POST ' + space + '/workers/{worker_id}/delete',
    'GET ' + space + '/artifacts', 'GET ' + space + '/tasks', 'GET ' + space + '/tasks/{task_id}',
    'GET ' + space + '/spawns/{spawn_id}', 'POST ' + space + '/messages', 'GET ' + space + '/messages/{message_id}/images/{image_id}',
    'POST ' + space + '/delete',
    'POST ' + space + '/local-sessions', 'POST ' + space + '/local-sessions/attach',
    'POST ' + space + '/spawn-auto-approval/disable', 'POST ' + space + '/spawn-auto-approval/enable',
    'GET ' + space + '/router/command-approval', 'POST ' + space + '/router/command-approval',
    'POST ' + space + '/inbox/{item_id}/replies', 'POST ' + space + '/workers/{worker_id}/messages', 'GET /approvals', 'POST /approvals/{spawn_id}',
    'GET ' + space + '/im', 'POST ' + space + '/im',
  ];
  assert.deepEqual(routes.map(route => route.method + ' ' + route.path.slice(prefix.length)).sort(), expected.sort());
  for (const route of routes) {
    assert.deepEqual(route.roles, ['user']);
    const legacy = contract['x-http'].find(item => item.method === route.method &&
      item.path === '/v1/collab' + route.path.slice(prefix.length));
    if ([space + '/local-sessions', space + '/local-sessions/attach', space + '/router/command-approval'].includes(route.path.slice(prefix.length))) {
      assert.equal(legacy, undefined);
      assert.equal(route.status, 200);
      continue;
    }
    if (route.path === prefix + space + '/workers/{worker_id}/messages') {
      assert.deepEqual(legacy.roles, ['router']);
      assert.equal(route.status, 202);
      const request = { request_id: 'send-1', text: 'Please check the logs' };
      const accepted = { kind: 'message', work_id: 'work-1', space_id: 'space-1', worker_id: 'worker-1',
        sender_role: 'user', text: request.text, created_at: 123, delivery_state: 'queued' };
      const body = resolveRef(route.request.$ref, contract);
      const result = resolveRef(route.response.$ref, contract);
      assert.ok(matches(request, ...body));
      assert.equal(matches({ ...request, sender_role: 'router' }, ...body), false);
      assert.ok(matches(accepted, ...result)); // Cooperative members have no delivery ID.
      assert.ok(matches({ ...accepted, delivery_id: 'work-1' }, ...result));
      assert.equal(matches({ ...accepted, sender_role: 'router' }, ...result), false);
      continue;
    }
    assert.deepEqual(route.request, legacy.request);
    assert.deepEqual(route.multipart, legacy.multipart);
    assert.deepEqual(route.responseContentTypes, legacy.responseContentTypes);
    assert.deepEqual(route.response, legacy.responseByRole?.user ?? legacy.response);
    assert.equal(route.status, legacy.status);
  }
});

test('spawn approval contract preserves manual decisions and supports space auto-approval', () => {
  const route = suffix => contract['x-http'].find(item => item.method === 'POST' &&
    item.path === '/v1/collab' + suffix);
  const approval = route('/approvals/{spawn_id}');
  const decision = { request_id: 'decision', decision: 'approve', binding_hash: 'a'.repeat(64) };
  assert.ok(matches(decision, approval.request, contract));
  assert.ok(matches({ ...decision, auto_approve_spawn: true }, approval.request, contract));
  assert.ok(matches({ ...decision, decision: 'reject' }, approval.request, contract));
  assert.equal(matches({ ...decision, decision: 'reject', auto_approve_spawn: true }, approval.request, contract), false);
  assert.equal(matches({ ...decision, auto_approve_spawn: 'true' }, approval.request, contract), false);

  const spawn = route('/spaces/{space_id}/spawns');
  const result = { spawn_id: 'spawn-a', state: 'pending', expires_at: 1700000000000 };
  assert.ok(matches(result, spawn.response, contract));
  assert.ok(matches({ ...result, state: 'approved' }, spawn.response, contract));
  assert.equal(matches({ ...result, state: 'rejected' }, spawn.response, contract), false);

  for (const [action, enabled] of [['enable', true], ['disable', false]]) {
    const setting = route('/spaces/{space_id}/spawn-auto-approval/' + action);
    assert.deepEqual(setting.roles, ['user']);
    assert.equal(setting.status, 200);
    assert.ok(matches({ request_id: action }, setting.request, contract));
    assert.equal(matches({ request_id: action, auto_approve_spawn: enabled }, setting.request, contract), false);
    assert.ok(matches({ space_id: 'space-a', auto_approve_spawn: enabled }, setting.response, contract));
    assert.equal(matches({ space_id: 'space-a', auto_approve_spawn: !enabled }, setting.response, contract), false);
  }
  const userSpace = resolveRef('urn:connie:collab:v1:workbench#/$defs/user_space', contract);
  const space = { space_id: 'space-a', project_id: 'space-a', name: 'name', state: 'ready' };
  assert.ok(matches(space, ...userSpace));
  assert.ok(matches({ ...space, auto_approve_spawn: true }, ...userSpace));
  assert.equal(matches({ ...space, auto_approve_spawn: 'true' }, ...userSpace), false);
});

test('the Workbench local session inventory accepts optional binding availability', () => {
  const route = contract['x-http'].find(item => item.path.endsWith('/local-sessions'));
  const item = { id: 'cs_' + 'a'.repeat(64), tool: 'codex', title: 'Review plan', updated_at: 1 };
  assert.ok(matches({ items: [item] }, route.response, contract));
  for (const availability of ['available', 'attached_to_current', 'bound_to_other']) {
    assert.ok(matches({ items: [{ ...item, availability }] }, route.response, contract));
  }
  assert.equal(matches({ items: [{ ...item, availability: 'unknown' }] }, route.response, contract), false);
  assert.equal(matches({ items: [{ ...item, space_id: 'other' }] }, route.response, contract), false);
});

test('the Workbench only accepts a local session handle for attaching', () => {
  const route = contract['x-http'].find(item => item.path.endsWith('/local-sessions/attach'));
  const session = 'cs_' + 'a'.repeat(64);
  const request = { request_id: 'join', session_id: session };
  assert.ok(matches(request, route.request, contract));
  assert.equal(matches({ ...request, cwd: '/somewhere' }, route.request, contract), false);
  assert.ok(matches({ session_id: session, worker_id: 'worker', state: 'attached', execution_eligible: false },
    route.response, contract));
});

test('worker mutations use the canonical name and public member response', () => {
  const base = '/v1/collab/workbench/spaces/{space_id}/workers/{worker_id}';
  const rename = contract['x-http'].find(item => item.path === base + '/rename');
  const remove = contract['x-http'].find(item => item.path === base + '/delete');
  const request = { request_id: 'rename-1', session_name: '审阅 (二)' };
  assert.ok(matches(request, rename.request, contract));
  assert.equal(matches({ ...request, session_name: 'a/b' }, rename.request, contract), false);
  assert.equal(matches({ ...request, display_name: request.session_name }, rename.request, contract), false);
  const worker = { worker_id: 'worker-a', space_id: 'space-a', tool: 'codex', state: 'attached',
    session_name: request.session_name, display_name: request.session_name, activity_state: 'online' };
  assert.ok(matches(worker, rename.response, contract));
  assert.equal(matches({ ...worker, session_id: 'private' }, rename.response, contract), false);
  assert.ok(matches({ request_id: 'delete-1' }, remove.request, contract));
  assert.ok(matches({ worker_id: 'worker-a', deleted: true }, remove.response, contract));
  assert.equal(matches({ worker_id: 'worker-a', deleted: false }, remove.response, contract), false);
});

test('Router rename returns a public space with optional member name fields', () => {
  const path = '/v1/collab/workbench/spaces/{space_id}';
  const rename = contract['x-http'].find(item => item.path === path + '/router/rename');
  const overview = contract['x-http'].find(item => item.path === path && item.method === 'GET');
  const space = { space_id: 'space-a', project_id: 'space-a', name: '项目 A', state: 'ready' };
  const name = { session_name: '项目协调员', display_name: '项目协调员' };
  assert.ok(matches({ request_id: 'rename', session_name: name.session_name }, rename.request, contract));
  assert.ok(matches({ space, tasks: [], router_activity_state: 'offline' }, overview.response, contract));
  assert.ok(matches({ space: { ...space, ...name }, tasks: [], router_activity_state: 'offline' }, overview.response, contract));
  assert.ok(matches({ ...space, ...name }, rename.response, contract));
  assert.equal(matches({ ...space, ...name, owner_id: 'private' }, rename.response, contract), false);
});

test('Worker session approvals expose isolated grants and support checking without a notification', () => {
  const space = '/v1/collab/spaces/{space_id}';
  const check = contract['x-http'].find(route => route.path === space + '/worker-command-approvals');
  const status = contract['x-http'].find(route => route.method === 'GET' &&
    route.path === '/v1/collab/workbench/spaces/{space_id}/router/command-approval');
  const request = {
    request_id: 'approval-a', approval_id: 'approval-a', worker_id: 'worker-a', task_id: 'task-a',
    claim_id: 'claim-a', session_id: 'session-a',
  };
  assert.ok(matches(request, check.request, contract));
  assert.ok(matches({ ...request, membership_epoch: 1 }, check.request, contract));
  assert.equal(matches({ ...request, membership_epoch: 0 }, check.request, contract), false);
  assert.ok(matches({ approval_id: 'approval-a' }, check.response, contract));

  const grant = { id: 'approval-a', worker_id: 'worker-a' };
  const pending = { id: 'approval-b', command: 'echo b', cwd: '/work', expires_at: 1000 };
  assert.ok(matches({ pending, worker_session_approvals: [grant] }, status.response, contract));
  assert.equal(matches({ pending, worker_session_approvals: [{ id: grant.id }] }, status.response, contract), false);
});

test('workbench worker presence exposes only online, offline, and confirmed unreachability', () => {
  const route = contract['x-http'].find(item => item.path === '/v1/collab/workbench/spaces/{space_id}/workers');
  const worker = { worker_id: 'worker-a', space_id: 'space-a', tool: 'codex', state: 'attached' };
  const accepts = activity => matches({ workers: [{ ...worker, ...activity }] }, route.response, contract);
  assert.ok(accepts({ activity_state: 'online' }));
  assert.ok(accepts({ activity_state: 'offline' }));
  assert.ok(accepts({ activity_state: 'offline', activity_reason: 'daemon_unreachable' }));
  assert.ok(accepts({ state: 'detaching', activity_state: 'offline', activity_reason: 'daemon_unreachable' }));
  assert.equal(accepts({ activity_state: 'online', activity_reason: 'daemon_unreachable' }), false);
  for (const state of ['detaching', 'detached', 'unknown']) {
    assert.ok(accepts({ state, activity_state: 'offline' }));
  }
  for (const state of ['detached', 'unknown']) {
    assert.equal(accepts({ state, activity_state: 'offline', activity_reason: 'daemon_unreachable' }), false);
  }
  assert.equal(accepts({}), false);
  assert.equal(accepts({ activity_state: 'unknown' }), false);
  assert.equal(accepts({ activity_state: 'offline', activity_reason: '' }), false);
  assert.equal(accepts({ activity_state: 'offline', activity_reason: 'session_deleted' }), false);
  assert.equal(accepts({ activity_state: 'online', daemon_id: 'daemon-a' }), false);
  const overview = contract['x-http'].find(item => item.method === 'GET' &&
    item.path === '/v1/collab/workbench/spaces/{space_id}');
  const view = { space: { space_id: 'space-a', project_id: 'space-a', name: 'test', state: 'ready' }, tasks: [] };
  for (const router_activity_state of ['online', 'offline']) {
    assert.ok(matches({ ...view, router_activity_state }, overview.response, contract));
  }
  assert.equal(matches({ ...view, router_activity_state: 'unknown' }, overview.response, contract), false);
});

test('collab-v1 instance-bound spawn grant and expired ticket view', () => {
  const sample = fixtures('collab-v1');
  const { daemon_instance_id, ...missingInstance } = sample.consume;
  assert.ok(daemon_instance_id);
  assert.equal(matches(missingInstance, contract.properties.consume, contract), false);
  for (const grant_outcome of ['granted', 'already_consumed', 'unknown']) {
    assert.ok(matches({ ...sample.launch, grant_outcome }, contract.properties.launch, contract));
  }
  assert.equal(matches({ ...sample.launch, grant_outcome: 'claimed' }, contract.properties.launch, contract), false);
  assert.equal(sample.approved_spawn.state, 'approved');
  assert.equal(sample.approved_spawn.ticket_state, 'expired');
});

test('only a Router credential request can opt into recovery', () => {
  const route = contract['x-http'].find(item => item.method === 'POST' && item.path === '/v1/collab/tokens');
  const request = { request_id: 'recover-router', role: 'router', space_id: 'space-a', claim_id: 'claim-a' };
  assert.ok(matches({ ...request, router_recovery: true }, route.request, contract));
  assert.equal(matches({ ...request, router_recovery: false }, route.request, contract), false);
  assert.equal(matches({ ...request, role: 'worker', router_recovery: true }, route.request, contract), false);
});

test('cooperative member and self-report fixtures preserve the proof boundary', () => {
  const { cooperative_member: member, cooperative_report: report } = fixtures('collab-v1');
  assert.ok(matches(member, contract.properties.cooperative_member, contract));
  assert.ok(matches(report, contract.properties.cooperative_report, contract));
  for (const field of ['attach_proof', 'verified', 'turn_id']) {
    assert.equal(matches({ ...report, evidence: { ...report.evidence, [field]: 'forged' } }, contract.properties.cooperative_report, contract), false);
  }
  const bad = { ...member, capabilities: { ...member.capabilities, exclusive_turn: true } };
  assert.equal(matches(bad, contract.properties.cooperative_member, contract), false);
  const token = { request_id: 'issue', role: 'worker', attach_mode: 'cooperative', space_id: member.space_id,
    session_id: member.session_id, membership_epoch: member.membership_epoch, registration_hash: 'a'.repeat(64) };
  const issueToken = resolveRef('urn:connie:collab:v1:space#/$defs/issue_token', contract);
  assert.ok(matches(token, ...issueToken));
  assert.equal(matches({ ...token, task_id: 'task-a' }, ...issueToken), false);
  assert.equal(matches({ ...token, attach_proof_hash: 'a'.repeat(64) }, ...issueToken), false);
  const attach = resolveRef('urn:connie:collab:v1:space#/$defs/attach', contract);
  assert.equal(matches({ request_id: 'attach', session_id: 'native', tool: 'codex', cwd: '/workspace/project',
    capabilities: { bind_existing: true, input_busy: true, exclusive_turn: true } }, ...attach), false);
});

test('controlled results can omit the event sequence with native evidence', () => {
  const route = contract['x-http'].find(item => item.path === '/v1/collab/spaces/{space_id}/tasks/{task_id}/reports');
  const { cooperative_report: cooperative } = fixtures('collab-v1');
  const result = {
    request_id: 'result', kind: 'result',
    evidence: { state: 'succeeded', task_id: 'task', claim_id: 'claim', session_id: 'session', turn_id: 'turn' },
  };
  assert.ok(matches(result, route.requestByMode.controlled, contract));
  assert.equal(matches({ ...result, kind: 'progress' }, route.requestByMode.controlled, contract), false);
  assert.equal(matches({ request_id: 'result', kind: 'result' }, route.requestByMode.controlled, contract), false);
  const unsequenced = { ...cooperative };
  delete unsequenced.seq;
  assert.equal(matches(unsequenced, route.requestByMode.cooperative, contract), false);
});

test('daemon background spawn is optional, boolean, and part of a closed capability set', () => {
  const { capabilities } = fixtures('collab-v1');
  const schema = resolveRef('urn:connie:collab:v1:common#/$defs/capabilities', contract);
  assert.equal(capabilities.background_spawn, true);
  assert.equal(capabilities.visible_spawn, false);
  assert.equal(capabilities.input_busy, true);
  assert.ok(matches(capabilities, ...schema));
  const { background_spawn, ...legacy } = capabilities;
  assert.ok(matches({ ...legacy, visible_spawn: true }, ...schema));
  assert.equal(matches({ ...legacy, background_spawn: 'true' }, ...schema), false);
  assert.equal(matches({ ...capabilities, unknown_capability: true }, ...schema), false);
});

test('user message images extend multipart messages, log and work metadata only', () => {
  const routes = contract['x-http'];
  const path = '/v1/collab/spaces/{space_id}/messages';
  const post = routes.find(route => route.path === path);
  const [metadata, metadataResource] = resolveRef(post.multipart.metadata.$ref, contract);
  const [jsonRequest, requestResource] = resolveRef(post.request.$ref, contract);
  const [message, messageResource] = resolveRef(post.response.$ref, contract);
  const { user_message: fixture } = fixtures('collab-v1');
  assert.ok(matches({ request_id: 'request-a' }, metadata, metadataResource));
  assert.ok(matches({ request_id: 'request-a', text: '' }, metadata, metadataResource));
  assert.ok(!matches({ request_id: 'request-a', text: '' }, jsonRequest, requestResource));
  assert.ok(matches(fixture, message, messageResource));
  assert.ok(!matches({ ...fixture, images: [] }, message, messageResource));
  assert.ok(!matches({ ...fixture, images: [fixture.images[0], fixture.images[0], fixture.images[0], fixture.images[0], fixture.images[0]] }, message, messageResource));
  assert.ok(!matches({ ...fixture, images: [{ ...fixture.images[0], bytes: 'base64' }] }, message, messageResource));
  assert.equal(post.multipart.maxTotalImageBytes, 8 * 1024 * 1024);
  const images = routes.find(route => route.path === path + '/{message_id}/images/{image_id}');
  assert.deepEqual(images.roles, ['user', 'daemon']);
  assert.deepEqual(images.responseContentTypes, post.multipart.mediaTypes);
  const reply = routes.find(route => route.path === '/v1/collab/spaces/{space_id}/inbox/{item_id}/replies');
  const [replyRequest, replyResource] = resolveRef(reply.request.$ref, contract);
  assert.ok(matches({ request_id: 'request-a', text: 'reply' }, replyRequest, replyResource));
  assert.ok(!matches({ request_id: 'request-a' }, replyRequest, replyResource));
  assert.ok(!matches({ request_id: 'request-a', text: 'reply', images: fixture.images }, replyRequest, replyResource));
  assert.equal(reply.multipart, undefined);
  for (const [resource, def, value] of [
    ['workbench', 'user_log_entry', { cursor: 1, seq: 1, kind: 'message', data: fixture }],
    ['task', 'work', { items: [fixture], claims: [], next_cursor: 1, checkpoint_after: 1,
      server_epoch: 'epoch', next_page_cursor: null, has_more: false, scan_complete: true }],
  ]) {
    const scope = collabResources.get('urn:connie:collab:v1:' + resource);
    assert.ok(matches(value, scope.$defs[def], scope));
  }
});

test('Router messages carry optional space Worker mentions through both send routes and log', () => {
  const body = { request_id: 'request-a', text: '请 @目标 看看', mentions: [{ worker_id: 'worker-a' }] };
  const sent = { space_id: 'space-a', message_id: 'message-a', kind: 'message', text: body.text, created_at: 1,
    mentions: body.mentions };
  for (const route of contract['x-http'].filter(route => route.request?.$ref?.endsWith('/user_message_request'))) {
    const request = resolveRef(route.request.$ref, contract);
    assert.ok(matches(body, ...request));
    assert.ok(matches({ request_id: body.request_id, text: body.text }, ...request));
    for (const mentions of [null, [{ worker_id: '' }], [{ worker_id: 'worker-a', unexpected: true }],
      Array(51).fill(body.mentions[0])]) {
      assert.equal(matches({ ...body, mentions }, ...request), false);
    }
    assert.ok(matches(sent, ...resolveRef(route.response.$ref, contract)));
  }
  const log = resolveRef('urn:connie:collab:v1:workbench#/$defs/user_log_view', contract);
  assert.ok(matches({ items: [{ cursor: 1, seq: 1, kind: 'message', data: sent }] }, ...log));
  const inbox = resolveRef('urn:connie:collab:v1:task#/$defs/worker_inbox_item', contract);
  assert.ok(matches({ cursor: 1, kind: 'message', data: sent }, ...inbox));
  assert.ok(matches({ cursor: 1, kind: 'message', data: { mention_message_id: sent.message_id, text: sent.text } }, ...inbox));
});
