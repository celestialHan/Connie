import assert from 'node:assert/strict';
import test from 'node:test';
import { createAPI, createSpaceErrorMessage, parseRoute, routeHash } from '../workbench.js';
import {
  serverId, projects, base, parse, response, hasClass, composerInputs, flush, deferred, workbench,
} from './test-helpers.mjs';

test('createSpace API submits only request_id and name, parses 409 not_ready distinctly, and keeps existing API errors intact', async () => {
  const calls = [];
  const queue = [
    response({
      space_id: 'space-new', project_id: 'space-new', name: '搭建工作台', state: 'awaiting_attach',
      daemon_id: 'secret-daemon', owner_id: 'local-user', scope: { directories: ['/private'], actions: ['edit'] },
    }, 201),
    response({ code: 'not_ready', message: 'prerequisite is missing', daemon_id: 'hidden' }, 409),
    response({ code: 'conflict', message: 'request body differs' }, 409),
    response({ code: 'unauthorized', message: 'forbidden' }, 403),
    response({ code: 'method_not_allowed', message: 'not enabled' }, 405),
    response({ code: 'internal_error', message: 'boom' }, 503),
    response({ space_id: 'missing-project-id', name: 'bad' }, 201),
    response({ code: 'not_ready', message: 'ignored for approvals' }, 409),
  ];
  const api = createAPI(async (url, options) => {
    calls.push({ url, method: options.method, credentials: options.credentials, headers: options.headers, body: options.body && JSON.parse(options.body) });
    if (!queue.length) throw new Error('network down');
    return queue.shift();
  });

  const created = await api.createSpace({
    request_id: 'req-1',
    name: '搭建工作台',
    scope: { directories: ['/tmp'], actions: ['edit'] },
    daemon_id: 'daemon-1',
    project_name: '也不应发送',
  });
  assert.deepEqual(calls[0], {
    url: '/v1/collab/workbench/spaces',
    method: 'POST',
    credentials: 'omit',
    headers: { 'Content-Type': 'application/json' },
    body: { request_id: 'req-1', name: '搭建工作台' },
  });
  assert.deepEqual(created, {
    state: 'ready',
    value: { space_id: 'space-new', project_id: 'space-new', name: '搭建工作台', state: 'awaiting_attach' },
  });

  const notReady = await api.createSpace({ request_id: 'req-2', name: '搭建工作台' });
  assert.deepEqual(notReady, { state: 'not_ready', code: 'not_ready', message: 'prerequisite is missing' });
  const notReadyText = createSpaceErrorMessage(notReady);
  assert.match(notReadyText, /Daemon/);
  assert.match(notReadyText, /prerequisite is missing/);
  assert.doesNotMatch(notReadyText, /请确认 Server 监听本机回环地址|工作台访问被拒绝/);

  assert.deepEqual(await api.createSpace({ request_id: 'req-3', name: '搭建工作台' }), {
    state: 'conflict', code: 'conflict', message: 'request body differs',
  });
  assert.equal((await api.createSpace({ request_id: 'req-4', name: '搭建工作台' })).state, 'forbidden');
  assert.equal((await api.createSpace({ request_id: 'req-5', name: '搭建工作台' })).state, 'unconnected');
  assert.equal((await api.createSpace({ request_id: 'req-6', name: '搭建工作台' })).state, 'failed');
  assert.deepEqual(await api.createSpace({ request_id: 'req-7', name: '搭建工作台' }), { state: 'unknown' });

  // Existing approval 409 path keeps exact { state: 'conflict' } semantics without leaking error body.
  assert.deepEqual(await api.decision('spawn-a', { request_id: 'req-8', decision: 'approve', binding_hash: 'bind' }), { state: 'conflict' });

  // Network failure on POST maps to unknown.
  assert.deepEqual(await api.createSpace({ request_id: 'req-9', name: '搭建工作台' }), { state: 'unknown' });
  assert.match(createSpaceErrorMessage({ state: 'unknown' }), /提交结果未知/);
  assert.match(createSpaceErrorMessage({ state: 'failed' }), /读取失败/);
});

function createProjectNameField(content) {
  return content.querySelectorAll('input').find(input => input.attributes.get('id') === 'create-project-name');
}

