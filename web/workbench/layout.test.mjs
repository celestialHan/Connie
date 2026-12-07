import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  isPinnedToBottom, memberGroups, normalizeTheme, pinBottomThreshold, resolveTheme, routeHash,
  themeStorageKey,
} from '../workbench.js';
import {
  projects, base, response, hasClass, composerInputs, flush, workbench,
} from './test-helpers.mjs';

test('PMO conversation opens scrolled to the bottom without breaking reading position on poll or back', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1600, clientHeight: 600 });
  assert.equal(wb.scroll.scrollTop, 1000);

  // Scrolling up to read older messages is preserved when polling appends a new message.
  wb.scroll.scrollTop = 240;
  wb.log.push({ cursor: 2, kind: 'message', data: { message_id: 'msg-2', text: '轮询新消息' } });
  await wb.tick();
  assert.match(wb.ids.main.textContent, /轮询新消息/);
  assert.equal(wb.scroll.scrollTop, 240);

  // Entering a task detail from 会话 via link click and returning restores the saved PMO reading position.
  const taskLink = wb.ids.main.querySelectorAll('a').find(link => link.textContent === '查看任务');
  taskLink.dispatchEvent(new Event('click', { cancelable: true }));
  await flush();
  assert.equal(wb.scroll.scrollTop, 0);
  const backLink = wb.ids['task-drawer'].querySelectorAll('a').find(link => link.textContent.includes('返回会话'));
  await wb.goto(backLink.attributes.get('href'));
  assert.equal(wb.scroll.scrollTop, 240);

  // Pure hash roundtrip between tasks and PMO also restores the saved PMO reading position.
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  assert.equal(wb.scroll.scrollTop, 0);
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(wb.scroll.scrollTop, 240);

  // Switching to tasks tab and returning via PMO tab restores the saved PMO reading position.
  const tasksTab = wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a')[1];
  tasksTab.dispatchEvent(new Event('click'));
  await wb.goto(tasksTab.attributes.get('href'));
  assert.equal(wb.scroll.scrollTop, 0);
  const pmoTabFromTasks = wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a')[0];
  pmoTabFromTasks.dispatchEvent(new Event('click'));
  await wb.goto(pmoTabFromTasks.attributes.get('href'));
  assert.equal(wb.scroll.scrollTop, 240);

  // Clicking the active PMO tab resets to the default bottom position.
  const pmoTab = wb.ids.main.querySelectorAll('nav')[0].querySelectorAll('a')[0];
  assert.equal(pmoTab.textContent, '会话');
  pmoTab.dispatchEvent(new Event('click'));
  assert.equal(wb.scroll.scrollTop, 1000);

  // Switching to another project enters its PMO conversation scrolled to the bottom.
  wb.scroll.scrollTop = 120;
  wb.ids.projects.dispatchEvent(new Event('click'));
  const projectBLink = wb.ids['project-menu'].querySelectorAll('a').find(link => link.textContent === '项目 B');
  projectBLink.dispatchEvent(new Event('click'));
  await wb.goto(projectBLink.attributes.get('href'));
  assert.equal(wb.scroll.scrollTop, 1000);

  // Entering the first project after starting on the empty fallback page also scrolls to bottom.
  let spaces = [];
  const delayed = await workbench(t, {
    hash: '', scrollHeight: 1400, clientHeight: 500,
    fetch: path => path === '/spaces' ? response({ items: spaces }) : undefined,
  });
  assert.equal(delayed.scroll.scrollTop, 0);
  spaces = [{ project_id: 'space-a', name: '项目 A', state: 'running' }];
  await delayed.tick();
  assert.equal(delayed.location.hash, routeHash({ ...base, tab: 'pmo' }));
  assert.equal(delayed.scroll.scrollTop, 900);

  // An empty PMO log with no approvals stays at the top.
  const emptyLog = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1200, clientHeight: 500,
    fetch: path => path === '/spaces/space-a/log?after=0' ? response({ items: [] }) : undefined,
  });
  assert.equal(emptyLog.scroll.scrollTop, 0);

  // An empty PMO log with pending approvals opens at the bottom and keeps pinned readers at bottom on growth.
  const pendingApprovals = [
    { spawn_id: 'spawn-1', space_id: 'space-a', binding_hash: 'bind-1', state: 'pending', reason: '审批 1' },
  ];
  const approvalOnly = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1200, clientHeight: 500,
    fetch: path => {
      if (path === '/spaces/space-a/log?after=0') return response({ items: [] });
      if (path === '/approvals') return response({ items: pendingApprovals });
    },
  });
  assert.equal(approvalOnly.scroll.scrollTop, 700);
  Object.defineProperty(approvalOnly.scroll, 'scrollHeight', {
    configurable: true,
    get: () => 1200 + (approvalOnly.ids.main.querySelectorAll('article').length - 1) * 150,
  });
  pendingApprovals.push({ spawn_id: 'spawn-2', space_id: 'space-a', binding_hash: 'bind-2', state: 'pending', reason: '审批 2' });
  await approvalOnly.tick();
  assert.equal(approvalOnly.scroll.scrollTop, 850);
  approvalOnly.scroll.scrollTop = 200;
  pendingApprovals.push({ spawn_id: 'spawn-3', space_id: 'space-a', binding_hash: 'bind-3', state: 'pending', reason: '审批 3' });
  await approvalOnly.tick();
  assert.equal(approvalOnly.scroll.scrollTop, 200);
});

