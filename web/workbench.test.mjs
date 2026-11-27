import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { approvalMachine, approvalPhase, completionNote, createAPI, memberMode, memberName, listState, loadView, parseRoute, requestGate, returnRoute, routeHash } from './workbench.js';

const serverId = 'http://127.0.0.1:8080';
const projects = [{ project_id: 'space-a' }, { project_id: 'space-b' }];
const base = { serverId, projectId: 'space-a' };
const parse = hash => parseRoute(hash, serverId, projects);
const response = (value, status = 200) => new Response(JSON.stringify(value), { status });

test('hash restores views and library returns to the verified source', () => {
  const asset = { ...base, tab: 'library', item: 'artifact:/1', from: 'router-tasks', fromItem: 'task-a' };
  assert.deepEqual(parse(routeHash(asset)), { ...asset, state: 'ready', warnings: [] });
  assert.deepEqual(returnRoute(asset, ['task-a']), { ...base, tab: 'router', view: 'tasks', item: 'task-a' });
  assert.equal(returnRoute(asset, []).item, undefined);
  assert.equal(returnRoute({ ...asset, from: 'router' }, []).tab, 'router');
  assert.equal(returnRoute({ ...asset, from: undefined }, []).tab, 'library');
  const member = { ...base, tab: 'members', item: '成员/A' };
  assert.equal(parse(routeHash(member)).item, member.item);
  assert.equal(parse('').projectId, 'space-a');
  assert.equal(parseRoute('', serverId, []).state, 'empty');
});

test('invalid params recover only within a known project', () => {
  const path = routeHash(base);
  assert.equal(parse('#/session/old').state, 'invalid');
  assert.equal(parse(routeHash({ ...base, serverId: 'https://127.0.0.1:8080' })).state, 'unavailable');
  assert.equal(parse(routeHash({ ...base, projectId: 'missing' })).state, 'unavailable');
  assert.equal(parse(path.replace('tab/router', 'tab/other')).tab, 'router');
  assert.equal(parse(path + '?view=invalid').warnings.length, 1);
  const legacy = parse(path + '?goal=task-a');
  assert.equal(legacy.canonical, true);
  assert.equal(routeHash(legacy), path + '?view=tasks&item=task-a');
  const malformed = parse(path + '?view=tasks&item=first&item=second');
  assert.equal(malformed.item, undefined);
  assert.equal(malformed.warnings.length, 1);
  const invalidOrigin = parse(path.replace('tab/router', 'tab/library') + '?item=file&from=router-tasks');
  assert.equal(invalidOrigin.from, undefined);
  assert.equal(returnRoute(invalidOrigin, ['task-a']).tab, 'library');
});

test('a late response from the previous project cannot replace the selected view', async () => {
  const gate = requestGate();
  let finishA;
  const api = createAPI(url => {
    if (url === '/v1/collab/workbench/spaces/space-a') return new Promise(resolve => { finishA = resolve; });
    if (url === '/v1/collab/workbench/spaces/space-b') return response({ space: { space_id: 'space-b' }, tasks: [] });
    return response({ items: [] });
  });
  let shown;
  async function select(projectId) {
    const ticket = gate.begin();
    const view = await loadView(api, { ...base, projectId, tab: 'router', view: 'tasks' }, ticket.signal);
    if (ticket.current()) shown = view.overview.value.space.space_id;
    return ticket;
  }
  const a = select('space-a');
  await select('space-b');
  finishA(response({ space: { space_id: 'space-a' }, tasks: [] }));
  assert.equal((await a).signal.aborted, true);
  assert.equal(shown, 'space-b');
  const current = gate.begin();
  gate.cancel();
  assert.equal(current.current(), false);
});