test('create project flow from empty fallback validates input, posts only request_id and name, and navigates to PMO', async t => {
  const spaces = [];
  const spaceDetails = {};
  const wb = await workbench(t, {
    hash: '',
    fetch: (path, options) => {
      if (path === '/spaces' && options.method === 'GET') return response({ items: spaces });
      if (path === '/spaces' && options.method === 'POST') {
        const body = JSON.parse(options.body);
        const created = { space_id: 'space-new', project_id: 'space-new', name: body.name, state: 'ready' };
        spaces.push(created);
        spaceDetails[created.project_id] = created;
        return response(created, 201);
      }
      if (path === '/spaces/space-new') return response({ space: spaceDetails['space-new'], tasks: [] });
      if (path === '/spaces/space-new/workers') return response({ workers: [] });
      if (path === '/spaces/space-new/log?after=0') return response({ items: [
        { cursor: 1, kind: 'reply', data: { work_id: 'welcome', router_intro: true, text: '嗨，我是这个项目的协调员。' } },
      ] });
    },
  });

  const createBtn = wb.ids.main.querySelectorAll('button').find(btn => btn.textContent === '创建项目');
  assert.ok(createBtn);
  createBtn.dispatchEvent(new Event('click'));

  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'create');
  assert.equal(wb.ids['layer-title'].textContent, '创建项目');
  assert.equal(createBtn.attributes.get('aria-expanded'), 'true');

  const content = wb.ids['layer-content'];
  const labels = content.querySelectorAll('label');
  assert.equal(labels.length, 1);
  assert.equal(labels[0].textContent, '项目名称');
  assert.equal(content.querySelectorAll('textarea').length, 0);
  assert.equal(content.querySelectorAll('input').length, 1);
  const nameField = createProjectNameField(content);
  assert.ok(nameField);
  assert.equal(nameField.attributes.get('type'), 'text');
  assert.equal(nameField.attributes.has('rows'), false);
  assert.equal(nameField.parentNode, labels[0]);
  assert.equal(labels[0].attributes.get('for'), 'create-project-name');
  assert.equal(labels[0].attributes.get('class'), 'row');
  assert.equal(nameField.attributes.has('required'), true);
  assert.equal(nameField.attributes.get('name'), 'name');
  assert.equal(wb.doc.activeElement, nameField);
  const submitBtn = content.querySelectorAll('button').find(btn => btn.textContent === '创建项目');
  assert.ok(submitBtn);
  assert.ok(hasClass(submitBtn.parentNode, 'form-actions'));
  assert.doesNotMatch(content.textContent, /项目目标|daemon_id|scope/i);

  // Empty and whitespace-only names do not send any POST request.
  const [form] = content.querySelectorAll('form');
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  assert.equal(wb.calls.some(call => call.options.method === 'POST'), false);
  assert.match(wb.ids['layer-content'].textContent, /请输入项目名称/);

  const fieldAfterEmpty = createProjectNameField(wb.ids['layer-content']);
  fieldAfterEmpty.value = '   \t  ';
  fieldAfterEmpty.dispatchEvent(new Event('input'));
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  assert.equal(wb.calls.some(call => call.options.method === 'POST'), false);

  // Typing a valid name survives polling without losing draft or focus.
  const activeField = createProjectNameField(wb.ids['layer-content']);
  activeField.focus();
  activeField.value = '  构建多 Agent 协同工作台  ';
  activeField.dispatchEvent(new Event('input'));
  await wb.tick();
  assert.equal(createProjectNameField(wb.ids['layer-content']), activeField);
  assert.equal(activeField.value, '  构建多 Agent 协同工作台  ');
  assert.equal(wb.doc.activeElement, activeField);

  // Submitting sends only {request_id, name} and lands on #/p/{project_id}.
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  const postCalls = wb.calls.filter(call => call.path === '/spaces' && call.options.method === 'POST');
  assert.equal(postCalls.length, 1);
  const posted = JSON.parse(postCalls[0].options.body);
  assert.deepEqual(Object.keys(posted).sort(), ['name', 'request_id']);
  assert.equal(posted.name, '构建多 Agent 协同工作台');
  assert.ok(typeof posted.request_id === 'string' && posted.request_id.length > 0);

  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.location.hash, routeHash({ serverId, projectId: 'space-new', tab: 'pmo' }));
  assert.equal(wb.ids.workspace.dataset.page, 'project');
  assert.equal(wb.ids['project-name'].textContent, '构建多 Agent 协同工作台');
  assert.equal(wb.ids.main.querySelectorAll('h1')[0].textContent, '构建多 Agent 协同工作台');
  assert.doesNotMatch(wb.ids.main.textContent, /就绪/);
  assert.doesNotMatch(wb.ids.main.textContent, /协调员|暂无会话记录/);
  const composer = composerInputs(wb.ids.main).find(field => field.attributes.get('aria-label') === '消息内容');
  assert.ok(composer);
  composer.focus();
  composer.textContent = '先帮我梳理一下要做的事';
  composer.dispatchEvent(new Event('input'));
  const beforeReveal = wb.calls.length;
  await wb.runTimer(1000);
  assert.match(wb.ids.main.textContent, /嗨，我是这个项目的协调员/);
  assert.equal(wb.calls.length, beforeReveal);
  assert.equal(wb.doc.activeElement, composer);
  assert.equal(composer.textContent, '先帮我梳理一下要做的事');
});

