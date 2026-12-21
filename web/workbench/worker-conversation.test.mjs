import assert from 'node:assert/strict';
import test from 'node:test';
import { createAPI, routeHash } from '../workbench.js';
import {
  projects, base, parse, response, hasClass, composerInputs, flush, deferred, workbench, assertFocusAnchors,
} from './test-helpers.mjs';

test('Router rename and Worker actions share the layer and restore narrow member navigation', async t => {
  let workers = [{ worker_id: 'worker-a', session_name: '旧名称', display_name: '旧名称' }];
  let finishDelete;
  const space = { space_id: 'space-a', project_id: 'space-a', name: '项目 A', state: 'running' };
  let rejectDelete = true;
  const workerPath = '/spaces/space-a/workers';
  const wb = await workbench(t, {
    viewportWidth: 640,
    fetch: async (path, options) => {
      if (path === '/spaces/space-a') return response({ space, tasks: [] });
      if (path === '/spaces/space-a/router/rename') {
        space.session_name = space.display_name = JSON.parse(options.body).session_name;
        return response(space);
      }
      if (path === workerPath) return response({ workers });
      if (path === workerPath + '/worker-a/rename') {
        const { session_name } = JSON.parse(options.body);
        workers = [{ ...workers[0], session_name, display_name: session_name }];
        return response(workers[0]);
      }
      if (path === workerPath + '/worker-a/delete') {
        if (rejectDelete) {
          rejectDelete = false;
          return response({ code: 'not_ready' }, 409);
        }
        return new Promise(resolve => {
          finishDelete = () => {
            workers = [];
            resolve(response({ worker_id: 'worker-a', deleted: true }));
          };
        });
      }
    },
  });
  const { layer, members, menu, close, announcement, 'layer-content': content } = wb.ids;
  const control = (root, label) => root.querySelectorAll('button').find(node => node.textContent === label);
  const click = node => node.dispatchEvent(new Event('click'));
  const submit = () => content.querySelectorAll('form')[0].requestSubmit();
  const router = [...members.walk()].find(node => node.attributes.get('aria-label') === 'Router');
  assert.ok(control(router, '改名'));
  assert.equal(control(router, '删除'), undefined);
  assert.ok(control(members, '删除'));

  click(control([...members.walk()].find(node => node.attributes.get('aria-label') === 'Worker'), '改名'));
  assert.equal(layer.open, true);
  assert.equal(layer.dataset.mode, 'member');
  assertFocusAnchors(content);
  const [field] = content.querySelectorAll('input');
  assert.equal(field, wb.doc.activeElement);
  assert.equal(field.value, '旧名称');
  field.value = '  新名称  ';
  field.dispatchEvent(new Event('input'));
  submit();
  await flush();
  assert.equal(layer.open, false);
  assert.match(members.textContent, /新名称/);
  const rename = wb.calls.find(call => call.path.endsWith('/rename'));
  assert.equal(rename.options.method, 'POST');
  assert.equal(JSON.parse(rename.options.body).session_name, '新名称');
  assert.ok(JSON.parse(rename.options.body).request_id);

  click(menu);
  assert.equal(layer.dataset.mode, 'nav');
  const routerIn = root => [...root.walk()].find(node => node.attributes.get('aria-label') === 'Router');
  click(control(routerIn(content), '改名'));
  const [routerField] = content.querySelectorAll('input');
  assert.equal(routerField.value, 'Codex');
  routerField.value = '项目协调员';
  routerField.dispatchEvent(new Event('input'));
  submit();
  await flush();
  assert.equal(layer.open, true);
  assert.equal(layer.dataset.mode, 'nav');
  assert.match(routerIn(members).textContent, /项目协调员/);
  assert.match(routerIn(content).textContent, /项目协调员/);
  assert.equal(wb.doc.activeElement, control(routerIn(content), '改名'));
  assert.equal(wb.ids['project-name'].textContent, '项目 A');
  const renameRouter = wb.calls.find(call => call.path === '/spaces/space-a/router/rename');
  assert.equal(renameRouter.options.method, 'POST');
  assert.equal(JSON.parse(renameRouter.options.body).session_name, '项目协调员');
  click(control(content, '删除'));
  assert.equal(layer.dataset.mode, 'member');
  assert.match(content.textContent, /删除「新名称」/);
  assert.equal(wb.doc.activeElement, control(content, '取消'));
  assert.ok(hasClass(control(content, '确认删除'), 'danger'));
  click(control(content, '取消'));
  assert.equal(layer.dataset.mode, 'nav');
  assert.equal(wb.doc.activeElement, control(content, '删除'));
  click(control(content, '删除'));
  submit();
  await flush();
  assert.match(content.textContent, /仍有执行中的任务或正在启动/);
  submit();
  await flush();
  assert.equal(close.disabled, true);
  assert.ok(control(content, '取消').attributes.has('disabled'));
  layer.dispatchEvent(new Event('cancel', { cancelable: true }));
  assert.equal(layer.dataset.mode, 'member');

  finishDelete();
  await flush();
  assert.equal(layer.open, true);
  assert.equal(layer.dataset.mode, 'nav');
  assert.match(content.textContent, /暂无会话/);
  assert.match(members.textContent, /暂无会话/);
  assert.equal(announcement.textContent, '成员已删除。');
  const deletions = wb.calls.filter(call => call.path === workerPath + '/worker-a/delete');
  assert.equal(deletions.length, 2);
  assert.equal(deletions[0].options.method, 'POST');
  assert.deepEqual(Object.keys(JSON.parse(deletions[0].options.body)), ['request_id']);
  assert.equal(deletions[0].options.body, deletions[1].options.body);
  wb.log.push({ cursor: 2, kind: 'worker_removed', data: { text: '仅发给 Router 的后台通知' } });
  const readsBefore = wb.calls.filter(call => call.path === workerPath).length;
  await wb.tick();
  assert.equal(wb.calls.filter(call => call.path === workerPath).length, readsBefore + 1);
  assert.match(content.textContent, /暂无会话/);
  assert.doesNotMatch(wb.ids.main.textContent, /仅发给 Router 的后台通知/);
});