test('workbench loads genuine view data and submits only the user API shapes', async () => {
  const calls = [];
  const data = {
    '/v1/collab/workbench/spaces': { items: [{ space_id: 'space-a', project_id: 'space-a', goal: 'project' }] },
    '/v1/collab/workbench/spaces/space-a': { space: { space_id: 'space-a', goal: 'project' }, tasks: [{ task_id: 'task-a' }] },
    '/v1/collab/workbench/spaces/space-a/log?after=0': { items: [{ cursor: 1, kind: 'message', seq: 1, data: { text: '<script>plain</script>' } }] },
    '/v1/collab/workbench/spaces/space-a/tasks': { items: [{ task_id: 'task-a', state: 'running' }] },
    '/v1/collab/workbench/spaces/space-a/tasks/task-a': { task: { task_id: 'task-a' }, artifacts: [{ artifact_id: 'file' }], result: { summary: 'done' } },
    '/v1/collab/workbench/spaces/space-a/workers': { workers: [{ worker_id: 'worker-a', state: 'attached', activity_state: 'unknown' }] },
    '/v1/collab/workbench/spaces/space-a/artifacts': { artifacts: [{ artifact_id: 'file', published: true }] },
    '/v1/collab/workbench/approvals': { items: [{ space_id: 'space-a', spawn_id: 'spawn-a' }, { space_id: 'space-b', spawn_id: 'spawn-b' }] },
    '/v1/collab/workbench/spaces/space-a/messages': { message_id: 'message-a', text: 'hello' },
    '/v1/collab/workbench/spaces/space-a/inbox/item-a/replies': { reply_id: 'reply-a', item_id: 'item-a' },
  };
  const api = createAPI(async (url, options) => {
    calls.push([url, options]);
    assert.equal(options.credentials, 'omit');
    assert.equal(options.headers?.Authorization, undefined);
    assert.equal(options.headers?.['Content-Type'], options.method === 'POST' ? 'application/json' : undefined);
    assert.ok(data[url], url);
    return response(data[url], options.method === 'POST' ? 202 : 200);
  });
  assert.equal((await api.spaces()).value[0].project_id, 'space-a');
  const conversation = await loadView(api, { ...base, tab: 'router' });
  assert.deepEqual(conversation.approvals.value.map(item => item.spawn_id), ['spawn-a']);
  assert.equal(conversation.log.value[0].data.text, '<script>plain</script>');
  const task = await loadView(api, { ...base, tab: 'router', view: 'tasks', item: 'task-a' });
  assert.equal(task.task.value.result.summary, 'done');
  const members = await loadView(api, { ...base, tab: 'members', item: 'worker-a' });
  assert.equal(members.workers.value[0].activity_state, 'unknown');
  const library = await loadView(api, { ...base, tab: 'library', item: 'file', from: 'router-tasks' });
  assert.equal(library.artifacts.value[0].published, true);
  assert.equal(library.tasks.value[0].task_id, 'task-a');
  const input = { request_id: 'once', text: 'hello', token: 'discard' };
  assert.equal((await api.message('space-a', input)).value.message_id, 'message-a');
  assert.equal((await api.reply('space-a', 'item-a', input)).value.reply_id, 'reply-a');
  assert.deepEqual(calls.slice(-2).map(([, options]) => JSON.parse(options.body)), [
    { request_id: 'once', text: 'hello' }, { request_id: 'once', text: 'hello' },
  ]);
});

test('empty, unauthorized, unconnected, unavailable detail and network failure remain distinct', async () => {
  const statuses = [200, 403, 404, 404, 503];
  const api = createAPI(async () => response({ items: [] }, statuses.shift()));
  assert.equal(listState(await api.spaces()), 'empty');
  assert.deepEqual(await api.spaces(), { state: 'forbidden' });
  assert.deepEqual(await api.spaces(), { state: 'unconnected' });
  assert.deepEqual(await api.task('space-a', 'missing'), { state: 'missing' });
  assert.deepEqual(await api.spaces(), { state: 'failed' });
  assert.deepEqual(await createAPI(async () => { throw new Error('offline'); }).spaces(), { state: 'failed' });
});

test('approval decisions are explicit, preserve the binding and separate approval from launch', async () => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', binding_hash: 'binding-a', state: 'pending' };
  const calls = [];
  let status = 200;
  let answer = { ...spawn, state: 'approved', launch_state: 'not_started' };
  const api = createAPI(async (url, options) => {
    calls.push({ url, method: options.method, body: options.body && JSON.parse(options.body) });
    return response(answer, status);
  });
  let ids = 0;
  const machine = approvalMachine(api, () => 'request-' + ++ids);
  assert.deepEqual(calls, []);
  const request = machine.submit(spawn, 'approve');
  assert.equal(machine.read(spawn).state, 'submitting');
  assert.equal(await machine.submit(spawn, 'reject'), undefined);
  assert.equal(approvalPhase((await request).spawn), '已批准，启动结果未知');
  assert.deepEqual(calls[0], { url: '/v1/collab/workbench/approvals/spawn-a', method: 'POST',
    body: { request_id: 'request-1', decision: 'approve', binding_hash: 'binding-a' } });
  answer = { ...answer, launch_state: 'started' };
  assert.equal(approvalPhase((await machine.verify(spawn)).spawn), '已启动');
  assert.equal(calls[1].url, '/v1/collab/workbench/spaces/space-a/spawns/spawn-a');
  assert.equal(calls[1].method, 'GET');
  answer = { ...spawn, spawn_id: 'spawn-b', state: 'rejected' };
  assert.equal((await machine.submit({ ...spawn, spawn_id: 'spawn-b' }, 'reject')).spawn.state, 'rejected');
  for (const [code, state] of [[410, 'expired'], [409, 'conflict']]) {
    status = code;
    const next = { ...spawn, spawn_id: String(code) };
    assert.equal((await machine.submit(next, 'approve')).state, state);
    assert.equal(await machine.submit(next, 'approve'), undefined);
  }
});

