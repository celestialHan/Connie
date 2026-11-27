import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { approvalMachine, approvalPhase, completionNote, createAPI, memberMode, memberName, listState, loadView, parseRoute, requestGate, returnRoute, routeHash, startWorkbench } from './workbench.js';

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

// A minimal DOM that blurs a focused node when it is detached, including on moves.
class TestNode extends EventTarget {
  childNodes = [];
  attributes = new Map();
  dataset = {};
  value = '';
  parentNode = null;
  scrollTop = 0;
  clientHeight = 200;

  constructor(name, doc, data = '') {
    super();
    this.localName = name;
    this.nodeName = name;
    this.ownerDocument = doc;
    this.data = data;
  }

  get firstChild() { return this.childNodes[0] ?? null; }
  get nextSibling() {
    const siblings = this.parentNode?.childNodes;
    return siblings?.[siblings.indexOf(this) + 1] ?? null;
  }
  get className() { return this.attributes.get('class'); }
  get scrollHeight() { return (this.baseScrollHeight ?? 1000) + this.querySelectorAll('article').length * 100; }
  get open() { return this.attributes.has('open'); }
  set open(value) { if (value) this.setAttribute('open', ''); else this.attributes.delete('open'); }
  get textContent() { return this.data + this.childNodes.map(node => node.textContent).join(''); }
  set textContent(value) { this.replaceChildren(value); }

  setAttribute(name, value) {
    this.attributes.set(name, value);
    if (name === 'data-focus') this.dataset.focus = value;
    if (name === 'data-poll-key') this.dataset.pollKey = value;
    if (name === 'value') this.value = value;
  }

  contains(node) {
    return !!node && (node === this || this.childNodes.some(child => child.contains(node)));
  }

  insertBefore(node, position) {
    node.remove();
    const index = position ? this.childNodes.indexOf(position) : this.childNodes.length;
    assert.ok(index >= 0);
    this.childNodes.splice(index, 0, node);
    node.parentNode = this;
  }

  remove() {
    if (!this.parentNode) return;
    if (this.contains(this.ownerDocument.activeElement)) this.ownerDocument.activeElement = null;
    this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }

  append(...nodes) {
    for (const node of nodes) this.insertBefore(node instanceof TestNode ? node :
      new TestNode('#text', this.ownerDocument, String(node)), null);
  }

  replaceChildren(...nodes) {
    for (const node of [...this.childNodes]) node.remove();
    this.append(...nodes);
  }

  isEqualNode(other) {
    return this.nodeName === other.nodeName && this.data === other.data &&
      this.attributes.size === other.attributes.size &&
      [...this.attributes].every(([key, value]) => other.attributes.get(key) === value) &&
      this.childNodes.length === other.childNodes.length &&
      this.childNodes.every((node, index) => node.isEqualNode(other.childNodes[index]));
  }

  querySelectorAll(selector) {
    return this.childNodes.flatMap(node => [
      ...(node.localName === selector || selector === '[data-focus]' && node.dataset.focus ? [node] : []),
      ...node.querySelectorAll(selector),
    ]);
  }

  focus() { this.ownerDocument.activeElement = this; }
  setSelectionRange(start, end) { [this.selectionStart, this.selectionEnd] = [start, end]; }
  showModal() { this.open = true; }
  close() { this.open = false; this.dispatchEvent(new Event('close')); }
}

const flush = () => new Promise(resolve => setImmediate(resolve));
const deferred = () => Promise.withResolvers();