test('project settings confirms deletion, retries the same request, and returns to the workbench', async t => {
  const hash = routeHash({ serverId, projectId: 'space-a', tab: 'settings' });
  const bodies = [];
  const wb = await workbench(t, {
    hash,
    fetch: (path, options) => {
      if (path !== '/spaces/space-a/delete') return;
      assert.equal(options.method, 'POST');
      bodies.push(JSON.parse(options.body));
      return bodies.length === 1 ? response({ code: 'not_ready' }, 409) : response({ space_id: 'space-a', deleted: true });
    },
  });
  const content = wb.ids['layer-content'];
  const find = (container, name) => container.querySelectorAll('button').find(button => button.textContent === name);
  const click = node => node.dispatchEvent(new Event('click'));
  assert.equal(parseRoute(hash, serverId, [{ project_id: 'space-a' }]).tab, 'settings');
  assert.deepEqual(wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a').map(tab => tab.textContent), ['会话', '任务', '设置']);
  click(find(wb.ids.main, '删除项目'));
  assert.match(content.textContent, /删除「项目 A」/);
  assert.equal(wb.doc.activeElement, find(content, '取消'));
  click(find(content, '取消'));
  assert.equal(wb.ids.layer.open, false);
  assert.deepEqual(bodies, []);

  click(find(wb.ids.main, '删除项目'));
  click(find(content, '确认删除'));
  await flush();
  assert.equal(wb.ids.layer.open, true);
  assert.match(content.textContent, /执行中的任务/);
  assert.equal(wb.location.hash, hash);
  click(find(content, '确认删除'));
  await flush();
  assert.equal(bodies.length, 2);
  assert.deepEqual(bodies[0], bodies[1]);
  assert.deepEqual(Object.keys(bodies[0]), ['request_id']);
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.location.hash, '#/workbench');
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  assert.match(wb.ids.main.textContent, /项目工作台/);
  assert.deepEqual(wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a').map(link => link.textContent), ['项目 B']);
  click(wb.ids.projects);
  assert.doesNotMatch(wb.ids['project-menu'].textContent, /项目 A/);
  assert.match(wb.ids['project-menu'].textContent, /项目 B/);
});

test('project settings binds registered IM channels and scopes each draft', async t => {
  const channels = [{ id: 'feishu', display_name: '飞书', reactions: true }, { id: 'test_chat', display_name: '测试渠道', reactions: false }];
  const bots = [{ provider: 'feishu', id: 'cli_robot', display_name: '机器人 A' },
    { provider: 'test_chat', id: 'app:2', display_name: '测试机器人 B' }];
  let binding = null;
  const writes = [];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'settings' }),
    fetch: (path, options) => {
      if (path !== '/spaces/space-a/im') return;
      if (options.method === 'POST') {
        const { request_id, ...body } = JSON.parse(options.body);
        writes.push({ request_id, ...body });
        binding = body.provider === 'none' ? null : body;
      }
      return response({ binding, channels, bots });
    },
  });
  const field = key => [...wb.ids.main.walk()].find(node => node.dataset.focus === 'im:' + key);
  const change = (key, value, event = 'input') => {
    const node = field(key);
    node.value = value;
    node.dispatchEvent(new Event(event));
  };
  const submit = async () => {
    wb.ids.main.querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
    await flush();
  };
  assert.equal(field('provider').value, 'none');
  change('provider', 'feishu', 'change');
  assert.match(field('bot_id').textContent, /机器人 A/);
  change('bot_id', 'cli_robot', 'change');
  change('chat_id', 'oc_team');
  change('chat_name', '项目讨论群');
  change('senders', 'ou_owner=项目主理人\nou_member');
  await wb.tick();
  assert.equal(field('senders').value, 'ou_owner=项目主理人\nou_member');
  await submit();
  assert.equal(typeof writes[0].request_id, 'string');
  assert.deepEqual(binding, { provider: 'feishu', bot_id: 'cli_robot', chat_id: 'oc_team', chat_name: '项目讨论群',
    allowed_senders: { ou_owner: '项目主理人', ou_member: '' } });
  assert.match(wb.ids.main.textContent, /已关联 飞书 · 项目讨论群/);

  await wb.goto('#/p/space-b/settings');
  assert.equal(field('provider').value, 'none');
  await wb.goto('#/p/space-a/settings');
  assert.equal(field('provider').value, 'feishu');
  assert.equal(field('chat_id').value, 'oc_team');
  change('provider', 'none', 'change');
  await submit();
  assert.deepEqual(Object.keys(writes[1]).sort(), ['provider', 'request_id']);
  assert.equal(writes[1].provider, 'none');
  assert.equal(binding, null);
  assert.doesNotMatch(wb.ids.main.textContent, /已关联 飞书/);
  change('provider', 'test_chat', 'change');
  assert.match(field('bot_id').textContent, /测试机器人 B/);
  assert.doesNotMatch(field('bot_id').textContent, /机器人 A/);
  assert.equal(field('reactions'), undefined);
  change('bot_id', 'app:2', 'change');
  change('chat_id', 'department:thread');
  change('senders', 'user:42');
  await submit();
  assert.deepEqual(binding, { provider: 'test_chat', bot_id: 'app:2', chat_id: 'department:thread', allowed_senders: { 'user:42': '' } });
});

