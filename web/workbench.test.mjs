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

test('the latest approval check wins regardless of response order', async () => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', state: 'approved', launch_state: 'claimed' };
  const started = { ...spawn, launch_state: 'started' };
  const requests = [];
  const machine = approvalMachine(createAPI(() => new Promise(resolve => requests.push(resolve))));
  const background = machine.verify(spawn);
  const manual = machine.verify(spawn);
  requests[0](response(null, 503));
  await background;
  assert.equal(machine.read(spawn), undefined);
  requests[1](response(started));
  await manual;
  assert.deepEqual(machine.read(spawn).spawn, started);

  for (const late of [response(spawn), response(null, 503)]) {
    const older = machine.verify(spawn);
    const latest = machine.verify(spawn);
    requests.at(-1)(response(started));
    const confirmed = await latest;
    requests.at(-2)(late);
    await older;
    assert.equal(machine.read(spawn), confirmed);
  }
});

test('an approval check cannot overwrite an in-flight or completed decision', async () => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', state: 'pending', binding_hash: 'binding-a' };
  for (const checkFirst of [true, false]) {
    let finishCheck, finishDecision;
    const machine = approvalMachine({
      spawn: () => new Promise(resolve => { finishCheck = resolve; }),
      decision: () => new Promise(resolve => { finishDecision = resolve; }),
    }, () => 'request-a');
    const check = machine.verify(spawn);
    const decision = machine.submit(spawn, 'reject');
    assert.equal((await machine.verify(spawn)).state, 'submitting');
    const respondToCheck = () => finishCheck({ state: 'ready', value: spawn });
    if (checkFirst) {
      respondToCheck();
      assert.equal((await check).state, 'submitting');
    }
    finishDecision({ state: 'ready', value: { ...spawn, state: 'rejected' } });
    const decided = await decision;
    if (!checkFirst) respondToCheck();
    await check;
    assert.equal(machine.read(spawn), decided);
    assert.equal(decided.spawn.state, 'rejected');
  }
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

test('members, tasks, events and approvals render names as text beside intact badges', async t => {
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
      { cursor: 3, kind: 'message', data: { message_id: 'message-a', text: '请检查结果' } },
      { cursor: 4, kind: 'reply', data: { reply_id: 'reply-b', item_id: 'message-a', text: '检查完毕' } },
      { cursor: 5, kind: 'question', data: { work_id: 'question-a', question: '需要复查吗？', worker_id: workerID } },
      { cursor: 6, kind: 'wake', data: { instruction: '等待唤醒' } },
      { cursor: 7, kind: 'reply', data: { work_id: 'reply-c', item_id: 'question-a', text: '请复查', worker_id: workerID } },
      { cursor: 8, kind: 'decision', data: { work_id: 'decision-a', question: '确认范围？' } },
      { cursor: 9, kind: 'blocked', data: { task_id: task.task_id, summary: '等待确认访问权限' } },
      { cursor: 10, kind: 'failed', data: { task_id: task.task_id, reason: '任务执行失败' } },
      { cursor: 11, kind: 'wake', data: { instruction: '请求重新检查', delivery_state: 'failed', delivery_reason: 'host_rejected' } },
    ] },
    '/approvals': { items: [{ spawn_id: 'spawn-a', space_id: space.space_id, worker_id: workerID, state: 'pending',
      binding_hash: 'cd'.repeat(32), cwd: '/fixture/project', tool: 'codex', reason: '检查结果', expires_at: 1000 }] },
  };
  const requests = [];
  let completeDecision, intercept;
  let scrollX = 0, scrollY = 0;
  let pendingPoll, nextTimer = 0;
  const windowEvents = {}, documentEvents = {};
  const document = {
    getElementById: id => get(id), createElement: tag => new Element(tag), createElementNS: (_, tag) => new Element(tag),
    activeElement: null, hidden: false,
    addEventListener: (event, listener) => { documentEvents[event] = listener; },
  };

  // Exercise the browser entry point with text nodes kept distinct from elements.
  class Element {
    constructor(tag) { this.tag = tag; }
    children = [];
    attributes = {};
    dataset = {};
    listeners = {};
    setAttribute(key, value) {
      this.attributes[key] = value;
      if (key === 'data-focus') this.dataset.focus = value;
    }
    append(...children) {
      this.children.push(...children.map(child => child instanceof Element ? child : String(child)));
    }
    replaceChildren(...children) {
      if (this !== document.activeElement && this.contains(document.activeElement)) document.activeElement = null;
      this.children = [];
      this.append(...children);
      if (this.tag === 'main') scrollX = scrollY = 0;
    }
    addEventListener(event, listener) { this.listeners[event] = listener; }
    showModal() { this.open = true; }
    focus() { document.activeElement = this; }
    contains(node) { return [...this.walk()].includes(node); }
    querySelectorAll(selector) {
      assert.equal(selector, '[data-focus]');
      return [...this.walk()].filter(node => node.dataset.focus);
    }
    setSelectionRange(start, end, direction) {
      Object.assign(this, { selectionStart: start, selectionEnd: end, selectionDirection: direction });
    }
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
  const globals = {
    document,
    location,
    addEventListener: (event, listener) => { windowEvents[event] = listener; },
    matchMedia: () => ({ addEventListener() {} }),
    scrollTo(x, y) { scrollX = x; scrollY = y; },
    setTimeout(callback, delay) {
      assert.equal(delay, 2000);
      assert.equal(pendingPoll, undefined);
      pendingPoll = { callback, id: ++nextTimer };
      return nextTimer;
    },
    clearTimeout(id) { if (id === pendingPoll?.id) pendingPoll = undefined; },
    fetch: async (url, options) => {
      if (url === '/workbench/host.json') return response(null, 404);
      const path = url.replace('/v1/collab/workbench', '');
      requests.push({ path, ...options });
      const intercepted = intercept?.(path);
      if (intercepted) return intercepted;
      if (path === '/approvals/spawn-a') return new Promise(resolve => { completeDecision = resolve; });
      const data = paths[path];
      return data ? response(data) : response(null, 404);
    },
  };
  const restore = Object.fromEntries([...Object.keys(globals), 'scrollX', 'scrollY'].map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });
  Object.defineProperties(globalThis, {
    scrollX: { configurable: true, get: () => scrollX },
    scrollY: { configurable: true, get: () => scrollY },
  });
  const settle = () => new Promise(resolve => setImmediate(resolve));
  const poll = async () => {
    const { callback } = pendingPoll;
    pendingPoll = undefined;
    callback();
    await settle();
    assert.ok(pendingPoll);
  };
  const noRefresh = root => assert.ok([...root.walk()].every(element =>
    element.tag !== 'button' || !/刷新|refresh/i.test(element.textContent)));
  const show = async route => {
    location.hash = routeHash({ ...base, ...route });
    if (windowEvents.hashchange) windowEvents.hashchange();
    else await import('./workbench.js?member-rendering');
    await settle();
    noRefresh(get('main'));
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

    const entryWith = body => timeline.find(element => classIs(element, 'entry') && element.textContent.includes(body));
    await t.test('user messages and replies use right-side bubbles, Router and Worker messages use left-side bubbles', () => {
      for (const body of ['请检查结果', '用户回复']) {
        assert.ok(classIs(entryWith(body), 'chat-bubble') && classIs(entryWith(body), 'chat-user'));
      }
      for (const body of ['检查完毕', '需要复查吗？', '请复查', '确认范围？']) {
        assert.ok(classIs(entryWith(body), 'chat-bubble') && classIs(entryWith(body), 'chat-agent'));
      }
      assert.ok(entryWith('检查完毕').textContent.includes('Router 回复'));
      assert.ok(entryWith('需要复查吗？').textContent.includes('已回复'));
      assert.ok([...entryWith('确认范围？').walk()].some(element => element.tag === 'textarea'));
    });
    await t.test('blocked, failed and delivery failure entries show their details by default', () => {
      for (const [body, title] of [
        ['等待确认访问权限', '任务受阻'],
        ['任务执行失败', '失败记录'],
        ['请求重新检查', 'Router 唤醒请求'],
      ]) {
        const entry = entryWith(body);
        assert.ok(classIs(entry, 'chat-agent') && classIs(entry, 'chat-bubble') && !classIs(entry, 'chat-system'));
        assert.ok(entry.children.some(element => element.textContent === title));
        assert.ok(entry.children.some(element => element.tag === 'p' && element.textContent === body));
      }
      const taskLink = entryWith('等待确认访问权限').children.find(element => element.tag === 'a' && element.textContent === '查看任务');
      assert.equal(taskLink?.attributes.href, routeHash({ ...base, tab: 'router', view: 'tasks', item: task.task_id }));
      const delivery = entryWith('请求重新检查').children;
      assert.ok(delivery.some(element => classIs(element, 'badge') && element.textContent === '投递失败'));
      assert.ok(delivery.some(element => element.tag === 'p' && element.textContent === '宿主拒绝投递'));
    });
    await t.test('wake and member activity use collapsed system notices with accessible details', () => {
      const activity = timeline.find(element => classIs(element, 'chat-system') && element.textContent.includes('任务进展'));
      for (const entry of [entryWith('等待唤醒'), activity]) {
        assert.ok(classIs(entry, 'chat-system') && !classIs(entry, 'chat-bubble') && !classIs(entry, 'card'));
        const [details] = entry.children;
        assert.equal(details.tag, 'details');
        assert.equal(details.open, false);
        assert.equal(details.children[0].tag, 'summary');
      }
      assert.ok(activity.children[0].children[0].textContent.includes(name));
    });
    await t.test('approval card retains binding, decision controls, failure and status lookup', async () => {
      const approval = () => [...get('main').walk()].find(element => classIs(element, 'approval'));
      const control = action => [...approval().walk()].find(element => element.attributes['data-focus'] === 'approval:spawn-a:' + action);
      const spawn = paths['/approvals'].items[0];
      for (const value of ['待审批', spawn.binding_hash, spawn.cwd, spawn.tool, spawn.reason, '期限']) {
        assert.ok(approval().textContent.includes(value));
      }
      assert.equal(control('reject').textContent, '拒绝');
      assert.equal(control('verify').textContent, '回查状态');
      const approve = control('approve').listeners.click();
      assert.ok(approval().textContent.includes('正在提交'));
      for (const action of ['approve', 'reject', 'verify']) assert.equal(control(action), undefined);
      const request = requests.at(-1);
      assert.equal(request.path, '/approvals/spawn-a');
      assert.equal(request.method, 'POST');
      const posted = JSON.parse(request.body);
      assert.ok(posted.request_id);
      assert.deepEqual(posted, { request_id: posted.request_id, decision: 'approve', binding_hash: spawn.binding_hash });
      completeDecision(response(null, 503));
      await approve;
      assert.ok(approval().textContent.includes('读取失败'));
      assert.equal(control('approve').textContent, '重试批准');
      assert.equal(control('reject'), undefined);
      paths['/spaces/space-a/spawns/spawn-a'] = { ...spawn, state: 'approved', launch_state: 'started' };
      await control('verify').listeners.click();
      assert.equal(requests.at(-1).path, '/spaces/space-a/spawns/spawn-a');
      assert.equal(requests.at(-1).method, 'GET');
      assert.ok(approval().textContent.includes('已批准'));
      assert.ok(approval().textContent.includes('已启动'));
      assert.equal(control('approve'), undefined);
    });

    await t.test('historical approvals stop polling after confirmation and slow checks leave the stream responsive', async () => {
      const log = paths['/spaces/space-a/log?after=0'].items;
      const outcomes = {
        'spawn-a': { state: 'approved', launch_state: 'started', worker_id: workerID },
        'spawn-failed': { state: 'approved', launch_state: 'failed' },
        'spawn-rejected': { state: 'rejected' },
        'spawn-denied': { state: 'denied' },
        'spawn-expired': { state: 'expired' },
        'spawn-ticket': { state: 'approved', launch_state: 'not_started', ticket_state: 'expired' },
        'spawn-slow': { state: 'approved', launch_state: 'claimed' },
      };
      const spawnPath = id => '/spaces/space-a/spawns/' + id;
      const count = id => requests.filter(request => request.path === spawnPath(id)).length;
      for (const [id, outcome] of Object.entries(outcomes)) {
        log.push({ cursor: log.length + 1, kind: 'spawn', data: { spawn_id: id } });
        paths[spawnPath(id)] = { ...outcome, spawn_id: id, space_id: space.space_id };
      }
      paths['/approvals'].items = [];
      await poll();
      for (const id of Object.keys(outcomes)) assert.equal(count(id), 1, id);

      let finishSlow;
      intercept = path => path === spawnPath('spawn-slow') && new Promise(resolve => { finishSlow = resolve; });
      log.push({ cursor: log.length + 1, kind: 'message', data: { text: '审批回查期间的新消息' } });
      await poll();
      assert.equal(typeof finishSlow, 'function');
      assert.match(get('main').textContent, /审批回查期间的新消息/);
      assert.match(get('main').textContent, /已认领，等待启动证据/);
      await poll();
      assert.equal(count('spawn-slow'), 2);
      for (const id of Object.keys(outcomes).filter(id => id !== 'spawn-slow')) assert.equal(count(id), 1, id);
      finishSlow(response({ ...paths[spawnPath('spawn-slow')], launch_state: 'started', worker_id: workerID, reason: '回查完成' }));
      await settle();
      assert.match(get('main').textContent, /回查完成/);
      await poll();
      assert.equal(count('spawn-slow'), 2);
      intercept = undefined;

      const verify = [...get('main').walk()].find(element => element.dataset.focus === 'approval:spawn-a:verify');
      await verify.listeners.click();
      assert.equal(count('spawn-a'), 2);

      const lateID = 'spawn-late';
      log.push({ cursor: log.length + 1, kind: 'spawn', data: { spawn_id: lateID } });
      let finishLate;
      intercept = path => path === spawnPath(lateID) && new Promise(resolve => { finishLate = resolve; });
      await poll();
      const lateRequest = requests.findLast(request => request.path === spawnPath(lateID));
      assert.equal(lateRequest.signal.aborted, false);
      await show({ tab: 'members' });
      assert.equal(lateRequest.signal.aborted, true);
      finishLate(response({ spawn_id: lateID, space_id: space.space_id, state: 'approved', launch_state: 'started',
        reason: '切换视图后晚到的审批' }));
      await settle();
      intercept = undefined;
      paths[spawnPath(lateID)] = { spawn_id: lateID, space_id: space.space_id, state: 'expired' };
      await show({ tab: 'router' });
      assert.equal(count(lateID), 2);
      assert.doesNotMatch(get('main').textContent, /切换视图后晚到的审批/);
    });

    await t.test('historical approvals keep polling after started without a worker', async () => {
      const log = paths['/spaces/space-a/log?after=0'].items;
      const outcomes = [
        ['started', { worker_id: workerID }, '已启动', 2],
        ['bound', { worker_id: workerID }, name, 2],
        ['failed', {}, '启动失败', 2],
        ['unknown', {}, '已批准，启动结果未知', 3],
      ];
      for (const [launchState] of outcomes) {
        const id = 'spawn-transition-' + launchState;
        log.push({ cursor: log.length + 1, kind: 'spawn', data: { spawn_id: id } });
        paths['/spaces/space-a/spawns/' + id] = {
          spawn_id: id, space_id: space.space_id, state: 'approved', launch_state: 'started',
        };
      }
      const count = path => requests.filter(request => request.method === 'GET' && request.path === path).length;
      await poll();
      for (const [launchState, fields] of outcomes) {
        const path = '/spaces/space-a/spawns/spawn-transition-' + launchState;
        assert.equal(count(path), 1, launchState);
        paths[path] = { ...paths[path], launch_state: launchState, ...fields };
      }
      await poll();
      for (const [launchState, fields, label] of outcomes) {
        const id = 'spawn-transition-' + launchState;
        assert.equal(count('/spaces/space-a/spawns/' + id), 2, launchState);
        const card = [...get('main').walk()].find(element => classIs(element, 'approval') &&
          [...element.walk()].some(control => control.dataset.focus === 'approval:' + id + ':verify'));
        assert.ok(card?.textContent.includes(label), launchState);
        if (fields.worker_id) assert.ok(card.textContent.includes(name), launchState);
      }
      await poll();
      for (const [launchState, , , expectedCount] of outcomes) {
        assert.equal(count('/spaces/space-a/spawns/spawn-transition-' + launchState), expectedCount, launchState);
      }
    });

    await t.test('polling synchronizes every view without interrupting editing or reading', async () => {
      await show({ tab: 'router' });
      const editor = () => [...get('main').walk()].find(element => element.tag === 'textarea');
      const draft = editor();
      draft.focus();
      draft.value = '正在写的草稿';
      draft.setSelectionRange(1, 4, 'backward');
      draft.scrollTop = 12;
      draft.listeners.input();
      scrollX = 7;
      scrollY = 320;
      draft.listeners.compositionstart();
      paths['/spaces/space-a/log?after=0'].items.push({
        cursor: 9, kind: 'message', data: { message_id: 'message-b', text: '后台收到的新消息' },
      });
      paths['/approvals'].items.push({ space_id: space.space_id, spawn_id: 'spawn-b', state: 'pending', reason: '后台收到的申请' });
      await poll();
      assert.equal(document.activeElement, draft);
      draft.listeners.compositionend();
      await settle();
      assert.match(get('main').textContent, /后台收到的新消息/);
      assert.match(get('main').textContent, /后台收到的申请/);
      assert.equal(document.activeElement, editor());
      assert.equal(editor().value, '正在写的草稿');
      assert.deepEqual([editor().selectionStart, editor().selectionEnd, editor().selectionDirection], [1, 4, 'backward']);
      assert.deepEqual([editor().scrollTop, scrollX, scrollY], [12, 7, 320]);
      const unchanged = editor();
      await poll();
      assert.equal(editor(), unchanged);

      for (const [route, change, expected] of [
        [{ tab: 'router', view: 'tasks', item: task.task_id }, () => { task.instruction = '新任务说明'; }, '新任务说明'],
        [{ tab: 'members', item: workerID }, () => { worker.session_name = '新成员名称'; }, '新成员名称'],
        [{ tab: 'library' }, () => { paths['/spaces/space-a/artifacts'].artifacts.push({ task_id: task.task_id, artifact_id: 'new-artifact' }); }, 'new-artifact'],
      ]) {
        paths['/spaces/space-a/artifacts'] ??= { artifacts: [] };
        const elements = await show(route);
        const link = elements.find(element => element.tag === 'a');
        link?.focus();
        scrollY = 260;
        change();
        await poll();
        assert.ok(get('main').textContent.includes(expected), expected + ' in ' + get('main').textContent);
        assert.equal(scrollY, 260);
        if (link) assert.equal(document.activeElement.dataset.focus, link.dataset.focus);
        noRefresh(get('main'));
      }

      await show({ tab: 'router' });
      const resumed = editor();
      assert.equal(resumed.value, '正在写的草稿');
      resumed.focus();
      const log = paths['/spaces/space-a/log?after=0'];
      intercept = path => path.endsWith('/log?after=0') && response(null, 503);
      await poll();
      assert.match(get('main').textContent, /同步失败/);
      assert.equal(document.activeElement, editor());
      assert.equal(editor().value, '正在写的草稿');
      intercept = undefined;
      await poll();
      assert.doesNotMatch(get('main').textContent, /同步失败/);

      let resolveLate;
      intercept = path => path.endsWith('/log?after=0') && new Promise(resolve => { resolveLate = resolve; });
      const { callback } = pendingPoll;
      pendingPoll = undefined;
      callback();
      await settle();
      const inFlight = requests.findLast(request => request.path.endsWith('/log?after=0'));
      assert.equal(inFlight.signal.aborted, false);
      document.hidden = true;
      documentEvents.visibilitychange();
      assert.equal(pendingPoll, undefined);
      assert.equal(inFlight.signal.aborted, true);
      intercept = undefined;
      resolveLate(response({ items: [...log.items, { cursor: 10, kind: 'message', data: { text: '隐藏后晚到的数据' } }] }));
      await settle();
      assert.doesNotMatch(get('main').textContent, /隐藏后晚到的数据/);
      assert.equal(pendingPoll, undefined);
      document.hidden = false;
      documentEvents.visibilitychange();
      await settle();
      assert.ok(pendingPoll);
      windowEvents.pagehide();
      assert.equal(pendingPoll, undefined);
      windowEvents.pageshow({ persisted: true });
      await settle();
      assert.ok(pendingPoll);
    });

    await t.test('the project switch opens a dialog with a link to each project', async () => {
      paths['/spaces'].items.push({ space_id: 'space-b', project_id: 'space-b', goal: '另一个项目' });
      await poll();
      get('projects').listeners.click();
      const content = get('layer-content');
      assert.equal(get('layer').open, true);
      noRefresh(content);
      const links = [...content.walk()].filter(element => element.tag === 'a');
      assert.deepEqual(links.map(link => [link.textContent, link.attributes.href]), [
        ['project', routeHash(base)],
        ['另一个项目', routeHash({ ...base, projectId: 'space-b' })],
      ]);
    });

    delete worker.session_name;
    const legacy = await show({ tab: 'members' });
    assert.equal(legacy.find(element => classIs(element, 'member-name')).textContent, '成员 #ababab');
  } finally {
    windowEvents.pagehide?.();
    for (const [key, descriptor] of Object.entries(restore)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  }

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.chat-user\s*\{[^}]*justify-self:\s*end;/);
  assert.match(css, /\.chat-agent\s*\{[^}]*justify-self:\s*start;/);
  assert.match(css, /\.chat-system\s*\{[^}]*justify-self:\s*center;/);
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