async function workbench(t, { fetch, hash = routeHash(base) } = {}) {
  const doc = new EventTarget(), window = new EventTarget();
  const ids = Object.fromEntries(['main', 'layer', 'layer-title', 'layer-content', 'server-name',
    'project-name', 'nav', 'projects', 'menu', 'help', 'close', 'announcement'].map(id => [id, new TestNode(id, doc)]));
  doc.createElement = name => new TestNode(name, doc);
  doc.createElementNS = (_ns, name) => doc.createElement(name);
  doc.getElementById = id => ids[id];
  doc.scrollingElement = new TestNode('html', doc);
  doc.scrollingElement.append(ids.main);
  doc.visibilityState = 'visible';
  const location = { origin: serverId, host: new URL(serverId).host, hash };
  const globals = {
    document: doc, location, history: { replaceState: (_state, _title, hash) => { location.hash = hash; } },
    addEventListener: window.addEventListener.bind(window), removeEventListener: window.removeEventListener.bind(window),
    matchMedia: () => new EventTarget(), scrollTo: (_x, y) => { doc.scrollingElement.scrollTop = y; },
  };
  for (const [key, value] of Object.entries(globals)) {
    const prior = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { configurable: true, value });
    t.after(() => prior ? Object.defineProperty(globalThis, key, prior) : delete globalThis[key]);
  }
  const timers = new Map();
  const calls = [];
  const log = [{ cursor: 1, kind: 'question', data: { work_id: 'item-a', question: '问题' } }];
  let timerID = 0, clock = 0;
  startWorkbench({
    now: () => clock,
    setTimer: (callback, delay) => { timers.set(++timerID, { callback, delay }); return timerID; },
    clearTimer: id => timers.delete(id),
    fetcher: async (url, options) => {
      const path = url.replace('/v1/collab/workbench', '');
      calls.push({ path, options });
      const items = {
        '/spaces': { items: [{ project_id: 'space-a', goal: '项目 A' }, { project_id: 'space-b', goal: '项目 B' }] },
        '/spaces/space-a': { space: { state: 'running' }, tasks: [] },
        '/spaces/space-b': { space: { state: 'running' }, tasks: [] },
        '/spaces/space-a/log?after=0': { items: log },
        '/spaces/space-b/log?after=0': { items: [{ cursor: 2, kind: 'message', data: { text: '空间 B' } }] },
        '/spaces/space-a/workers': { workers: [] },
        '/spaces/space-b/workers': { workers: [] },
        '/approvals': { items: [] },
      };
      return await fetch?.(path, options) ?? response(items[path] ?? {});
    },
  });
  await flush();
  return {
    doc, window, ids, calls, log, location,
    advance: ms => { clock += ms; },
    delays: () => [...timers.values()].map(timer => timer.delay),
    tick: async (delay = 3000) => {
      assert.deepEqual([...timers.values()].map(timer => timer.delay), [delay]);
      const [id, timer] = timers.entries().next().value;
      timers.delete(id);
      clock += timer.delay;
      void timer.callback();
      await flush();
    },
    visibility: async hidden => {
      doc.hidden = hidden;
      doc.visibilityState = hidden ? 'hidden' : 'visible';
      doc.dispatchEvent(new Event('visibilitychange'));
      await flush();
    },
  };
}

test('polling is serial and pauses on visibility changes even with a slow fetch', async t => {
  let slow;
  const wb = await workbench(t, { fetch: path => path === '/spaces' ? slow?.promise : undefined });
  const initial = wb.calls.length;
  slow = deferred();
  await wb.tick();
  assert.equal(wb.calls.length, initial + 1);
  assert.deepEqual(wb.delays(), []);
  await wb.visibility(true);
  assert.equal(wb.calls.at(-1).options.signal.aborted, true);
  assert.deepEqual(wb.delays(), []);
  await wb.visibility(false);
  assert.equal(wb.calls.length, initial + 1);
  const request = slow;
  slow = undefined;
  request.resolve(response({ items: projects }));
  await flush();
  assert.equal(wb.calls.length, initial + 6);
  assert.deepEqual(wb.delays(), [3000]);
  await wb.visibility(true);
  assert.deepEqual(wb.delays(), []);
  const count = wb.calls.length;
  await wb.visibility(false);
  assert.equal(wb.calls.length, count + 5);
  assert.deepEqual(wb.delays(), [3000]);
});

