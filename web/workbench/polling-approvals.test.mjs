import assert from 'node:assert/strict';
import test from 'node:test';
import { routeHash } from '../workbench.js';
import {
  projects, base, parse, response, hasClass, composerInputs, flush, deferred, workbench,
} from './test-helpers.mjs';

test('Router command approval can reject, approve once, and grant or revoke session approval', async t => {
  const host = deferred();
  const rejection = deferred();
  const calls = [];
  const command = id => ({ id, command: 'touch /approved/test', cwd: '/work', expires_at: Date.now() + 120000 });
  let pending = command('approval-a');
  let sessionApprovalID;
  const wb = await workbench(t, {
    signedIn: true,
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path === '/workbench/host.json') return host.promise;
      if (!path.endsWith('/router/command-approval')) return;
      if (options.method === 'GET') return response({ pending, session_approval_id: sessionApprovalID });
      const body = JSON.parse(options.body);
      assert.ok(body.request_id);
      calls.push({ action: body.action, id: body.id });
      switch (body.action) {
        case 'reject':
          pending = command('approval-b');
          return rejection.promise;
        case 'approve':
          pending = command('approval-c');
          return response({ state: 'approved' });
        case 'approve_session':
          sessionApprovalID = body.id;
          pending = null;
          return response({ state: 'session_approved' });
        case 'revoke_session':
          sessionApprovalID = undefined;
          return response({ state: 'session_revoked' });
      }
    },
  });
  host.resolve(response({ host_mode: 'real' }));
  await flush();
  const card = () => wb.ids.main.querySelectorAll('article').find(node => node.textContent.includes('Router 命令审批'));
  const button = (root, label) => root.querySelectorAll('button').find(node => node.textContent === label);
  const click = (root, label) => button(root, label).dispatchEvent(new Event('click'));
  assert.match(card().textContent, /touch \/approved\/test/);
  assert.match(card().textContent, /\/work/);
  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.equal(card(), undefined);
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.deepEqual(Array.from(card().querySelectorAll('button'), node => node.textContent),
    ['拒绝', '始终批准', '批准本次']);
  const reject = button(card(), '拒绝');
  reject.dispatchEvent(new Event('click'));
  reject.dispatchEvent(new Event('click'));
  assert.ok(card().querySelectorAll('button').every(node => node.attributes.has('disabled')));
  assert.equal(calls.length, 1);
  rejection.resolve(response({ state: 'rejected' }));
  await flush();

  click(card(), '批准本次');
  await flush();
  click(card(), '始终批准');
  await flush();
  assert.equal(card(), undefined);
  assert.doesNotMatch(wb.ids.main.textContent, /本会话始终批准/);
  assert.equal(button(wb.ids.main, '恢复逐次审批'), undefined);

  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.match(wb.ids.main.textContent, /Router 命令审批 · 本会话始终批准/);
  click(wb.ids.main, '恢复逐次审批');
  await flush();
  assert.equal(button(wb.ids.main, '恢复逐次审批'), undefined);
  assert.deepEqual(calls, [
    { action: 'reject', id: 'approval-a' },
    { action: 'approve', id: 'approval-b' },
    { action: 'approve_session', id: 'approval-c' },
    { action: 'revoke_session', id: 'approval-c' },
  ]);
});

