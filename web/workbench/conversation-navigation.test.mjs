import assert from 'node:assert/strict';
import test from 'node:test';
import { routeHash, routeState } from '../workbench.js';
import {
  serverId, base, response, hasClass, composerInputs, flush, workbench,
} from './test-helpers.mjs';

test('a delivered PMO message waits below the conversation until its Router reply arrives', async t => {
  const msg = { cursor: 1, kind: 'message', data: { message_id: 'msg', delivery_id: 'msg-work', text: '在吗' } };
  const events = [msg];
  const wb = await workbench(t, { fetch: path => path.startsWith('/spaces/space-a/log') ? response({ items: events }) : undefined });
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  assert.equal(waiting(), undefined);
  events.push({ cursor: 2, kind: 'delivery_receipt', data: { delivery_id: 'msg-work', delivery_state: 'delivered' } });
  await wb.tick();
  assert.equal(waiting().attributes.get('role'), 'status');
  assert.doesNotMatch(wb.ids.main.textContent, /已送入会话/);
  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'another-item', text: '另一条回复', work_id: 'other' } });
  await wb.tick();
  assert.ok(waiting());
  events.push({ cursor: 4, kind: 'reply', data: { item_id: 'msg', text: '我在', work_id: 'reply' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.match(wb.ids.main.textContent, /我在/);
});

test('a newer Workbench reply clears the waiting indicator left by earlier Workbench messages', async t => {
  const message = (cursor, id, text) => ({ cursor, kind: 'message', data: { message_id: id, delivery_id: id, text, delivery_state: 'delivered' } });
  const events = [message(1, 'historic', '早先的问题')];
  const submitted = message(2, 'old', '当前页面发出的旧问题');
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        return response({ ...submitted.data, kind: 'message', space_id: 'space-a', delivery_state: 'queued' }, 202);
      }
    },
  });
  const waiting = () => [...wb.ids.main.walk()].some(node => hasClass(node, 'reply-wait'));
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  area.textContent = submitted.data.text;
  area.dispatchEvent(new Event('input'));
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  events.push(submitted, message(3, 'new', '后来发的问题'));
  await wb.tick();
  assert.equal(waiting(), true);
  events.push({ cursor: 4, kind: 'reply', data: { item_id: 'new', text: '后来问题的答复' } });
  await wb.tick();
  assert.equal(waiting(), false);
  assert.match(wb.ids.main.textContent, /早先的问题/);
  assert.match(wb.ids.main.textContent, /当前页面发出的旧问题/);

  await wb.goto('#/p/space-b');
  await wb.goto('#/p/space-a');
  assert.equal(waiting(), false);

  events.push(message(5, 'latest', '新的问题'));
  await wb.tick();
  assert.equal(waiting(), true);
  events.push({ cursor: 6, kind: 'reply', data: { item_id: 'old', text: '早先问题的迟到答复' } });
  await wb.tick();
  assert.equal(waiting(), true);
  events.push({ cursor: 7, kind: 'router_reply_closed', data: { item_id: 'latest', outcome: 'no_answer' } });
  await wb.tick();
  assert.equal(waiting(), false);
  assert.match(wb.ids.main.textContent, /Router 已结束，未生成回复/);
});

test('terminal Feishu Router outcomes stop waiting only for their original messages', async t => {
  const events = ['第一条', '第二条', '第三条'].flatMap((text, index) => {
    const id = 'feishu-' + index;
    return [
      { cursor: index * 2 + 1, kind: 'message', data: { message_id: id, delivery_id: id, text, origin_channel: 'feishu' } },
      { cursor: index * 2 + 2, kind: 'delivery_receipt', data: { delivery_id: id, delivery_state: 'delivered' } },
    ];
  });
  const wb = await workbench(t, { fetch: path => path.startsWith('/spaces/space-a/log') ? response({ items: events }) : undefined });
  const messages = () => wb.ids.main.querySelectorAll('article').filter(node => hasClass(node, 'chat-user'));
  const waiting = () => [...wb.ids.main.walk()].some(node => hasClass(node, 'reply-wait'));
  assert.equal(waiting(), true);

  events.push(
    { cursor: 7, kind: 'router_reply_closed', data: { item_id: 'other-message', outcome: 'cancelled' } },
    { cursor: 8, kind: 'router_reply_closed', data: { item_id: 'feishu-0', outcome: 'failed' } },
    { cursor: 9, kind: 'router_reply_closed', data: { item_id: 'feishu-1', outcome: 'cancelled' } },
  );
  await wb.tick();
  assert.equal(waiting(), true);
  assert.match(messages()[0].textContent, /Router 回合失败/);
  assert.match(messages()[1].textContent, /Router 回合已取消/);
  assert.deepEqual(messages()[2].querySelectorAll('p').map(node => node.textContent), ['第三条']);

  events.push({ cursor: 10, kind: 'router_reply_closed', data: { item_id: 'feishu-2', outcome: 'no_answer' } });
  await wb.tick();
  assert.equal(waiting(), false);
  assert.match(messages()[2].textContent, /Router 已结束，未生成回复/);

  await wb.goto('#/p/space-b');
  await wb.goto('#/p/space-a');
  assert.equal(waiting(), false);
  assert.match(messages()[2].textContent, /Router 已结束，未生成回复/);
});