test('silent updates preserve DOM, draft selection, expanded events, the dialog and scroll', async t => {
  const { doc, ids, log, tick } = await workbench(t);
  const main = ids.main;
  const [area] = main.querySelectorAll('textarea');
  const [entry] = main.querySelectorAll('article');
  const [details] = main.querySelectorAll('details');
  area.value = '还在编辑';
  area.dispatchEvent(new Event('input'));
  area.focus();
  area.setSelectionRange(1, 3);
  details.open = true;
  details.dispatchEvent(new Event('toggle'));
  doc.scrollingElement.scrollTop = 215;
  await tick();
  assert.equal(main.querySelectorAll('article')[0], entry);
  log[0].data.question = '更新的问题';
  log.unshift({ cursor: 0, kind: 'message', data: { text: '新记录' } });
  await tick();
  assert.match(main.textContent, /更新的问题/);
  assert.equal(main.querySelectorAll('textarea')[0], area);
  assert.equal(doc.activeElement, area);
  assert.equal(area.value, '还在编辑');
  assert.deepEqual([area.selectionStart, area.selectionEnd], [1, 3]);
  assert.equal(main.querySelectorAll('details')[1], details);
  assert.equal(details.open, true);
  assert.equal(doc.scrollingElement.scrollTop, 215);
  ids.projects.dispatchEvent(new Event('click'));
  const layerContent = ids['layer-content'].firstChild;
  doc.scrollingElement.scrollTop = doc.scrollingElement.scrollHeight - doc.scrollingElement.clientHeight;
  log.push({ cursor: 2, kind: 'message', data: { text: '更新到底部' } });
  await tick();
  assert.equal(ids.layer.open, true);
  assert.equal(ids['layer-content'].firstChild, layerContent);
  assert.equal(doc.scrollingElement.scrollTop, doc.scrollingElement.scrollHeight - doc.scrollingElement.clientHeight);
});

test('a write interrupts an in-flight poll and foreground catch-up waits for the write', async t => {
  let read, post;
  const wb = await workbench(t, { fetch: (path, options) => {
    if (options.method === 'POST') return post.promise;
    if (path === '/spaces') return read?.promise;
  } });
  const form = wb.ids.main.querySelectorAll('form').at(-1);
  const [area] = form.querySelectorAll('textarea');
  area.value = '发送内容';
  area.dispatchEvent(new Event('input'));
  read = deferred();
  post = deferred();
  await wb.tick();
  const signal = wb.calls.at(-1).options.signal;
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(wb.calls.at(-1).options.method, 'POST');
  assert.equal(signal.aborted, true);
  const request = read;
  read = undefined;
  request.resolve(response({ items: projects }));
  await wb.visibility(true);
  const count = wb.calls.length;
  await wb.visibility(false);
  assert.equal(wb.calls.length, count);
  assert.deepEqual(wb.delays(), []);
  post.resolve(response({ message_id: 'message-a', space_id: 'space-a' }));
  await flush();
  assert.deepEqual(wb.delays(), [3000]);
});

test('failed polls back off to 15 seconds, preserve the view, and reset on success', async t => {
  let fail;
  const wb = await workbench(t, { fetch: path => path === fail ? response({}, 503) : undefined });
  const [status, page] = wb.ids.main.childNodes;
  for (const [path, wait, next] of [
    ['/spaces', 3000, 6000], ['/spaces/space-a/log?after=0', 6000, 12000],
    ['/spaces', 12000, 15000], ['/spaces', 15000, 15000],
  ]) {
    fail = path;
    await wb.tick(wait);
    assert.deepEqual(wb.delays(), [next]);
    assert.equal(wb.ids.main.childNodes[1], page);
    assert.match(status.textContent, /上次快照/);
    assert.doesNotMatch(page.textContent, /读取失败/);
  }
  fail = undefined;
  const count = wb.calls.length;
  for (const remaining of [14000, 13000, 12000]) {
    await wb.visibility(true);
    assert.deepEqual(wb.delays(), []);
    wb.advance(1000);
    await wb.visibility(false);
    assert.equal(wb.calls.length, count);
    assert.deepEqual(wb.delays(), [remaining]);
  }
  await wb.tick(12000);
  assert.deepEqual(wb.delays(), [3000]);
  assert.equal(status.textContent, '');
  assert.equal(status.hidden, true);
});