test('PMO conversation stays pinned to bottom within 48px threshold on poll without pulling up-scrolled readers', async t => {
  assert.equal(pinBottomThreshold, 48);
  assert.equal(isPinnedToBottom(952, 1000), true);
  assert.equal(isPinnedToBottom(951, 1000), false);

  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1600, clientHeight: 600 });
  assert.equal(wb.scroll.scrollTop, 1000);
  Object.defineProperty(wb.scroll, 'scrollHeight', {
    configurable: true,
    get: () => 1600 + (wb.ids.main.querySelectorAll('article').length - 1) * 150,
  });

  // At exact bottom: polling appends a message and keeps viewport pinned to the new bottom.
  wb.log.push({ cursor: 2, kind: 'message', data: { message_id: 'msg-2', text: '贴底跟随消息一' } });
  await wb.tick();
  assert.match(wb.ids.main.textContent, /贴底跟随消息一/);
  assert.equal(wb.scroll.scrollTop, 1150);

  // Within 48px of bottom (1150 - 1102 = 48): still considered pinned and follows new messages.
  wb.scroll.scrollTop = 1102;
  wb.log.push({ cursor: 3, kind: 'message', data: { message_id: 'msg-3', text: '阈值内跟随消息二' } });
  await wb.tick();
  assert.match(wb.ids.main.textContent, /阈值内跟随消息二/);
  assert.equal(wb.scroll.scrollTop, 1300);

  // Within 48px of bottom without height growth: keeps exact reading offset without jumping.
  wb.scroll.scrollTop = 1270;
  wb.log[0].data.question = '问题已更新但高度不变';
  await wb.tick();
  assert.equal(wb.scroll.scrollTop, 1270);

  // Scrolled up beyond 48px (1300 - 1251 = 49): polling must not pull the user back to bottom.
  wb.scroll.scrollTop = 1251;
  wb.log.push({ cursor: 4, kind: 'message', data: { message_id: 'msg-4', text: '上翻时不拉回消息三' } });
  await wb.tick();
  assert.match(wb.ids.main.textContent, /上翻时不拉回消息三/);
  assert.equal(wb.scroll.scrollTop, 1251);
});