test('Worker deep links validate against successful member reads and restore through tabs and task details', async t => {
  const hash = routeHash({ ...base, workerId: 'worker-a' });
  assert.equal(hash, '#/p/space-a/w/worker-a');
  let memberFailure = true;
  let members = [{ worker_id: 'worker-a', state: 'attached', session_name: '排查会话' }];
  const wb = await workbench(t, {
    hash,
    viewportWidth: 480,
    scrollHeight: 900,
    clientHeight: 400,
    fetch: path => {
      if (path === '/spaces/space-a/workers') return memberFailure ? response({}, 503) : response({ workers: members });
      if (path.startsWith('/spaces/space-a/log')) return response({ items: [
        { cursor: 1, kind: 'result', data: { worker_id: 'worker-a', task_id: 'task-a', summary: '已排查' } },
      ] });
    },
  });
  assert.equal(wb.location.hash, hash);
  assert.match(wb.ids.main.textContent, /成员读取失败，将自动重试/);
  memberFailure = false;
  await wb.tick(wb.delays()[0]);
  assert.equal(wb.location.hash, hash);
  assert.equal(wb.ids.main.querySelectorAll('h1')[0].textContent, '排查会话');
  assertFocusAnchors(wb.ids.main);
  assert.equal(wb.scroll.scrollTop, 500);
  const link = (container, href) => container.querySelectorAll('a').find(node => node.attributes.get('href') === href);
  const tab = () => wb.ids.main.querySelectorAll('a').find(node => hasClass(node, 'tab-link') && node.textContent === '会话');
  assert.equal(tab().attributes.get('aria-current'), 'page');
  assert.equal(link(wb.ids.members, hash).attributes.get('aria-current'), 'page');
  wb.scroll.scrollTop = 93;

  await wb.goto('#/p/space-a/settings');
  assert.equal(tab().attributes.get('href'), hash);
  await wb.goto(hash);
  assert.equal(wb.scroll.scrollTop, 93);

  const task = link(wb.ids.main, '#/p/space-a/tasks/task-a');
  task.dispatchEvent(new Event('click', { cancelable: true }));
  await flush();
  assert.deepEqual(wb.history.state, { from: 'pmo', projectId: 'space-a', item: 'task-a', worker_id: 'worker-a' });
  assertFocusAnchors(wb.ids['task-drawer']);
  wb.ids['task-drawer-close'].dispatchEvent(new Event('click'));
  await wb.goto(wb.location.hash);
  assert.equal(wb.location.hash, hash);

  await wb.goto(routeHash(base));
  wb.ids.menu.dispatchEvent(new Event('click'));
  const member = link(wb.ids['layer-content'], hash);
  assertFocusAnchors(wb.ids['layer-content']);
  assert.equal(member.localName, 'a');
  assert.equal(member.attributes.get('tabindex'), undefined);
  member.focus();
  // Native keyboard activation of a link dispatches click, then follows href.
  member.dispatchEvent(new Event('click', { cancelable: true }));
  await wb.goto(hash);
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.doc.activeElement.dataset.focus, 'conversation-title');

  link(wb.ids.main, '#/p/space-a/tasks/task-a').dispatchEvent(new Event('click', { cancelable: true }));
  await flush();
  members = [];
  await wb.tick();
  wb.ids['task-drawer-close'].dispatchEvent(new Event('click'));
  assert.equal(wb.location.hash, '#/p/space-a/tasks');
  const unavailable = /该 Worker 不可用，已返回 Router/;
  for (const tab of ['tasks', 'settings']) {
    await wb.goto(hash);
    assert.equal(wb.location.hash, routeHash(base));
    assert.match(wb.ids.main.textContent, unavailable);
    assert.match(wb.ids.announcement.textContent, unavailable);
    await wb.goto('#/p/space-a/' + tab);
    assert.doesNotMatch(wb.ids.main.textContent, unavailable);
    assert.doesNotMatch(wb.ids.announcement.textContent, unavailable);
  }
  await wb.goto('#/p/space-b/w/worker-a');
  assert.equal(wb.location.hash, '#/p/space-b');
  assert.match(wb.ids.announcement.textContent, unavailable);
  members = [{ worker_id: 'worker-a', state: 'attached', session_name: '排查会话' }];
  await wb.goto(hash);
  assert.equal(wb.location.hash, hash);
  assert.doesNotMatch(wb.ids.main.textContent, unavailable);
  assert.doesNotMatch(wb.ids.announcement.textContent, unavailable);
});