test('Worker command cards can grant and revoke approval for one session', async t => {
  const host = deferred();
  const result = deferred();
  const calls = [];
  const expires_at = Date.now() + 120000;
  let pending = [
    { id: 'worker-approval-a', worker_id: 'worker-a', task_id: 'task-a', command: 'echo a', cwd: '/work/a', expires_at },
    { id: 'worker-approval-b', worker_id: 'worker-b', task_id: 'task-b', command: 'echo b', cwd: '/work/b', expires_at },
  ];
  let grants = [];
  const wb = await workbench(t, {
    signedIn: true,
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path === '/workbench/host.json') return host.promise;
      if (!path.endsWith('/router/command-approval')) return;
      if (options.method === 'GET') return response({
        pending: null, worker_pending: pending, worker_session_approvals: grants,
      });
      const { id, action } = JSON.parse(options.body);
      calls.push({ id, action });
      if (action === 'revoke_session') {
        grants = grants.filter(grant => grant.id !== id);
        return response({ state: 'session_revoked' });
      }
      return result.promise;
    },
  });
  host.resolve(response({ host_mode: 'real' }));
  await flush();
  const cards = () => wb.ids.main.querySelectorAll('article').filter(node => node.textContent.includes('Worker 命令审批'));
  assert.equal(cards().length, 2);
  assert.match(cards()[0].textContent, /主会话 A/);
  assert.match(cards()[0].textContent, /task-a/);
  assert.deepEqual(cards()[0].querySelectorAll('button').map(node => node.textContent), ['拒绝', '始终批准', '批准本次']);
  cards()[0].querySelectorAll('button')[1].dispatchEvent(new Event('click'));
  assert.ok(cards()[0].querySelectorAll('button').every(node => node.attributes.has('disabled')));
  assert.ok(cards()[1].querySelectorAll('button').every(node => !node.attributes.has('disabled')));
  assert.deepEqual(calls, [{ id: 'worker-approval-a', action: 'approve_session' }]);

  pending = pending.slice(1);
  grants = [{ id: 'worker-approval-a', worker_id: 'worker-a' }];
  result.resolve(response({ state: 'session_approved' }));
  await flush();
  assert.equal(cards().length, 1);
  assert.match(cards()[0].textContent, /task-b/);
  assert.doesNotMatch(wb.ids.main.textContent, /主会话 A · 本会话始终批准/);
  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.equal(cards().length, 0);
  assert.match(wb.ids.main.textContent, /Worker 命令审批 · 主会话 A · 本会话始终批准/);
  const revoke = wb.ids.main.querySelectorAll('button').find(node => node.textContent === '恢复逐次审批');
  revoke.dispatchEvent(new Event('click'));
  await flush();
  assert.doesNotMatch(wb.ids.main.textContent, /主会话 A · 本会话始终批准/);
  assert.deepEqual(calls, [
    { id: 'worker-approval-a', action: 'approve_session' },
    { id: 'worker-approval-a', action: 'revoke_session' },
  ]);
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(cards().length, 1);
  assert.match(cards()[0].textContent, /task-b/);
});

test('single modal layer hosts narrow-screen members, live updates, switches modes, and closes when unavailable', async t => {
  let available = true;
  const host = deferred();
  let workers = [{ worker_id: 'worker-a', session_name: '初始会话', display_name: '张工', tool: 'codex', state: 'attached', activity_state: 'offline' }];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => {
      if (path === '/workbench/host.json') return host.promise;
      if (path === '/spaces') return response({ items: available ? [{ project_id: 'space-a', name: '项目 A', state: 'running' }] : [] });
      if (path === '/spaces/space-a/workers') return response({ workers });
    },
  });

  // Open narrow-screen member drawer.
  wb.ids.menu.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'nav');
  assert.equal(wb.ids['layer-title'].textContent, '成员列表');
  assert.equal(wb.ids.menu.attributes.get('aria-expanded'), 'true');
  host.resolve(response({ host_mode: 'mock' }));
  await flush();
  for (const container of [wb.ids.members, wb.ids['layer-content']]) {
    const sections = container.querySelectorAll('section').filter(node => hasClass(node, 'member-section'));
    assert.deepEqual(sections.map(node => node.attributes.get('aria-label')), ['Router', 'Worker']);
    assert.equal(sections[0].textContent, 'Router离线模拟 Agent改名');
    assert.match(sections[1].textContent, /初始会话/);
  }
  assert.ok(wb.ids['layer-content'].textContent.includes('初始会话'));
  assert.ok(wb.ids['layer-content'].textContent.includes('离线'));
  assert.ok([...wb.ids['layer-content'].walk()].some(node => hasClass(node, 'status-dot') && hasClass(node, 'offline')));

  // Poll updates the open narrow-screen member drawer live.
  workers = [{ worker_id: 'worker-a', session_name: '更新会话', display_name: '张工', tool: 'codex', state: 'attached', activity_state: 'online' }];
  await wb.tick();
  assert.ok(wb.ids['layer-content'].textContent.includes('更新会话'));
  assert.ok(wb.ids['layer-content'].textContent.includes('在线'));
  assert.ok([...wb.ids['layer-content'].walk()].some(node => hasClass(node, 'status-dot') && hasClass(node, 'online')));

  // Opening appearance and help reuses the same single modal layer and updates aria-expanded.
  wb.ids.appearance.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'appearance');
  assert.equal(wb.ids['layer-title'].textContent, '外观');
  assert.equal(wb.ids.menu.attributes.get('aria-expanded'), 'false');
  assert.equal(wb.ids.appearance.attributes.get('aria-expanded'), 'true');

  wb.ids.help.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'help');
  assert.equal(wb.ids.appearance.attributes.get('aria-expanded'), 'false');
  assert.equal(wb.ids.menu.attributes.get('aria-expanded'), 'false');
  assert.equal(wb.ids.help.attributes.get('aria-expanded'), 'true');
  assert.doesNotMatch(wb.ids['layer-content'].textContent, /资料库|会话流/);

  // Reopen member drawer, then project disappears -> drawer closes and hides rail/menu cleanly.
  wb.ids.menu.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.dataset.mode, 'nav');
  available = false;
  await wb.tick();
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  assert.equal(wb.ids.rail.hidden, true);
  assert.equal(wb.ids.menu.hidden, true);
  assert.equal(wb.doc.activeElement, wb.ids.main);
});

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
  assert.deepEqual(wb.delays(), [2000]);
  await wb.visibility(true);
  assert.deepEqual(wb.delays(), []);
  const count = wb.calls.length;
  await wb.visibility(false);
  assert.equal(wb.calls.length, count + 5);
  assert.deepEqual(wb.delays(), [2000]);
});