test('long project titles ellipsize in top bar and switcher while keeping an accessible page heading', async t => {
  const longName = '这是一个非常长的项目标题用于验证顶栏与项目切换列表仅做纯展示截断且不修改原始数据'.repeat(3);
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => {
      if (path === '/spaces') return response({ items: [{ project_id: 'space-a', name: longName, state: 'running' }] });
      if (path === '/spaces/space-a') return response({ space: { space_id: 'space-a', name: longName, state: 'running' }, tasks: [] });
    },
  });
  assert.equal(wb.ids['project-name'].textContent, longName);
  assert.equal(wb.ids['project-name'].attributes.get('title'), longName);
  const [heading] = wb.ids.main.querySelectorAll('h1');
  assert.equal(heading.textContent, longName);
  assert.equal(heading.attributes.get('class'), 'sr-only');
  assert.equal(heading.parentNode.textContent.includes('运行中'), false);

  wb.ids.projects.dispatchEvent(new Event('click'));
  const [option] = wb.ids['project-menu'].querySelectorAll('span');
  assert.equal(option.textContent, longName);
  assert.equal(option.attributes.get('class'), 'project-option-label');
  assert.equal(option.attributes.get('title'), longName);
  wb.ids.projects.dispatchEvent(new Event('click'));

  // Empty fallback omits title on the default "选择项目" button label.
  const emptyWb = await workbench(t, {
    hash: '',
    fetch: path => path === '/spaces' ? response({ items: [] }) : undefined,
  });
  assert.equal(emptyWb.ids['project-name'].textContent, '选择项目');
  assert.equal(emptyWb.ids['project-name'].attributes.get('title'), undefined);

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.project-picker\s*\{[^}]*min-width:\s*0;[^}]*max-width:\s*min\(340px,\s*100%\);/);
  assert.match(css, /\.project-switch\s*\{[^}]*justify-content:\s*flex-start;/);
  assert.doesNotMatch(css, /\.project-switch\s*\{[^}]*justify-content:\s*space-between;/);
  assert.match(css, /\.project-switch > strong\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.project-option-label\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.list-label\s*\{[^}]*overflow-wrap:\s*anywhere;/);
  assert.doesNotMatch(css, /\.list-label\s*\{[^}]*white-space:\s*nowrap;/);
});

test('member actions overlay full-width names on hover, focus, and touch', () => {
  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.member-row,\s*\.router-row\s*\{[^}]*position:\s*relative;[^}]*--member-row-bg:\s*var\(--bg-sidebar\);/);
  assert.match(css, /\.member-row\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/);
  assert.match(css, /\.member-actions\s*\{[^}]*position:\s*absolute;[^}]*inset-inline-end:[^;}]+;[^}]*opacity:\s*0;\s*pointer-events:\s*none;/);
  assert.match(css, /\.member-actions\s*\{[^}]*background:\s*linear-gradient\(90deg,\s*transparent,\s*var\(--member-row-bg\)\s+16px\);/);
  assert.match(css, /\.member-row:hover,\s*\.member-row:focus-within\s*\{[^}]*--member-row-bg:\s*var\(--bg-surface\);[^}]*background-color:\s*var\(--member-row-bg\);/);
  assert.match(css, /\.member-row:hover \.member-actions,\s*\.member-row:focus-within \.member-actions,\s*\.router-row:hover \.member-actions,\s*\.router-row:focus-within \.member-actions\s*\{\s*opacity:\s*1;\s*pointer-events:\s*auto;\s*\}/);
  assert.match(css, /@media\s*\(hover:\s*none\)\s*\{\s*\.member-actions\s*\{\s*opacity:\s*1;\s*pointer-events:\s*auto;\s*\}\s*\}/);
  assert.match(css, /\.member-activity-reason\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/);
});