test('Worker timeline associates tasks, replies and receipts before filtering and keeps shared questions', async t => {
  const item = (cursor, kind, data) => ({ cursor, kind, data });
  const events = [
    item(1, 'reply', { item_id: 'question-a', reply_id: 'reply-a', text: '更早的答复' }),
    item(2, 'result', { task_id: 'later-task', summary: '这个结果属于 A' }),
    item(3, 'result', { task_id: 'other-task', summary: '这个结果属于 B' }),
    item(4, 'message', { worker_id: 'worker-a', work_id: 'read-work', sender_role: 'user', text: '用户直发已读', delivery_state: 'read' }),
    item(5, 'delivery_receipt', { work_id: 'read-work', delivery_state: 'failed', delivery_reason: 'host_rejected' }),
    item(6, 'message', { worker_id: 'worker-a', work_id: 'pending-work', sender_role: 'user', text: '自主协作排队', delivery_state: 'queued' }),
    item(7, 'message', { worker_id: 'worker-a', work_id: 'controlled-work', delivery_id: 'delivery', sender_role: 'user', text: '受控已提醒' }),
    item(8, 'delivery_receipt', { delivery_id: 'delivery', delivery_state: 'delivered' }),
    item(9, 'question', { work_id: 'question-a', worker_id: 'worker-a', text: '此前提问' }),
    item(10, 'task', { task: { task_id: 'later-task', worker_id: 'worker-a' } }),
    item(11, 'message', { worker_id: 'worker-a', work_id: 'legacy', text: 'Router 旧消息', delivery_state: 'unknown', delivery_reason: 'host_unconfirmed' }),
    item(12, 'question', { work_id: 'open', worker_id: 'worker-a', text: '待答复问题' }),
    item(13, 'message', { worker_id: 'worker-a', work_id: 'failed-work', sender_role: 'user', text: '被拒绝的投递' }),
    item(14, 'delivery_receipt', { work_id: 'failed-work', delivery_state: 'failed', delivery_reason: 'host_rejected' }),
    item(15, 'decision', { work_id: 'decision', text: '无归属确认' }),
    item(16, 'message', { worker_id: 'worker-a', work_id: 'unsupported-work', sender_role: 'user', text: '宿主无法投递的消息' }),
    item(17, 'delivery_receipt', { work_id: 'unsupported-work', delivery_state: 'unsupported', delivery_reason: 'host_unavailable' }),
    item(18, 'message', { worker_id: 'worker-a', work_id: 'worker-note', sender_role: 'worker', text: 'Worker 新消息' }),
    item(19, 'message', { work_id: 'router-note', item_id: 'worker-note', sender_role: 'router', from: 'space-a', text: 'Router 跟进' }),
    item(20, 'message', { work_id: 'worker-followup', item_id: 'router-note', sender_role: 'worker', text: 'Worker 再跟进' }),
    item(21, 'worker_reply', { worker_id: 'worker-a', item_id: 'read-work', reply_id: 'private', text: '私聊答复' }),
    item(22, 'worker_reply', { worker_id: 'worker-b', text: '另一位的私聊' }),
    item(23, 'worker_reply', { worker_id: 'worker-a', item_id: 'controlled-work', outcome: 'no_answer' }),
  ];
  const hash = routeHash({ ...base, workerId: 'worker-a' });
  const reply = deferred();
  let posts = 0;
  const wb = await workbench(t, {
    hash,
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: [...events].reverse() });
      if (path === '/spaces/space-a' && options.method === 'GET') return response({
        space: { state: 'running' }, tasks: [{ task_id: 'other-task', worker_id: 'worker-b' }],
      });
      if (path.endsWith('/inbox/open/replies')) { posts++; return reply.promise; }
    },
  });
  const main = wb.ids.main;
  const entry = label => [...main.walk()].find(node => hasClass(node, 'entry') && node.textContent.includes(label));
  const replyForm = () => entry('待答复问题').querySelectorAll('form')[0];
  assert.match(main.textContent, /这个结果属于 A/);
  assert.doesNotMatch(main.textContent, /这个结果属于 B|无归属确认|正在等待 Router 回复/);
  assert.match(entry('用户直发已读').textContent, /用户发给 Worker 的消息.*已读/);
  assert.doesNotMatch(entry('用户直发已读').textContent, /投递失败/);
  assert.match(entry('自主协作排队').textContent, /已入箱/);
  assert.match(entry('受控已提醒').textContent, /已提醒/);
  assert.match(entry('被拒绝的投递').textContent, /投递失败.*宿主拒绝投递/);
  assert.match(entry('宿主无法投递的消息').textContent, /宿主不支持此操作.*宿主缺少投递能力/);
  assert.match(entry('Router 旧消息').textContent, /Router 给 Worker 的消息/);
  assert.doesNotMatch(entry('Router 旧消息').textContent, /已提醒|已入箱|已读|投递结果待核实|宿主未返回可验证回执/);
  assert.match(entry('Worker 新消息').textContent, /Worker 给 Router 的消息/);
  assert.match(entry('Router 跟进').textContent, /Router 给 Worker 的消息/);
  assert.ok(entry('Worker 再跟进'));
  assert.ok(entry('更早的答复'));
  assert.ok(hasClass(entry('私聊答复'), 'chat-agent'));
  assert.match(main.textContent, /Worker 已结束，未生成回复/);
  assert.doesNotMatch(main.textContent, /另一位的私聊/);
  assert.equal(entry('此前提问').querySelectorAll('form').length, 0);
  const form = replyForm();
  composerInputs(form)[0].textContent = '答复一次';
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  await wb.goto(routeHash(base));
  assert.match(main.textContent, /待答复问题/);
  assert.match(main.textContent, /这个结果属于 A/);
  assert.doesNotMatch(main.textContent, /Router 旧消息|用户直发已读|自主协作排队|受控已提醒|私聊答复|另一位的私聊|Worker 已结束/);
  const summaries = [...main.walk()].filter(node => hasClass(node, 'entry') &&
    node.querySelectorAll('a').some(link => link.textContent.startsWith('查看 ') && link.attributes.get('href') === hash));
  assert.doesNotMatch(main.textContent, /用户发给 Worker 的消息|正在等待 Router 回复/);
  assert.equal(summaries.length, 4);
  assert.equal(summaries.filter(card => card.textContent.includes('Worker 给 Router 的消息')).length, 2);
  for (const summary of summaries) {
    assert.doesNotMatch(summary.textContent, /投递失败|宿主拒绝投递|宿主不支持此操作|宿主缺少投递能力|投递结果待核实|宿主未返回可验证回执|已入箱|已提醒|已读/);
  }
  assert.equal(replyForm().querySelectorAll('button')[0].disabled, true);
  replyForm().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(posts, 1);
  reply.resolve(response({ space_id: 'space-a', item_id: 'open', reply_id: 'saved' }));
  await flush();
  assert.equal(replyForm(), undefined);
  await wb.goto(hash);
  assert.equal(replyForm(), undefined);
});

