import assert from 'node:assert/strict';
import test from 'node:test';
import { routeHash, routeState } from '../workbench.js';
import {
  serverId, projects, base, parse, response, hasClass, composerInputs, flush, workbench,
} from './test-helpers.mjs';

test('session picker selects an Agent, attaches multiple sessions and retries only failed ones', async t => {
  const items = [
    { id: 'cs_' + 'a'.repeat(64), tool: 'codex', title: '整理会话：接入' },
    { id: 'cs_' + 'b'.repeat(64), tool: 'codex', title: '更新 README' },
    { id: 'cs_' + 'c'.repeat(64), tool: 'claude_code', title: '设计评审' },
    { id: 'cs_' + 'd'.repeat(64), tool: 'codex', title: '当前项目会话', availability: 'attached_to_current' },
    { id: 'cs_' + 'e'.repeat(64), tool: 'codex', title: '其他项目会话', availability: 'bound_to_other' },
  ];
  const requests = [];
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path.endsWith('/local-sessions')) return response({ items });
      if (path.endsWith('/local-sessions/attach')) {
        const request = JSON.parse(options.body);
        requests.push(request);
        if (requests.length === 2) return response({ code: 'not_ready' }, 409);
        return response({ session_id: request.session_id, worker_id: 'worker-' + requests.length,
          state: 'attached' });
      }
    },
  });
  const modal = wb.ids['layer-content'];
  const plus = wb.ids.members.querySelectorAll('button').find(node => node.attributes.get('aria-label') === '接入已有会话');
  plus.dispatchEvent(new Event('click'));
  await flush();
  const agentOptions = () => modal.querySelectorAll('button').filter(node => node.attributes.has('aria-pressed'));
  const changeAgent = name => agentOptions().find(node => node.textContent === name).dispatchEvent(new Event('click'));
  const sessionDropdown = () => modal.querySelectorAll('summary').find(node => node.dataset.focus === 'session-list');
  const inputs = () => modal.querySelectorAll('input');
  const select = input => {
    input.checked = true;
    input.dispatchEvent(new Event('change'));
  };
  const submit = () => modal.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');
  const submitForm = () => modal.querySelectorAll('form')[0].requestSubmit(submit());
  assert.deepEqual(agentOptions().map(option => option.textContent), ['Codex', 'Claude Code', 'TRAE CLI']);
  const trae = agentOptions().find(option => option.textContent === 'TRAE CLI');
  assert.equal(trae.querySelectorAll('img')[0].attributes.get('src'), '/workbench/agent-icons/trae.svg');
  assert.equal(modal.querySelectorAll('summary')[0].textContent, '请选择 Agent');
  assert.equal(sessionDropdown(), undefined);
  changeAgent('Codex');
  assert.equal(agentOptions()[0].attributes.get('aria-pressed'), 'true');
  assert.equal(wb.doc.activeElement.dataset.focus, 'session-agent');
  assert.match(sessionDropdown().textContent, /请选择会话/);
  assert.deepEqual(inputs().map(input => input.value), [items[0], items[1], items[3], items[4]].map(item => item.id));
  assert.ok(inputs().every(input => input.attributes.get('type') === 'checkbox'));
  assert.ok(inputs().slice(2).every(input => input.attributes.has('disabled') && !input.attributes.has('checked')));
  const rows = modal.querySelectorAll('label');
  assert.match(rows[2].textContent, /当前项目会话.*已接入当前项目/);
  assert.match(rows[3].textContent, /其他项目会话.*已绑定到其他项目/);
  inputs().slice(2).forEach(select);
  assert.match(sessionDropdown().textContent, /请选择会话/);
  assert.ok(submit().attributes.has('disabled'));
  select(inputs()[0]);
  changeAgent('Claude Code');
  assert.deepEqual(inputs().map(input => input.value), [items[2].id]);
  assert.ok(submit().attributes.has('disabled'));
  changeAgent('Codex');
  inputs().forEach(select);
  assert.match(sessionDropdown().textContent, /已选 2 个会话/);
  submitForm();
  assert.ok(inputs().every(input => input.attributes.has('disabled')));
  await flush();
  assert.deepEqual(requests.map(request => request.session_id), items.slice(0, 2).map(item => item.id));
  assert.notEqual(requests[0].request_id, requests[1].request_id);
  assert.deepEqual(inputs().map(input => input.value), [items[1], items[3], items[4]].map(item => item.id));
  assert.ok(inputs()[0].attributes.has('checked'));
  assert.ok(inputs().slice(1).every(input => input.attributes.has('disabled') && !input.attributes.has('checked')));
  assert.ok(wb.ids.layer.open);
  assert.match(wb.ids.announcement.textContent, /已接入 1 个会话。/);
  assert.match(modal.textContent, /未能接入「更新 README」。接入失败，请确认本机 Daemon 与原会话可用。/);
  assert.equal(modal.querySelectorAll('pre').length, 0);
  submitForm();
  await flush();
  assert.deepEqual(requests[2], requests[1]);
  assert.equal(wb.ids.layer.open, false);
  assert.equal(modal.textContent, '');
  assert.match(wb.ids.announcement.textContent, /已接入 1 个会话/);
  assert.equal(wb.doc.activeElement.attributes.get('aria-label'), '接入已有会话');
});