test('a write interrupts an in-flight poll and foreground catch-up waits for the write', async t => {
  let read, post;
  const wb = await workbench(t, { fetch: (path, options) => {
    if (options.method === 'POST') return post.promise;
    if (path === '/spaces') return read?.promise;
  } });
  const form = wb.ids.main.querySelectorAll('form').at(-1);
  const [area] = composerInputs(form);
  area.textContent = '发送内容';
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
  assert.deepEqual(wb.delays(), [2000]);
});

test('failed polls back off to 15 seconds, preserve the view, and reset on success', async t => {
  let fail;
  const wb = await workbench(t, { fetch: path => path === fail ? response({}, 503) : undefined });
  for (const [path, wait, next] of [
    ['/spaces', 2000, 4000], ['/spaces/space-a/log?after=0', 4000, 8000],
    ['/spaces', 8000, 15000], ['/spaces', 15000, 15000],
  ]) {
    fail = path;
    await wb.tick(wait);
    assert.deepEqual(wb.delays(), [next]);
    assert.match(wb.ids.main.textContent, /同步失败.*上次读取的数据/);
    assert.match(wb.ids.main.textContent, /问题/);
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
  assert.deepEqual(wb.delays(), [2000]);
  assert.doesNotMatch(wb.ids.main.textContent, /同步失败/);
});

test('bfcache restoration reads immediately and keeps routing', async t => {
  const wb = await workbench(t);
  const calls = wb.calls.length;
  const persisted = type => Object.assign(new Event(type), { persisted: true });
  wb.window.dispatchEvent(persisted('pagehide'));
  await wb.visibility(false);
  assert.equal(wb.calls.length, calls);
  assert.deepEqual(wb.delays(), []);
  wb.log.push({ cursor: 2, kind: 'message', data: { text: '恢复后的新消息' } });
  wb.window.dispatchEvent(persisted('pageshow'));
  await flush();
  assert.equal(wb.calls.length, calls + 5);
  assert.match(wb.ids.main.textContent, /恢复后的新消息/);
  assert.deepEqual(wb.delays(), [2000]);
  await wb.goto(routeHash({ ...base, projectId: 'space-b', tab: 'pmo' }));
  assert.match(wb.ids.main.textContent, /空间 B/);
});

test('poll refreshes the active task detail and drops results after switching projects', async t => {
  let summary = '原任务详情', pending;
  const hash = routeHash({ ...base, tab: 'tasks', item: 'task-a' });
  const wb = await workbench(t, { hash, fetch: path => {
    if (path === '/spaces/space-a/tasks') return response({ items: [{ task_id: 'task-a', instruction: '任务 A' }] });
    if (path === '/spaces/space-a/tasks/task-a') {
      return pending?.promise ?? response({ task: { task_id: 'task-a' }, artifacts: [], result: { summary } });
    }
  } });
  assert.match(wb.ids['task-drawer'].textContent, /原任务详情/);
  summary = '新任务详情';
  await wb.tick();
  assert.match(wb.ids['task-drawer'].textContent, /新任务详情/);
  pending = deferred();
  await wb.tick();
  await wb.goto(routeHash({ ...base, projectId: 'space-b', tab: 'pmo' }));
  assert.match(wb.ids.main.textContent, /空间 B/);
  pending.resolve(response({ task: { task_id: 'task-a' }, artifacts: [], result: { summary: '旧项目晚到' } }));
  await flush();
  assert.match(wb.ids.main.textContent, /空间 B/);
  assert.doesNotMatch(wb.ids.main.textContent, /旧项目晚到/);
  assert.deepEqual(wb.delays(), [2000]);
});

test('PMO anchors the approval card in the conversation through pending and approved states', async t => {
  let pending = true, launchState = 'claimed';
  const spawn = { spawn_id: 'spawn-inflow', space_id: 'space-a', binding_hash: 'binding', role: '验收会话', reason: '核对结果' };
  const wb = await workbench(t, { fetch: path => {
    if (path === '/approvals') return response({ items: pending ? [{ ...spawn, state: 'pending' }] : [] });
    if (path.endsWith('/spawns/spawn-inflow')) return response({ ...spawn, state: 'approved', launch_state: launchState });
  } });
  wb.log.splice(0, 1,
    { cursor: 1, kind: 'message', data: { message_id: 'first', text: '发起检查', delivery_state: 'queued' } },
    { cursor: 2, kind: 'spawn_requested', data: { spawn_id: spawn.spawn_id, reason: spawn.reason, created_at: 1700000000000 } },
    { cursor: 3, kind: 'reply', data: { item_id: 'first', text: '审批后开始' } });
  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const ordered = () => stream().childNodes.map(element => {
    if (hasClass(element, 'approval')) return '审批卡';
    if (hasClass(element, 'worker-started')) return element.textContent;
    return element.querySelectorAll('p')[0].textContent;
  });
  await wb.tick();
  assert.deepEqual(ordered(), ['发起检查', '审批卡', '审批后开始']);
  const card = [...stream().walk()].find(node => hasClass(node, 'approval'));
  assert.match(card.textContent, /未启用 Google 登录/);
  assert.deepEqual(card.querySelectorAll('button').map(node => node.textContent), ['拒绝']);
  assert.match(stream().textContent, /待审批/);
  assert.doesNotMatch(stream().textContent, /等待宿主接收/);
  assert.equal(wb.scroll.contains(stream()), true);
  assert.equal(wb.scroll.contains(wb.ids.main.querySelectorAll('nav')[0]), false);
  assert.equal(wb.scroll.contains(composerInputs(wb.ids.main).at(-1)), false);

  pending = false;
  wb.log.push({ cursor: 4, kind: 'spawn', data: { spawn_id: spawn.spawn_id } },
    { cursor: 5, kind: 'message', data: { text: '继续协作' } });
  await wb.tick();
  assert.deepEqual(ordered(), ['发起检查', '审批卡', '审批后开始', '继续协作']);
  assert.match(stream().textContent, /已批准/);
  assert.doesNotMatch(stream().textContent, /已启动/);
  launchState = 'started';
  wb.log.push({ cursor: 6, kind: 'started', data: {} },
    { cursor: 7, kind: 'started', data: { spawn_id: spawn.spawn_id, session_name: spawn.role } },
    { cursor: 8, kind: 'bound', data: {} });
  await wb.tick();
  assert.deepEqual(ordered(), ['发起检查', '审批卡', '审批后开始', '继续协作', 'Worker 已启动 · 验收会话']);
});

test('Worker approval remembers the space and settings switch confirmation both ways', async t => {
  const first = { spawn_id: 'spawn-first', space_id: 'space-a', state: 'pending', binding_hash: 'first-binding' };
  let enabled = false;
  let pending = [first];
  let failDecision = true;
  const decisions = [];
  const wb = await workbench(t, { signedIn: true, fetch: (path, options) => {
    if (path === '/spaces/space-a') {
      return response({ space: { space_id: 'space-a', state: 'running', auto_approve_spawn: enabled }, tasks: [] });
    }
    if (path === '/approvals') return response({ items: pending });
    if (path === '/spaces/space-a/spawns/spawn-first') return response({ ...first, state: 'approved' });
    if (path.startsWith('/approvals/')) {
      const body = JSON.parse(options.body);
      decisions.push(body);
      if (failDecision) {
        failDecision = false;
        return response(null, 503);
      }
      enabled = body.auto_approve_spawn ?? enabled;
      const spawn = pending.shift();
      return response({ ...spawn, state: body.decision === 'approve' ? 'approved' : 'rejected' });
    }
    if (path === '/spaces/space-a/spawn-auto-approval/enable' || path === '/spaces/space-a/spawn-auto-approval/disable') {
      assert.equal(options.method, 'POST');
      assert.deepEqual(Object.keys(JSON.parse(options.body)), ['request_id']);
      enabled = path.endsWith('/enable');
      return response({ space_id: 'space-a', auto_approve_spawn: enabled });
    }
  } });
  const cards = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'approval'));
  const click = (container, name) => {
    const button = container.querySelectorAll('button').find(node => node.textContent === name);
    assert.ok(button, name);
    button.dispatchEvent(new Event('click'));
  };
  const actionRow = cards()[0].querySelectorAll('div').find(node => hasClass(node, 'form-actions'));
  assert.deepEqual(actionRow.querySelectorAll('button').map(node => node.textContent), ['始终确认', '批准', '拒绝']);
  click(cards()[0], '始终确认');
  await flush();
  assert.equal(decisions[0].decision, 'approve');
  assert.equal(decisions[0].auto_approve_spawn, true);
  assert.deepEqual(cards()[0].querySelectorAll('button').map(node => node.textContent), ['重试始终确认']);
  click(cards()[0], '重试始终确认');
  await flush();
  assert.deepEqual(decisions[1], decisions[0]);

  wb.log.push(
    { cursor: 3, kind: 'spawn_requested', data: { spawn_id: 'spawn-auto', auto_approved: true } },
    { cursor: 4, kind: 'spawn', data: { spawn_id: 'spawn-auto', auto_approved: true } },
    { cursor: 5, kind: 'started', data: { spawn_id: 'spawn-auto', session_name: '自动创建' } },
    { cursor: 6, kind: 'spawn', data: { spawn_id: 'notice-only', auto_approved: true } });
  await wb.tick();
  assert.equal(cards().length, 1);
  assert.match(wb.ids.main.textContent, /Worker 已启动 · 自动创建/);
  assert.equal(wb.calls.some(call => /\/spawns\/(spawn-auto|notice-only)$/.test(call.path)), false);

  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  const setting = () => wb.ids.main.querySelectorAll('select')[0];
  assert.match(wb.ids.main.textContent, /Worker 启动审批/);
  assert.deepEqual(setting().querySelectorAll('option').map(option => option.textContent), ['每次确认', '始终确认']);
  assert.equal(setting().value, 'true');
  for (const [value, action] of [['false', 'disable'], ['true', 'enable'], ['false', 'disable']]) {
    setting().value = value;
    setting().dispatchEvent(new Event('change'));
    assert.equal(setting().attributes.has('disabled'), true);
    await flush();
    assert.equal(wb.calls.filter(call => call.path.includes('/spawn-auto-approval/')).at(-1)?.path,
      '/spaces/space-a/spawn-auto-approval/' + action);
    assert.equal(setting().value, value);
    assert.equal(setting().attributes.has('disabled'), false);
  }
  pending = [{ ...first, spawn_id: 'spawn-manual' }, { ...first, spawn_id: 'spawn-reject' }];
  await wb.goto(routeHash(base));
  assert.equal(cards().length, 3);
  click(cards().at(-2), '批准');
  await flush();
  assert.equal(decisions[2].decision, 'approve');
  assert.equal(Object.hasOwn(decisions[2], 'auto_approve_spawn'), false);
  assert.equal(enabled, false);
  failDecision = true;
  click(cards().at(-1), '拒绝');
  await flush();
  assert.equal(decisions[3].decision, 'reject');
  assert.equal(Object.hasOwn(decisions[3], 'auto_approve_spawn'), false);
  assert.deepEqual(cards().at(-1).querySelectorAll('button').map(node => node.textContent), ['重试拒绝']);
  click(cards().at(-1), '重试拒绝');
  await flush();
  assert.deepEqual(decisions[4], decisions[3]);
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
  assert.match(wb.ids.main.textContent, /已批准/);
  ticket_state = 'expired';
  await wb.tick();
  assert.match(wb.ids.main.textContent, /Router 请求创建新的 Worker已过期/);
});