test('Worker drafts and uncertain sends stay scoped when responses arrive after a switch', async t => {
  const workers = [
    { worker_id: 'worker-a', session_name: 'A 会话', state: 'attached', activity_state: 'offline' },
    { worker_id: 'worker-b', session_name: 'B 会话', state: 'attached' },
  ];
  const first = deferred();
  const entries = [
    { cursor: 11, kind: 'message', data: { worker_id: 'worker-a', sender_role: 'router', text: 'A 的引用来源' } },
    { cursor: 12, kind: 'message', data: { worker_id: 'worker-b', sender_role: 'router', text: 'B 的引用来源' } },
  ];
  const requests = [];
  const hash = workerId => routeHash({ ...base, workerId });
  const wb = await workbench(t, {
    hash: hash('worker-a'),
    fetch: (path, options) => {
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path.startsWith('/spaces/space-a/log')) return response({ items: entries });
      if (path.endsWith('/workers/worker-a/messages')) {
        const body = JSON.parse(options.body);
        requests.push(body);
        return requests.length === 1 ? first.promise : response({
          work_id: 'saved', worker_id: 'worker-a', space_id: 'space-a', kind: 'message', sender_role: 'user',
          text: body.text, delivery_state: 'queued', reply_to: { cursor: 11, text: 'A 的引用来源' },
        }, 202);
      }
    },
  });
  const form = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const area = () => composerInputs(form())[0];
  const quote = () => form().querySelectorAll('blockquote')[0]?.textContent;
  const selectQuote = cursor => wb.ids.main.querySelectorAll('button').find(button => button.dataset.focus === 'quote-message:' + cursor)
    .dispatchEvent(new Event('click'));
  const type = value => { area().textContent = value; area().dispatchEvent(new Event('input')); };
  const send = () => form().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(area().attributes.get('data-placeholder'), '发给A 会话');
  assert.equal(area().attributes.get('role'), 'textbox');
  assert.equal(area().attributes.get('aria-haspopup'), undefined);
  type('@B 会话');
  selectQuote(11);
  assert.equal(quote(), 'A 的引用来源');
  assert.equal(form().querySelectorAll('div').some(node => hasClass(node, 'mention-menu')), false);
  send();
  await wb.goto(hash('worker-b'));
  assert.equal(area().textContent, '');
  assert.equal(quote(), undefined);
  selectQuote(12);
  type('B 的草稿');
  first.reject(new Error('network timeout'));
  await flush();
  assert.equal(area().textContent, 'B 的草稿');
  assert.doesNotMatch(wb.ids.main.textContent, /提交结果未知|@B 会话/);
  await wb.goto(hash('worker-a'));
  assert.equal(area().textContent, '@B 会话');
  assert.equal(quote(), 'A 的引用来源');
  assert.match(wb.ids.main.textContent, /提交结果未知/);
  send();
  await flush();
  assert.deepEqual(requests[1], requests[0]);
  assert.equal(requests[0].reply_to_cursor, 11);
  assert.match(wb.ids.main.textContent, /@B 会话.*已入箱/s);
  assert.equal(area().textContent, '');
  assert.equal(quote(), undefined);
  await wb.goto(hash('worker-b'));
  assert.equal(area().textContent, 'B 的草稿');
  assert.equal(quote(), 'B 的引用来源');
  workers[1].state = 'detached';
  await wb.tick();
  assert.equal(form(), undefined);
  assert.match(wb.ids.main.textContent, /已退出，仍可查看协作记录/);
});