test('an expired approval ticket takes precedence over the launch result', async () => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', state: 'approved',
    ticket_state: 'expired', binding_hash: 'binding-a' };
  let writes = 0;
  const api = createAPI(async (_url, options) => {
    if (options.method === 'POST') writes++;
    return response({ ...spawn, launch_state: 'unknown' });
  });
  const machine = approvalMachine(api);
  const result = await machine.verify(spawn);
  assert.equal(approvalPhase(result.spawn), '已过期');
  for (const launch_state of ['not_started', 'unknown', 'started', 'claimed']) {
    for (const state of ['approved', 'pending']) {
      const expired = { ...spawn, state, launch_state };
      assert.equal(approvalPhase(expired), '已过期');
      assert.equal(await machine.submit(expired, 'approve'), undefined);
      assert.equal(await machine.submit(expired, 'reject'), undefined);
    }
  }
  assert.equal(writes, 0);
});

test('approval timeout preserves unknown and retries only the same request ID and decision', async () => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', binding_hash: 'binding-a', state: 'pending' };
  const posted = [];
  const api = createAPI(async (_url, options) => {
    if (options.method === 'GET') return response(spawn);
    posted.push(JSON.parse(options.body));
    if (posted.length === 1) throw new DOMException('private detail', 'TimeoutError');
    return response({ ...spawn, state: 'approved', launch_state: 'unknown' });
  });
  let ids = 0;
  const machine = approvalMachine(api, () => 'request-' + ++ids);
  assert.equal((await machine.submit(spawn, 'approve')).state, 'unknown');
  assert.equal((await machine.verify(spawn)).state, 'unknown');
  assert.equal(await machine.submit(spawn, 'reject'), undefined);
  assert.equal((await machine.submit(spawn, 'approve')).spawn.state, 'approved');
  assert.deepEqual(posted[0], posted[1]);
  assert.equal(ids, 1);
});

test('credentials and approval tickets stay out of state, URLs and error messages', async () => {
  const token = 'synthetic-browser-key';
  let url;
  const api = createAPI(async (input, options) => {
    url = input;
    assert.equal(options.credentials, 'omit');
    if (input.endsWith('/missing')) throw new Error('private-ticket ' + token);
    return response({ spawn_id: 'spawn-a', space_id: 'space-a', state: 'approved',
      ticket_state: 'consumed', reason: '[redacted]',
      approval_ticket: 'private-ticket', worker_token: 'private-worker-token' });
  });
  const machine = approvalMachine(api, () => 'request-a');
  const approved = await machine.submit({ spawn_id: 'spawn-a', space_id: 'space-a', state: 'pending' }, 'approve');
  const failed = await api.spawn('space-a', 'missing');
  const serialized = JSON.stringify([api, approved, failed, routeHash(base), url]);
  for (const secret of [token, 'approval_ticket', 'private-ticket', 'private-worker-token']) assert.ok(!serialized.includes(secret));
  assert.equal(approved.spawn.ticket_state, 'consumed');
  assert.deepEqual(failed, { state: 'failed' });
});