test('beforeunload clears the polling timer and listeners', async t => {
  const wb = await workbench(t);
  const calls = wb.calls.length;
  assert.deepEqual(wb.delays(), [3000]);
  wb.window.dispatchEvent(new Event('beforeunload'));
  assert.deepEqual(wb.delays(), []);
  await wb.visibility(false);
  wb.window.dispatchEvent(new Event('pageshow'));
  wb.window.dispatchEvent(new Event('hashchange'));
  await flush();
  assert.equal(wb.calls.length, calls);
  assert.deepEqual(wb.delays(), []);
});

for (const unload of [false, true]) {
  test('bfcache restoration reads immediately and keeps routing' + (unload ? ' after beforeunload' : ''), async t => {
    const wb = await workbench(t);
    const calls = wb.calls.length;
    const persisted = type => Object.assign(new Event(type), { persisted: true });
    if (unload) wb.window.dispatchEvent(new Event('beforeunload'));
    wb.window.dispatchEvent(persisted('pagehide'));
    await wb.visibility(false);
    assert.equal(wb.calls.length, calls);
    assert.deepEqual(wb.delays(), []);
    wb.log.push({ cursor: 2, kind: 'message', data: { text: '恢复后的新消息' } });
    wb.window.dispatchEvent(persisted('pageshow'));
    await flush();
    assert.equal(wb.calls.length, calls + 5);
    assert.match(wb.ids.main.textContent, /恢复后的新消息/);
    assert.deepEqual(wb.delays(), [3000]);
    wb.location.hash = routeHash({ ...base, projectId: 'space-b' });
    wb.window.dispatchEvent(new Event('hashchange'));
    await flush();
    assert.match(wb.ids.main.textContent, /空间 B/);
  });
}

test('poll refreshes the active task detail and drops results after switching projects', async t => {
  let summary = '原任务详情', pending;
  const hash = routeHash({ ...base, view: 'tasks', item: 'task-a' });
  const wb = await workbench(t, { hash, fetch: path => {
    if (path === '/spaces/space-a/tasks') return response({ items: [{ task_id: 'task-a', instruction: '任务 A' }] });
    if (path === '/spaces/space-a/tasks/task-a') {
      return pending?.promise ?? response({ task: { task_id: 'task-a' }, artifacts: [], result: { summary } });
    }
  } });
  assert.match(wb.ids.main.textContent, /原任务详情/);
  summary = '新任务详情';
  await wb.tick();
  assert.match(wb.ids.main.textContent, /新任务详情/);
  pending = deferred();
  await wb.tick();
  wb.location.hash = routeHash({ ...base, projectId: 'space-b' });
  wb.window.dispatchEvent(new Event('hashchange'));
  await flush();
  assert.match(wb.ids.main.textContent, /空间 B/);
  pending.resolve(response({ task: { task_id: 'task-a' }, artifacts: [], result: { summary: '旧项目晚到' } }));
  await flush();
  assert.match(wb.ids.main.textContent, /空间 B/);
  assert.doesNotMatch(wb.ids.main.textContent, /旧项目晚到/);
  assert.deepEqual(wb.delays(), [3000]);
});