test('project settings renames the project and keeps the Router name', async t => {
  const space = {
    space_id: 'space-a', project_id: 'space-a', name: '项目 A', state: 'ready',
    session_name: '项目协调员', display_name: '项目协调员',
  };
  const bodies = [];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'settings' }),
    fetch: (path, options) => {
      if (path === '/spaces') return response({ items: [space] });
      if (path === '/spaces/space-a') return response({ space, tasks: [] });
      if (path !== '/spaces/space-a/rename') return;
      assert.equal(options.method, 'POST');
      const body = JSON.parse(options.body);
      bodies.push(body);
      if (bodies.length === 1) return response({ code: 'invalid_display_name' }, 400);
      if (bodies.length === 2) throw new Error('network down');
      space.name = body.name;
      return response({ ...space, session_name: '意外的会话名', display_name: '意外的展示名' });
    },
  });
  const { main, layer, members, announcement, projects } = wb.ids;
  const click = (container, label) => container.querySelectorAll('button')
    .find(node => node.textContent === label).dispatchEvent(new Event('click'));
  const form = () => main.querySelectorAll('form')[0];
  const field = () => form().querySelectorAll('input')[0];
  const change = value => {
    field().value = value;
    field().dispatchEvent(new Event('input'));
  };
  const submit = async () => {
    form().requestSubmit();
    await flush();
  };

  click(main, '修改项目名称');
  assert.equal(Boolean(layer.open), false);
  assert.equal(field().value, '项目 A');
  assert.equal(field().attributes.get('name'), 'name');
  assert.equal(form().querySelectorAll('label')[0].textContent, '项目名称');
  assert.ok(hasClass(form().querySelectorAll('button')[1].parentNode, 'form-actions'));
  change(' ');
  await submit();
  assert.match(form().textContent, /请输入项目名称。/);
  assert.equal(bodies.length, 0);

  change('不可用/名称');
  await submit();
  assert.match(form().textContent, /此名称不可用，请修改后重试。/);
  change('  新项目名称  ');
  await submit();
  assert.match(form().textContent, /提交结果未知/);
  await submit();
  assert.ok(bodies[2].request_id);
  assert.deepEqual(Object.keys(bodies[2]).sort(), ['name', 'request_id']);
  assert.deepEqual(bodies[2], bodies[1]);
  assert.equal(bodies[2].name, '新项目名称');
  assert.equal(wb.ids['project-name'].textContent, '新项目名称');
  assert.equal(field().value, '新项目名称');
  assert.equal(announcement.textContent, '项目已改名。');
  assert.match(members.textContent, /项目协调员/);
  assert.doesNotMatch(members.textContent, /意外的/);
  click(main, '取消');
  click(main, '修改项目名称');
  assert.equal(field().value, '新项目名称');

  projects.dispatchEvent(new Event('click'));
  assert.match(wb.ids['project-menu'].textContent, /新项目名称/);
  click(main, '删除项目');
  assert.match(wb.ids['layer-content'].textContent, /删除「新项目名称」/);
});

test('renameSpace treats a mismatched project or missing name as an unknown result', async () => {
  const replies = [
    { project_id: 'space-b', name: '新项目名称' },
    { project_id: 'space-a' },
  ];
  const api = createAPI(async () => response(replies.shift()));
  for (let i = 0; i < 2; i++) {
    const result = await api.renameSpace('space-a', { request_id: 'rename', name: '新项目名称' });
    assert.deepEqual(result, { state: 'unknown' });
  }
});