test('PMO keeps the message editor across live updates and sends Enter only after IME commits', async t => {
  const wb = await workbench(t, {
    fetch: (path, options) => path.endsWith('/messages') && options.method === 'POST'
      ? response({ space_id: 'space-a', message_id: 'mixed-message' }, 202)
      : undefined,
  });
  const editor = () => composerInputs(wb.ids.main).find(node => node.attributes.get('aria-label') === '消息内容');
  const messages = () => wb.calls.filter(call => call.path.endsWith('/messages') && call.options.method === 'POST');
  const pressEnter = (field, init = {}) => field.dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), {
    key: 'Enter', ...init,
  }));
  const field = editor();
  const form = wb.ids.main.querySelectorAll('form').at(-1);
  const send = form.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');
  assert.equal(field.attributes.get('contenteditable'), 'true');
  assert.equal(field.attributes.get('aria-multiline'), 'true');
  assert.equal(send.attributes.get('aria-label'), '发送消息');
  assert.equal(send.querySelectorAll('svg').length, 1);
  assert.equal(send.disabled, true);
  field.focus();
  field.textContent = '中文 English';
  field.dispatchEvent(new Event('input'));
  assert.equal(send.disabled, false);
  wb.log.push({ cursor: 2, kind: 'message', data: { message_id: 'new-activity', text: '实时更新' } });
  await wb.tick();
  assert.match(wb.ids.main.textContent, /实时更新/);
  assert.equal(editor(), field);
  assert.equal(wb.doc.activeElement, field);
  assert.equal(field.textContent, '中文 English');

  assert.equal(pressEnter(field, { shiftKey: true }), true);
  assert.equal(pressEnter(field, { ctrlKey: true }), true);
  assert.equal(pressEnter(field, { keyCode: 229 }), true);
  field.dispatchEvent(new Event('compositionstart'));
  assert.equal(pressEnter(field, { isComposing: true }), true);
  field.dispatchEvent(new Event('compositionend'));
  assert.equal(pressEnter(field), true);
  field.textContent = field.textContent + '\n第二行';
  field.dispatchEvent(new Event('input'));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(messages().length, 0);
  assert.equal(editor(), field);

  assert.equal(pressEnter(field, { repeat: true }), false);
  assert.equal(messages().length, 0);
  assert.equal(pressEnter(field), false);
  await flush();
  assert.deepEqual(messages().map(call => JSON.parse(call.options.body).text), ['中文 English\n第二行']);
  assert.equal(editor().textContent, '');
});

test('browser-native startup loads projects, polls, and clears polling when hidden', async t => {
  let hostReads = 0;
  const wb = await workbench(t, {
    hash: '#/workbench',
    browserGlobals: true,
    fetch: path => {
      if (path !== '/workbench/host.json') return undefined;
      hostReads++;
      return response({ host_mode: 'mock' });
    },
  });
  assert.equal(hostReads, 1);
  assert.equal(wb.calls.filter(call => call.path === '/spaces').length, 1);

  wb.ids.projects.dispatchEvent(new Event('click'));
  assert.match(wb.ids['project-menu'].textContent, /项目 A/);
  assert.match(wb.ids['project-menu'].textContent, /项目 B/);
  await wb.tick();
  assert.equal(wb.calls.filter(call => call.path === '/spaces').length, 2);

  await wb.visibility(true);
  assert.deepEqual(wb.delays(), []);
});

