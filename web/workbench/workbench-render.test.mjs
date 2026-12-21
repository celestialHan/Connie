import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { completionNote, createAPI, memberName, routeHash, routeState, startWorkbench } from '../workbench.js';
import { serverId, projects, base, parse, response, workbench } from './test-helpers.mjs';

test('member rail, dual tabs, PMO conversation, tasks, events and approvals render safely', async t => {
  const workerID = 'ab'.repeat(32);
  const name = '<img src=x onerror=alert(1)>' + '长会话'.repeat(30);
  const userName = '<script>user</script>张工';
  const task = { task_id: 'task-a', worker_id: workerID, instruction: 'review', execution_mode: 'cooperative',
    completion_basis: 'self_report', self_reported_finished: true, result_received: true };
  const worker = { worker_id: workerID, session_name: name, display_name: userName, tool: 'codex',
    activity_state: 'offline', attach_mode: 'cooperative', state: 'attached', last_seen_at: 5 };
  const space = { space_id: 'space-a', project_id: 'space-a', name: 'project' };
  const messageTime = Date.UTC(2026, 11, 1, 8, 44, 8);
  const paths = {
    '/spaces': { items: [space] },
    '/spaces/space-a': { space, tasks: [task] },
    '/spaces/space-a/workers': { workers: [worker] },
    '/spaces/space-a/tasks': { items: [task] },
    '/spaces/space-a/tasks/task-a': {
      task,
      artifacts: [{ artifact_id: 'report.md', task_id: 'task-a', type: 'text/markdown', size: 128, hash: 'ef'.repeat(32), published: true }],
      result: { summary: '审阅完成' },
    },
    '/spaces/space-a/log?after=0': { items: [
      { cursor: 1, seq: 1, kind: 'progress', data: { task_id: task.task_id } },
      { cursor: 2, seq: 1, kind: 'reply', data: { reply_id: 'reply-a', text: '用户回复', delivery_state: 'queued' } },
      { cursor: 3, kind: 'message', data: { message_id: 'message-a', text: '请检查结果', created_at: messageTime } },
      { cursor: 4, kind: 'reply', data: { reply_id: 'reply-b', item_id: 'message-a', text: '检查完毕', created_at: messageTime + 19000 } },
      { cursor: 5, kind: 'question', data: { work_id: 'question-a', question: '需要复查吗？', worker_id: workerID } },
      { cursor: 6, kind: 'wake', data: { instruction: '等待唤醒' } },
      { cursor: 7, kind: 'reply', data: { work_id: 'reply-c', item_id: 'question-a', text: '请复查', worker_id: workerID } },
      { cursor: 8, kind: 'decision', data: { work_id: 'decision-a', question: '确认范围？' } },
      { cursor: 9, kind: 'blocked', data: { task_id: task.task_id, summary: '等待确认访问权限' } },
      { cursor: 10, kind: 'failed', data: { task_id: task.task_id, reason: '任务执行失败' } },
      { cursor: 11, kind: 'wake', data: { instruction: '请求重新检查', delivery_state: 'failed', delivery_reason: 'host_rejected' } },
      { cursor: 12, kind: 'reconcile', data: { instruction: '内部对账' } },
      { cursor: 13, kind: 'started', data: { instruction: '内部启动记录' } },
      { cursor: 14, kind: 'message', data: { message_id: 'message-b', text: '再检查一下', delivery_id: 'delivery-b' } },
      { cursor: 15, kind: 'delivery_receipt', data: { delivery_id: 'delivery-b', delivery_state: 'failed',
        delivery_reason: 'host_rejected', instruction: '内部回执' } },
      { cursor: 16, kind: 'result', data: { task_id: task.task_id, summary: '任务结果正文' } },
      { cursor: 17, kind: 'result', data: { task_id: task.task_id, summary: '克隆失败，Git 无法读取 GitHub 用户名。' } },
      { cursor: 18, kind: 'reply', data: { reply_id: 'reply-d', item_id: 'message-a',
        text: 'git@github.com: Permission denied (publickey).' } },
      { cursor: 19, kind: 'result', data: { task_id: task.task_id, summary: '仓库页面返回 HTTP 404。' } },
    ] },
    '/approvals': { items: [{ spawn_id: 'spawn-a', space_id: space.space_id, worker_id: workerID, state: 'pending',
      binding_hash: 'cd'.repeat(32), cwd: '/fixture/project', tool: 'codex', reason: '检查结果', expires_at: 1000 }] },
  };
  const requests = [];
  let completeDecision, intercept;
  let pendingPoll, nextTimer = 0;
  const windowEvents = {}, documentEvents = {};
  let documentElement;
  const document = {
    get documentElement() { return documentElement; },
    querySelector: selector => get(selector),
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
    style = {};
    scrollLeft = 0;
    scrollTop = 0;
    listeners = {};
    setAttribute(key, value) {
      this.attributes[key] = value;
      if (key.startsWith('data-')) {
        const prop = key.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        this.dataset[prop] = value;
      }
    }
    removeAttribute(key) {
      delete this.attributes[key];
      if (key.startsWith('data-')) {
        const prop = key.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        delete this.dataset[prop];
      }
    }
    append(...children) {
      this.children.push(...children.map(child => child instanceof Element ? child : String(child)));
    }
    replaceChildren(...children) {
      if (this !== document.activeElement && this.contains(document.activeElement)) document.activeElement = null;
      this.children = [];
      this.append(...children);
    }
    addEventListener(event, listener) { this.listeners[event] = listener; }
    showModal() { this.open = true; }
    close() { this.open = false; this.listeners.close?.(); }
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

  documentElement = new Element('html');
  const nodes = new Map();
  const get = id => {
    if (!nodes.has(id)) nodes.set(id, new Element(id));
    return nodes.get(id);
  };
  get('project-picker').append(get('projects'), get('project-menu'));
  get('task-drawer').append(get('task-drawer-close'), get('task-drawer-content'));
  const location = { origin: serverId, host: '127.0.0.1:8080' };
  const history = {
    state: null,
    pushState(state, _title, hash) { this.state = state; location.hash = hash; },
    replaceState(state, _title, hash) { this.state = state; location.hash = hash; },
  };
  const globals = {
    document,
    localStorage: { getItem: () => null },
    location,
    history,
    addEventListener: (event, listener) => { windowEvents[event] = listener; },
    matchMedia: () => ({ addEventListener() {} }),
    setTimeout(callback, delay) {
      if (delay === 0) return setImmediate(callback);
      assert.equal(pendingPoll, undefined);
      pendingPoll = { callback, delay, id: ++nextTimer };
      return nextTimer;
    },
    clearTimeout(id) { if (id === pendingPoll?.id) pendingPoll = undefined; },
    fetch: async (url, options) => {
      const path = url.replace('/v1/collab/workbench', '');
      requests.push({ path, ...options });
      const intercepted = intercept?.(path);
      if (intercepted) return intercepted;
      if (path === '/approvals/spawn-a') return new Promise(resolve => { completeDecision = resolve; });
      const data = paths[path];
      return data ? response(data) : response(null, 404);
    },
  };
  const restore = Object.fromEntries(Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });
  const settle = () => new Promise(resolve => setImmediate(resolve));
  const poll = async (delay = 2000) => {
    const { callback } = pendingPoll;
    assert.equal(pendingPoll.delay, delay);
    pendingPoll = undefined;
    callback();
    await settle();
    assert.ok(pendingPoll);
  };
  const noRefresh = root => assert.ok([...root.walk()].every(element =>
    element.tag !== 'button' || !/刷新|refresh/i.test(element.textContent)));
  const show = async route => {
    history.state = routeState({ ...base, ...route });
    location.hash = routeHash({ ...base, ...route });
    if (windowEvents.hashchange) windowEvents.hashchange();
    else startWorkbench({ signedIn: true });
    await settle();
    noRefresh(get('main'));
    noRefresh(get('members'));
    const elements = [...get('main').walk(), ...(get('task-drawer').open ? get('task-drawer').walk() : [])];
    assert.ok([...elements, ...get('members').walk()].every(element => element.tag !== 'script' &&
      (element.tag !== 'img' || element.attributes.src === '/workbench/agent-icons/codex.svg')));
    return elements;
  };
  const classIs = (node, name) => node.attributes.class?.split(' ').includes(name);
  const projectScroll = () => [...get('main').walk()].find(node => classIs(node, 'project-scroll'));
  try {
    const timeline = await show({ tab: 'pmo' });

    // The sole user's session is shown directly with its Agent icon, status, and name.
    assert.equal(get('workspace').dataset.page, 'project');
    assert.equal(get('rail').hidden, false);
    const [routerSection, workerSection] = get('members').children;
    assert.deepEqual(get('members').children.map(node => node.attributes['aria-label']), ['Router', 'Worker']);
    assert.equal(routerSection.textContent, 'Router离线Codex改名');
    assert.equal([...routerSection.walk()].find(element => classIs(element, 'router-agent')).children[0].attributes.title, '离线');
    assert.equal([...routerSection.walk()].find(element => element.tag === 'img').attributes.src, '/workbench/agent-icons/codex.svg');
    const railElements = [...get('members').walk()];
    const memberList = [...workerSection.walk()].find(element => classIs(element, 'member-list'));
    assert.equal(memberList.attributes.role, 'list');
    assert.equal(railElements.some(element => classIs(element, 'member-group-head')), false);
    const memberRow = railElements.find(element => classIs(element, 'member-row'));
    assert.ok(memberRow);
    const rowMain = [...memberRow.walk()].find(element => classIs(element, 'member-row-main'));
    const heading = [...rowMain.walk()].find(element => element.tag === 'h3' && classIs(element, 'member-name'));
    const agentIcon = [...rowMain.walk()].find(element => classIs(element, 'member-agent-icon'));
    const statusDot = [...rowMain.walk()].find(element => classIs(element, 'status-dot'));
    assert.equal(heading.textContent, name);
    assert.equal(heading.attributes.title, name);
    assert.ok(!classIs(heading, 'mono'));
    assert.equal(agentIcon.attributes['aria-label'], 'Codex');
    assert.equal(agentIcon.attributes.title, 'Codex');
    assert.ok(classIs(statusDot, 'offline'));
    assert.equal(rowMain.children[0], statusDot);
    assert.equal(rowMain.children[1], agentIcon);
    assert.equal(statusDot.textContent, '离线');
    assert.equal([...rowMain.walk()].some(element => classIs(element, 'badge')), false);
    assert.equal(railElements.some(element => element.tag === 'dt' && element.textContent === '所属 Agent'), false);
    assert.equal(railElements.some(element => element.tag === 'dt' && element.textContent === '所属用户'), false);
    assert.equal(railElements.some(element => element.tag === 'details'), false);
    assert.ok(!get('members').textContent.includes(workerID));
    assert.ok(!get('members').textContent.includes('电脑不可达'));

    // Right top tab bar has strictly the two target tabs with exact names and no legacy navigation.
    const tabBar = timeline.find(element => element.tag === 'nav' && classIs(element, 'tab-bar'));
    const tabLinks = [...tabBar.walk()].filter(element => element.tag === 'a');
    assert.deepEqual(tabLinks.map(link => link.textContent), ['会话', '任务', '设置']);
    assert.equal(tabLinks[0].attributes['aria-current'], 'page');
    assert.equal(tabLinks[1].attributes['aria-current'], undefined);
    for (const legacy of ['Router 视角', '资料库', '会话流', 'Router 子视图']) {
      assert.ok(!get('main').textContent.includes(legacy), legacy);
      assert.ok(!get('members').textContent.includes(legacy), legacy);
    }

    // Narrow-screen drawer opens the member list in the single modal layer.
    get('menu').listeners.click();
    assert.equal(get('layer').open, true);
    assert.equal(get('layer').dataset.mode, 'nav');
    assert.equal(get('layer-title').textContent, '成员列表');
    assert.deepEqual(get('layer-content').children.map(node => node.attributes['aria-label']), ['Router', 'Worker']);
    assert.ok(get('layer-content').textContent.includes(name));
    assert.ok(get('layer-content').textContent.includes('Codex'));
    assert.ok(!get('layer-content').textContent.includes(userName));
    assert.equal([...get('layer-content').walk()].some(element => classIs(element, 'member-group-head')), false);
    get('layer').close();

    // Task detail renders member name, completion basis, inline artifact metadata, and back link.
    const tasks = await show({ tab: 'tasks', item: task.task_id, from: 'pmo' });
    assert.ok(tasks.some(element => element.tag === 'dd' && element.textContent === name));
    assert.ok(get('task-drawer-content').textContent.includes('已结束（会话自报）'));
    assert.ok(!get('task-drawer-content').textContent.includes('等待执行停止证据'));
    assert.ok(!get('task-drawer-content').textContent.includes(workerID));
    assert.ok(get('task-drawer-content').textContent.includes('report.md'));
    assert.ok(get('task-drawer-content').textContent.includes('当前仅提供元数据。正文与下载尚未接通。'));
    const backLink = tasks.find(element => element.tag === 'a' && element.textContent.includes('返回会话'));
    assert.equal(backLink?.attributes.href, routeHash({ ...base, tab: 'pmo' }));
    assert.equal(tasks.some(element => element.attributes.href?.includes('tab/library')), false);

    // Pending approvals show the session name.
    const pmoStream = await show({ tab: 'pmo' });
    const entryWith = body => pmoStream.find(element => classIs(element, 'entry') && element.textContent.includes(body));
    const pendingApproval = pmoStream.find(element => classIs(element, 'approval'));
    assert.ok([...pendingApproval.walk()].some(element => element.tag === 'dd' && element.textContent === name));
    assert.ok(pendingApproval.children.some(element => classIs(element, 'form-actions')));
    assert.ok(!get('main').textContent.includes(workerID));

    const replyEntry = elements => elements.find(element => classIs(element, 'entry') &&
      element.textContent.includes('用户回复'));
    const replyBadge = elements => replyEntry(elements).children.find(element => classIs(element, 'badge'));
    assert.equal(replyBadge(pmoStream), undefined);
    assert.doesNotMatch(replyEntry(pmoStream).textContent, /等待成员确认|已提醒成员|成员已确认接收/);
    paths['/spaces/space-a/log?after=0'].items[1].data.delivery_state = 'delivered';
    paths['/spaces/space-a/log?after=0'].items[1].data.worker_id = workerID;
    const deliveredStream = await show({ tab: 'pmo' });
    assert.equal(replyBadge(deliveredStream), undefined);
    assert.doesNotMatch(replyEntry(deliveredStream).textContent, /等待成员确认|已提醒成员|成员已确认接收/);
    delete paths['/spaces/space-a/log?after=0'].items[1].data.worker_id;
    paths['/spaces/space-a/log?after=0'].items[1].data.delivery_state = 'read';
    const readStream = await show({ tab: 'pmo' });
    assert.equal(replyBadge(readStream), undefined);
    assert.doesNotMatch(replyEntry(readStream).textContent, /等待成员确认|已提醒成员|成员已确认接收/);

    await t.test('user messages and replies use right-side bubbles, Router and Worker messages use left-side bubbles', () => {
      for (const body of ['请检查结果', '用户回复']) {
        assert.ok(classIs(entryWith(body), 'chat-bubble') && classIs(entryWith(body), 'chat-user'));
        assert.ok(entryWith(body).children.every(element => element.tag !== 'details'));
      }
      assert.ok(!entryWith('请检查结果').textContent.includes('已收到回复'));
      for (const body of ['检查完毕', '需要复查吗？', '请复查', '确认范围？']) {
        assert.ok(classIs(entryWith(body), 'chat-bubble') && classIs(entryWith(body), 'chat-agent'));
      }
      assert.ok(entryWith('检查完毕').attributes['aria-label'].startsWith('Router 回复'));
      const answeredQuestion = [...entryWith('需要复查吗？').walk()];
      assert.ok(!entryWith('需要复查吗？').textContent.includes('已回复'));
      assert.equal(answeredQuestion.some(element => element.tag === 'form' || classIs(element, 'composer-input') || element.tag === 'textarea'), false);
      assert.equal(answeredQuestion.some(element => classIs(element, 'badge')), false);
      const decision = [...entryWith('确认范围？').walk()];
      assert.ok(decision.some(element => classIs(element, 'composer-input') && element.attributes.contenteditable === 'true'));
      assert.ok(decision.some(element => classIs(element, 'form-actions')));
    });
    await t.test('every bubble omits event records and task results retain the task link', () => {
      const bubbles = pmoStream.filter(element => classIs(element, 'chat-bubble'));
      assert.ok(bubbles.length > 0);
      for (const bubble of bubbles) {
        assert.ok(![...bubble.walk()].some(element => element.tag === 'details'));
        assert.doesNotMatch(bubble.textContent, /事件记录/);
      }
      const resultLink = entryWith('任务结果正文').children.find(element => element.tag === 'a');
      assert.equal(resultLink.textContent, '查看任务');
      assert.equal(resultLink.attributes.href, routeHash({ ...base, tab: 'tasks', item: task.task_id, from: 'pmo' }));
    });
    await t.test('explicit GitHub authentication errors show matching recovery steps', () => {
      const https = entryWith('Git 无法读取 GitHub 用户名');
      assert.match(https.textContent, /需要 GitHub 仓库授权/);
      assert.match(https.textContent, /gh auth login/);
      assert.match(https.textContent, /git ls-remote/);
      const link = [...https.walk()].find(element => element.textContent === 'GitHub 命令行授权指南' && element.tag === 'a');
      assert.equal(new URL(link.attributes.href).hostname, 'docs.github.com');
      const ssh = entryWith('Permission denied (publickey)');
      assert.match(ssh.textContent, /SSH 公钥/);
      assert.doesNotMatch(ssh.textContent, /gh auth login/);
      assert.doesNotMatch(entryWith('仓库页面返回 HTTP 404').textContent, /需要 GitHub 仓库授权/);
    });
    await t.test('user and Router bubbles show no timestamp on hover or inline', () => {
      const html = readFileSync(new URL('../workbench.html', import.meta.url), 'utf8');
      assert.doesNotMatch(html, /id="message-time"/);
      for (const [body, time] of [['请检查结果', messageTime], ['检查完毕', messageTime + 19000]]) {
        const entry = entryWith(body);
        assert.deepEqual(entry.children.filter(element => element.tag === 'p').map(element => element.textContent), [body]);
        assert.ok(entry.children.every(element => element.tag !== 'details'));
        assert.equal(entry.listeners.pointerenter, undefined);
        assert.equal(entry.listeners.pointerleave, undefined);
        assert.equal(entry.attributes.title, undefined);
        assert.ok(![...entry.walk()].some(element => element.tag === 'time'));
        const timestamp = new Date(time).toLocaleString('zh-CN');
        assert.ok(!entry.textContent.includes(timestamp));
        assert.ok(entry.attributes['aria-label'].includes(timestamp));
      }
    });
    await t.test('blocked, failed and delivery failure entries show their messages and link to task paths without query params', () => {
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
      assert.equal(taskLink?.attributes.href, '#/p/space-a/tasks/' + task.task_id);
      const delivery = entryWith('请求重新检查').children;
      assert.ok(delivery.some(element => classIs(element, 'badge') && element.textContent === '投递失败'));
      assert.ok(delivery.some(element => element.tag === 'p' && element.textContent === '宿主拒绝投递'));
    });
    await t.test('system events stay out of the conversation and failed receipts update their message', () => {
      for (const hidden of ['等待唤醒', '任务进展', '内部对账', '内部启动记录', '内部回执', '宿主投递回执']) {
        assert.ok(!get('main').textContent.includes(hidden), hidden);
      }
      assert.match(entryWith('再检查一下').textContent, /投递失败.*宿主拒绝投递/);
    });
    await t.test('approval card shows the name and reason and updates decisions automatically', async () => {
      const approval = () => [...get('main').walk()].find(element => classIs(element, 'approval'));
      const control = action => [...approval().walk()].find(element => element.attributes['data-focus'] === 'approval:spawn-a:' + action);
      const spawn = paths['/approvals'].items[0];
      for (const value of ['Router 请求创建新的 Worker', '待审批', name, spawn.reason]) {
        assert.ok(approval().textContent.includes(value), value);
      }
      assert.deepEqual([...approval().walk()].filter(element => element.tag === 'dt').map(element => element.textContent), ['Worker 名', '工作目录', '原因']);
      assert.doesNotMatch(approval().textContent, /回查状态|绑定摘要|期限/);
      assert.ok(!approval().textContent.includes(spawn.binding_hash));
      assert.equal(control('reject').textContent, '拒绝');
      const approve = control('approve').listeners.click();
      assert.ok(approval().textContent.includes('正在提交'));
      for (const action of ['auto-approve', 'approve', 'reject', 'verify']) assert.equal(control(action), undefined);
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
      assert.equal(control('auto-approve'), undefined);
      assert.equal(control('reject'), undefined);
      paths['/spaces/space-a/spawns/spawn-a'] = { ...spawn, state: 'approved', launch_state: 'claimed' };
      paths['/approvals'].items = [];
      await poll();
      assert.equal(requests.at(-1).path, '/spaces/space-a/spawns/spawn-a');
      assert.equal(requests.at(-1).method, 'GET');
      assert.ok(approval().textContent.includes('已批准'));
      assert.ok(!approval().textContent.includes('已启动'));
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
      for (const id of Object.keys(outcomes)) assert.equal(count(id), id === 'spawn-a' ? 2 : 1, id);

      let finishSlow;
      intercept = path => path === spawnPath('spawn-slow') && new Promise(resolve => { finishSlow = resolve; });
      log.push({ cursor: log.length + 1, kind: 'message', data: { text: '审批回查期间的新消息' } });
      await poll();
      assert.equal(typeof finishSlow, 'function');
      assert.match(get('main').textContent, /审批回查期间的新消息/);
      assert.match(get('main').textContent, /已认领，等待启动证据/);
      await poll();
      assert.equal(count('spawn-slow'), 2);
      for (const id of Object.keys(outcomes).filter(id => id !== 'spawn-slow')) assert.equal(count(id), id === 'spawn-a' ? 2 : 1, id);
      finishSlow(response({ ...paths[spawnPath('spawn-slow')], launch_state: 'started', worker_id: workerID, reason: '回查完成' }));
      await settle();
      assert.match(get('main').textContent, /回查完成/);
      await poll();
      assert.equal(count('spawn-slow'), 2);
      intercept = undefined;

      const lateID = 'spawn-late';
      log.push({ cursor: log.length + 1, kind: 'spawn', data: { spawn_id: lateID } });
      let finishLate;
      intercept = path => path === spawnPath(lateID) && new Promise(resolve => { finishLate = resolve; });
      await poll();
      const lateRequest = requests.findLast(request => request.path === spawnPath(lateID));
      assert.equal(lateRequest.signal.aborted, false);
      await show({ tab: 'tasks' });
      assert.equal(lateRequest.signal.aborted, true);
      finishLate(response({ spawn_id: lateID, space_id: space.space_id, state: 'approved', launch_state: 'started',
        reason: '切换视图后晚到的审批' }));
      await settle();
      intercept = undefined;
      paths[spawnPath(lateID)] = { spawn_id: lateID, space_id: space.space_id, state: 'expired' };
      await show({ tab: 'pmo' });
      assert.equal(count(lateID), 2);
      assert.doesNotMatch(get('main').textContent, /切换视图后晚到的审批/);
    });

    await t.test('historical approvals keep polling after started without a worker', async () => {
      const log = paths['/spaces/space-a/log?after=0'].items;
      const outcomes = [
        ['started', { worker_id: workerID }, name, 2],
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
          element.dataset.focus === 'approval:' + id);
        assert.ok(card?.textContent.includes(label), launchState);
        if (fields.worker_id) assert.ok(card.textContent.includes(name), launchState);
      }
      await poll();
      for (const [launchState, , , expectedCount] of outcomes) {
        assert.equal(count('/spaces/space-a/spawns/' + 'spawn-transition-' + launchState), expectedCount, launchState);
      }
    });

    await t.test('polling synchronizes PMO, tasks and member rail without interrupting editing or reading', async () => {
      await show({ tab: 'pmo' });
      const editor = () => [...get('main').walk()].find(element => classIs(element, 'composer-input'));
      const draft = editor();
      draft.focus();
      draft.textContent = '正在写的草稿';
      draft.setSelectionRange(1, 4, 'backward');
      draft.scrollTop = 12;
      draft.listeners.input();
      projectScroll().scrollLeft = 7;
      projectScroll().scrollTop = 320;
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
      assert.equal(editor().textContent, '正在写的草稿');
      assert.deepEqual([editor().selectionStart, editor().selectionEnd, editor().selectionDirection], [1, 4, 'backward']);
      assert.deepEqual([editor().scrollTop, projectScroll().scrollLeft, projectScroll().scrollTop], [12, 7, 320]);
      const unchanged = editor();
      await poll();
      assert.equal(editor(), unchanged);

      const taskElements = await show({ tab: 'tasks', item: task.task_id });
      const link = taskElements.find(element => element.tag === 'a');
      link?.focus();
      projectScroll().scrollTop = 260;
      task.instruction = '新任务说明';
      worker.session_name = '新成员名称';
      worker.activity_state = 'online';
      await poll();
      assert.ok(get('main').textContent.includes('新任务说明'));
      assert.ok(get('members').textContent.includes('新成员名称'));
      assert.ok(get('members').textContent.includes('在线'));
      assert.ok([...get('members').walk()].some(element => classIs(element, 'status-dot') && classIs(element, 'online')));
      assert.equal(projectScroll().scrollTop, 260);
      if (link) assert.equal(document.activeElement.dataset.focus, link.dataset.focus);
      noRefresh(get('main'));

      await show({ tab: 'pmo' });
      const resumed = editor();
      assert.equal(resumed.textContent, '正在写的草稿');
      resumed.focus();
      const log = paths['/spaces/space-a/log?after=0'];
      intercept = path => path.endsWith('/log?after=0') && response(null, 503);
      await poll();
      assert.match(get('main').textContent, /同步失败/);
      assert.equal(document.activeElement, editor());
      assert.equal(editor().textContent, '正在写的草稿');
      intercept = undefined;
      await poll(4000);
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

    await t.test('the project dropdown links to each project default PMO tab and dismisses outside', async () => {
      paths['/spaces'].items.push({ space_id: 'space-b', project_id: 'space-b', name: '另一个项目' });
      await poll();
      get('projects').listeners.click();
      const content = get('project-menu');
      assert.ok(!get('layer').open);
      assert.equal(content.hidden, false);
      noRefresh(content);
      const links = [...content.walk()].filter(element => element.tag === 'a');
      assert.deepEqual(links.map(link => [link.textContent, link.attributes.href]), [
        ['project', routeHash({ ...base, tab: 'pmo' })],
        ['另一个项目', routeHash({ ...base, projectId: 'space-b', tab: 'pmo' })],
      ]);
      documentEvents.pointerdown({ target: get('main') });
      assert.equal(content.hidden, true);
      assert.equal(get('projects').attributes['aria-expanded'], 'false');
    });

    delete worker.session_name;
    delete worker.display_name;
    await show({ tab: 'pmo' });
    assert.equal([...get('members').walk()].find(element => classIs(element, 'member-name')).textContent, '成员 #ababab');
  } finally {
    windowEvents.pagehide?.();
    for (const [key, descriptor] of Object.entries(restore)) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  }

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.workspace\[data-page="project"\]\s*\{/);
  assert.match(css, /\.tab-bar\s*\{/);
  assert.match(css, /\.chat-user\s*\{[^}]*justify-self:\s*end;/);
  assert.match(css, /\.chat-agent\s*\{[^}]*justify-self:\s*start;/);
  assert.match(css, /\.badge\s*\{[^}]*flex-shrink:\s*0;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.list-link\s*\{[^}]*display:\s*flex;[^}]*min-width:\s*0;/);
  assert.match(css, /\.list-label\s*\{[^}]*min-width:\s*0;/);
  assert.match(css, /\.status-dot\.online\s*\{[^}]*background:\s*var\(--status-online\);[^}]*border:\s*0;/);
  assert.match(css, /\.status-dot\.offline\s*\{[^}]*background:\s*transparent;[^}]*border:[^}]*solid/);
  assert.doesNotMatch(css, /\.status-dot\.unknown/);
  assert.match(css, /\.member-name\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  const modules = readdirSync(new URL('./', import.meta.url), { withFileTypes: true })
    .filter(entry => entry.isFile() && entry.name.endsWith('.js'))
    .map(entry => './' + entry.name);
  for (const path of ['../workbench.js', ...modules]) {
    const source = readFileSync(new URL(path, import.meta.url), 'utf8');
    assert.doesNotMatch(source, /\b(?:innerHTML|outerHTML|insertAdjacentHTML)\b/, path);
  }
});