test('poll rereads historical approvals and displays ticket expiry before launch status', async t => {
  let ticket_state = 'consumed';
  const wb = await workbench(t, { fetch: path => {
    if (path === '/spaces/space-a/log?after=0') {
      return response({ items: [{ cursor: 1, kind: 'spawn', data: { spawn_id: 'spawn-a' } }] });
    }
    if (path === '/spaces/space-a/spawns/spawn-a') {
      return response({ spawn_id: 'spawn-a', space_id: 'space-a', state: 'approved', launch_state: 'started', ticket_state });
    }
  } });
  assert.match(wb.ids.main.textContent, /已启动/);
  ticket_state = 'expired';
  await wb.tick();
  assert.match(wb.ids.main.textContent, /Worker 启动申请已过期/);
});

test('removing a drafted reply refreshes the timeline and unacted approval expiry', async t => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', binding_hash: 'binding-a', state: 'pending' };
  let expired = false;
  const wb = await workbench(t, { fetch: path => {
    if (path === '/approvals') return response({ items: expired ? [] : [spawn] });
    if (path === '/spaces/space-a/spawns/spawn-a') return response({ ...spawn, ticket_state: 'expired' });
  } });
  const main = wb.ids.main;
  const [reply, message] = main.querySelectorAll('textarea');
  reply.value = '仍在编辑的回复';
  reply.dispatchEvent(new Event('input'));
  reply.focus();
  const buttons = () => main.querySelectorAll('button').map(button => button.textContent);
  assert.ok(buttons().includes('批准'));
  assert.ok(buttons().includes('拒绝'));
  assert.equal(wb.calls.some(call => call.path.includes('/spawns/')), false);

  expired = true;
  wb.log.splice(0, 1, { cursor: 2, kind: 'message', data: { text: '下一轮的新记录' } });
  await wb.tick();
  assert.deepEqual(main.querySelectorAll('textarea'), [message]);
  assert.equal(main.contains(reply), false);
  assert.match(main.textContent, /下一轮的新记录/);
  assert.match(main.textContent, /Worker 启动申请已过期/);
  assert.ok(!buttons().includes('批准') && !buttons().includes('拒绝'));
  assert.equal(wb.calls.filter(call => call.path.endsWith('/spawns/spawn-a')).length, 1);
  assert.ok(wb.calls.every(call => call.options.method !== 'POST'));
});

test('network and auth failures show a safe stale status until a complete poll succeeds', async t => {
  let fail;
  const secret = 'private-credential';
  const wb = await workbench(t, { fetch: path => {
    if (fail === 'network' && path.endsWith('/log?after=0')) throw new Error(secret);
    if (fail === 401 && path === '/spaces') return response({ error: secret }, fail);
    if (fail === 403 && path === '/approvals') return response({ error: secret }, fail);
  } });
  const [status, page] = wb.ids.main.childNodes;
  const [reply] = page.querySelectorAll('textarea');
  for (const [failure, wait, message] of [
    ['network', 3000, /自动刷新受阻.*上次快照/],
    [401, 6000, /访问受限.*上次快照/],
    [403, 12000, /访问受限.*上次快照/],
  ]) {
    fail = failure;
    await wb.tick(wait);
    assert.equal(wb.ids.main.childNodes[1], page);
    assert.equal(page.querySelectorAll('textarea')[0], reply);
    assert.equal(status.hidden, false);
    assert.match(status.textContent, message);
    assert.ok(!wb.ids.main.textContent.includes(secret));
  }
  fail = undefined;
  wb.log[0].data.question = '恢复后的问题';
  await wb.tick(15000);
  assert.equal(status.hidden, true);
  assert.equal(status.textContent, '');
  assert.match(wb.ids.main.textContent, /恢复后的问题/);
});

test('a timeline that initially fits in the viewport does not jump when it starts overflowing', async t => {
  const wb = await workbench(t);
  const scroll = wb.doc.scrollingElement;
  scroll.baseScrollHeight = 50;
  assert.ok(scroll.scrollHeight < scroll.clientHeight);
  wb.log.push({ cursor: 2, kind: 'message', data: { text: '新增记录' } });
  await wb.tick();
  assert.ok(scroll.scrollHeight > scroll.clientHeight);
  assert.match(wb.ids.main.textContent, /新增记录/);
  assert.equal(scroll.scrollTop, 0);
});