test('workbench preserves structured fields and the approval binding', async () => {
  const spawn = {
    spawn_id: 'spawn-a', space_id: 'space-a', binding_hash: 'a1'.repeat(32),
    state: 'pending', launch_state: 'not_started', reason: 'a can review data',
  };
  const posted = [];
  const api = createAPI(async (url, options) => {
    assert.equal(options.headers?.Authorization, undefined);
    if (options.method === 'POST') {
      posted.push([url, JSON.parse(options.body)]);
      return response({ ...spawn, state: 'approved' });
    }
    return response({ items: [spawn] });
  });
  const pending = (await api.approvals()).value[0];
  assert.deepEqual(pending, spawn);
  const approval = await approvalMachine(api, () => 'request-a').submit(pending, 'approve');
  assert.deepEqual(posted, [['/v1/collab/workbench/approvals/spawn-a', {
    request_id: 'request-a', decision: 'approve', binding_hash: spawn.binding_hash,
  }]]);
  assert.equal(approval.spawn.spawn_id, spawn.spawn_id);
  assert.equal(approval.spawn.binding_hash, spawn.binding_hash);
  assert.equal(approval.spawn.state, 'approved');
});

test('member headings use the session name with a safe legacy fallback', () => {
  const id = 'ab'.repeat(29) + '123456';
  assert.equal(memberName({ worker_id: id, session_name: '主会话', display_name: '别名' }), '主会话');
  assert.equal(memberName({ worker_id: id, session_name: id, display_name: '旧版会话' }), '旧版会话');
  assert.equal(memberName({ worker_id: id }), '成员 #123456');
  assert.equal(memberName(undefined, '/private/local/path'), '成员');
});

test('members, tasks, events and approvals render names as text beside intact badges', async () => {
  const workerID = 'ab'.repeat(32);
  const name = '<img src=x onerror=alert(1)>' + '长会话'.repeat(30);
  const task = { task_id: 'task-a', worker_id: workerID, instruction: 'review', execution_mode: 'cooperative',
    completion_basis: 'self_report', self_reported_finished: true, result_received: true };
  const worker = { worker_id: workerID, session_name: name, activity_state: 'unknown',
    attach_mode: 'cooperative', state: 'attached', last_seen_at: 5 };
  const space = { space_id: 'space-a', project_id: 'space-a', goal: 'project' };
  const paths = {
    '/spaces': { items: [space] },
    '/spaces/space-a': { space, tasks: [task] },
    '/spaces/space-a/workers': { workers: [worker] },
    '/spaces/space-a/tasks': { items: [task] },
    '/spaces/space-a/tasks/task-a': { task, artifacts: [] },
    '/spaces/space-a/log?after=0': { items: [
      { cursor: 1, seq: 1, kind: 'progress', data: { task_id: task.task_id } },
      { cursor: 2, seq: 1, kind: 'reply', data: { reply_id: 'reply-a', text: '用户回复', delivery_state: 'queued' } },
    ] },
    '/approvals': { items: [{ spawn_id: 'spawn-a', space_id: space.space_id, worker_id: workerID, state: 'pending' }] },
  };

  // Exercise the browser entry point with text nodes kept distinct from elements.
  class Element {
    constructor(tag) { this.tag = tag; }
    children = [];
    attributes = {};
    setAttribute(key, value) { this.attributes[key] = value; }
    append(...children) { this.children.push(...children); }
    replaceChildren(...children) { this.children = children; }
    addEventListener() {}
    focus() {}
    set innerHTML(_) { assert.fail('HTML insertion is unsafe'); }
    get textContent() { return this.children.map(child => typeof child === 'string' ? child : child.textContent).join(''); }
    set textContent(value) { this.children = [value]; }
    *walk() {
      yield this;
      for (const child of this.children) if (child instanceof Element) yield* child.walk();
    }
  }

  const nodes = new Map();
  const get = id => {
    if (!nodes.has(id)) nodes.set(id, new Element(id));
    return nodes.get(id);
  };
  const location = { origin: serverId, host: '127.0.0.1:8080' };
  let navigate;
  const globals = {
    document: { getElementById: get, createElement: tag => new Element(tag), createElementNS: (_, tag) => new Element(tag) },
    location,
    addEventListener: (_, listener) => { navigate = listener; },
    matchMedia: () => ({ addEventListener() {} }),
    scrollTo() {},
    fetch: async url => {
      if (url === '/workbench/host.json') return response(null, 404);
      const data = paths[url.replace('/v1/collab/workbench', '')];
      return data ? response(data) : response(null, 404);
    },
  };
  const restore = Object.fromEntries(Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });
  const show = async route => {
    location.hash = routeHash({ ...base, ...route });
    if (navigate) navigate();
    else await import('./workbench.js?member-rendering');
    await new Promise(resolve => setImmediate(resolve));
    const elements = [...get('main').walk()];
    assert.ok(elements.every(element => element.tag !== 'img' && element.tag !== 'script'));
    return elements;
  };
  const classIs = (node, name) => node.attributes.class?.split(' ').includes(name);
  try {
    const members = await show({ tab: 'members', item: workerID });
    const row = members.find(element => classIs(element, 'list-link'));
    const [label, badge] = row.children;
    assert.equal(label.textContent, name);
    assert.ok(classIs(label, 'list-label') && classIs(label, 'member-name') && !classIs(label, 'mono'));
    assert.ok(classIs(badge, 'badge'));
    assert.equal(badge.textContent, '未知');
    assert.equal(row.children[2].textContent, '自主协作 · cooperative');
    assert.ok(members.some(element => element.tag === 'dd' && element.textContent === '自主协作 · cooperative'));
    assert.ok(members.some(element => element.tag === 'h2' && element.textContent === name));
    assert.ok(members.some(element => element.tag === 'dd' && classIs(element, 'mono') && element.textContent === workerID));

    const tasks = await show({ tab: 'router', view: 'tasks', item: task.task_id });
    assert.ok(tasks.some(element => element.tag === 'dd' && element.textContent === name));
    assert.ok(get('main').textContent.includes('已结束（会话自报）'));
    assert.ok(!get('main').textContent.includes('等待执行停止证据'));
    assert.ok(!get('main').textContent.includes(workerID));

    const timeline = await show({ tab: 'router' });
    for (const kind of ['entry', 'approval']) {
      const card = timeline.find(element => classIs(element, kind));
      assert.ok([...card.walk()].some(element => element.tag === 'dd' && element.textContent === name));
    }
    assert.ok(!get('main').textContent.includes(workerID));

    const replyBadge = elements => elements.find(element => classIs(element, 'entry') &&
      element.textContent.includes('用户回复')).children.find(element => classIs(element, 'badge'));
    assert.equal(replyBadge(timeline).textContent, '等待成员确认');
    paths['/spaces/space-a/log?after=0'].items[1].data.delivery_state = 'read';
    assert.equal(replyBadge(await show({ tab: 'router' })).textContent, '成员已确认接收');

    delete worker.session_name;
    const legacy = await show({ tab: 'members' });
    assert.equal(legacy.find(element => classIs(element, 'member-name')).textContent, '成员 #ababab');
  } finally {
    for (const [key, descriptor] of Object.entries(restore)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  }

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.badge\s*\{[^}]*flex-shrink:\s*0;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.list-link\s*\{[^}]*display:\s*flex;[^}]*min-width:\s*0;/);
  assert.match(css, /\.list-label\s*\{[^}]*min-width:\s*0;/);
  assert.match(css, /\.member-name\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  const source = readFileSync(new URL('./workbench.js', import.meta.url), 'utf8');
  assert.doesNotMatch(source, /\b(?:innerHTML|outerHTML|insertAdjacentHTML)\b/);
});