test('project dropdown supports keyboard navigation and opens the create project form', async t => {
  const spaces = [
    { space_id: 'space-a', project_id: 'space-a', name: '项目 A', state: 'running' },
    { space_id: 'space-b', project_id: 'space-b', name: '项目 B', state: 'ready' },
  ];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path === '/spaces' && options.method === 'GET') return response({ items: spaces });
      if (path === '/spaces' && options.method === 'POST') {
        const body = JSON.parse(options.body);
        const created = { space_id: 'space-c', project_id: 'space-c', name: body.name, state: 'awaiting_attach' };
        spaces.push(created);
        return response(created, 201);
      }
      if (path === '/spaces/space-c') return response({ space: spaces.at(-1), tasks: [] });
      if (path === '/spaces/space-c/workers') return response({ workers: [] });
      if (path === '/spaces/space-c/log?after=0') return response({ items: [] });
    },
  });

  // Topbar projects switcher includes a 创建项目 button alongside existing project links.
  const menu = wb.ids['project-menu'];
  const press = key => wb.ids['project-picker'].dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key }));
  wb.ids.projects.focus();
  press('ArrowDown');
  assert.equal(menu.hidden, false);
  assert.ok(!wb.ids.layer.open);
  assert.equal(wb.doc.activeElement.textContent, '项目 A');
  assert.equal(wb.doc.activeElement.attributes.get('aria-current'), 'page');
  press('ArrowDown');
  assert.equal(wb.doc.activeElement.textContent, '项目 B');
  press('Escape');
  assert.equal(menu.hidden, true);
  assert.equal(wb.doc.activeElement, wb.ids.projects);
  wb.ids.projects.dispatchEvent(new Event('click'));
  const switcherCreate = menu.querySelectorAll('button').find(btn => btn.textContent === '创建项目');
  assert.ok(switcherCreate);

  // Clicking 创建项目 closes the dropdown and opens the create dialog.
  switcherCreate.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'create');
  assert.equal(wb.ids['layer-title'].textContent, '创建项目');
  assert.equal(wb.ids.projects.attributes.get('aria-expanded'), 'false');
  assert.equal(menu.hidden, true);

  // Closing via Close button returns focus to the topbar projects trigger.
  wb.ids.close.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.ids.projects.attributes.get('aria-expanded'), 'false');
  assert.equal(wb.doc.activeElement, wb.ids.projects);

  // Help layer branch remains intact.
  wb.ids.help.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.dataset.mode, 'help');
  assert.equal(wb.ids['layer-title'].textContent, '工作台帮助');
  assert.match(wb.ids['layer-content'].textContent, /打开观察页/);
  wb.ids.layer.close();

  // Reopen from projects switcher and create a third project.
  wb.ids.projects.dispatchEvent(new Event('click'));
  menu.querySelectorAll('button').find(btn => btn.textContent === '创建项目').dispatchEvent(new Event('click'));
  const nameField = createProjectNameField(wb.ids['layer-content']);
  nameField.value = '第三个项目';
  nameField.dispatchEvent(new Event('input'));
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();

  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.location.hash, routeHash({ serverId, projectId: 'space-c', tab: 'pmo' }));
  assert.equal(wb.ids['project-name'].textContent, '第三个项目');
  const workerEmpty = [...wb.ids.members.walk()].find(node => hasClass(node, 'worker-empty'));
  assert.equal(workerEmpty.textContent, '暂无会话');
  assert.equal(hasClass(workerEmpty, 'card'), false);
});