test('task list status changes retain focus on the same task even when reordered', async t => {
  const first = { task_id: 'task-a', instruction: '任务 A', state: 'running' };
  const second = { task_id: 'task-b', instruction: '任务 B', state: 'running' };
  let items = [first, second];
  const wb = await workbench(t, { hash: routeHash({ ...base, view: 'tasks' }),
    fetch: path => path === '/spaces/space-a/tasks' ? response({ items }) : undefined });
  const [link] = wb.ids.main.querySelectorAll('a').filter(node => node.className === 'action list-link');
  link.focus();
  items = [second, { ...first, state: 'succeeded' }];
  await wb.tick();
  assert.equal(wb.doc.activeElement, link);
  assert.equal(wb.ids.main.querySelectorAll('a').filter(node => node.className === 'action list-link')[1], link);
  assert.match(link.textContent, /已完成/);
});

test('a silent render exception is caught and the next poll retries', async t => {
  const wb = await workbench(t);
  const createElement = wb.doc.createElement;
  wb.doc.createElement = name => {
    if (name === 'article') throw new Error('render failed');
    return createElement(name);
  };
  await wb.tick();
  assert.deepEqual(wb.delays(), [6000]);
  assert.match(wb.ids.main.textContent, /自动刷新受阻/);
  wb.doc.createElement = createElement;
  await wb.tick(6000);
  assert.deepEqual(wb.delays(), [3000]);
  assert.doesNotMatch(wb.ids.main.textContent, /自动刷新受阻/);
});

test('silent polls keep member names, cooperative badges and reply delivery state', async t => {
  const workerID = 'ab'.repeat(32);
  const worker = { worker_id: workerID, session_name: '主会话', activity_state: 'online',
    attach_mode: 'cooperative', state: 'attached' };
  const items = [{ cursor: 1, kind: 'reply', data: { reply_id: 'reply-a', text: '用户回复',
    worker_id: workerID, delivery_state: 'read' } }];
  const wb = await workbench(t, { fetch: path => {
    if (path.endsWith('/workers')) return response({ workers: [worker] });
    if (path.includes('/log?after=')) return response({ items });
  } });
  assert.match(wb.ids.main.textContent, /主会话/);
  assert.match(wb.ids.main.textContent, /成员已确认接收/);
  assert.doesNotMatch(wb.ids.main.textContent, /自动刷新受阻/);
  await wb.tick();
  assert.match(wb.ids.main.textContent, /主会话/);
  assert.match(wb.ids.main.textContent, /成员已确认接收/);
  wb.location.hash = routeHash({ ...base, tab: 'members' });
  wb.window.dispatchEvent(new Event('hashchange'));
  await flush();
  assert.match(wb.ids.main.textContent, /主会话/);
  assert.match(wb.ids.main.textContent, /自主协作 · cooperative/);
  await wb.tick();
  assert.match(wb.ids.main.textContent, /主会话/);
  assert.match(wb.ids.main.textContent, /自主协作 · cooperative/);
  assert.doesNotMatch(wb.ids.main.textContent, /自动刷新受阻/);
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
    contains(node) { return !!node && (node === this || this.children.some(child => child instanceof Element && child.contains(node))); }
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
    document: { getElementById: get, createElement: tag => new Element(tag), createElementNS: (_, tag) => new Element(tag),
      addEventListener() {}, removeEventListener() {}, visibilityState: 'visible' },
    location,
    addEventListener: (type, listener) => { if (type === 'hashchange') navigate = listener; },
    removeEventListener() {},
    setTimeout() { return 0; },
    clearTimeout() {},
    matchMedia: () => ({ addEventListener() {}, removeEventListener() {} }),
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