test('removing a drafted reply refreshes the timeline and unacted approval expiry', async t => {
  const spawn = { spawn_id: 'spawn-a', space_id: 'space-a', binding_hash: 'binding-a', state: 'pending' };
  let expired = false;
  const wb = await workbench(t, { signedIn: true, fetch: path => {
    if (path === '/approvals') return response({ items: expired ? [] : [spawn] });
    if (path === '/spaces/space-a/spawns/spawn-a') return response({ ...spawn, ticket_state: 'expired' });
  } });
  const main = wb.ids.main;
  const [reply, message] = composerInputs(main);
  reply.textContent = '仍在编辑的回复';
  reply.dispatchEvent(new Event('input'));
  reply.focus();
  const buttons = () => main.querySelectorAll('button').map(button => button.textContent);
  assert.ok(buttons().includes('批准'));
  assert.ok(buttons().includes('拒绝'));
  assert.equal(wb.calls.some(call => call.path.includes('/spawns/')), false);

  expired = true;
  wb.log.splice(0, 1, { cursor: 2, kind: 'message', data: { text: '下一轮的新记录' } });
  await wb.tick();
  assert.equal(composerInputs(main).length, 1);
  assert.equal(composerInputs(main)[0].dataset.focus, message.dataset.focus);
  assert.equal(main.contains(reply), false);
  assert.match(main.textContent, /下一轮的新记录/);
  assert.match(main.textContent, /Router 请求创建新的 Worker已过期/);
  assert.ok(!buttons().includes('批准') && !buttons().includes('拒绝'));
  assert.equal(wb.calls.filter(call => call.path.endsWith('/spawns/spawn-a')).length, 1);
  assert.ok(wb.calls.every(call => call.options.method !== 'POST'));
});

test('PMO explains unavailable Codex profiles and clears the warning when the Daemon recovers', async t => {
  let status = { router_issue: 'isolated_home_not_logged_in', worker_issue: 'isolated_home_not_logged_in' };
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => {
      if (path === '/workbench/host.json') return response({ host_mode: 'real' });
      if (path.endsWith('/router/command-approval')) return response(status);
      if (path.endsWith('/log?after=0')) return response({ items: [
        { cursor: 1, kind: 'message', data: { text: '你好', message_id: 'm1', delivery_state: 'delivered' } },
      ] });
    },
  });
  assert.match(wb.ids.main.textContent, /Codex 未登录.*无需重发.*Router 和 Worker/);
  assert.doesNotMatch(wb.ids.main.textContent, /正在等待 Router 回复/);
  status = { worker_issue: 'isolated_home_not_logged_in' };
  await wb.tick();
  assert.match(wb.ids.main.textContent, /暂时无法启动新的 Worker/);
  assert.doesNotMatch(wb.ids.main.textContent, /Router 暂时无法回复/);
  status = {};
  await wb.tick();
  assert.doesNotMatch(wb.ids.main.textContent, /Codex 未登录/);
});