test('member cards show display names and modes while self-reports keep their own completion basis', async () => {
  const display_name = '<img src=x onerror=alert(1)> 项目';
  const api = createAPI(async path => response(path.endsWith('/workers') ? { workers: [
    { worker_id: 'coop-a', display_name, attach_mode: 'cooperative', last_seen_at: 5,
      registration_hash: 'private', activity_state: 'unknown' },
    { worker_id: 'ab'.repeat(29) + '123456', attach_mode: 'controlled' },
    { worker_id: 'old-public-id' },
  ] } : { task: { task_id: 'task', state: 'succeeded', result_received: true,
    execution_mode: 'cooperative', completion_basis: 'self_report', self_reported_finished: true,
    membership_epoch: 4 }, result: { summary: 'checked' }, artifacts: [] }));
  const workers = (await api.workers('space-a')).value;
  assert.equal(memberName(workers[0]), display_name);
  assert.equal(memberMode(workers[0]), '自主协作 · cooperative');
  assert.equal(memberName(workers[1]), '成员 #123456');
  assert.equal(memberMode(workers[1]), '受控 · controlled');
  assert.equal(memberMode(workers[2]), '模式未知');
  assert.equal(workers[0].registration_hash, undefined);
  assert.equal(workers[0].last_seen_at, 5);
  const task = (await api.task('space-a', 'task')).value.task;
  assert.equal(task.membership_epoch, undefined);
  assert.equal(completionNote(task), '已结束（会话自报）');
  assert.match(completionNote({ result_received: true }), /等待执行停止证据/);
});