test('empty project list lands on the workbench fallback page without fake projects and exposes create project', async t => {
  let spaces = [];
  const wb = await workbench(t, {
    hash: '',
    fetch: path => path === '/spaces' ? response({ items: spaces }) : undefined,
  });
  assert.equal(wb.location.hash, '');
  assert.equal(wb.ids.workspace.dataset.page, 'workbench');
  assert.equal(wb.ids.rail.hidden, true);
  assert.equal(wb.ids.menu.hidden, true);
  assert.match(wb.ids.main.textContent, /项目工作台/);
  assert.match(wb.ids.main.textContent, /此用户暂无项目。/);
  const actionRow = [...wb.ids.main.walk()].find(node => hasClass(node, 'row'));
  assert.ok(actionRow);
  const actionLabels = actionRow.querySelectorAll('button').map(btn => btn.textContent);
  assert.deepEqual(actionLabels, ['创建项目']);
  for (const forbidden of ['会话', '任务', 'Router 视角', '资料库', '会话流']) {
    assert.ok(!wb.ids.main.textContent.includes(forbidden), forbidden);
  }

  // Once a real project appears, polling enters its project detail page in default 会话.
  spaces = [{ project_id: 'space-a', name: '项目 A', state: 'running' }];
  await wb.tick();
  assert.equal(wb.location.hash, routeHash({ ...base, tab: 'pmo' }));
  assert.equal(wb.ids.workspace.dataset.page, 'project');
  assert.equal(wb.ids.rail.hidden, false);
  assert.equal(wb.ids.menu.hidden, false);
  assert.deepEqual(
    wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a').map(link => link.textContent),
    ['会话', '任务', '设置'],
  );
});

test('entering a project renders the single-user member list and project tabs', async t => {
  const wb = await workbench(t, { hash: '' });
  assert.equal(wb.location.hash, routeHash({ ...base, tab: 'pmo' }));
  assert.equal(wb.ids.workspace.dataset.page, 'project');
  assert.equal(wb.ids.rail.hidden, false);

  const railNodes = [...wb.ids.members.walk()];
  const railText = wb.ids.members.textContent;
  const rowMain = railNodes.find(node => hasClass(node, 'member-row-main'));
  const agentIcon = [...rowMain.walk()].find(node => hasClass(node, 'member-agent-icon'));
  const statusDot = [...rowMain.walk()].find(node => hasClass(node, 'status-dot'));
  assert.ok(railText.includes('主会话 A'));
  assert.ok(railText.includes('在线'));
  assert.ok(hasClass(statusDot, 'online'));
  assert.equal(agentIcon.attributes.get('aria-label'), 'Codex');
  assert.equal(agentIcon.attributes.get('title'), 'Codex');
  assert.ok(!railText.includes('张工'));
  assert.equal(railNodes.some(node => hasClass(node, 'member-group-head')), false);
  assert.equal([...rowMain.walk()].some(node => hasClass(node, 'badge')), false);
  assert.ok(!rowMain.textContent.includes('所属 Agent'));
  assert.ok(!rowMain.textContent.includes('所属用户'));

  const navs = wb.ids.main.querySelectorAll('nav');
  assert.equal(navs.length, 1);
  const tabLinks = navs[0].querySelectorAll('a');
  assert.deepEqual(tabLinks.map(link => link.textContent), ['会话', '任务', '设置']);
  for (const legacy of ['Router 视角', '资料库', '会话流', 'Router 子视图']) {
    assert.ok(!wb.ids.main.textContent.includes(legacy), legacy);
    assert.ok(!railText.includes(legacy), legacy);
  }
});

test('workbench home lists accessible projects, refreshes changes, and links to their conversations', async t => {
  const spaces = [{ project_id: 'space-a', name: '项目 A' }];
  const wb = await workbench(t, {
    hash: '#/workbench',
    fetch: path => path === '/spaces' ? response({ items: spaces }) : undefined,
  });
  const links = () => wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a');
  assert.deepEqual(links().map(link => link.textContent), ['项目 A']);
  const [initial] = links();
  initial.focus();
  spaces.push({ project_id: 'space-b', name: '项目 B' });
  await wb.tick();
  assert.equal(wb.location.hash, '#/workbench');
  assert.deepEqual(links().map(link => link.textContent), ['项目 A', '项目 B']);
  assert.equal(wb.doc.activeElement, links()[0]);
  const href = links()[1].attributes.get('href');
  assert.equal(href, routeHash({ serverId, projectId: 'space-b', tab: 'pmo' }));
  await wb.goto(href);
  assert.equal(wb.ids.workspace.dataset.page, 'project');
  assert.equal(wb.ids['project-name'].textContent, '项目 B');
});

test('the session sidebar collapses and expands across polling and tab changes', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }) });
  const toggle = wb.ids['rail-toggle'];
  toggle.dispatchEvent(new Event('click'));
  assert.equal(toggle.attributes.get('aria-expanded'), 'false');
  assert.equal(toggle.attributes.get('aria-label'), '展开会话列表');
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  assert.equal(wb.ids.members.hidden, true);
  await wb.tick();
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  assert.equal(wb.ids.members.hidden, true);
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.members.hidden, false);
  assert.equal(toggle.attributes.get('aria-expanded'), 'true');
  assert.equal(toggle.attributes.get('aria-label'), '收起会话列表');
});