test('member list groups by user with unknown last, applies default expansion, and syncs wide and narrow views', async t => {
  const initialWorkers = [
    { worker_id: 'w-unk-1', session_name: '未归属会话 1', tool: 'custom-tool', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-alice-1', session_name: 'Alice-1', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-bob-1', session_name: 'Bob-1', display_name: 'bob', tool: 'claude_code', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-alice-2', session_name: 'Alice-2', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-unk-2', session_name: '未归属会话 2', display_name: '未归属会话 2', tool: 'codex', state: 'attached', activity_state: 'offline' },
  ];

  // Unit check for grouping order: first appearance order, unknown group placed last, session order preserved.
  const grouped = memberGroups(initialWorkers);
  assert.deepEqual(grouped.map(g => [g.key, g.label, g.workers.map(w => w.worker_id)]), [
    ['alice', 'alice', ['w-alice-1', 'w-alice-2']],
    ['bob', 'bob', ['w-bob-1']],
    ['未知', '未知用户', ['w-unk-1', 'w-unk-2']],
  ]);

  let workers = initialWorkers;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => path === '/spaces/space-a/workers' ? response({ workers }) : undefined,
  });

  const groupsIn = root => [...root.walk()].filter(node => hasClass(node, 'member-group'));
  const groupInfo = group => {
    const head = [...group.walk()].find(node => hasClass(node, 'member-group-head'));
    const name = [...head.walk()].find(node => hasClass(node, 'member-group-name')).textContent;
    const count = [...head.walk()].find(node => hasClass(node, 'member-group-count')).textContent;
    const sessions = [...group.walk()].find(node => hasClass(node, 'member-group-sessions'));
    return { key: group.dataset.userKey, head, name, count, expanded: head.attributes.get('aria-expanded'), hidden: sessions.hidden, sessions };
  };

  // Multi-group with an online member: only the online group (bob) defaults expanded.
  const railGroups = groupsIn(wb.ids.members).map(groupInfo);
  assert.deepEqual(railGroups.map(g => [g.name, g.count, g.expanded, g.hidden]), [
    ['alice', '2', 'false', true],
    ['bob', '1', 'true', false],
    ['未知用户', '2', 'false', true],
  ]);

  // Verify default rows contain only Agent icon, status dot, and session name (no dt/dd or badges).
  const bobRows = [...railGroups[1].sessions.walk()].filter(node => hasClass(node, 'member-row'));
  assert.equal(bobRows.length, 1);
  const bobMain = [...bobRows[0].walk()].find(node => hasClass(node, 'member-row-main'));
  assert.equal([...bobMain.walk()].find(node => hasClass(node, 'member-agent-icon')).attributes.get('aria-label'), 'Claude Code');
  assert.ok(hasClass([...bobMain.walk()].find(node => hasClass(node, 'status-dot')), 'online'));
  assert.equal([...bobMain.walk()].find(node => hasClass(node, 'member-name')).textContent, 'Bob-1');
  assert.equal([...bobMain.walk()].some(node => hasClass(node, 'badge')), false);

  // Toggling alice expands it in both wide rail and narrow drawer, and survives polling.
  railGroups[0].head.dispatchEvent(new Event('click'));
  assert.equal(railGroups[0].head.attributes.get('aria-expanded'), 'true');
  assert.equal(railGroups[0].sessions.hidden, false);

  wb.ids.menu.dispatchEvent(new Event('click'));
  const drawerGroups = groupsIn(wb.ids['layer-content']).map(groupInfo);
  assert.equal(drawerGroups[0].expanded, 'true');
  assert.equal(drawerGroups[0].hidden, false);

  // Toggling bob closed in narrow drawer updates wide rail in sync.
  drawerGroups[1].head.dispatchEvent(new Event('click'));
  assert.equal(railGroups[1].head.attributes.get('aria-expanded'), 'false');
  assert.equal(railGroups[1].sessions.hidden, true);
  wb.ids.layer.close();

  // Polling with updated worker list preserves manual expand/collapse choices.
  workers = initialWorkers.map(w => w.worker_id === 'w-alice-1' ? { ...w, session_name: 'Alice-1-已更新' } : w);
  await wb.tick();
  const afterPoll = groupsIn(wb.ids.members).map(groupInfo);
  assert.equal(afterPoll[0].expanded, 'true');
  assert.equal(afterPoll[1].expanded, 'false');
  assert.ok(afterPoll[0].sessions.textContent.includes('Alice-1-已更新'));

  // Switching projects resets member-group overrides (not restored when returning to project A).
  await wb.goto(routeHash({ ...base, projectId: 'space-b', tab: 'pmo' }));
  await wb.goto(routeHash({ ...base, projectId: 'space-a', tab: 'pmo' }));
  const afterReturn = groupsIn(wb.ids.members).map(groupInfo);
  assert.deepEqual(afterReturn.map(g => g.expanded), ['false', 'true', 'false']);

  // If a poll leaves one user with several sessions, both member lists flatten and show every session.
  workers = initialWorkers.filter(worker => worker.display_name === 'alice');
  wb.ids.menu.dispatchEvent(new Event('click'));
  await wb.tick();
  for (const container of [wb.ids.members, wb.ids['layer-content']]) {
    const list = container.querySelectorAll('div').find(node => hasClass(node, 'member-list'));
    assert.equal(list.attributes.get('role'), 'list');
    assert.deepEqual(list.querySelectorAll('h3').map(node => node.textContent), ['Alice-1', 'Alice-2']);
    assert.deepEqual(list.querySelectorAll('button').map(node => node.textContent), ['改名', '删除', '改名', '删除']);
  }
  workers = initialWorkers;
  await wb.tick();
  assert.deepEqual(groupsIn(wb.ids.members).map(groupInfo).map(g => g.name), ['alice', 'bob', '未知用户']);
  assert.deepEqual(groupsIn(wb.ids['layer-content']).map(groupInfo).map(g => g.name), ['alice', 'bob', '未知用户']);
  wb.ids.layer.close();

  // Multi-group with zero online members expands only the first non-unknown group.
  const allOffline = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => path === '/spaces/space-a/workers' ? response({
      workers: [
        { worker_id: 'w-u', session_name: '未知会话', tool: 'codex', activity_state: 'offline' },
        { worker_id: 'w-a', session_name: 'A-1', display_name: 'alice', tool: 'codex', activity_state: 'offline' },
        { worker_id: 'w-b', session_name: 'B-1', display_name: 'bob', tool: 'claude_code', activity_state: 'offline' },
      ],
    }) : undefined,
  });
  const offlineGroups = groupsIn(allOffline.ids.members).map(groupInfo);
  assert.deepEqual(offlineGroups.map(g => [g.name, g.expanded]), [
    ['alice', 'true'],
    ['bob', 'false'],
    ['未知用户', 'false'],
  ]);

});