test('create layer handles 409 not_ready without misrouting, protects submission with whileWriting, and restores focus on backdrop close', async t => {
  const spaces = [];
  let slowRead, pendingPost;
  const wb = await workbench(t, {
    hash: '',
    fetch: (path, options) => {
      if (path === '/spaces' && options.method === 'GET') return slowRead?.promise ?? response({ items: spaces });
      if (path === '/spaces' && options.method === 'POST') return pendingPost.promise;
      if (path === '/spaces/space-retry') return response({ space: spaces[0], tasks: [] });
      if (path === '/spaces/space-retry/workers') return response({ workers: [] });
      if (path === '/spaces/space-retry/log?after=0') return response({ items: [] });
    },
  });

  // Backdrop click closes the layer and restores focus to the empty fallback 创建项目 button.
  const createBtn = wb.ids.main.querySelectorAll('button').find(btn => btn.textContent === '创建项目');
  createBtn.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  wb.ids.layer.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, false);
  assert.equal(createBtn.attributes.get('aria-expanded'), 'false');
  assert.equal(wb.doc.activeElement, createBtn);

  // Reopen, fill name, start an in-flight poll, then submit: whileWriting aborts the poll and blocks foreground polling.
  createBtn.dispatchEvent(new Event('click'));
  const initialField = createProjectNameField(wb.ids['layer-content']);
  initialField.value = '待就绪项目';
  initialField.dispatchEvent(new Event('input'));

  slowRead = deferred();
  await wb.tick();
  const pollSignal = wb.calls.at(-1).options.signal;
  assert.equal(pollSignal.aborted, false);

  pendingPost = deferred();
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(pollSignal.aborted, true);
  assert.deepEqual(wb.delays(), []);

  // Submitting state makes field readonly, disables submit button, and suppresses duplicate submits and polls.
  const submittingField = createProjectNameField(wb.ids['layer-content']);
  const submittingBtn = wb.ids['layer-content'].querySelectorAll('button')[0];
  assert.equal(submittingField.readOnly, true);
  assert.equal(submittingBtn.disabled, true);
  assert.equal(submittingBtn.textContent, '创建项目');
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(wb.calls.filter(call => call.path === '/spaces' && call.options.method === 'POST').length, 1);

  const readToFinish = slowRead;
  slowRead = undefined;
  readToFinish.resolve(response({ items: spaces }));
  await wb.visibility(true);
  const countBeforeResume = wb.calls.length;
  await wb.visibility(false);
  assert.equal(wb.calls.length, countBeforeResume);
  assert.deepEqual(wb.delays(), []);

  // 409 not_ready stays in form, renders clear Chinese Daemon message + response message, never uses forbidden copy, and allows retry.
  pendingPost.resolve(response({ code: 'not_ready', message: 'prerequisite is missing' }, 409));
  await flush();
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'create');
  assert.equal(wb.location.hash, '');
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  const errorText = wb.ids['layer-content'].textContent;
  assert.match(errorText, /本机 Daemon 未就绪/);
  assert.match(errorText, /prerequisite is missing/);
  assert.doesNotMatch(errorText, /请确认 Server 监听本机回环地址|工作台访问被拒绝/);

  const retryField = createProjectNameField(wb.ids['layer-content']);
  const retryBtn = wb.ids['layer-content'].querySelectorAll('button')[0];
  assert.equal(retryField.value, '待就绪项目');
  assert.equal(retryField.readOnly, false);
  assert.equal(retryBtn.disabled, false);

  // Polling after 409 not_ready keeps the draft, error message, and focus intact.
  retryField.focus();
  await wb.tick();
  assert.equal(createProjectNameField(wb.ids['layer-content']), retryField);
  assert.equal(retryField.value, '待就绪项目');
  assert.equal(wb.doc.activeElement, retryField);
  assert.match(wb.ids['layer-content'].textContent, /prerequisite is missing/);

  // Network error produces unknown notice and reuses the same request_id on retry for the same name.
  pendingPost = deferred();
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  pendingPost.reject(new Error('network timeout'));
  await flush();
  assert.equal(wb.ids.layer.open, true);
  assert.match(wb.ids['layer-content'].textContent, /提交结果未知/);
  const unknownRequestId = JSON.parse(wb.calls.findLast(call => call.options.method === 'POST').options.body).request_id;

  // Retry succeeds with 201 and navigates to the new project's PMO tab.
  pendingPost = deferred();
  wb.ids['layer-content'].querySelectorAll('form')[0].dispatchEvent(new Event('submit', { cancelable: true }));
  const retriedBody = JSON.parse(wb.calls.findLast(call => call.options.method === 'POST').options.body);
  assert.equal(retriedBody.request_id, unknownRequestId);
  assert.deepEqual(Object.keys(retriedBody).sort(), ['name', 'request_id']);

  const created = { space_id: 'space-retry', project_id: 'space-retry', name: '待就绪项目', state: 'awaiting_attach' };
  spaces.push(created);
  pendingPost.resolve(response(created, 201));
  await flush();
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.location.hash, routeHash({ serverId, projectId: 'space-retry', tab: 'pmo' }));
  assert.equal(wb.ids['project-name'].textContent, '待就绪项目');
});