test('worker summaries retain public data and self-reports keep their own completion basis', async () => {
  const display_name = '<img src=x onerror=alert(1)> 项目';
  const api = createAPI(async path => response(path.endsWith('/workers') ? { workers: [
    { worker_id: 'coop-a', display_name, attach_mode: 'cooperative', last_seen_at: 5,
      registration_hash: 'private', daemon_id: 'private', activity_state: 'offline', activity_reason: 'daemon_unreachable' },
    { worker_id: 'ab'.repeat(29) + '123456', attach_mode: 'controlled' },
    { worker_id: 'old-public-id' },
  ] } : { task: { task_id: 'task', state: 'succeeded', result_received: true,
    execution_mode: 'cooperative', completion_basis: 'self_report', self_reported_finished: true,
    membership_epoch: 4 }, result: { summary: 'checked' }, artifacts: [] }));
  const workers = (await api.workers('space-a')).value;
  assert.equal(memberName(workers[0]), display_name);
  assert.equal(memberName(workers[1]), '成员 #123456');
  assert.equal(workers[0].attach_mode, 'cooperative');
  assert.equal(workers[1].attach_mode, 'controlled');
  assert.equal(workers[0].registration_hash, undefined);
  assert.equal(workers[0].daemon_id, undefined);
  assert.equal(workers[0].activity_reason, 'daemon_unreachable');
  assert.equal(workers[0].last_seen_at, 5);
  const task = (await api.task('space-a', 'task')).value.task;
  assert.equal(task.membership_epoch, undefined);
  assert.equal(completionNote(task), '已结束（会话自报）');
  assert.match(completionNote({ result_received: true }), /等待执行停止证据/);
});