test('polling online status changes preserves default-expanded member groups, focus, and rail scroll', async t => {
  let workers = [
    { worker_id: 'w-alice', session_name: 'Alice-1', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-bob', session_name: 'Bob-1', display_name: 'bob', tool: 'claude_code', state: 'attached', activity_state: 'offline' },
  ];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: path => path === '/spaces/space-a/workers' ? response({ workers }) : undefined,
  });
  const groupStates = () => [...wb.ids.members.walk()]
    .filter(node => hasClass(node, 'member-group'))
    .map(group => {
      const head = [...group.walk()].find(node => hasClass(node, 'member-group-head'));
      const sessions = [...group.walk()].find(node => hasClass(node, 'member-group-sessions'));
      return { key: group.dataset.userKey, head, expanded: head.attributes.get('aria-expanded'), hidden: sessions.hidden };
    });

  const before = groupStates();
  assert.deepEqual(before.map(g => [g.key, g.expanded, g.hidden]), [
    ['alice', 'true', false],
    ['bob', 'false', true],
  ]);

  // Without clicking any group head, keep focus on alice's group head and scroll the left rail.
  before[0].head.focus();
  wb.ids.members.scrollTop = 88;

  // Poll swaps online/offline states: default-initialized open/closed states, focus, and rail scroll must stay intact.
  workers = [
    { worker_id: 'w-alice', session_name: 'Alice-1', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-bob', session_name: 'Bob-1', display_name: 'bob', tool: 'claude_code', state: 'attached', activity_state: 'online' },
  ];
  await wb.tick();
  const afterSwap = groupStates();
  assert.deepEqual(afterSwap.map(g => [g.key, g.expanded, g.hidden]), [
    ['alice', 'true', false],
    ['bob', 'false', true],
  ]);
  assert.equal(wb.doc.activeElement, afterSwap[0].head);
  assert.equal(wb.ids.members.scrollTop, 88);

  // Newly appearing groups initialize by the current default rule without resetting existing groups.
  workers = [
    ...workers,
    { worker_id: 'w-charlie', session_name: 'Charlie-1', display_name: 'charlie', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-dave', session_name: 'Dave-1', display_name: 'dave', tool: 'codex', state: 'attached', activity_state: 'offline' },
  ];
  await wb.tick();
  assert.deepEqual(groupStates().map(g => [g.key, g.expanded]), [
    ['alice', 'true'],
    ['bob', 'false'],
    ['charlie', 'true'],
    ['dave', 'false'],
  ]);

  // Switching projects and returning re-initializes groups using the default rules.
  await wb.goto(routeHash({ ...base, projectId: 'space-b', tab: 'pmo' }));
  await wb.goto(routeHash({ ...base, projectId: 'space-a', tab: 'pmo' }));
  assert.deepEqual(groupStates().map(g => [g.key, g.expanded]), [
    ['alice', 'false'],
    ['bob', 'true'],
    ['charlie', 'true'],
    ['dave', 'false'],
  ]);
});

test('appearance switcher resolves light/dark/system, reacts to OS changes, and persists only connie-workbench-theme', async t => {
  assert.equal(themeStorageKey, 'connie-workbench-theme');
  assert.equal(normalizeTheme('light'), 'light');
  assert.equal(normalizeTheme('dark'), 'dark');
  assert.equal(normalizeTheme('system'), 'system');
  assert.equal(normalizeTheme('invalid'), 'system');
  assert.equal(normalizeTheme(null), 'system');
  assert.equal(resolveTheme('system', false), 'light');
  assert.equal(resolveTheme('system', true), 'dark');
  assert.equal(resolveTheme('dark', false), 'dark');
  assert.equal(resolveTheme('light', true), 'light');

  // Default system preference on light OS resolves to light (never data-theme="system").
  const wb = await workbench(t, { prefersDark: false });
  assert.equal(wb.doc.documentElement.dataset.theme, 'light');
  assert.equal(wb.doc.documentElement.attributes.get('data-theme'), 'light');
  assert.equal(wb.doc.documentElement.style.colorScheme, 'light');
  assert.equal(wb.storage.size, 0);

  // Following system updates immediately when OS switches to dark and back to light.
  wb.setPrefersDark(true);
  assert.equal(wb.doc.documentElement.dataset.theme, 'dark');
  assert.equal(wb.doc.documentElement.style.colorScheme, 'dark');
  wb.setPrefersDark(false);
  assert.equal(wb.doc.documentElement.dataset.theme, 'light');

  // Open appearance layer and verify the three radio options.
  wb.ids.appearance.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, true);
  assert.equal(wb.ids.layer.dataset.mode, 'appearance');
  assert.equal(wb.ids['layer-title'].textContent, '外观');
  const options = wb.ids['layer-content'].querySelectorAll('button');
  assert.deepEqual(options.map(btn => [btn.textContent, btn.attributes.get('aria-checked')]), [
    ['浅色', 'false'],
    ['深色', 'false'],
    ['跟随系统', 'true'],
  ]);

  // Selecting 深色 applies dark theme immediately, persists only connie-workbench-theme, and closes layer.
  options[1].dispatchEvent(new Event('click'));
  assert.equal(wb.ids.layer.open, false);
  assert.equal(wb.doc.documentElement.dataset.theme, 'dark');
  assert.equal(wb.doc.documentElement.style.colorScheme, 'dark');
  assert.deepEqual([...wb.storage.entries()], [['connie-workbench-theme', 'dark']]);

  // Manual choice is not overridden when OS preference changes.
  wb.setPrefersDark(false);
  assert.equal(wb.doc.documentElement.dataset.theme, 'dark');
  wb.setPrefersDark(true);
  assert.equal(wb.doc.documentElement.dataset.theme, 'dark');

  // Typing a draft does not pollute localStorage.
  const editor = composerInputs(wb.ids.main).at(-1);
  editor.textContent = '草稿不进本地存储';
  editor.dispatchEvent(new Event('input'));
  assert.deepEqual([...wb.storage.keys()], ['connie-workbench-theme']);

  // Reloading with persisted dark preference restores dark even on light OS.
  const persistedDark = await workbench(t, { storage: { 'connie-workbench-theme': 'dark' }, prefersDark: false });
  assert.equal(persistedDark.doc.documentElement.dataset.theme, 'dark');
  assert.equal(persistedDark.doc.documentElement.style.colorScheme, 'dark');

  // Invalid stored value falls back to system preference.
  const invalidStored = await workbench(t, { storage: { 'connie-workbench-theme': 'neon-purple' }, prefersDark: true });
  assert.equal(invalidStored.doc.documentElement.dataset.theme, 'dark');
  invalidStored.setPrefersDark(false);
  assert.equal(invalidStored.doc.documentElement.dataset.theme, 'light');

  // CSS defines [data-theme="dark"] tokens and dark primary button contrast without conflicting prefers-color-scheme rules.
  const html = readFileSync(new URL('../workbench.html', import.meta.url), 'utf8');
  assert.match(html, /id="appearance"[^>]*aria-label="外观"/);
  assert.ok(html.indexOf('id="appearance"') < html.indexOf('id="help"'));
  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\[data-theme="dark"\]\s*\{[^}]*--bg-canvas:\s*#161412;[^}]*--accent:\s*#8EC4BC;/);
  assert.match(css, /\[data-theme="dark"\]\s+\.primary:not\(:disabled\)\s*\{[^}]*color:\s*#161412;/);
  assert.doesNotMatch(css, /prefers-color-scheme/);
});