test('signed-in users can sign out from settings, not the conversation or tasks', async t => {
  const wb = await workbench(t, { signedIn: true, hash: routeHash({ ...base, tab: 'pmo' }) });
  const logout = () => wb.ids.main.querySelectorAll('button').filter(btn => btn.textContent === '退出登录');
  assert.equal(logout().length, 0);
  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.match(wb.ids.main.textContent, /工作台账号.*已通过 Google 登录/);
  assert.equal(logout().length, 1);
  await wb.tick();
  assert.equal(logout().length, 1);
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  assert.equal(logout().length, 0);
});

test('account settings remain available when a signed-in user has no projects', async t => {
  const wb = await workbench(t, { signedIn: true, hash: '', fetch: path => path === '/spaces' ? response({ items: [] }) : undefined });
  assert.match(wb.ids.main.textContent, /账号设置.*退出登录/);
});

test('the settings logout button ends the session and redirects to login with the original route', async t => {
  const hash = routeHash({ ...base, tab: 'settings' });
  const wb = await workbench(t, { signedIn: true, hash });
  const events = [];
  wb.storage.set('connie.workbench.session', 'mock-session');
  t.mock.method(globalThis, 'fetch', async (path, options) => {
    events.push([path, options.method, options.headers['X-Connie-Session'], JSON.parse(options.body).action]);
    return response({ authenticated: false });
  });
  wb.location.replace = url => events.push(url);
  wb.ids.main.querySelectorAll('button').find(btn => btn.textContent === '退出登录').dispatchEvent(new Event('click'));
  await flush();
  assert.deepEqual(events, [['/workbench/session', 'POST', 'mock-session', 'logout'], '/workbench/login/' + hash]);
  assert.equal(wb.storage.has('connie.workbench.session'), false);
});