test('deep links, history back/forward, reload and legacy links restore state honestly', async t => {
  const legacyPrefix = '#/s/' + encodeURIComponent(serverId) + '/p/space-a';
  const taskPath = '#/p/space-a/tasks/task-a';
  const fromState = routeState({ ...base, tab: 'tasks', item: 'task-a', from: 'pmo' });

  // Legacy hash with from=pmo strips origin/tab/query from URL and moves return source to history.state.
  const wb = await workbench(t, { hash: legacyPrefix + '/tab/tasks?item=task-a&from=pmo' });
  assert.equal(wb.location.hash, taskPath);
  assert.deepEqual(wb.history.state, fromState);
  assert.match(wb.ids['task-drawer'].textContent, /任务 A 摘要/);
  assert.ok(wb.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')));

  // Polling keeps the history.state-backed return link intact without re-adding query params.
  await wb.tick();
  assert.equal(wb.location.hash, taskPath);
  assert.ok(wb.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')));

  // Back to 会话 rereads server data; draft stays in memory only.
  const beforeBack = wb.calls.length;
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(wb.location.hash, '#/p/space-a');
  assert.ok(wb.calls.length > beforeBack);
  const editor = composerInputs(wb.ids.main).at(-1);
  editor.textContent = '仅内存草稿';
  editor.dispatchEvent(new Event('input'));

  // Forward to task detail (with history.state) and back preserves in-memory draft without replaying POSTs.
  await wb.goto(taskPath, fromState);
  assert.ok(wb.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')));
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(composerInputs(wb.ids.main).at(-1).textContent, '仅内存草稿');
  assert.equal(wb.calls.some(call => call.options.method === 'POST'), false);

  // Legacy tab/pmo, tab/tasks, tab/settings, tab/router, and removed tabs normalize to new paths.
  await wb.goto(legacyPrefix + '/tab/pmo');
  assert.equal(wb.location.hash, '#/p/space-a');

  await wb.goto(legacyPrefix + '/tab/tasks');
  assert.equal(wb.location.hash, '#/p/space-a/tasks');

  await wb.goto(legacyPrefix + '/tab/settings');
  assert.equal(wb.location.hash, '#/p/space-a/settings');

  await wb.goto(legacyPrefix + '/tab/tasks?item=task-a');
  assert.equal(wb.location.hash, taskPath);
  assert.equal(wb.history.state, null);
  assert.equal(wb.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')), false);

  const legacyTasks = legacyPrefix + '/tab/router?view=tasks&item=task-a';
  await wb.goto(legacyTasks);
  assert.equal(wb.location.hash, taskPath);
  assert.match(wb.ids['task-drawer'].textContent, /任务 A 摘要/);

  const legacyLibrary = legacyPrefix + '/tab/library?item=file&from=router-tasks&fromItem=task-a';
  await wb.goto(legacyLibrary);
  assert.equal(wb.location.hash, '#/p/space-a');
  assert.match(wb.ids.main.textContent, /旧视图地址已调整/);

  // New-form hashes with leftover or invalid query strings are scrubbed via replaceState.
  await wb.goto('#/p/space-a?from=pmo');
  assert.equal(wb.location.hash, '#/p/space-a');
  assert.equal(wb.history.state, null);
  assert.match(wb.ids.main.textContent, /参数无效/);

  await wb.goto('#/p/space-a/tasks/task-a?from=bad', fromState);
  assert.equal(wb.location.hash, taskPath);
  assert.equal(wb.history.state, null);
  assert.match(wb.ids.main.textContent, /返回来源无效/);
  assert.equal(wb.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')), false);

  await wb.goto('#/p/space-a/settings?x=1');
  assert.equal(wb.location.hash, '#/p/space-a/settings');
  assert.match(wb.ids.main.textContent, /参数无效/);

  await wb.goto('#/p/space-a?');
  assert.equal(wb.location.hash, '#/p/space-a');

  await wb.goto('#/p/space-a/tasks?item=..');
  assert.equal(wb.location.hash, '#/p/space-a/tasks');
  assert.match(wb.ids.main.textContent, /条目地址无效/);

  // Unknown origin on legacy links or missing project stops at unavailable fallback without cross-jumping.
  await wb.goto('#/s/' + encodeURIComponent('https://other.example') + '/p/space-a/tab/pmo');
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  assert.equal(wb.ids.rail.hidden, true);
  assert.match(wb.ids.main.textContent, /该源站或项目不可用/);

  await wb.goto('#/p/missing');
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  assert.equal(wb.ids.rail.hidden, true);
  assert.match(wb.ids.main.textContent, /该源站或项目不可用/);

  // Reloading a task URL without history.state opens the task cleanly without a stale return source.
  const freshTask = await workbench(t, { hash: taskPath });
  assert.equal(freshTask.location.hash, taskPath);
  assert.match(freshTask.ids['task-drawer'].textContent, /任务 A 摘要/);
  assert.equal(freshTask.ids['task-drawer'].querySelectorAll('a').some(link => link.textContent.includes('返回会话')), false);

  // Reloading in a fresh workbench instance restores route from hash and clears prior memory drafts.
  const reloaded = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }) });
  assert.equal(composerInputs(reloaded.ids.main).at(-1).textContent, '');
  assert.equal(reloaded.calls.some(call => call.options.method === 'POST'), false);
});

test('member rows show confirmed unreachability alongside session details', async t => {
  let workers;
  const wb = await workbench(t, {
    fetch: path => {
      if (path === '/spaces/space-a/workers' && workers) return response({ workers });
    },
  });
  for (const [activity_state, activity_reason, status, unreachable] of [
    ['online', undefined, 'online', false],
    ['offline', undefined, 'offline', false],
    ['offline', 'daemon_unreachable', 'offline', true],
    ['offline', 'invalid', 'offline', false],
    ['unknown', 'daemon_unreachable', 'offline', false],
    ['invalid', 'daemon_unreachable', 'offline', false],
    [undefined, undefined, 'offline', false],
    ['online', 'daemon_unreachable', 'online', false],
  ]) {
    workers = [{ worker_id: 'worker-a', session_name: '主会话', activity_state, activity_reason }];
    await wb.tick();
    const row = [...wb.ids.members.walk()].find(node => hasClass(node, 'member-row'));
    const dot = [...row.walk()].find(node => hasClass(node, 'status-dot'));
    const reason = [...row.walk()].find(node => hasClass(node, 'member-activity-reason'));
    assert.ok(hasClass(dot, status));
    assert.ok(!hasClass(dot, 'unknown'));
    assert.equal(dot.textContent, status === 'online' ? '在线' : '离线');
    assert.equal(reason?.textContent, unreachable ? '电脑不可达' : undefined);
    if (reason) assert.equal(reason.parentNode, row);
    assert.doesNotMatch(row.textContent, /会话已删除|agent 已退出|暂无实时活动证据/);
  }
});

test('Router updates appear once in the main conversation without answering a pending user message', async t => {
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'pending', text: '进度如何', delivery_state: 'delivered' } },
    { cursor: 2, kind: 'router_message', data: { message_id: 'update', sender_role: 'router', text: '第一项核验完成' } },
  ];
  const wb = await workbench(t, { fetch: path => path.startsWith('/spaces/space-a/log') ? response({ items: events }) : undefined });
  const entries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-agent'));
  const waiting = () => entries().some(node => hasClass(node, 'reply-wait'));
  assert.ok(waiting());
  const update = entries().find(node => node.textContent.includes('第一项核验完成'));
  assert.match(update.attributes.get('aria-label'), /Router 消息/);
  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'pending', text: '已安排第二项' } });
  await wb.tick();
  assert.equal(waiting(), false);
  events.push({ cursor: 4, kind: 'router_message', data: { message_id: 'final', sender_role: 'router', text: '全部核验完成' } });
  await wb.tick();
  assert.equal(entries().filter(node => node.textContent.includes('全部核验完成')).length, 1);
  await wb.goto(routeHash({ ...base, workerId: 'worker-a' }));
  assert.doesNotMatch(wb.ids.main.textContent, /第一项核验完成|全部核验完成/);
});