test('the task board groups cards by status and moves them after a poll', async t => {
  const items = [
    { task_id: 'accepted', title: '已命名任务', instruction: '一段较长的任务描述', state: 'accepted' },
    { task_id: 'running', instruction: '正在执行', state: 'running' },
    { task_id: 'unknown', instruction: '待对账', state: 'unknown' },
    { task_id: 'succeeded', instruction: '成功任务', state: 'succeeded' },
    { task_id: 'failed', instruction: '失败任务', state: 'failed' },
    { task_id: 'cancelled', instruction: '取消任务', state: 'cancelled' },
  ];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'tasks' }),
    fetch: path => path === '/spaces/space-a/tasks' ? response({ items }) : undefined,
  });
  const columns = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'task-column'));
  const counts = () => columns().map(column => column.querySelectorAll('header')[0].textContent);
  assert.deepEqual(counts(), ['待执行1', '进行中2', '已结束3']);
  const [first] = columns()[0].querySelectorAll('a');
  assert.equal(first.textContent, '已命名任务');
  assert.match(columns()[1].textContent, /状态待核实/);
  assert.match(columns()[2].textContent, /失败.*已取消/);
  first.focus();
  items[0].state = 'running';
  await wb.tick();
  assert.deepEqual(counts(), ['待执行0', '进行中3', '已结束3']);
  assert.equal(wb.doc.activeElement, columns()[1].querySelectorAll('a')[0]);
});

test('closing the task drawer keeps board scroll, and project switching enters default PMO cleanly', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }) });
  const taskLink = wb.ids.main.querySelectorAll('a').find(link => link.textContent === '查看任务');
  assert.equal(taskLink.attributes.get('href'), '#/p/space-a/tasks/task-a');
  assert.ok(!taskLink.attributes.get('href').includes('from'));

  // Enter task item from 会话 via link click; return source lives in history.state, not the URL.
  const openClick = new Event('click', { cancelable: true });
  taskLink.dispatchEvent(openClick);
  assert.equal(openClick.defaultPrevented, true);
  await flush();
  assert.equal(wb.location.hash, '#/p/space-a/tasks/task-a');
  assert.deepEqual(wb.history.state, { from: 'pmo', projectId: 'space-a', item: 'task-a' });
  assert.match(wb.ids['task-drawer'].textContent, /任务 A 摘要/);
  const backLink = wb.ids['task-drawer'].querySelectorAll('a').find(link => link.textContent.includes('返回会话'));
  assert.equal(backLink.attributes.get('href'), '#/p/space-a');

  // Closing the drawer clears item & from and keeps the board position.
  wb.scroll.scrollTop = 240;
  wb.scroll.scrollLeft = 96;
  const closeDrawer = new Event('cancel', { cancelable: true });
  wb.ids['task-drawer'].dispatchEvent(closeDrawer);
  assert.equal(closeDrawer.defaultPrevented, true);
  await wb.goto(wb.location.hash);
  assert.equal(wb.location.hash, '#/p/space-a/tasks');
  assert.equal(wb.history.state, null);
  assert.equal(wb.scroll.scrollTop, 240);
  assert.equal(wb.scroll.scrollLeft, 96);
  assert.equal(wb.ids['task-drawer'].open, false);
  assert.ok(hasClass(wb.doc.activeElement, 'task-card'));

  // Re-enter task with history.state return source, then switch to Project B via project switcher.
  await wb.goto(routeHash({ ...base, tab: 'tasks', item: 'task-a' }),
    routeState({ ...base, tab: 'tasks', item: 'task-a', from: 'pmo' }));
  wb.ids.projects.dispatchEvent(new Event('click'));
  const projectBLink = wb.ids['project-menu'].querySelectorAll('a').find(link => link.textContent === '项目 B');
  assert.equal(projectBLink.attributes.get('href'), '#/p/space-b');
  projectBLink.dispatchEvent(new Event('click'));
  assert.equal(wb.ids['project-menu'].hidden, true);
  await wb.goto(projectBLink.attributes.get('href'));
  assert.equal(wb.location.hash, '#/p/space-b');
  assert.equal(wb.history.state, null);
  assert.match(wb.ids.main.textContent, /空间 B/);
  assert.doesNotMatch(wb.ids.main.textContent, /任务 A/);
  assert.ok(wb.ids.members.textContent.includes('主会话 B'));
  assert.ok(wb.ids.members.textContent.includes('离线'));
  const avatar = [...wb.ids.members.walk()].find(node => node.attributes.get('aria-label') === 'Claude Code');
  assert.equal(avatar.querySelectorAll('img')[0].attributes.get('src'), '/workbench/agent-icons/claude.svg');
  assert.ok(!wb.ids.members.textContent.includes('李工'));
  assert.ok(!wb.ids.members.textContent.includes('主会话 A'));
});