test('logout failures keep the session and allow retry', async t => {
  const hash = routeHash({ ...base, tab: 'settings' });
  const wb = await workbench(t, { signedIn: true, hash });
  wb.storage.set('connie.workbench.session', 'mock-session');
  const attempts = [() => response({}, 503), () => { throw new DOMException('timeout', 'TimeoutError'); },
    () => response({ authenticated: false })];
  t.mock.method(globalThis, 'fetch', async () => attempts.shift()());
  let redirect;
  wb.location.replace = url => { redirect = url; };
  const click = async () => {
    wb.ids.main.querySelectorAll('button').find(btn => btn.textContent === '退出登录').dispatchEvent(new Event('click'));
    await flush();
  };
  for (let i = 0; i < 2; i++) {
    await click();
    assert.match(wb.ids.main.textContent, /无法确认退出成功/);
    assert.equal(redirect, undefined);
    assert.equal(wb.storage.get('connie.workbench.session'), 'mock-session');
  }
  await click();
  assert.equal(redirect, '/workbench/login/' + hash);
  assert.equal(wb.storage.has('connie.workbench.session'), false);
});

test('Codex profile controls keep role selections independent and send no credential values', async t => {
  const wb = await workbench(t, { signedIn: true, hash: routeHash({ ...base, tab: 'settings' }) });
  const profile = () => ({ auth: false, preferences: false, skills: { mode: 'off' }, mcp: { mode: 'off' } });
  let policy = { router: profile(), worker: profile(), history: { mode: 'all' } };
  let revision = 'original';
  let saved;
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    assert.equal(url, '/workbench/session');
    const request = JSON.parse(options.body);
    if (request.action === 'codex_save') {
      saved = request;
      if (request.revision !== revision) return response({ code: 'profile_stale' }, 409);
      policy = request.settings;
      return response({ busy: true });
    }
    assert.equal(request.action, 'codex_settings');
    const state = { cli: true, authenticated: false, version: '0.165.0', recovery: 'unverified' };
    return response({ revision, policy: structuredClone(policy), router: state, worker: { ...state, has_auth: true },
      auth_available: true, preferences_available: true, skills: ['local'], servers: ['issues'] });
  });
  const control = key => [...wb.ids.main.walk()].find(node => node.dataset.focus === 'codex-' + key);
  control('toggle').dispatchEvent(new Event('click'));
  await flush();
  assert.match(wb.ids.main.textContent, /CLI 0.165.0.*未尝试恢复/);
  assert.ok(control('worker-auth').attributes.has('disabled'));
  const change = (key, value) => {
    const field = control(key);
    if (typeof value === 'boolean') field.checked = value;
    else field.value = value;
    field.dispatchEvent(new Event('change'));
  };
  change('router-auth', true);
  change('router-skills', 'selected');
  change('router-skills-local', true);
  change('history', 'off');
  await wb.tick();
  assert.equal(control('router-skills-local').checked, true);
  wb.ids.main.querySelectorAll('button').find(node => node.textContent === '保存环境设置').dispatchEvent(new Event('click'));
  await flush();
  assert.deepEqual(Object.keys(saved), ['action', 'settings', 'revision']);
  assert.equal(saved.revision, 'original');
  assert.deepEqual(saved.settings.router.skills, { mode: 'selected', names: ['local'] });
  assert.equal(saved.settings.router.auth, true);
  assert.equal(saved.settings.router.mcp.mode, 'off');
  assert.deepEqual(saved.settings.worker, profile());
  assert.equal(saved.settings.history.mode, 'off');
  assert.match(wb.ids.main.textContent, /已保存/);
  revision = 'revoked';
  policy.router = profile();
  change('worker-preferences', true);
  const button = label => wb.ids.main.querySelectorAll('button').find(node => node.textContent === label);
  button('保存环境设置').dispatchEvent(new Event('click'));
  await flush();
  assert.match(wb.ids.main.textContent, /本次未保存/);
  assert.equal(button('保存环境设置'), undefined);
  button('重新读取设置').dispatchEvent(new Event('click'));
  await flush();
  assert.equal(control('router-auth').checked, false);
  assert.equal(control('worker-preferences').checked, false);
});
