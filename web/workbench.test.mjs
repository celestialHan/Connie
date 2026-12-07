import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';
import {
  applyMention, approvalMachine, approvalPhase, clampRailWidth, completionNote, createAPI, createSpaceErrorMessage,
  domPositionToTextOffset, isPinnedToBottom, listState, loadView, memberAgent, memberGroups, memberName, memberStatus,
  memberUser, mentionCandidates, mentionQuery, normalizeTheme, parseLinkSegments, parseRailWidth, parseRoute,
  pinBottomThreshold, railCollapsedWidth, railCompactDefaultWidth, railDefaultForViewport, railDefaultWidth, railKeyStep,
  railMaxWidth, railMaxWidthCap, railMinMainWidth, railMinWidth, railWidthStep, railWidthStorageKey, readEditorText,
  requestGate, resolveTheme, returnRoute, routeHash, routeState, safeHttpHref, startWorkbench, textOffsetToDomPosition,
  themeStorageKey,
} from './workbench.js';

const serverId = 'http://127.0.0.1:8080';
const projects = [{ project_id: 'space-a' }, { project_id: 'space-b' }];
const base = { serverId, projectId: 'space-a' };
const parse = (hash, state) => parseRoute(hash, serverId, projects, state);
const response = (value, status = 200) => new Response(JSON.stringify(value), { status });

test('hash restores simplified PMO, task and settings views, keeps from in history state, and falls back when source is invalid', () => {
  assert.equal(routeHash(base), '#/p/space-a');
  assert.equal(routeHash({ projectId: 'space-a' }), '#/p/space-a');
  assert.equal(routeHash({ ...base, tab: 'pmo', item: 'task-a', from: 'pmo' }), '#/p/space-a');
  assert.equal(routeHash({ ...base, tab: 'tasks' }), '#/p/space-a/tasks');
  assert.equal(routeHash({ ...base, tab: 'tasks', from: 'pmo' }), '#/p/space-a/tasks');
  assert.equal(routeHash({ ...base, tab: 'settings' }), '#/p/space-a/settings');
  assert.equal(routeHash({ ...base, tab: 'tasks', item: 'task-a' }), '#/p/space-a/tasks/task-a');
  assert.equal(routeHash({ ...base, tab: 'tasks', item: 'task-a', from: 'pmo' }), '#/p/space-a/tasks/task-a');
  assert.equal(routeHash({ ...base, tab: 'tasks', item: 'task-a', from: 'router-tasks', fromItem: 'task-b' }), '#/p/space-a/tasks/task-a');
  assert.equal(routeHash({ ...base, tab: 'tasks', item: '任务/A' }), '#/p/space-a/tasks/' + encodeURIComponent('任务/A'));

  const fromPmo = { ...base, tab: 'tasks', item: 'task-a', from: 'pmo' };
  const fromState = routeState(fromPmo);
  assert.deepEqual(fromState, { from: 'pmo', projectId: 'space-a', item: 'task-a' });
  assert.equal(routeState({ ...base, tab: 'tasks', item: 'task-a' }), null);
  assert.equal(routeState({ ...base, tab: 'pmo', from: 'pmo' }), null);
  assert.ok(!routeHash(fromPmo).includes('from'));
  assert.ok(!routeHash(fromPmo).includes('?'));
  assert.deepEqual(parse(routeHash(fromPmo), fromState), { ...fromPmo, state: 'ready', warnings: [] });
  assert.deepEqual(parse(routeHash(fromPmo)), { ...base, tab: 'tasks', item: 'task-a', state: 'ready', warnings: [] });
  assert.deepEqual(parse(routeHash(fromPmo), { from: 'pmo', projectId: 'space-b', item: 'task-a' }),
    { ...base, tab: 'tasks', item: 'task-a', state: 'ready', warnings: [] });
  assert.deepEqual(parse(routeHash(fromPmo), { from: 'pmo', projectId: 'space-a', item: 'task-b' }),
    { ...base, tab: 'tasks', item: 'task-a', state: 'ready', warnings: [] });
  assert.deepEqual(parse(routeHash({ ...base, tab: 'tasks', item: '任务/A' })),
    { ...base, tab: 'tasks', item: '任务/A', state: 'ready', warnings: [] });
  assert.deepEqual(parse(routeHash({ ...base, tab: 'settings' })),
    { ...base, tab: 'settings', state: 'ready', warnings: [] });
  assert.deepEqual(returnRoute(fromPmo), { ...base, tab: 'pmo' });
  assert.deepEqual(returnRoute(fromPmo, ['pmo']), { ...base, tab: 'pmo' });
  assert.deepEqual(returnRoute(fromPmo, []), { ...base, tab: 'tasks' });
  assert.deepEqual(returnRoute(fromPmo, false), { ...base, tab: 'tasks' });
  assert.deepEqual(returnRoute({ ...fromPmo, from: 'router-tasks' }), { ...base, tab: 'tasks' });
  assert.deepEqual(returnRoute({ ...base, tab: 'tasks', item: 'task-a' }), { ...base, tab: 'tasks' });

  assert.deepEqual(parse(''), { ...base, tab: 'pmo', state: 'ready', warnings: [] });
  assert.deepEqual(parse('#'), { ...base, tab: 'pmo', state: 'ready', warnings: [] });
  assert.deepEqual(parseRoute('', serverId, []), { state: 'empty' });
  assert.deepEqual(parseRoute('#', serverId, []), { state: 'empty' });
});

test('invalid params and legacy deep links recover and canonicalize only within a confirmed project', () => {
  const pmoPath = '#/p/space-a';
  const tasksPath = '#/p/space-a/tasks';
  const settingsPath = '#/p/space-a/settings';
  const legacyPrefix = '#/s/' + encodeURIComponent(serverId) + '/p/space-a';
  const otherOriginPrefix = '#/s/' + encodeURIComponent('https://127.0.0.1:8080') + '/p/space-a';

  assert.equal(parse('#/session/old').state, 'invalid');
  assert.equal(parse('#/project/space-a').state, 'invalid');
  assert.equal(parse('#/p/space-a/tasks/task-a/extra').state, 'invalid');
  assert.equal(parse('#/p/space-a/settings/extra').state, 'invalid');
  assert.equal(parse(otherOriginPrefix + '/tab/pmo').state, 'unavailable');
  assert.equal(parse('#/p/missing').state, 'unavailable');
  assert.equal(parse(legacyPrefix.replace('p/space-a', 'p/missing') + '/tab/router').state, 'unavailable');

  for (const clean of [pmoPath, tasksPath, settingsPath, tasksPath + '/task-a']) {
    const parsedClean = parse(clean);
    assert.equal(parsedClean.state, 'ready');
    assert.equal(parsedClean.canonical, undefined, clean);
    assert.deepEqual(parsedClean.warnings, [], clean);
    assert.equal(routeHash(parsedClean), clean);
  }
  const cleanWithState = parse(tasksPath + '/task-a', { from: 'pmo', projectId: 'space-a', item: 'task-a' });
  assert.equal(cleanWithState.from, 'pmo');
  assert.equal(cleanWithState.canonical, undefined);

  const badTab = parse('#/p/space-a/other');
  assert.equal(badTab.tab, 'pmo');
  assert.equal(badTab.canonical, true);
  assert.equal(routeHash(badTab), pmoPath);
  assert.equal(badTab.warnings.length, 1);

  const pmoFromParam = parse(pmoPath + '?from=pmo');
  assert.equal(pmoFromParam.state, 'ready');
  assert.equal(pmoFromParam.tab, 'pmo');
  assert.equal(pmoFromParam.from, undefined);
  assert.equal(pmoFromParam.canonical, true);
  assert.equal(routeHash(pmoFromParam), pmoPath);
  assert.equal(pmoFromParam.warnings.length, 1);

  const badPmoParam = parse(pmoPath + '?item=task-a&from=pmo');
  assert.equal(badPmoParam.tab, 'pmo');
  assert.equal(badPmoParam.item, undefined);
  assert.equal(badPmoParam.from, undefined);
  assert.equal(badPmoParam.canonical, true);
  assert.equal(routeHash(badPmoParam), pmoPath);
  assert.equal(badPmoParam.warnings.length, 1);

  const emptyPmoQuery = parse(pmoPath + '?');
  assert.equal(emptyPmoQuery.state, 'ready');
  assert.equal(emptyPmoQuery.tab, 'pmo');
  assert.equal(emptyPmoQuery.canonical, true);
  assert.deepEqual(emptyPmoQuery.warnings, []);
  assert.equal(routeHash(emptyPmoQuery), pmoPath);

  const badPathItem = parse(tasksPath + '/..');
  assert.equal(badPathItem.tab, 'tasks');
  assert.equal(badPathItem.item, undefined);
  assert.equal(badPathItem.canonical, true);
  assert.equal(routeHash(badPathItem), tasksPath);
  assert.equal(badPathItem.warnings.length, 1);

  const badControlItem = parse(tasksPath + '/%00');
  assert.equal(badControlItem.tab, 'tasks');
  assert.equal(badControlItem.item, undefined);
  assert.equal(badControlItem.canonical, true);
  assert.equal(routeHash(badControlItem), tasksPath);
  assert.equal(badControlItem.warnings.length, 1);

  const newTasksOrphanFrom = parse(tasksPath + '?from=pmo');
  assert.equal(newTasksOrphanFrom.state, 'ready');
  assert.equal(newTasksOrphanFrom.tab, 'tasks');
  assert.equal(newTasksOrphanFrom.item, undefined);
  assert.equal(newTasksOrphanFrom.from, undefined);
  assert.equal(newTasksOrphanFrom.canonical, true);
  assert.equal(routeHash(newTasksOrphanFrom), tasksPath);
  assert.equal(newTasksOrphanFrom.warnings.length, 1);

  const newTasksBadItem = parse(tasksPath + '?item=..');
  assert.equal(newTasksBadItem.state, 'ready');
  assert.equal(newTasksBadItem.tab, 'tasks');
  assert.equal(newTasksBadItem.item, undefined);
  assert.equal(newTasksBadItem.canonical, true);
  assert.equal(routeHash(newTasksBadItem), tasksPath);
  assert.equal(newTasksBadItem.warnings.length, 1);

  const newTaskBadFrom = parse(tasksPath + '/t1?from=bad', { from: 'pmo', projectId: 'space-a', item: 't1' });
  assert.equal(newTaskBadFrom.state, 'ready');
  assert.equal(newTaskBadFrom.tab, 'tasks');
  assert.equal(newTaskBadFrom.item, 't1');
  assert.equal(newTaskBadFrom.from, undefined);
  assert.equal(newTaskBadFrom.canonical, true);
  assert.equal(routeHash(newTaskBadFrom), tasksPath + '/t1');
  assert.equal(routeState(newTaskBadFrom), null);
  assert.equal(newTaskBadFrom.warnings.length, 1);

  for (const settingsQuery of ['?foo=bar', '?x=1']) {
    const badSettingsParam = parse(settingsPath + settingsQuery);
    assert.equal(badSettingsParam.state, 'ready');
    assert.equal(badSettingsParam.tab, 'settings');
    assert.equal(badSettingsParam.canonical, true);
    assert.equal(routeHash(badSettingsParam), settingsPath);
    assert.equal(badSettingsParam.warnings.length, 1);
  }

  // Legacy /s/{origin}/p/{project}/tab/... routes canonicalize to the simplified paths.
  const legacyPmo = parse(legacyPrefix + '/tab/pmo');
  assert.equal(legacyPmo.tab, 'pmo');
  assert.equal(legacyPmo.canonical, true);
  assert.deepEqual(legacyPmo.warnings, []);
  assert.equal(routeHash(legacyPmo), pmoPath);

  const legacyTasksTab = parse(legacyPrefix + '/tab/tasks');
  assert.equal(legacyTasksTab.tab, 'tasks');
  assert.equal(legacyTasksTab.canonical, true);
  assert.deepEqual(legacyTasksTab.warnings, []);
  assert.equal(routeHash(legacyTasksTab), tasksPath);

  const legacySettingsTab = parse(legacyPrefix + '/tab/settings');
  assert.equal(legacySettingsTab.tab, 'settings');
  assert.equal(legacySettingsTab.canonical, true);
  assert.deepEqual(legacySettingsTab.warnings, []);
  assert.equal(routeHash(legacySettingsTab), settingsPath);

  const legacyTaskItem = parse(legacyPrefix + '/tab/tasks?item=task-a');
  assert.equal(legacyTaskItem.tab, 'tasks');
  assert.equal(legacyTaskItem.item, 'task-a');
  assert.equal(legacyTaskItem.from, undefined);
  assert.equal(legacyTaskItem.canonical, true);
  assert.deepEqual(legacyTaskItem.warnings, []);
  assert.equal(routeHash(legacyTaskItem), tasksPath + '/task-a');

  const legacyTaskFromPmo = parse(legacyPrefix + '/tab/tasks?item=task-a&from=pmo');
  assert.equal(legacyTaskFromPmo.tab, 'tasks');
  assert.equal(legacyTaskFromPmo.item, 'task-a');
  assert.equal(legacyTaskFromPmo.from, 'pmo');
  assert.equal(legacyTaskFromPmo.canonical, true);
  assert.deepEqual(legacyTaskFromPmo.warnings, []);
  assert.equal(routeHash(legacyTaskFromPmo), tasksPath + '/task-a');
  assert.deepEqual(routeState(legacyTaskFromPmo), { from: 'pmo', projectId: 'space-a', item: 'task-a' });

  const malformed = parse(legacyPrefix + '/tab/tasks?item=first&item=second');
  assert.equal(malformed.tab, 'tasks');
  assert.equal(malformed.item, undefined);
  assert.equal(malformed.canonical, true);
  assert.equal(malformed.warnings.length, 1);

  const invalidOrigin = parse(legacyPrefix + '/tab/tasks?item=task-a&from=router-tasks&fromItem=task-b',
    { from: 'pmo', projectId: 'space-a', item: 'task-a' });
  assert.equal(invalidOrigin.item, 'task-a');
  assert.equal(invalidOrigin.from, undefined);
  assert.equal(invalidOrigin.canonical, true);
  assert.equal(invalidOrigin.warnings.length, 1);
  assert.deepEqual(returnRoute(invalidOrigin), { ...base, tab: 'tasks' });

  const orphanFrom = parse(legacyPrefix + '/tab/tasks?from=pmo');
  assert.equal(orphanFrom.from, undefined);
  assert.equal(orphanFrom.canonical, true);
  assert.equal(orphanFrom.warnings.length, 1);

  const queryItemNewPrefix = parse(tasksPath + '?item=task-a&from=pmo');
  assert.equal(queryItemNewPrefix.tab, 'tasks');
  assert.equal(queryItemNewPrefix.item, 'task-a');
  assert.equal(queryItemNewPrefix.from, 'pmo');
  assert.equal(queryItemNewPrefix.canonical, true);
  assert.equal(routeHash(queryItemNewPrefix), tasksPath + '/task-a');
  assert.deepEqual(routeState(queryItemNewPrefix), { from: 'pmo', projectId: 'space-a', item: 'task-a' });

  const pathItemFromNewPrefix = parse(tasksPath + '/task-a?from=pmo');
  assert.equal(pathItemFromNewPrefix.tab, 'tasks');
  assert.equal(pathItemFromNewPrefix.item, 'task-a');
  assert.equal(pathItemFromNewPrefix.from, 'pmo');
  assert.equal(pathItemFromNewPrefix.canonical, true);
  assert.deepEqual(pathItemFromNewPrefix.warnings, []);
  assert.equal(routeHash(pathItemFromNewPrefix), tasksPath + '/task-a');
  assert.deepEqual(routeState(pathItemFromNewPrefix), { from: 'pmo', projectId: 'space-a', item: 'task-a' });

  const legacyRouter = parse(legacyPrefix + '/tab/router');
  assert.equal(legacyRouter.tab, 'pmo');
  assert.equal(legacyRouter.canonical, true);
  assert.equal(routeHash(legacyRouter), pmoPath);

  const legacyTasks = parse(legacyPrefix + '/tab/router?view=tasks&item=task-a');
  assert.equal(legacyTasks.tab, 'tasks');
  assert.equal(legacyTasks.item, 'task-a');
  assert.equal(legacyTasks.canonical, true);
  assert.equal(routeHash(legacyTasks), tasksPath + '/task-a');

  const legacyGoal = parse(legacyPrefix + '/tab/router?goal=task-a');
  assert.equal(legacyGoal.tab, 'tasks');
  assert.equal(legacyGoal.item, 'task-a');
  assert.equal(legacyGoal.canonical, true);
  assert.equal(routeHash(legacyGoal), tasksPath + '/task-a');

  const legacyBadView = parse(legacyPrefix + '/tab/router?view=invalid');
  assert.equal(legacyBadView.tab, 'pmo');
  assert.equal(legacyBadView.canonical, true);
  assert.equal(legacyBadView.warnings.length, 1);

  for (const removed of ['tab/members?item=worker-a', 'tab/library?item=file&from=router-tasks&fromItem=task-a']) {
    const recovered = parse(legacyPrefix + '/' + removed);
    assert.equal(recovered.tab, 'pmo');
    assert.equal(recovered.canonical, true);
    assert.equal(recovered.item, undefined);
    assert.equal(recovered.from, undefined);
    assert.equal(recovered.warnings.length, 1);
    assert.equal(routeHash(recovered), pmoPath);
  }
});

test('a late response from the previous project cannot replace the selected view', async () => {
  const gate = requestGate();
  let finishA;
  const api = createAPI(url => {
    if (url === '/v1/collab/workbench/spaces/space-a') return new Promise(resolve => { finishA = resolve; });
    if (url === '/v1/collab/workbench/spaces/space-b') return response({ space: { space_id: 'space-b' }, tasks: [] });
    if (url.endsWith('/workers')) return response({ workers: [] });
    return response({ items: [] });
  });
  let shown;
  async function select(projectId) {
    const ticket = gate.begin();
    const view = await loadView(api, { ...base, projectId, tab: 'tasks' }, ticket.signal);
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
    '/v1/collab/workbench/spaces': { items: [{ space_id: 'space-a', project_id: 'space-a', name: 'project' }] },
    '/v1/collab/workbench/spaces/space-a': { space: { space_id: 'space-a', name: 'project' }, tasks: [{ task_id: 'task-a' }] },
    '/v1/collab/workbench/spaces/space-a/log?after=0': { items: [{ cursor: 1, kind: 'message', seq: 1, data: { text: '<script>plain</script>' } }] },
    '/v1/collab/workbench/spaces/space-a/tasks': { items: [{ task_id: 'task-a', state: 'running' }] },
    '/v1/collab/workbench/spaces/space-a/tasks/task-a': { task: { task_id: 'task-a' }, artifacts: [{ artifact_id: 'file', published: true }], result: { summary: 'done' } },
    '/v1/collab/workbench/spaces/space-a/workers': { workers: [{ worker_id: 'worker-a', session_name: '主会话', display_name: '张工', tool: 'codex', state: 'attached', activity_state: 'offline' }] },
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
  const pmo = await loadView(api, { ...base, tab: 'pmo' });
  assert.deepEqual(pmo.approvals.value.map(item => item.spawn_id), ['spawn-a']);
  assert.equal(pmo.log.value[0].data.text, '<script>plain</script>');
  assert.equal(pmo.workers.value[0].activity_state, 'offline');
  const task = await loadView(api, { ...base, tab: 'tasks', item: 'task-a' });
  assert.equal(task.task.value.result.summary, 'done');
  assert.equal(task.task.value.artifacts[0].published, true);
  assert.equal(task.workers.value[0].tool, 'codex');
  assert.equal(calls.some(([url]) => url.endsWith('/artifacts')), false);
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

test('member helpers map session name, online status, agent, user and mode honestly', () => {
  const id = 'ab'.repeat(29) + '123456';
  assert.equal(memberName({ worker_id: id, session_name: '主会话', display_name: '张工' }), '主会话');
  assert.equal(memberName({ worker_id: id, session_name: id, display_name: '旧版会话' }), '旧版会话');
  assert.equal(memberName({ worker_id: id }), '成员 #123456');
  assert.equal(memberName(undefined, '/private/local/path'), '成员');

  assert.equal(memberStatus({ activity_state: 'online' }), 'online');
  assert.equal(memberStatus({ activity_state: 'offline' }), 'offline');
  assert.equal(memberStatus({ activity_state: 'unknown' }), 'offline');
  assert.equal(memberStatus({ activity_state: 'invalid' }), 'offline');
  assert.equal(memberStatus({}), 'offline');

  assert.equal(memberAgent({ tool: 'codex' }), 'Codex');
  assert.equal(memberAgent({ tool: 'claude_code' }), 'Claude Code');
  assert.equal(memberAgent({}), '未知');

  assert.equal(memberUser({ session_name: '主会话', display_name: '张工' }), '张工');
  assert.equal(memberUser({ session_name: 'Codex · project', display_name: 'Codex · project' }), '未知');
  assert.equal(memberUser({ session_name: '主会话' }), '未知');
  assert.equal(memberUser({ display_name: '旧版会话' }), '未知');
  assert.equal(memberUser({ session_name: '主会话', display_name: id }), '未知');
});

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
    else await import('./workbench.js?member-rendering');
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
    await t.test('user and Router bubbles show a timestamp on hover without inline metadata', () => {
      const hint = get('message-time');
      hint.getBoundingClientRect = () => ({ width: 140, height: 26 });
      documentElement.clientWidth = 1000;
      documentElement.clientHeight = 800;
      for (const [body, time] of [['请检查结果', messageTime], ['检查完毕', messageTime + 19000]]) {
        const entry = entryWith(body);
        assert.deepEqual(entry.children.filter(element => element.tag === 'p').map(element => element.textContent), [body]);
        assert.ok(entry.children.every(element => element.tag !== 'details'));
        const timestamp = new Date(time).toLocaleString('zh-CN');
        assert.ok(entry.attributes['aria-label'].includes(timestamp));
        assert.equal(hint.hidden, true);
        entry.listeners.pointerenter({ pointerType: 'mouse', clientX: 650, clientY: 700 });
        assert.equal(hint.textContent, timestamp);
        assert.equal(hint.hidden, false);
        entry.listeners.pointerleave();
        assert.equal(hint.hidden, true);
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
      assert.deepEqual([...approval().walk()].filter(element => element.tag === 'dt').map(element => element.textContent), ['Worker 名', '原因']);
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

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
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
  const modules = readdirSync(new URL('./workbench/', import.meta.url), { withFileTypes: true })
    .filter(entry => entry.isFile() && entry.name.endsWith('.js'))
    .map(entry => './workbench/' + entry.name);
  for (const path of ['./workbench.js', ...modules]) {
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

class TestStyle {
  setProperty(name, value) { this[name] = String(value); }
  removeProperty(name) {
    const previous = this[name] ?? '';
    delete this[name];
    return previous;
  }
  getPropertyValue(name) { return this[name] ?? ''; }
}

// A minimal DOM that blurs a focused node when it is detached, including on moves.
class TestNode extends EventTarget {
  childNodes = [];
  attributes = new Map();
  dataset = {};
  style = new TestStyle();
  value = '';
  parentNode = null;
  scrollLeft = 0;
  scrollTop = 0;
  hidden = false;

  constructor(name, doc, data = '') {
    super();
    this.localName = name;
    this.nodeName = name;
    this.ownerDocument = doc;
    this.data = data;
  }

  get open() { return this.attributes.has('open'); }
  set open(value) { if (value) this.setAttribute('open', ''); else this.attributes.delete('open'); }
  get textContent() { return this.data + this.childNodes.map(node => node.textContent).join(''); }
  set textContent(value) { this.replaceChildren(value); }

  setAttribute(name, value) {
    this.attributes.set(name, value);
    if (name.startsWith('data-')) {
      const prop = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[prop] = value;
    }
    if (name === 'value') this.value = value;
    if (name === 'hidden') this.hidden = true;
  }

  removeAttribute(name) {
    this.attributes.delete(name);
    if (name.startsWith('data-')) {
      const prop = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      delete this.dataset[prop];
    }
    if (name === 'hidden') this.hidden = false;
  }

  contains(node) {
    return !!node && (node === this || this.childNodes.some(child => child.contains(node)));
  }

  remove() {
    if (!this.parentNode) return;
    if (this.contains(this.ownerDocument.activeElement)) this.ownerDocument.activeElement = null;
    this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }

  append(...nodes) {
    for (const value of nodes) {
      const node = value instanceof TestNode ? value : new TestNode('#text', this.ownerDocument, String(value));
      node.remove();
      this.childNodes.push(node);
      node.parentNode = this;
    }
  }

  replaceChildren(...nodes) {
    for (const node of [...this.childNodes]) node.remove();
    this.append(...nodes);
  }

  querySelectorAll(selector) {
    return this.childNodes.flatMap(node => [
      ...(node.localName === selector || selector === '[data-focus]' && node.dataset.focus ? [node] : []),
      ...node.querySelectorAll(selector),
    ]);
  }

  *walk() {
    yield this;
    for (const child of this.childNodes) yield* child.walk();
  }

  focus() { this.ownerDocument.activeElement = this; }
  setSelectionRange(start, end, direction) {
    Object.assign(this, { selectionStart: start, selectionEnd: end, selectionDirection: direction });
  }
  setRangeText(replacement, start, end, mode) {
    this.value = this.value.slice(0, start) + replacement + this.value.slice(end);
    assert.equal(mode, 'end');
    this.setSelectionRange(start + replacement.length, start + replacement.length);
  }
  requestSubmit(submitter) {
    if (submitter && !this.contains(submitter)) throw new Error('Submitter does not belong to this form');
    if (!submitter?.disabled) this.dispatchEvent(new Event('submit', { cancelable: true }));
  }
  showModal() { this.open = true; }
  close() { this.open = false; this.dispatchEvent(new Event('close')); }
}

const hasClass = (node, name) => Boolean(node?.attributes?.get?.('class')?.split(' ').includes(name));
const composerInputs = root => [...root.walk()].filter(node => hasClass(node, 'composer-input'));
const flush = () => new Promise(resolve => setImmediate(resolve));
const deferred = () => Promise.withResolvers();

async function workbench(t, {
  fetch, hash = routeHash(base), historyState = null, scrollHeight, clientHeight, viewportWidth,
  storage: initialStorage = {}, storageThrows = false, prefersDark = false,
} = {}) {
  const doc = new EventTarget(), window = new EventTarget();
  const ids = Object.fromEntries(['workspace', 'rail', 'rail-toggle', 'rail-resize', 'members', 'main', 'layer', 'layer-title', 'layer-content',
    'task-drawer', 'task-drawer-content', 'task-drawer-close',
    'project-name', 'projects', 'project-picker', 'project-menu', 'menu', 'appearance', 'help', 'close', 'announcement']
    .map(id => [id, new TestNode(id, doc)]));
  ids['project-picker'].append(ids.projects, ids['project-menu']);
  ids['task-drawer'].append(ids['task-drawer-close'], ids['task-drawer-content']);
  doc.createElement = name => Object.assign(new TestNode(name, doc), { scrollHeight, clientHeight });
  doc.createElementNS = (_ns, name) => doc.createElement(name);
  doc.getElementById = id => ids[id];
  doc.scrollingElement = new TestNode('html', doc);
  doc.documentElement = doc.scrollingElement;
  if (Number.isFinite(scrollHeight)) doc.scrollingElement.scrollHeight = scrollHeight;
  if (Number.isFinite(clientHeight)) doc.scrollingElement.clientHeight = clientHeight;
  let currentViewportWidth = Number.isFinite(viewportWidth) ? viewportWidth : undefined;
  if (currentViewportWidth !== undefined) doc.scrollingElement.clientWidth = currentViewportWidth;
  doc.scrollingElement.append(ids.workspace);
  ids.workspace.append(ids.rail, ids.main);
  ids.rail.append(ids.members, ids['rail-resize']);
  doc.visibilityState = 'visible';
  const storage = new Map(Object.entries(initialStorage));
  const localStorage = storageThrows
    ? {
      get length() { throw new Error('storage disabled'); },
      key: () => { throw new Error('storage disabled'); },
      getItem: () => { throw new Error('storage disabled'); },
      setItem: () => { throw new Error('storage disabled'); },
      removeItem: () => { throw new Error('storage disabled'); },
      clear: () => { throw new Error('storage disabled'); },
    }
    : {
      get length() { return storage.size; },
      key: index => [...storage.keys()][index] ?? null,
      getItem: key => storage.has(key) ? storage.get(key) : null,
      setItem: (key, value) => { storage.set(String(key), String(value)); },
      removeItem: key => { storage.delete(key); },
      clear: () => { storage.clear(); },
    };
  let darkMatches = prefersDark;
  const darkQueries = [];
  const narrowQueries = [];
  const wideQueries = [];
  const matchesMedia = query => {
    if (query === '(prefers-color-scheme: dark)') return darkMatches;
    if (query === '(max-width: 767px)') return currentViewportWidth !== undefined && currentViewportWidth <= 767;
    if (query === '(min-width: 768px)') return currentViewportWidth === undefined || currentViewportWidth >= 768;
    return false;
  };
  const matchMedia = query => {
    const mql = new EventTarget();
    mql.media = query;
    Object.defineProperty(mql, 'matches', {
      configurable: true,
      get: () => matchesMedia(query),
    });
    if (query === '(prefers-color-scheme: dark)') darkQueries.push(mql);
    if (query === '(max-width: 767px)') narrowQueries.push(mql);
    if (query === '(min-width: 768px)') wideQueries.push(mql);
    return mql;
  };
  const location = { origin: serverId, host: new URL(serverId).host, hash };
  const history = {
    state: historyState,
    pushState(state, _title, nextHash) { this.state = state; location.hash = nextHash; },
    replaceState(state, _title, nextHash) { this.state = state; location.hash = nextHash; },
  };
  const globals = {
    document: doc, location, localStorage, history,
    addEventListener: window.addEventListener.bind(window), removeEventListener: window.removeEventListener.bind(window),
    matchMedia, scrollX: 0,
    get innerWidth() { return currentViewportWidth; },
    get scrollY() { return doc.scrollingElement.scrollTop; },
    scrollTo: (_x, y) => { doc.scrollingElement.scrollTop = y; },
  };
  for (const [key, descriptor] of Object.entries(Object.getOwnPropertyDescriptors(globals))) {
    const prior = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, descriptor);
    t.after(() => prior ? Object.defineProperty(globalThis, key, prior) : delete globalThis[key]);
  }
  const timers = new Map();
  const calls = [];
  const log = [{ cursor: 1, kind: 'question', data: { work_id: 'item-a', question: '问题', task_id: 'task-a' } }];
  let timerID = 0, clock = 0;
  startWorkbench({
    now: () => clock,
    setTimer: (callback, delay) => { timers.set(++timerID, { callback, delay }); return timerID; },
    clearTimer: id => timers.delete(id),
    fetcher: async (url, options) => {
      if (url === '/workbench/host.json') return await fetch?.(url, options) ?? response(null, 404);
      const path = url.replace('/v1/collab/workbench', '');
      calls.push({ path, options });
      const items = {
        '/spaces': { items: [{ project_id: 'space-a', name: '项目 A', state: 'running' }, { project_id: 'space-b', name: '项目 B', state: 'ready' }] },
        '/spaces/space-a': { space: { space_id: 'space-a', name: '项目 A', state: 'running' }, tasks: [{ task_id: 'task-a', instruction: '任务 A', state: 'running' }] },
        '/spaces/space-b': { space: { space_id: 'space-b', name: '项目 B', state: 'ready' }, tasks: [] },
        '/spaces/space-a/log?after=0': { items: log },
        '/spaces/space-a/im': { binding: null, channels: [], bots: [] },
        '/spaces/space-b/im': { binding: null, channels: [], bots: [] },
        '/spaces/space-b/log?after=0': { items: [{ cursor: 2, kind: 'message', data: { text: '空间 B' } }] },
        '/spaces/space-a/tasks': { items: [{ task_id: 'task-a', instruction: '任务 A', state: 'running' }] },
        '/spaces/space-a/tasks/task-a': { task: { task_id: 'task-a', instruction: '任务 A', state: 'running' }, artifacts: [], result: { summary: '任务 A 摘要' } },
        '/spaces/space-b/tasks': { items: [] },
        '/spaces/space-a/workers': { workers: [{ worker_id: 'worker-a', session_name: '主会话 A', display_name: '张工', tool: 'codex', state: 'attached', activity_state: 'online' }] },
        '/spaces/space-b/workers': { workers: [{ worker_id: 'worker-b', session_name: '主会话 B', display_name: '李工', tool: 'claude_code', state: 'attached', activity_state: 'offline' }] },
        '/approvals': { items: [] },
      };
      return await fetch?.(path, options) ?? response(items[path] ?? {});
    },
  });
  t.after(() => window.dispatchEvent(new Event('pagehide')));
  await flush();
  const runTimer = async delay => {
    const entry = [...timers].find(([, timer]) => timer.delay === delay);
    assert.ok(entry, `expected a ${delay}ms timer`);
    const [id, timer] = entry;
    timers.delete(id);
    clock += timer.delay;
    void timer.callback();
    await flush();
  };
  return {
    doc, window, ids, calls, log, location, history, storage,
    get scroll() { return [...ids.main.walk()].find(node => hasClass(node, 'project-scroll')) ?? doc.scrollingElement; },
    setPrefersDark: next => {
      darkMatches = Boolean(next);
      for (const mql of darkQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: darkMatches }));
    },
    setViewportWidth: nextWidth => {
      const wasNarrow = matchesMedia('(max-width: 767px)');
      currentViewportWidth = nextWidth;
      doc.scrollingElement.clientWidth = nextWidth;
      const isNarrow = matchesMedia('(max-width: 767px)');
      if (isNarrow !== wasNarrow) {
        for (const mql of narrowQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: isNarrow }));
        for (const mql of wideQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: !isNarrow }));
      }
      window.dispatchEvent(new Event('resize'));
    },
    advance: ms => { clock += ms; },
    delays: () => [...timers.values()].map(timer => timer.delay),
    goto: async (nextHash, nextState = null) => {
      history.state = nextState;
      location.hash = nextHash;
      window.dispatchEvent(new Event('hashchange'));
      await flush();
    },
    tick: async (delay = 2000) => {
      assert.deepEqual([...timers.values()].map(timer => timer.delay), [delay]);
      await runTimer(delay);
    },
    runTimer,
    visibility: async hidden => {
      doc.hidden = hidden;
      doc.visibilityState = hidden ? 'hidden' : 'visible';
      doc.dispatchEvent(new Event('visibilitychange'));
      await flush();
    },
  };
}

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

test('Router command approval can reject, approve once, and grant or revoke session approval', async t => {
  const host = deferred();
  const rejection = deferred();
  const calls = [];
  const command = id => ({ id, command: 'touch /approved/test', cwd: '/work', expires_at: Date.now() + 120000 });
  let pending = command('approval-a');
  let sessionApprovalID;
  const wb = await workbench(t, {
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
  const wb = await workbench(t, { fetch: (path, options) => {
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
  const wb = await workbench(t, { fetch: path => {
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

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.project-picker\s*\{[^}]*min-width:\s*0;[^}]*max-width:\s*min\(340px,\s*100%\);/);
  assert.match(css, /\.project-switch\s*\{[^}]*justify-content:\s*flex-start;/);
  assert.doesNotMatch(css, /\.project-switch\s*\{[^}]*justify-content:\s*space-between;/);
  assert.match(css, /\.project-switch > strong\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.project-option-label\s*\{[^}]*overflow:\s*hidden;[^}]*text-overflow:\s*ellipsis;[^}]*white-space:\s*nowrap;/);
  assert.match(css, /\.list-label\s*\{[^}]*overflow-wrap:\s*anywhere;/);
  assert.doesNotMatch(css, /\.list-label\s*\{[^}]*white-space:\s*nowrap;/);
});

test('member actions overlay full-width names on hover, focus, and touch', () => {
  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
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
  const html = readFileSync(new URL('./workbench.html', import.meta.url), 'utf8');
  assert.match(html, /id="appearance"[^>]*aria-label="外观"/);
  assert.ok(html.indexOf('id="appearance"') < html.indexOf('id="help"'));
  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\[data-theme="dark"\]\s*\{[^}]*--bg-canvas:\s*#161412;[^}]*--accent:\s*#8EC4BC;/);
  assert.match(css, /\[data-theme="dark"\]\s+\.primary:not\(:disabled\)\s*\{[^}]*color:\s*#161412;/);
  assert.doesNotMatch(css, /prefers-color-scheme/);
});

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

test('mention helpers parse @ queries, filter existing workers without hashes, and insert mentions cleanly', () => {
  const hashId = 'ab'.repeat(29) + '123456';
  assert.deepEqual(mentionQuery('@', 1), { start: 0, end: 1, query: '' });
  assert.deepEqual(mentionQuery('请 @主会话', 6), { start: 2, end: 6, query: '主会话' });
  assert.equal(mentionQuery('请问@张工', 5), null);
  assert.deepEqual(mentionQuery('第一行\n@codex', 10), { start: 4, end: 10, query: 'codex' });
  assert.equal(mentionQuery('user@example.com', 10), null);
  assert.equal(mentionQuery('请＠张工', 4), null);
  assert.equal(mentionQuery('请 @主会话 看看', 7), null);
  assert.equal(mentionQuery('普通消息', 4), null);

  // Mid-word editing filters only by text before the caret, but replaces the full mention token.
  const midWord = mentionQuery('请 @前端会话 看一下', 4);
  assert.deepEqual(midWord, { start: 2, end: 7, query: '前' });
  assert.deepEqual(applyMention('请 @前端会话 看一下', midWord, '前台会话'), {
    value: '请 @前台会话 看一下',
    cursor: 8,
  });
  const atStartOfExisting = mentionQuery('请 @前端会话 看一下', 3);
  assert.deepEqual(atStartOfExisting, { start: 2, end: 7, query: '' });
  assert.deepEqual(applyMention('请 @前端会话 看一下', atStartOfExisting, '后端会话'), {
    value: '请 @后端会话 看一下',
    cursor: 8,
  });
  const midWordAtEnd = mentionQuery('请 @前端会话', 4);
  assert.deepEqual(midWordAtEnd, { start: 2, end: 7, query: '前' });
  assert.deepEqual(applyMention('请 @前端会话', midWordAtEnd, '前台会话'), {
    value: '请 @前台会话 ',
    cursor: 8,
  });
  const beforeSecondAt = mentionQuery('请 @前端@后端 看看', 4);
  assert.deepEqual(beforeSecondAt, { start: 2, end: 5, query: '前' });
  assert.deepEqual(applyMention('请 @前端@后端 看看', beforeSecondAt, '前台会话'), {
    value: '请 @前台会话 @后端 看看',
    cursor: 8,
  });

  const workers = [
    { worker_id: 'router-id', role: 'router', session_name: 'Router' },
    { worker_id: 'user-id', role: 'user', session_name: '我' },
    { worker_id: hashId, tool: 'codex', activity_state: 'offline' },
    { worker_id: 'w-alice', session_name: '前端会话', display_name: 'alice', tool: 'codex', activity_state: 'online' },
    { worker_id: 'w-bob', session_name: '后端会话', display_name: 'bob', tool: 'claude_code', activity_state: 'offline' },
  ];
  // Reuses memberGroups ordering (known users first, unknown last) and never exposes 64-char hashes.
  const all = mentionCandidates(workers, '');
  assert.deepEqual(all.map(item => [item.name, item.user, item.agent, item.status]), [
    ['前端会话', 'alice', 'Codex', 'online'],
    ['后端会话', 'bob', 'Claude Code', 'offline'],
    ['成员 #123456', '未知', 'Codex', 'offline'],
  ]);
  assert.ok(all.every(item => !item.name.includes(hashId)));
  assert.deepEqual(mentionCandidates(workers, 'alice').map(item => item.name), ['前端会话']);
  assert.deepEqual(mentionCandidates(workers, 'claude').map(item => item.name), ['后端会话']);
  assert.deepEqual(mentionCandidates(workers, '123456').map(item => item.name), ['成员 #123456']);
  assert.deepEqual(mentionCandidates(workers, '不存在'), []);

  assert.deepEqual(applyMention('请 @前', { start: 2, end: 4, query: '前' }, '前端会话'), {
    value: '请 @前端会话 ',
    cursor: 8,
  });
  assert.deepEqual(applyMention('请 @前 看一下', { start: 2, end: 4, query: '前' }, '前端会话'), {
    value: '请 @前端会话 看一下',
    cursor: 8,
  });
  assert.deepEqual(applyMention('@前\n第二行', { start: 0, end: 2, query: '前' }, '前端会话'), {
    value: '@前端会话 \n第二行',
    cursor: 6,
  });
});

test('PMO composer supports accessible @ member mention from existing workers without breaking IME or Enter submit', async t => {
  const hashId = 'cd'.repeat(29) + 'abcdef';
  let workers = [
    { worker_id: 'router-id', role: 'router', session_name: 'Router' },
    { worker_id: 'user-id', role: 'user', session_name: '我' },
    { worker_id: hashId, tool: 'codex', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-alice', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-bob', session_name: '后端会话', display_name: 'bob', tool: 'claude_code', state: 'attached', activity_state: 'offline' },
  ];
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path.endsWith('/messages') && options.method === 'POST') {
        return response({ space_id: 'space-a', message_id: 'mention-msg' }, 202);
      }
    },
  });

  const editor = () => composerInputs(wb.ids.main).find(node => node.attributes.get('aria-label') === '消息内容');
  const listbox = () => [...wb.ids.main.walk()].find(node => node.attributes.get('role') === 'listbox');
  const options = () => [...listbox().walk()].filter(node => node.attributes.get('role') === 'option');
  const messages = () => wb.calls.filter(call => call.path.endsWith('/messages') && call.options.method === 'POST');
  const keydown = (field, key, init = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...init });
    field.dispatchEvent(event);
    return event;
  };

  // Non-PMO inline reply box does not attach an extra mention listbox.
  const allListboxes = [...wb.ids.main.walk()].filter(node => node.attributes.get('role') === 'listbox');
  assert.equal(allListboxes.length, 1);

  const field = editor();
  assert.equal(field.attributes.get('role'), 'combobox');
  assert.equal(field.attributes.get('aria-haspopup'), 'listbox');
  assert.equal(field.attributes.get('aria-expanded'), 'false');
  assert.equal(field.attributes.get('aria-controls'), listbox().attributes.get('id'));
  assert.equal(listbox().hidden, true);

  // Typing @ opens accessible listbox populated directly from existing project workers.
  field.focus();
  field.textContent = '请 @';
  field.setSelectionRange(3, 3);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  assert.equal(field.attributes.get('aria-expanded'), 'true');
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-0');
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['前端会话', '后端会话', '成员 #abcdef'],
  );
  assert.ok(!listbox().textContent.includes(hashId));
  assert.deepEqual(options().map(opt => opt.attributes.get('aria-selected')), ['true', 'false', 'false']);

  // Filtering narrows candidates by name or user; no match shows concise empty state.
  field.textContent = '请 @bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  assert.equal(options().length, 1);
  assert.match(options()[0].textContent, /后端会话/);

  field.textContent = '请 @不存在';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  assert.equal(options().length, 0);
  assert.equal(listbox().hidden, false);
  assert.match(listbox().textContent, /无匹配成员/);
  assert.equal(field.attributes.get('aria-activedescendant'), undefined);

  // Esc closes the mention menu without submitting or altering text.
  const esc = keydown(field, 'Escape');
  assert.equal(esc.defaultPrevented, true);
  assert.equal(listbox().hidden, true);
  assert.equal(field.attributes.get('aria-expanded'), 'false');
  assert.equal(field.textContent, '请 @不存在');
  assert.equal(messages().length, 0);

  // Removing @ and typing a fresh @ reopens; ArrowDown + Enter selects member without submitting.
  field.textContent = '请 ';
  field.setSelectionRange(2, 2);
  field.dispatchEvent(new Event('input'));
  field.textContent = '请 @';
  field.setSelectionRange(3, 3);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);

  assert.equal(keydown(field, 'ArrowDown').defaultPrevented, true);
  assert.deepEqual(options().map(opt => opt.attributes.get('aria-selected')), ['false', 'true', 'false']);
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-1');

  assert.equal(keydown(field, 'ArrowUp').defaultPrevented, true);
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-0');

  assert.equal(keydown(field, 'ArrowDown').defaultPrevented, true);
  const selectEnter = keydown(field, 'Enter');
  assert.equal(selectEnter.defaultPrevented, true);
  assert.equal(field.textContent, '请 @后端会话 ');
  assert.equal(field.selectionStart, 8);
  assert.equal(listbox().hidden, true);
  assert.equal(messages().length, 0);

  // Delete inside the token removes it as a unit, then reselect the Worker.
  field.setSelectionRange(5, 5);
  assert.equal(keydown(field, 'Delete').defaultPrevented, true);
  assert.equal(field.textContent, '请  ');
  field.textContent = '请 @bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));
  assert.equal(keydown(field, 'Backspace').defaultPrevented, true);
  assert.equal(field.textContent, '请 ');
  field.textContent += '@bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));

  // Mouse click selects another member and writes readable fallback name (never 64-char hash).
  field.textContent = field.textContent + '和 @';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  options()[2].dispatchEvent(new Event('click'));
  assert.equal(field.textContent, '请 @后端会话 和 @成员 #abcdef ');
  assert.ok(!field.textContent.includes(hashId));
  assert.equal(listbox().hidden, true);

  // Mentioning the same Worker twice preserves both tokens and sends one ID.
  field.textContent += '@bob';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));

  // Live worker updates from polling immediately reflect in an open mention menu (same workers source).
  field.textContent = field.textContent + '@';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  workers = [{ worker_id: 'w-new', session_name: '验收会话', display_name: 'carol', tool: 'codex', activity_state: 'online' }];
  await wb.tick();
  assert.equal(listbox().hidden, false);
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['验收会话'],
  );

  // IME composition does not swallow keys or prematurely insert/send.
  field.dispatchEvent(new Event('compositionstart'));
  const imeEnter = keydown(field, 'Enter', { isComposing: true });
  assert.equal(imeEnter.defaultPrevented, false);
  field.dispatchEvent(new Event('compositionend'));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(messages().length, 0);

  // Select the newly polled worker, then press Enter with menu closed to send the message.
  options()[0].dispatchEvent(new Event('click'));
  assert.equal(field.textContent, '请 @后端会话 和 @成员 #abcdef @后端会话 @验收会话 ');
  assert.equal(listbox().hidden, true);
  const sendEnter = keydown(field, 'Enter');
  assert.equal(sendEnter.defaultPrevented, true);
  await flush();
  assert.deepEqual(messages().map(call => JSON.parse(call.options.body).text), ['请 @后端会话 和 @成员 #abcdef @后端会话 @验收会话']);
  assert.deepEqual(JSON.parse(messages()[0].options.body).mentions, [
    { worker_id: 'w-bob' }, { worker_id: hashId }, { worker_id: 'w-new' },
  ]);

  // Editing in the middle of an existing mention filters by prefix before caret and replaces the full token.
  workers = [
    { worker_id: 'w-frontend', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-frontdesk', session_name: '前台会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
  ];
  await wb.tick();
  const midField = editor();
  midField.focus();
  midField.textContent = '请 @前端会话 看一下';
  midField.setSelectionRange(4, 4);
  midField.dispatchEvent(new Event('click'));
  assert.equal(listbox().hidden, false);
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['前端会话', '前台会话'],
  );
  assert.equal(keydown(midField, 'ArrowDown').defaultPrevented, true);
  assert.equal(keydown(midField, 'Enter').defaultPrevented, true);
  assert.equal(midField.textContent, '请 @前台会话 看一下');
  assert.equal(midField.selectionStart, 8);
  assert.equal(midField.selectionEnd, 8);
  assert.equal(listbox().hidden, true);
  assert.equal(messages().length, 1);

  // Empty workers list shows a clean empty state on @.
  workers = [];
  await wb.tick();
  const nextField = editor();
  nextField.textContent = '@';
  nextField.setSelectionRange(1, 1);
  nextField.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  assert.match(listbox().textContent, /暂无可提及成员/);
});

test('PMO conversation layout matches the centered 72rem page column in wide and collapsed-rail modes without altering bubble styles or reading columns', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }) });
  const page = [...wb.ids.main.walk()].find(node => hasClass(node, 'project-detail'));
  const layout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  const stream = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const composerForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  assert.ok(page);
  assert.ok(hasClass(page, 'page'));
  assert.ok(layout);
  assert.equal(page.contains(layout), true);
  assert.equal(hasClass(layout, 'reading'), false);
  assert.equal(layout.contains(stream), true);
  assert.equal(layout.contains(composerForm), true);

  // Collapsing the member rail keeps the same widened, centered .pmo-layout container.
  wb.ids['rail-toggle'].dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  const layoutCollapsed = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  assert.equal(layoutCollapsed, layout);
  assert.equal(hasClass(layoutCollapsed, 'reading'), false);

  // Other reading columns (settings and workbench fallback) keep .reading at 44rem.
  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.ok([...wb.ids.main.walk()].some(node => hasClass(node, 'reading')));
  await wb.goto('#/workbench');
  const fallback = [...wb.ids.main.walk()].find(node => hasClass(node, 'workbench-fallback'));
  assert.ok(fallback && hasClass(fallback, 'reading'));

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  const pmoLayoutRule = css.match(/\.pmo-layout\s*\{[^}]*\}/);
  assert.ok(pmoLayoutRule);
  assert.doesNotMatch(pmoLayoutRule[0], /44rem/);
  assert.match(css, /\.page\s*\{[^}]*max-width:\s*72rem;[^}]*margin-inline:\s*auto;/);
  assert.match(css, /\.reading\s*\{[^}]*max-width:\s*44rem;/);
  assert.match(css, /\.project-detail\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/);
  assert.match(css, /\.pmo-layout\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*width:\s*100%;[^}]*max-width:\s*72rem;[^}]*min-width:\s*0;[^}]*justify-self:\s*center;[^}]*margin-inline:\s*auto;/);
  assert.match(css, /\.chat-bubble\s*\{[^}]*max-width:\s*78%;[^}]*border-radius:\s*var\(--radius-xl\);/);
  assert.match(css, /\.chat-user\s*\{[^}]*justify-self:\s*end;/);
  assert.match(css, /\.chat-agent\s*\{[^}]*justify-self:\s*start;/);
  assert.match(css, /@media\s*\(max-width:\s*767px\)\s*\{[\s\S]*\.chat-bubble\s*\{\s*max-width:\s*88%;\s*\}/);
});

test('PMO conversation hides visible scrollbars while preserving scrolling, bottom-pinned composer, and other page scrollbars', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1600, clientHeight: 600 });
  const layout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  const stream = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const composerForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  assert.ok(layout);
  assert.equal(layout.childNodes.length, 2);
  const [scroller, editorWrap] = layout.childNodes;
  assert.ok(hasClass(scroller, 'project-scroll'));
  assert.equal(scroller.parentNode, layout);
  assert.equal(editorWrap.parentNode, layout);
  assert.equal(scroller.attributes.get('tabindex'), undefined);
  assert.equal(wb.scroll, scroller);
  assert.equal(scroller.contains(stream), true);
  assert.equal(scroller.contains(composerForm), false);
  assert.equal(editorWrap.contains(composerForm), true);

  // Conversation scroller remains programmatically scrollable and keeps reading position.
  assert.equal(scroller.scrollTop, 1000);
  scroller.scrollTop = 320;
  assert.equal(scroller.scrollTop, 320);

  // Tasks and settings keep .project-scroll directly under .project-detail (outside .pmo-layout).
  for (const tab of ['tasks', 'settings']) {
    await wb.goto(routeHash({ ...base, tab }));
    const detail = [...wb.ids.main.walk()].find(node => hasClass(node, 'project-detail'));
    const pmoLayout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
    assert.ok(detail);
    assert.equal(pmoLayout, undefined);
    assert.equal(wb.scroll.parentNode, detail);
    assert.ok(hasClass(wb.scroll, 'project-scroll'));
  }

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  const mainRule = css.match(/^main\s*\{[^}]*\}/m);
  const projectMainRule = css.match(/\.workspace\[data-page="project"\]\s+main\s*\{[^}]*\}/);
  const pageRule = css.match(/^\.page\s*\{[^}]*\}/m);
  const projectScrollRule = css.match(/^\.project-scroll\s*\{[^}]*\}/m);
  const pmoScrollRule = css.match(/\.pmo-layout\s*>\s*\.project-scroll\s*\{[^}]*\}/);
  const pmoWebkitRule = css.match(/\.pmo-layout\s*>\s*\.project-scroll::-webkit-scrollbar\s*\{[^}]*\}/);
  assert.ok(mainRule && projectMainRule && pageRule && projectScrollRule && pmoScrollRule && pmoWebkitRule);

  // Page/main do not steal scrolling; .project-detail and .pmo-layout keep the composer pinned at the bottom.
  assert.doesNotMatch(mainRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.doesNotMatch(projectMainRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.doesNotMatch(pageRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.match(css, /\.workspace\[data-page="project"\]\s*\{[^}]*height:\s*calc\(100dvh - var\(--topbar-height\)\);[^}]*overflow:\s*hidden;/);
  assert.match(css, /\.project-detail\s*\{[^}]*height:\s*100%;[^}]*grid-template-rows:\s*auto minmax\(0,\s*1fr\);/);
  assert.match(css, /\.pmo-layout\s*\{[^}]*grid-template-rows:\s*minmax\(0,\s*1fr\)\s+auto;[^}]*min-height:\s*0;/);

  // Base .project-scroll keeps overflow scrolling and stable gutter for non-PMO pages.
  assert.match(projectScrollRule[0], /min-height:\s*0;[^}]*overflow:\s*auto;[^}]*overscroll-behavior:\s*contain;[^}]*scrollbar-gutter:\s*stable;/);
  assert.doesNotMatch(projectScrollRule[0], /scrollbar-width:\s*none/);
  assert.doesNotMatch(css, /^\.project-scroll::-webkit-scrollbar/m);

  // Only .pmo-layout > .project-scroll hides visible scrollbars and drops the reserved gutter without disabling overflow.
  assert.match(pmoScrollRule[0], /scrollbar-gutter:\s*auto;/);
  assert.match(pmoScrollRule[0], /scrollbar-width:\s*none;/);
  assert.doesNotMatch(pmoScrollRule[0], /\boverflow(?:-[xy])?\s*:\s*hidden/);
  assert.match(pmoWebkitRule[0], /display:\s*none;/);
  assert.match(css, /\.rail-inner\s*\{[^}]*overflow-y:\s*auto;/);
  assert.doesNotMatch(css, /\.rail-inner[^{]*\{[^}]*scrollbar-width:\s*none/);
  assert.doesNotMatch(css, /\.rail-inner::-webkit-scrollbar/);
});

test('member rail width helpers enforce 4px grid, viewport-aware bounds, and strict storage parsing', () => {
  assert.equal(railWidthStorageKey, 'connie-workbench-rail-width');
  assert.equal(railDefaultWidth, 272);
  assert.equal(railCompactDefaultWidth, 240);
  assert.equal(railCollapsedWidth, 52);
  assert.equal(railMinWidth, 180);
  assert.equal(railMaxWidthCap, 560);
  assert.equal(railMinMainWidth, 400);
  assert.equal(railWidthStep, 4);
  assert.equal(railKeyStep, 16);

  assert.equal(railDefaultForViewport(1440), 272);
  assert.equal(railDefaultForViewport(951), 272);
  assert.equal(railDefaultForViewport(950), 240);
  assert.equal(railDefaultForViewport(768), 240);
  assert.equal(railDefaultForViewport(undefined), 272);

  assert.equal(railMaxWidth(1920), 560);
  assert.equal(railMaxWidth(1440), 560);
  assert.equal(railMaxWidth(1280), 560);
  assert.equal(railMaxWidth(1024), 512);
  assert.equal(railMaxWidth(900), 448);
  assert.equal(railMaxWidth(800), 400);
  assert.equal(railMaxWidth(768), 368);
  assert.equal(railMaxWidth(500), 180);
  assert.equal(railMaxWidth(undefined), 560);

  assert.equal(clampRailWidth(100, 1440), 180);
  assert.equal(clampRailWidth(322, 1440), 324);
  assert.equal(clampRailWidth(321, 1440), 320);
  assert.equal(clampRailWidth(700, 1440), 560);
  assert.equal(clampRailWidth(700, 800), 400);
  assert.equal(clampRailWidth(700, 768), 368);
  assert.equal(clampRailWidth(Number.NaN, 1440), 272);
  assert.equal(clampRailWidth(Number.NaN, 900), 240);

  assert.equal(parseRailWidth('320'), 320);
  assert.equal(parseRailWidth(' 322 '), 324);
  assert.equal(parseRailWidth('180'), 180);
  assert.equal(parseRailWidth('560'), 560);
  for (const invalid of ['', '   ', 'abc', '320px', '-200', '0', '52', '179', '561', '9999', 'NaN', 'Infinity', '1e2', null, undefined, 320]) {
    assert.equal(parseRailWidth(invalid), null, String(invalid));
  }
});

test('member rail resizes via pointer drag, clamps to bounds, prevents text selection, and persists across reload', async t => {
  const pointer = (type, clientX, extra = {}) => Object.assign(new Event(type, { cancelable: true }), {
    pointerId: 1, button: 0, clientX, ...extra,
  });

  // Fresh launch with no stored width keeps CSS default without polluting localStorage.
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), viewportWidth: 1440 });
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.size, 0);
  assert.equal(handle.hidden, false);
  assert.equal(handle.attributes.get('aria-valuemin'), '180');
  assert.equal(handle.attributes.get('aria-valuemax'), '560');
  assert.equal(handle.attributes.get('aria-valuenow'), '272');

  // Non-primary button and click-without-move do not alter width or write localStorage.
  handle.dispatchEvent(pointer('pointerdown', 272, { button: 2 }));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  handle.dispatchEvent(pointer('pointerdown', 272));
  assert.equal(wb.doc.documentElement.dataset.railResizing, 'true');
  assert.equal(handle.dataset.resizing, 'true');
  wb.window.dispatchEvent(pointer('pointerup', 272));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  assert.equal(handle.dataset.resizing, undefined);
  assert.equal(wb.storage.size, 0);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');

  // Pointer drag snaps to 4px grid live, prevents text selection while dragging, and persists on release.
  const down = pointer('pointerdown', 272);
  handle.dispatchEvent(down);
  assert.equal(down.defaultPrevented, true);
  assert.equal(wb.doc.documentElement.dataset.railResizing, 'true');
  wb.window.dispatchEvent(pointer('pointermove', 362));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '364px');
  assert.equal(handle.attributes.get('aria-valuenow'), '364');
  assert.equal(wb.storage.size, 0);
  wb.window.dispatchEvent(pointer('pointerup', 362));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  assert.equal(handle.dataset.resizing, undefined);
  assert.equal(wb.storage.get(railWidthStorageKey), '364');

  // Dragging below minimum and above maximum clamps strictly to [180, max(viewport)].
  handle.dispatchEvent(pointer('pointerdown', 364));
  wb.window.dispatchEvent(pointer('pointermove', 20));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '180px');
  wb.window.dispatchEvent(pointer('pointermove', 1200));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  wb.window.dispatchEvent(pointer('pointerup', 1200));
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Pointer cancel reverts to the width before that drag and keeps the previous persisted value.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.window.dispatchEvent(pointer('pointermove', 300));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '300px');
  wb.window.dispatchEvent(pointer('pointercancel', 300));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);

  // Compact desktop viewport (800px) caps max width so the main pane keeps at least 400px.
  wb.setViewportWidth(800);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(handle.attributes.get('aria-valuemax'), '400');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  handle.dispatchEvent(pointer('pointerdown', 400));
  wb.window.dispatchEvent(pointer('pointermove', 340));
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');

  // Reloading restores the persisted width and preserves it across polls, tab switches, and project changes.
  const reloaded = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: Object.fromEntries(wb.storage),
  });
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(reloaded.ids['rail-resize'].attributes.get('aria-valuenow'), '340');
  await reloaded.tick();
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  await reloaded.goto(routeHash({ ...base, tab: 'tasks' }));
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  await reloaded.goto(routeHash({ serverId, projectId: 'space-b', tab: 'pmo' }));
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
});

test('member rail zero-delta pointerup after mid-drag viewport shrink keeps stored wide preference while genuine drags still persist', async t => {
  const pointer = (type, clientX, extra = {}) => Object.assign(new Event(type, { cancelable: true }), {
    pointerId: 1, button: 0, clientX, ...extra,
  });

  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: { [railWidthStorageKey]: '560' },
  });
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Press without moving, shrink viewport to 800px (display clamps to 400px), then release at the original clientX.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  wb.window.dispatchEvent(pointer('pointerup', 560));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);

  // Returning to 1440px restores the stored 560px preference intact.
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // A zero-delta pointermove during mid-drag viewport shrink also must not overwrite storage.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  wb.window.dispatchEvent(pointer('pointermove', 560));
  wb.window.dispatchEvent(pointer('pointerup', 560));
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');

  // Genuinely dragging the handle after viewport shrink persists the new clamped width.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  wb.window.dispatchEvent(pointer('pointermove', 340));
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');

  // Moving away and then dragging back to startX (delta = 0) still restores the visual width to startWidth.
  handle.dispatchEvent(pointer('pointerdown', 340));
  wb.window.dispatchEvent(pointer('pointermove', 420));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '420px');
  wb.window.dispatchEvent(pointer('pointermove', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');
});

test('member rail ignores invalid storage, tolerates unavailable localStorage, and keeps expanded width across collapse', async t => {
  for (const invalid of ['abc', '', '0', '-100', '52', '179', '561', '9999', '300px']) {
    const wb = await workbench(t, {
      hash: routeHash({ ...base, tab: 'pmo' }),
      viewportWidth: 1440,
      storage: { [railWidthStorageKey]: invalid },
    });
    assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '', invalid);
    assert.equal(wb.ids['rail-resize'].attributes.get('aria-valuenow'), '272', invalid);
  }

  // Unavailable localStorage falls back cleanly and still allows in-memory dragging.
  const noStorage = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storageThrows: true,
  });
  assert.equal(noStorage.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  noStorage.ids['rail-resize'].dispatchEvent(Object.assign(new Event('pointerdown', { cancelable: true }), { pointerId: 1, button: 0, clientX: 272 }));
  noStorage.window.dispatchEvent(Object.assign(new Event('pointermove'), { pointerId: 1, clientX: 352 }));
  noStorage.window.dispatchEvent(Object.assign(new Event('pointerup'), { pointerId: 1, clientX: 352 }));
  assert.equal(noStorage.ids.workspace.style.getPropertyValue('--rail-user-width'), '352px');

  // Collapse uses the 52px collapsed state without persisting collapse, and re-expanding restores the stored width.
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: { [railWidthStorageKey]: '360' },
  });
  const toggle = wb.ids['rail-toggle'];
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  assert.equal(wb.ids.members.hidden, true);
  assert.equal(handle.hidden, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(toggle.attributes.get('aria-expanded'), 'false');
  assert.equal(toggle.attributes.get('aria-label'), '展开会话列表');
  assert.deepEqual([...wb.storage.entries()], [[railWidthStorageKey, '360']]);

  // Polling while collapsed keeps the 52px collapsed rail; expanding restores 360px.
  await wb.tick();
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'expanded');
  assert.equal(wb.ids.members.hidden, false);
  assert.equal(handle.hidden, false);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
  assert.equal(toggle.attributes.get('aria-expanded'), 'true');
  assert.equal(toggle.attributes.get('aria-label'), '收起会话列表');

  // Reloading after collapsing still opens expanded at the persisted 360px width.
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  const reloaded = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: Object.fromEntries(wb.storage),
  });
  assert.equal(reloaded.ids.workspace.dataset.rail, undefined);
  assert.equal(reloaded.ids.members.hidden, false);
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
});

test('member rail supports keyboard resize, viewport clamping, narrow-screen isolation, and accessible markup', async t => {
  const keydown = (node, key, extra = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...extra });
    node.dispatchEvent(event);
    return event;
  };

  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), viewportWidth: 1440 });
  const handle = wb.ids['rail-resize'];

  assert.equal(keydown(handle, 'ArrowRight').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '288px');
  assert.equal(wb.storage.get(railWidthStorageKey), '288');

  assert.equal(keydown(handle, 'ArrowRight', { shiftKey: true }).defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '320px');
  assert.equal(wb.storage.get(railWidthStorageKey), '320');

  assert.equal(keydown(handle, 'ArrowLeft').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '304px');
  assert.equal(wb.storage.get(railWidthStorageKey), '304');

  assert.equal(keydown(handle, 'Home').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '180px');
  assert.equal(wb.storage.get(railWidthStorageKey), '180');

  assert.equal(keydown(handle, 'End').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Enter and dblclick reset back to CSS default and clear the stored width.
  assert.equal(keydown(handle, 'Enter').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.has(railWidthStorageKey), false);
  assert.equal(handle.attributes.get('aria-valuenow'), '272');

  assert.equal(keydown(handle, 'ArrowRight').defaultPrevented, true);
  assert.equal(wb.storage.get(railWidthStorageKey), '288');
  handle.dispatchEvent(new Event('dblclick'));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.has(railWidthStorageKey), false);

  // Narrow viewport hides the desktop resize handle, ignores persisted width, and restores on wide return.
  const narrowWb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 640,
    storage: { [railWidthStorageKey]: '480' },
  });
  assert.equal(narrowWb.ids['rail-resize'].hidden, true);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  narrowWb.ids['rail-resize'].dispatchEvent(Object.assign(new Event('pointerdown', { cancelable: true }), { pointerId: 1, button: 0, clientX: 240 }));
  assert.equal(narrowWb.doc.documentElement.dataset.railResizing, undefined);
  narrowWb.ids.menu.dispatchEvent(new Event('click'));
  assert.equal(narrowWb.ids.layer.open, true);
  assert.equal(narrowWb.ids.layer.dataset.mode, 'nav');

  // Returning to desktop width closes the mobile nav drawer and restores the persisted width clamped to viewport.
  narrowWb.setViewportWidth(800);
  assert.equal(narrowWb.ids.layer.open, false);
  assert.equal(narrowWb.ids['rail-resize'].hidden, false);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(narrowWb.storage.get(railWidthStorageKey), '480');
  narrowWb.setViewportWidth(1440);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '480px');

  // Markup and CSS preserve accessible separator attributes, col-resize cursor, 52px collapse, and narrow-screen hiding.
  const html = readFileSync(new URL('./workbench.html', import.meta.url), 'utf8');
  assert.match(html, /id="rail-resize"[^>]*role="separator"[^>]*tabindex="0"[^>]*aria-orientation="vertical"[^>]*aria-label="调整成员列表宽度"/);
  assert.match(html, /id="rail-toggle"[^>]*aria-label="收起会话列表"[^>]*aria-expanded="true"/);
  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.workspace\[data-page="project"\]\s*\{[^}]*--rail-default-width:\s*272px;[^}]*--rail-width:\s*var\(--rail-user-width,\s*var\(--rail-default-width\)\);/);
  assert.match(css, /\.workspace\[data-page="project"\]\[data-rail="collapsed"\]\s*\{\s*--rail-width:\s*52px;\s*\}/);
  assert.match(css, /\.rail-resize\s*\{[^}]*cursor:\s*col-resize;/);
  assert.match(css, /:root\[data-rail-resizing="true"\][^{]*\{[^}]*user-select:\s*none;[^}]*cursor:\s*col-resize !important;/);
  assert.match(css, /@media\s*\(max-width:\s*950px\)\s*\{[^}]*--rail-default-width:\s*240px;/);
  assert.match(css, /@media\s*\(max-width:\s*767px\)\s*\{[\s\S]*\.rail-resize\s*\{\s*display:\s*none;\s*\}/);
});

test('non-interactive layout containers omit tabindex and avoid focus outlines while controls keep :focus-visible', async t => {
  const pendingApproval = {
    spawn_id: 'spawn-focus-check',
    space_id: 'space-a',
    worker_id: 'worker-a',
    state: 'pending',
    binding_hash: 'bind-focus-check',
    reason: '检查审批卡片焦点锚点',
  };
  const pendingDecision = deferred();
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    scrollHeight: 1400,
    clientHeight: 500,
    viewportWidth: 1440,
    fetch: path => {
      if (path === '/approvals') return response({ items: [pendingApproval] });
      if (path === '/approvals/spawn-focus-check') return pendingDecision.promise;
      return undefined;
    },
  });

  // PMO scroller and passive layout containers are not placed in the tab order.
  const pmoScroll = wb.scroll;
  assert.ok(hasClass(pmoScroll, 'project-scroll'));
  assert.equal(pmoScroll.attributes.get('tabindex'), undefined);
  for (const className of ['project-detail', 'pmo-layout', 'chat-stream', 'chat-bubble']) {
    const node = [...wb.ids.main.walk()].find(el => hasClass(el, className));
    assert.ok(node, `expected .${className} on PMO tab`);
    assert.equal(node.attributes.get('tabindex'), undefined, `.${className} should not carry tabindex`);
  }
  assert.equal(wb.ids.rail.attributes.get('tabindex'), undefined);
  assert.equal(wb.ids.members.attributes.get('tabindex'), undefined);

  // Only programmatic focus fallback cards use tabindex="-1" inside main; nothing inside main uses tabindex="0".
  const mainTabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
  assert.equal(mainTabindexed.length, 2);
  assert.ok(mainTabindexed.some(node => node.dataset.focus === 'conversation-title'));
  const approvalFocus = mainTabindexed.find(node => hasClass(node, 'approval'));
  assert.ok(approvalFocus);
  assert.equal(approvalFocus.attributes.get('tabindex'), '-1');

  // Interactive controls inside the approval card remain native focusable buttons, and programmatic restoreFocus still anchors on the card.
  const approveBtn = [...approvalFocus.walk()].find(node => node.dataset.focus === 'approval:spawn-focus-check:approve');
  assert.ok(approveBtn);
  assert.equal(approveBtn.localName, 'button');
  assert.equal(approveBtn.attributes.get('tabindex'), undefined);
  approveBtn.focus();
  approveBtn.dispatchEvent(new Event('click'));
  const updatedApproval = [...wb.ids.main.walk()].find(node => hasClass(node, 'approval'));
  assert.equal(wb.doc.activeElement, updatedApproval);
  assert.equal(updatedApproval.attributes.get('tabindex'), '-1');
  pendingDecision.resolve(response({ ...pendingApproval, state: 'approved', launch_state: 'started' }));
  await flush();

  // Tasks, settings, and workbench fallback pages also omit tabindex from scroll and layout containers while preserving programmatic main.focus().
  for (const tab of ['tasks', 'settings']) {
    await wb.goto(routeHash({ ...base, tab }));
    assert.equal(wb.doc.activeElement, wb.ids.main);
    assert.ok(hasClass(wb.scroll, 'project-scroll'));
    assert.equal(wb.scroll.attributes.get('tabindex'), undefined);
    const tabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
    assert.deepEqual(tabindexed, [], `${tab} tab should not add tabindex to containers`);
  }
  await wb.goto('#/workbench');
  assert.equal(wb.doc.activeElement, wb.ids.main);
  const fallbackTabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
  assert.deepEqual(fallbackTabindexed, []);

  // Static markup keeps tabindex="-1" only on #main and tabindex="0" only on the keyboard-operable #rail-resize separator.
  const html = readFileSync(new URL('./workbench.html', import.meta.url), 'utf8');
  const htmlTabindexes = [...html.matchAll(/<([a-z0-9-]+)\b([^>]*\btabindex="([^"]+)"[^>]*)>/gi)]
    .map(([, tag, attrs, value]) => ({ tag, id: attrs.match(/\bid="([^"]+)"/)?.[1], role: attrs.match(/\brole="([^"]+)"/)?.[1], value }));
  assert.deepEqual(htmlTabindexes, [
    { tag: 'div', id: 'rail-resize', role: 'separator', value: '0' },
    { tag: 'main', id: 'main', role: undefined, value: '-1' },
  ]);

  // CSS preserves global :focus-visible for keyboard controls, suppresses outlines on programmatic focus containers, and never disables outlines globally.
  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /^:focus-visible\s*\{\s*outline:\s*2px solid var\(--focus-ring\);\s*outline-offset:\s*2px;\s*\}/m);
  assert.match(css, /\.project-menu\s+\.list-link:focus-visible\s*\{\s*outline-offset:\s*-2px;\s*\}/);
  assert.match(css, /\.rail-resize:focus-visible\s*\{\s*outline:\s*2px solid var\(--focus-ring\);\s*outline-offset:\s*-2px;\s*\}/);
  assert.match(css, /\.composer-bar:focus-within\s*\{[^}]*border-color:\s*var\(--focus-ring\);/);

  const cssWithoutComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  const outlineNoneSelectors = new Set();
  for (const [, rawSelectors, body] of cssWithoutComments.matchAll(/([^{};]+)\{([^{}]+)\}/g)) {
    if (!/\boutline\s*:\s*(?:none|0(?:\b|;))/i.test(body)) continue;
    for (const selector of rawSelectors.split(',')) {
      outlineNoneSelectors.add(selector.trim().replace(/\s+/g, ' '));
    }
  }
  assert.deepEqual(outlineNoneSelectors, new Set([
    'main[tabindex="-1"]:focus',
    'main[tabindex="-1"]:focus-visible',
    '.approval[tabindex="-1"]:focus',
    '.approval[tabindex="-1"]:focus-visible',
    '.composer-bar .composer-input',
  ]));
});

test('PMO quotes a message in the composer and persists the quote with the reply', async t => {
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'original', text: '核对日志' } },
    { cursor: 2, kind: 'reply', data: { item_id: 'original', reply_id: 'router-reply', text: '找到两条记录。' } },
  ];
  const posting = deferred();
  let sent;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        sent = JSON.parse(options.body);
        return posting.promise;
      }
    },
  });
  const form = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const area = () => composerInputs(form())[0];
  const quote = () => form().querySelectorAll('blockquote')[0];
  const reply = () => wb.ids.main.querySelectorAll('button').find(button => button.dataset.focus === 'quote-message:2');
  area().textContent = '再解释一下第二条';
  area().dispatchEvent(new Event('input'));
  reply().dispatchEvent(new Event('click'));
  assert.equal(quote().textContent, '找到两条记录。');
  assert.equal(area().textContent, '再解释一下第二条');
  assert.equal(wb.doc.activeElement, area());
  form().querySelectorAll('button').find(button => button.textContent === '取消引用').dispatchEvent(new Event('click'));
  assert.equal(quote(), undefined);
  assert.equal(area().textContent, '再解释一下第二条');
  reply().dispatchEvent(new Event('click'));
  form().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.deepEqual(sent, { request_id: sent.request_id, text: '再解释一下第二条', reply_to_cursor: 2 });
  assert.equal(quote(), undefined);
  assert.equal(wb.ids.main.querySelectorAll('blockquote').length, 1);

  const data = {
    message_id: 'quoted-message', text: sent.text, reply_to: { cursor: 2, text: '找到两条记录。' },
    space_id: 'space-a', kind: 'message', delivery_state: 'queued',
  };
  events.push({ cursor: 3, kind: 'message', data });
  posting.resolve(response(data, 202));
  await flush();
  const cards = wb.ids.main.querySelectorAll('article').filter(card => card.textContent.includes(sent.text));
  assert.equal(cards.length, 1);
  assert.equal(cards[0].querySelectorAll('blockquote')[0].textContent, '找到两条记录。');
});

test('PMO send renders user bubble and waiting dots optimistically, transitions smoothly through delivered to Router reply, and deduplicates log sync', async t => {
  const events = [];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  const send = form.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');

  assert.match(stream().textContent, /暂无会话记录/);
  assert.equal(waiting(), undefined);

  // Submitting immediately shows the user bubble and left-side loading bubble before POST resolves.
  pendingPost = deferred();
  area.focus();
  area.textContent = '请帮我核对进度';
  area.dispatchEvent(new Event('input'));
  assert.equal(send.disabled, false);
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  assert.equal(area.textContent, '');
  assert.equal(send.disabled, true);
  assert.equal(wb.doc.activeElement, area);
  assert.deepEqual(wb.delays(), []);
  assert.doesNotMatch(stream().textContent, /暂无会话记录/);
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.equal(waiting()?.attributes.get('role'), 'status');
  assert.equal(retries().length, 0);

  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  assert.equal(postCalls().length, 1);
  const postedBody = JSON.parse(postCalls()[0].options.body);
  assert.equal(postedBody.text, '请帮我核对进度');
  assert.ok(postedBody.request_id);

  // POST succeeds and log returns the queued message: no duplicate bubble and waiting dots stay without flicker.
  const savedMessage = {
    message_id: 'msg-opt-1',
    space_id: 'space-a',
    kind: 'message',
    text: '请帮我核对进度',
    created_at: 1700000001000,
    delivery_id: 'del-opt-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 1, kind: 'message', data: savedMessage });
  pendingPost.resolve(response(savedMessage, 202));
  await flush();

  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.ok(waiting());
  assert.equal(retries().length, 0);

  // Delivery receipt confirms delivered while awaiting Router reply: waiting dots remain and no duplicate bubble.
  events.push({ cursor: 2, kind: 'delivery_receipt', data: { delivery_id: 'del-opt-1', delivery_state: 'delivered' } });
  await wb.tick();
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.ok(waiting());

  // An unrelated Router reply keeps waiting dots visible.
  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'other-msg', text: '其他回复', work_id: 'other' } });
  await wb.tick();
  assert.ok(waiting());

  // The matching Router reply removes waiting dots and keeps a single user bubble.
  events.push({ cursor: 4, kind: 'reply', data: { item_id: 'msg-opt-1', text: '已核对完成', work_id: 'reply-opt-1' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.match(stream().textContent, /已核对完成/);
});

test('PMO send failure hides waiting dots, shows an accessible left-side red retry exclamation button, and retries with the same request_id', async t => {
  const events = [];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);

  pendingPost = deferred();
  area.textContent = '重试这条消息';
  area.dispatchEvent(new Event('input'));
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());
  assert.equal(postCalls().length, 1);
  const firstBody = JSON.parse(postCalls()[0].options.body);
  assert.ok(firstBody.request_id);

  // POST failure collapses waiting dots and places a clickable red exclamation button to the left of the user bubble.
  pendingPost.resolve(response(null, 503));
  await flush();

  assert.equal(waiting(), undefined);
  assert.equal(form.querySelectorAll('p').filter(node => !node.hidden).length, 0);
  assert.equal(area.attributes.get('contenteditable'), 'true');
  assert.equal(area.attributes.get('aria-readonly'), undefined);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.equal(retries().length, 1);
  const retryBtn = retries()[0];
  const row = retryBtn.parentNode;
  assert.ok(hasClass(row, 'chat-user-row'));
  assert.equal(row.childNodes[0], retryBtn);
  assert.equal(row.childNodes[1], userBubbles('重试这条消息')[0]);
  assert.equal(retryBtn.localName, 'button');
  assert.equal(retryBtn.attributes.get('type'), 'button');
  assert.equal(retryBtn.attributes.get('tabindex'), undefined);
  assert.equal(retryBtn.disabled, false);
  assert.equal(retryBtn.querySelectorAll('svg').length, 1);
  assert.equal(retryBtn.querySelectorAll('svg')[0].attributes.get('aria-hidden'), 'true');
  const retryLabel = retryBtn.attributes.get('aria-label');
  assert.match(retryLabel, /投递失败/);
  assert.match(retryLabel, /重新发送/);

  // Clicking the exclamation button retries with the exact same request_id and immediately restores waiting dots.
  pendingPost = deferred();
  retryBtn.dispatchEvent(new Event('click'));

  assert.equal(retries().length, 0);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());
  assert.equal(postCalls().length, 2);
  const retryBody = JSON.parse(postCalls()[1].options.body);
  assert.deepEqual(retryBody, firstBody);

  // Once the retried POST succeeds and the log catches up, deduplication keeps a single bubble.
  const saved = {
    message_id: 'msg-retry-1',
    space_id: 'space-a',
    kind: 'message',
    text: '重试这条消息',
    delivery_id: 'del-retry-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 1, kind: 'message', data: saved });
  pendingPost.resolve(response(saved, 202));
  await flush();

  assert.equal(retries().length, 0);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 2, kind: 'delivery_receipt', data: { delivery_id: 'del-retry-1', delivery_state: 'delivered' } });
  await wb.tick();
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'msg-retry-1', text: '重发后收到', work_id: 'reply-retry-1' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('重试这条消息').length, 1);

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.chat-user-row\s*\{[^}]*display:\s*flex;[^}]*justify-content:\s*flex-end;/);
  assert.match(css, /\.chat-retry\s*\{[^}]*color:\s*var\(--status-danger\);/);
});

test('PMO send unknown outcome never poses as delivered, reconciles realistic /log messages without request_id, and leaves inline reply composers untouched', async t => {
  const events = [{ cursor: 1, kind: 'question', data: { work_id: 'item-q1', question: '需要确认吗？' } }];
  let pendingPost;
  let pendingReply;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
      if (path === '/spaces/space-a/inbox/item-q1/replies' && options.method === 'POST') return pendingReply.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const pmoForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [pmoArea] = composerInputs(pmoForm);

  // Network error yields unknown: waiting dots disappear, unknown badge is shown, and retry reuses request_id.
  pendingPost = deferred();
  pmoArea.textContent = '网络超时消息';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.ok(waiting());
  const firstRequestId = JSON.parse(postCalls()[0].options.body).request_id;

  pendingPost.reject(new Error('network timeout'));
  await flush();

  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 1);
  assert.match(retries()[0].attributes.get('aria-label'), /投递失败.*重新发送/);
  assert.match(userBubbles('网络超时消息')[0].textContent, /投递结果待核实/);

  // Retrying reuses the same request_id; if the server later reports delivery_state unknown, waiting dots stop cleanly.
  pendingPost = deferred();
  retries()[0].dispatchEvent(new Event('click'));
  assert.equal(JSON.parse(postCalls()[1].options.body).request_id, firstRequestId);
  assert.ok(waiting());

  const savedUnknown = {
    message_id: 'msg-unk-1',
    space_id: 'space-a',
    kind: 'message',
    text: '网络超时消息',
    delivery_id: 'del-unk-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 2, kind: 'message', data: savedUnknown });
  pendingPost.resolve(response(savedUnknown, 202));
  await flush();
  assert.equal(userBubbles('网络超时消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 3, kind: 'delivery_receipt', data: { delivery_id: 'del-unk-1', delivery_state: 'unknown', delivery_reason: 'host_unconfirmed' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('网络超时消息').length, 1);
  assert.match(userBubbles('网络超时消息')[0].textContent, /投递结果待核实/);

  // A second message whose realistic /log event omits request_id still reconciles without duplicating bubbles.
  pendingPost = deferred();
  pmoArea.textContent = '按真实投影去重';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.ok(JSON.parse(postCalls()[2].options.body).request_id);
  pendingPost.reject(new Error('dropped after persist'));
  await flush();
  assert.equal(retries().length, 1);
  assert.equal(userBubbles('按真实投影去重').length, 1);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  events.push({
    cursor: 4,
    kind: 'message',
    data: {
      message_id: 'msg-real-dedup',
      space_id: 'space-a',
      kind: 'message',
      text: '按真实投影去重',
      created_at: 1700000004000,
      delivery_id: 'del-real-dedup',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(retries().length, 0);
  assert.equal(userBubbles('按真实投影去重').length, 1);
  assert.equal(waiting(), undefined);
  assert.doesNotMatch(wb.ids.announcement.textContent, /待核实/);

  // Inline reply composer inside a question card keeps its own failure flow without optimistic bubbles or retry icons.
  const replyForm = [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  assert.ok(replyForm);
  const [replyArea] = composerInputs(replyForm);
  pendingReply = deferred();
  replyArea.textContent = '确认继续';
  replyArea.dispatchEvent(new Event('input'));
  replyForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 0);

  pendingReply.resolve(response(null, 503));
  await flush();
  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 0);
  const updatedReplyForm = [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  assert.match(updatedReplyForm.textContent, /读取失败/);
  assert.equal(composerInputs(updatedReplyForm)[0].textContent, '确认继续');
});

test('PMO unknown POST reconciles against realistic /log without request_id, clears retry and announcement, and survives tab/space switches', async t => {
  const api = createAPI(async () => response({
    items: [{
      cursor: 1,
      kind: 'message',
      seq: 1,
      data: {
        message_id: 'msg-strip-check',
        request_id: 'fake-non-contract-field',
        space_id: 'space-a',
        text: '过滤非契约字段',
        created_at: 1700000000000,
        delivery_id: 'del-strip-check',
        delivery_state: 'queued',
      },
    }],
  }));
  const logResult = await api.log('space-a');
  assert.equal(logResult.state, 'ready');
  assert.equal(logResult.value[0].data.request_id, undefined);

  const events = [];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path.startsWith('/spaces/space-b/log')) return response({ items: [] });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && (!text || node.textContent.includes(text)));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // Unknown POST followed by realistic /log projection (no request_id) leaves 1 bubble, 0 retries, and clears the stale announcement.
  pendingPost = deferred();
  submitMessage('网络超时但服务端已受理');
  pendingPost.reject(new Error('network dropped after persist'));
  await flush();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 1);
  assert.equal(retries().length, 1);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  events.push({
    cursor: 1,
    kind: 'message',
    data: {
      message_id: 'msg-im-1',
      space_id: 'space-a',
      text: '网络超时但服务端已受理',
      delivery_state: 'delivered',
      origin_channel: 'test_chat',
    },
  }, {
    cursor: 2,
    kind: 'router_reply_closed',
    data: { item_id: 'msg-im-1', outcome: 'cancelled' },
  });
  await wb.tick();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 2);
  assert.equal(retries().length, 1);
  assert.match(wb.ids.main.textContent, /Router 回合已取消/);
  assert.equal([...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait')), undefined);
  events.push({
    cursor: 3,
    kind: 'message',
    data: {
      message_id: 'msg-real-1',
      space_id: 'space-a',
      kind: 'message',
      text: '网络超时但服务端已受理',
      created_at: 1700000001000,
      delivery_id: 'del-real-1',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 2);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');

  // Switching away to another space after an unknown POST does not leak the bubble, and returning reconciles when /log has the persisted message.
  pendingPost = deferred();
  submitMessage('切空间后收敛');
  pendingPost.reject(new Error('network dropped before switch'));
  await flush();
  assert.equal(userBubbles('切空间后收敛').length, 1);
  assert.equal(retries().length, 1);

  await wb.goto(routeHash({ serverId, projectId: 'space-b', tab: 'pmo' }));
  assert.equal(userBubbles('切空间后收敛').length, 0);
  assert.equal(retries().length, 0);

  events.push({
    cursor: 4,
    kind: 'message',
    data: {
      message_id: 'msg-real-2',
      space_id: 'space-a',
      kind: 'message',
      text: '切空间后收敛',
      created_at: 1700000002000,
      delivery_id: 'del-real-2',
      delivery_state: 'delivered',
    },
  });
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(userBubbles('切空间后收敛').length, 1);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');
});

test('PMO optimistic reconciliation never merges two independent sends with identical text', async t => {
  const events = [{
    cursor: 1,
    kind: 'message',
    data: {
      message_id: 'msg-existing',
      space_id: 'space-a',
      kind: 'message',
      text: '继续',
      created_at: 1700000001000,
      delivery_id: 'del-existing',
      delivery_state: 'delivered',
    },
  }];
  const pendingPosts = [];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        const next = deferred();
        pendingPosts.push({ deferred: next, body: JSON.parse(options.body) });
        return next.promise;
      }
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // 1. A new unknown send with the same text as an already-logged message must NOT merge into the older message.
  submitMessage('继续');
  assert.equal(userBubbles('继续').length, 2);
  pendingPosts.shift().deferred.reject(new Error('not persisted'));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('继续').length, 2);
  assert.equal(retries().length, 1);

  // Once the second send actually appears at a newer cursor, only the second send reconciles (still 2 bubbles).
  events.push({
    cursor: 2,
    kind: 'message',
    data: {
      message_id: 'msg-second',
      space_id: 'space-a',
      kind: 'message',
      text: '继续',
      created_at: 1700000002000,
      delivery_id: 'del-second',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(userBubbles('继续').length, 2);
  assert.equal(retries().length, 0);

  // 2. Two rapid sends with identical text: #1 succeeds and is pruned, #2 fails with unknown (not persisted).
  // Even on subsequent polls after #1 is pruned, #2 must NOT merge into #1's logged message.
  submitMessage('再次确认');
  submitMessage('再次确认');
  assert.equal(userBubbles('再次确认').length, 2);
  const rapid1 = pendingPosts.shift();
  const rapid2 = pendingPosts.shift();
  const savedRapid1 = {
    message_id: 'msg-rapid-1',
    space_id: 'space-a',
    kind: 'message',
    text: '再次确认',
    created_at: 1700000003000,
    delivery_id: 'del-rapid-1',
    delivery_state: 'delivered',
  };
  events.push({ cursor: 3, kind: 'message', data: savedRapid1 });
  rapid1.deferred.resolve(response(savedRapid1, 202));
  rapid2.deferred.reject(new Error('dropped before server'));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 1);
  // Second poll after #1 has already been pruned from deliveries: #2 must still stay separate.
  await wb.tick();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 1);

  // Retrying #2 reuses rapid2.body.request_id and converges cleanly once persisted as msg-rapid-2.
  retries()[0].dispatchEvent(new Event('click'));
  const rapid2Retry = pendingPosts.shift();
  assert.deepEqual(rapid2Retry.body, rapid2.body);
  const savedRapid2 = {
    message_id: 'msg-rapid-2',
    space_id: 'space-a',
    kind: 'message',
    text: '再次确认',
    created_at: 1700000004000,
    delivery_id: 'del-rapid-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 4, kind: 'message', data: savedRapid2 });
  rapid2Retry.deferred.resolve(response(savedRapid2, 202));
  await flush();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 0);

  // 3. Two concurrent unknown sends with identical text when ONLY ONE message appears in /log:
  // avoid guessing which request_id succeeded; clicking retry resolves via idempotent message_id without dropping the other.
  submitMessage('双超时');
  submitMessage('双超时');
  const ambig1 = pendingPosts.shift();
  const ambig2 = pendingPosts.shift();
  ambig1.deferred.reject(new Error('timeout 1'));
  ambig2.deferred.reject(new Error('timeout 2'));
  await flush();
  const savedAmbig1 = {
    message_id: 'msg-ambig-1',
    space_id: 'space-a',
    kind: 'message',
    text: '双超时',
    created_at: 1700000005000,
    delivery_id: 'del-ambig-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 5, kind: 'message', data: savedAmbig1 });
  await wb.tick();
  assert.equal(retries().length, 2);

  // Retrying the first hits idempotency and claims msg-ambig-1; the second stays as an independent retryable message.
  retries()[0].dispatchEvent(new Event('click'));
  const ambig1Retry = pendingPosts.shift();
  assert.deepEqual(ambig1Retry.body, ambig1.body);
  ambig1Retry.deferred.resolve(response(savedAmbig1, 202));
  await flush();
  assert.equal(userBubbles('双超时').length, 2);
  assert.equal(retries().length, 1);

  retries()[0].dispatchEvent(new Event('click'));
  const ambig2Retry = pendingPosts.shift();
  assert.deepEqual(ambig2Retry.body, ambig2.body);
  const savedAmbig2 = {
    message_id: 'msg-ambig-2',
    space_id: 'space-a',
    kind: 'message',
    text: '双超时',
    created_at: 1700000006000,
    delivery_id: 'del-ambig-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 6, kind: 'message', data: savedAmbig2 });
  ambig2Retry.deferred.resolve(response(savedAmbig2, 202));
  await flush();
  assert.equal(userBubbles('双超时').length, 2);
  assert.equal(retries().length, 0);

  // 4. Two concurrent unknown sends with identical text when BOTH appear in /log reconcile 1-to-1 cleanly.
  submitMessage('双双落库');
  submitMessage('双双落库');
  pendingPosts.shift().deferred.reject(new Error('drop 1'));
  pendingPosts.shift().deferred.reject(new Error('drop 2'));
  await flush();
  assert.equal(retries().length, 2);
  events.push(
    {
      cursor: 7,
      kind: 'message',
      data: {
        message_id: 'msg-both-1',
        space_id: 'space-a',
        kind: 'message',
        text: '双双落库',
        created_at: 1700000007000,
        delivery_id: 'del-both-1',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 8,
      kind: 'message',
      data: {
        message_id: 'msg-both-2',
        space_id: 'space-a',
        kind: 'message',
        text: '双双落库',
        created_at: 1700000008000,
        delivery_id: 'del-both-2',
        delivery_state: 'queued',
      },
    },
  );
  await wb.tick();
  assert.equal(userBubbles('双双落库').length, 2);
  assert.equal(retries().length, 0);

  // 5. An earlier unknown send must not steal a /log entry produced by a newer still-submitting send with the same text.
  submitMessage('竞态相同文本');
  const race1 = pendingPosts.shift();
  race1.deferred.reject(new Error('dropped before server'));
  await flush();
  assert.equal(retries().length, 1);

  submitMessage('竞态相同文本');
  const race2 = pendingPosts.shift();
  const savedRace2 = {
    message_id: 'msg-race-2',
    space_id: 'space-a',
    kind: 'message',
    text: '竞态相同文本',
    created_at: 1700000009000,
    delivery_id: 'del-race-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 9, kind: 'message', data: savedRace2 });
  // Trigger a non-poll view reload while race2 is still submitting (e.g. tab switch round-trip).
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  // race1 must still retain its retry button rather than stealing race2's message.
  assert.equal(retries().length, 1);
  race2.deferred.resolve(response(savedRace2, 202));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('竞态相同文本').length, 2);
  assert.equal(retries().length, 1);
});

test('PMO reconciliation and waiting dots ignore Worker messages (#41) and their summaries omit delivery failures', async t => {
  const events = [
    {
      cursor: 1,
      kind: 'reply',
      data: {
        work_id: 'intro-1',
        space_id: 'space-a',
        text: '我是这个项目的 Router。',
        created_at: 1700000001000,
      },
    },
    {
      cursor: 2,
      kind: 'message',
      data: {
        work_id: 'wmsg-coop-1',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000002000,
        delivery_state: 'queued',
      },
    },
  ];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && (!text || node.textContent.includes(text)));
  const agentBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-agent') && (!text || node.textContent.includes(text)));
  const badgesOf = node => [...node.walk()].filter(child => hasClass(child, 'badge'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // Unsolicited router-intro reply (no item_id) must not reclassify a Worker message; informational queued badge stays hidden.
  const initialWorkerCards = agentBubbles('Router 给 Worker 的消息');
  assert.equal(initialWorkerCards.length, 1);
  assert.match(initialWorkerCards[0].textContent, /查看 主会话 A 的会话/);
  assert.doesNotMatch(initialWorkerCards[0].textContent, /请检查日志/);
  assert.deepEqual(badgesOf(initialWorkerCards[0]), []);
  assert.doesNotMatch(initialWorkerCards[0].textContent, /等待成员确认|已提醒成员|成员已确认接收/);
  assert.equal(userBubbles('请检查日志').length, 0);
  assert.equal(waiting(), undefined);

  // An unknown user PMO send must NEVER be claimed by a Worker message with identical text,
  // whether the Worker message uses the real work_id-only projection or defensively carries a message_id.
  pendingPost = deferred();
  submitMessage('请检查日志');
  pendingPost.reject(new Error('network timeout'));
  await flush();
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 1);
  assert.equal(waiting(), undefined);

  events.push(
    {
      cursor: 3,
      kind: 'message',
      data: {
        work_id: 'wmsg-ctrl-2',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000003000,
        delivery_id: 'wdel-ctrl-2',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 4,
      kind: 'delivery_receipt',
      data: {
        delivery_id: 'wdel-ctrl-2',
        delivery_state: 'delivered',
      },
    },
    {
      cursor: 5,
      kind: 'message',
      data: {
        work_id: 'wmsg-synth-3',
        message_id: 'msg-worker-synth-3',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000004000,
        delivery_id: 'wdel-synth-3',
        delivery_state: 'delivered',
      },
    },
  );
  await wb.tick();

  // All three Worker summaries remain left-side cards without informational badges; waiting dots stay hidden;
  // the user's unknown PMO send keeps its retry button and is not falsely reconciled.
  const workerCards = agentBubbles('Router 给 Worker 的消息');
  assert.equal(workerCards.length, 3);
  for (const card of workerCards) {
    assert.deepEqual(badgesOf(card), []);
    assert.doesNotMatch(card.textContent, /等待成员确认|已提醒成员|成员已确认接收/);
  }
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 1);
  assert.equal(waiting(), undefined);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  // A failed Worker delivery still renders as a summary without a badge or reason.
  events[3] = {
    ...events[3],
    data: { ...events[3].data, delivery_state: 'failed', delivery_reason: 'host_rejected' },
  };
  await wb.tick();
  const failedWorkerCard = agentBubbles('Router 给 Worker 的消息')[1];
  assert.deepEqual(badgesOf(failedWorkerCard), []);
  assert.match(failedWorkerCard.textContent, /查看 主会话 A 的会话/);
  assert.doesNotMatch(failedWorkerCard.textContent, /投递失败|宿主拒绝投递/);
  assert.equal(retries().length, 1);

  // Once the Worker ACKs (read), delivery_state stays 'read' despite the earlier failed receipt without showing an informational badge.
  events[2] = {
    ...events[2],
    data: { ...events[2].data, delivery_state: 'read' },
  };
  await wb.tick();
  const readWorkerCard = agentBubbles('Router 给 Worker 的消息')[1];
  assert.deepEqual(badgesOf(readWorkerCard), []);
  assert.doesNotMatch(readWorkerCard.textContent, /投递失败|成员已确认接收/);
  assert.equal(retries().length, 1);

  // Only a genuine user PMO message (no worker_id) reconciles the unknown send cleanly.
  events.push({
    cursor: 6,
    kind: 'message',
    data: {
      message_id: 'msg-user-real-1',
      space_id: 'space-a',
      text: '请检查日志',
      created_at: 1700000005000,
      delivery_id: 'del-user-real-1',
      delivery_state: 'delivered',
    },
  });
  await wb.tick();
  assert.equal(agentBubbles('Router 给 Worker 的消息').length, 3);
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');
  assert.ok(waiting());
});

test('conversation bubbles omit informational delivery and reply badges while keeping failure, unverified, unsupported, and retry states', async t => {
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'msg-queued', text: '用户排队消息', delivery_state: 'queued' } },
    { cursor: 2, kind: 'message', data: { message_id: 'msg-delivered', delivery_id: 'del-delivered', text: '用户已投递消息' } },
    { cursor: 3, kind: 'delivery_receipt', data: { delivery_id: 'del-delivered', delivery_state: 'delivered' } },
    { cursor: 4, kind: 'message', data: { message_id: 'msg-read', text: '用户已读消息', delivery_state: 'read' } },
    { cursor: 5, kind: 'reply', data: { reply_id: 'reply-queued', text: '用户排队回复', delivery_state: 'queued' } },
    { cursor: 6, kind: 'reply', data: { reply_id: 'reply-reminded', text: '用户提醒回复', worker_id: 'worker-a', delivery_state: 'delivered' } },
    { cursor: 7, kind: 'reply', data: { reply_id: 'reply-read', text: '用户已确认回复', delivery_state: 'read' } },
    { cursor: 8, kind: 'reply', data: { work_id: 'router-reply-1', item_id: 'msg-read', text: 'Router 普通回复', worker_id: 'worker-a', delivery_state: 'delivered' } },
    { cursor: 9, kind: 'reply', data: { work_id: 'router-reply-2', item_id: 'q-answered', text: 'Router 已读回复', worker_id: 'worker-a', delivery_state: 'read' } },
    { cursor: 10, kind: 'message', data: { message_id: 'w-msg-queued', worker_id: 'worker-a', text: 'Worker 排队消息', delivery_state: 'queued' } },
    { cursor: 11, kind: 'message', data: { message_id: 'w-msg-delivered', worker_id: 'worker-a', text: 'Worker 提醒消息', delivery_state: 'delivered' } },
    { cursor: 12, kind: 'message', data: { message_id: 'w-msg-read', worker_id: 'worker-a', text: 'Worker 已读消息', delivery_state: 'read' } },
    { cursor: 13, kind: 'question', data: { work_id: 'q-answered', question: '旧问题已答复？', worker_id: 'worker-a', delivery_state: 'read' } },
    { cursor: 14, kind: 'decision', data: { work_id: 'dec-open', question: '是否执行发布？', delivery_state: 'delivered' } },
    { cursor: 15, kind: 'message', data: { message_id: 'msg-failed', delivery_id: 'del-failed', text: '投递失败消息' } },
    { cursor: 16, kind: 'delivery_receipt', data: { delivery_id: 'del-failed', delivery_state: 'failed', delivery_reason: 'host_rejected' } },
    { cursor: 17, kind: 'message', data: { message_id: 'msg-unknown', delivery_id: 'del-unknown', text: '结果待核实消息' } },
    { cursor: 18, kind: 'delivery_receipt', data: { delivery_id: 'del-unknown', delivery_state: 'unknown', delivery_reason: 'host_unconfirmed' } },
    { cursor: 19, kind: 'reply', data: { reply_id: 'reply-unsupported', delivery_id: 'del-unsupported', text: '不支持操作回复' } },
    { cursor: 20, kind: 'delivery_receipt', data: { delivery_id: 'del-unsupported', delivery_state: 'unsupported', delivery_reason: 'host_unavailable' } },
    { cursor: 21, kind: 'wake', data: { instruction: '唤醒失败提示', delivery_state: 'failed', delivery_reason: 'target_stopped' } },
  ];
  let replyAttempts = 0;
  let messageAttempts = 0;
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/inbox/dec-open/replies' && options?.method === 'POST') {
        replyAttempts++;
        if (replyAttempts === 1) return Promise.reject(new TypeError('network down'));
        const body = JSON.parse(options.body);
        return response({
          reply_id: 'reply-dec-open', item_id: 'dec-open', space_id: 'space-a',
          kind: 'reply', text: body.text, delivery_state: 'queued',
        });
      }
      if (path === '/spaces/space-a/messages' && options?.method === 'POST') {
        messageAttempts++;
        if (messageAttempts === 1) return Promise.reject(new TypeError('network down'));
        const body = JSON.parse(options.body);
        return response({
          message_id: 'msg-retried', space_id: 'space-a', kind: 'message', text: body.text, delivery_state: 'queued',
        });
      }
    },
  });

  const entryOf = text => [...wb.ids.main.walk()].find(node => hasClass(node, 'entry') && node.textContent.includes(text));
  const badgesOf = node => [...node.walk()].filter(child => hasClass(child, 'badge'));

  // None of the informational status badges appear anywhere in the conversation stream.
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);
  for (const text of [
    '用户排队消息', '用户已投递消息', '用户已读消息',
    '用户排队回复', '用户提醒回复', '用户已确认回复',
    'Router 普通回复', 'Router 已读回复',
    '旧问题已答复？',
  ]) {
    const bubble = entryOf(text);
    assert.ok(bubble, text);
    assert.deepEqual(badgesOf(bubble), [], text);
  }

  // Worker messages keep #41 left-side agent classification and heading; delivered user message still waits for reply.
  const workerBubble = entryOf('Router 给 Worker 的消息');
  assert.deepEqual(badgesOf(workerBubble), []);
  assert.doesNotMatch(wb.ids.main.textContent, /Worker (排队|提醒|已读)消息/);
  assert.ok(hasClass(workerBubble, 'chat-agent'));
  assert.ok(workerBubble.textContent.includes('Router 给 Worker 的消息'));
  assert.ok([...wb.ids.main.walk()].some(node => hasClass(node, 'reply-wait')));

  // Already-replied question hides its reply composer without rendering an informational badge.
  const answeredBubble = entryOf('旧问题已答复？');
  assert.equal(answeredBubble.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(answeredBubble).length, 0);

  // Failure, unknown, and unsupported badges plus delivery reason captions remain visible.
  const failedBubble = entryOf('投递失败消息');
  assert.deepEqual(badgesOf(failedBubble).map(node => node.textContent), ['投递失败']);
  assert.match(failedBubble.textContent, /宿主拒绝投递/);

  const unknownBubble = entryOf('投递结果待核实');
  assert.deepEqual(badgesOf(unknownBubble).map(node => node.textContent), ['投递结果待核实']);
  assert.ok(hasClass(badgesOf(unknownBubble)[0], 'unknown'));
  assert.match(unknownBubble.textContent, /宿主未返回可验证回执/);

  const unsupportedBubble = entryOf('不支持操作回复');
  assert.deepEqual(badgesOf(unsupportedBubble).map(node => node.textContent), ['宿主不支持此操作']);
  assert.match(unsupportedBubble.textContent, /宿主缺少投递能力/);

  const stoppedWake = entryOf('唤醒失败提示');
  assert.deepEqual(badgesOf(stoppedWake).map(node => node.textContent), ['投递失败']);
  assert.match(stoppedWake.textContent, /目标任务已停止/);

  // Unreplied decision retains its reply composer and retry button on unknown submission, then hides the composer once replied.
  const openDecision = entryOf('是否执行发布？');
  assert.deepEqual(badgesOf(openDecision), []);
  const [replyForm] = openDecision.querySelectorAll('form');
  const [replyArea] = composerInputs(replyForm);
  const [replyBtn] = replyForm.querySelectorAll('button');
  assert.equal(replyBtn.textContent, '发送回复');
  replyArea.textContent = '同意发布';
  replyArea.dispatchEvent(new Event('input'));
  replyForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();

  const retryDecision = entryOf('是否执行发布？');
  const [retryForm] = retryDecision.querySelectorAll('form');
  const [retryArea] = composerInputs(retryForm);
  const [retryBtn] = retryForm.querySelectorAll('button');
  assert.equal(retryArea.attributes.get('contenteditable'), 'false');
  assert.equal(retryArea.attributes.get('aria-readonly'), 'true');
  assert.equal(retryBtn.textContent, '重试相同提交');
  assert.match(retryDecision.textContent, /提交结果未知/);
  const firstReplyCall = wb.calls.findLast(call => call.path === '/spaces/space-a/inbox/dec-open/replies');
  const replyRequestID = JSON.parse(firstReplyCall.options.body).request_id;

  retryForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  const secondReplyCall = wb.calls.findLast(call => call.path === '/spaces/space-a/inbox/dec-open/replies');
  assert.equal(JSON.parse(secondReplyCall.options.body).request_id, replyRequestID);

  // Even before the log refresh adds the reply event, the replied decision hides its composer without showing "已回复".
  const repliedDecisionBeforeLog = entryOf('是否执行发布？');
  assert.equal(repliedDecisionBeforeLog.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(repliedDecisionBeforeLog).length, 0);
  assert.deepEqual(badgesOf(repliedDecisionBeforeLog), []);
  assert.doesNotMatch(repliedDecisionBeforeLog.textContent, /已回复/);

  events.push({ cursor: 22, kind: 'reply', data: { reply_id: 'reply-dec-open', item_id: 'dec-open', text: '同意发布', delivery_state: 'read' } });
  await wb.tick();
  const repliedDecisionAfterLog = entryOf('是否执行发布？');
  assert.equal(repliedDecisionAfterLog.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(repliedDecisionAfterLog).length, 0);
  assert.deepEqual(badgesOf(repliedDecisionAfterLog), []);
  assert.deepEqual(badgesOf(entryOf('同意发布')), []);
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);

  // Bottom PMO composer renders an optimistic bubble with a left-side retry button and unverified badge on unknown submission.
  const pmoForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [pmoArea] = composerInputs(pmoForm);
  pmoArea.textContent = '重试底栏消息';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  const unknownOptimistic = entryOf('重试底栏消息');
  assert.ok(unknownOptimistic);
  assert.deepEqual(badgesOf(unknownOptimistic).map(node => node.textContent), ['投递结果待核实']);
  const retryButtons = [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  assert.equal(retryButtons.length, 1);
  assert.equal(retryButtons[0].attributes.get('aria-label'), '投递失败，结果待核实，点击重新发送');
  retryButtons[0].dispatchEvent(new Event('click'));
  await flush();
  const msgCalls = wb.calls.filter(call => call.path === '/spaces/space-a/messages');
  assert.equal(msgCalls.length, 2);
  assert.equal(JSON.parse(msgCalls[0].options.body).request_id, JSON.parse(msgCalls[1].options.body).request_id);
  const retriedOptimistic = entryOf('重试底栏消息');
  assert.ok(retriedOptimistic);
  assert.deepEqual(badgesOf(retriedOptimistic), []);
  assert.equal([...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry')).length, 0);
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);
});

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
  wb.ids['task-drawer-close'].dispatchEvent(new Event('click'));
  await wb.goto(wb.location.hash);
  assert.equal(wb.location.hash, hash);

  await wb.goto(routeHash(base));
  wb.ids.menu.dispatchEvent(new Event('click'));
  const member = link(wb.ids['layer-content'], hash);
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
  assert.ok(entry('更早的答复'));
  assert.equal(entry('此前提问').querySelectorAll('form').length, 0);
  const form = replyForm();
  composerInputs(form)[0].textContent = '答复一次';
  form.dispatchEvent(new Event('submit', { cancelable: true }));
  await wb.goto(routeHash(base));
  assert.match(main.textContent, /待答复问题/);
  assert.match(main.textContent, /这个结果属于 A/);
  assert.doesNotMatch(main.textContent, /Router 旧消息|用户直发已读|自主协作排队|受控已提醒/);
  const summaries = [...main.walk()].filter(node => hasClass(node, 'entry') &&
    node.querySelectorAll('a').some(link => link.textContent.startsWith('查看 ') && link.attributes.get('href') === hash));
  assert.equal(summaries.length, 6);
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

test('PMO selects and pastes image previews, removes individual images, and sends image-only and mixed messages', async t => {
  const png = new File([Uint8Array.of(137, 80, 78, 71)], 'sample.png', { type: 'image/png' });
  const gif = new File(['GIF89a'], 'sample.gif', { type: 'image/gif' });
  const messages = [];
  const source = { cursor: 1, kind: 'reply', data: { reply_id: 'source', text: '请补充截图' } };
  const wbLog = [];
  const wb = await workbench(t, {
    fetch: async (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: [source, ...wbLog] });
      if (!path.endsWith('/messages') || options.method !== 'POST') return undefined;
      assert.ok(options.body instanceof FormData);
      assert.equal(options.headers, undefined);
      const draft = JSON.parse(options.body.get('message'));
      const files = options.body.getAll('images');
      messages.push({ draft, files });
      if (messages.length === 2) throw new Error('response lost');
      const data = { space_id: 'space-a', message_id: 'message-image-' + messages.length, text: draft.text,
        images: files.map((file, index) => ({ image_id: 'image-' + index, media_type: file.type, size: file.size })) };
      if (draft.reply_to_cursor) data.reply_to = { cursor: draft.reply_to_cursor, text: source.data.text };
      wbLog.push({ cursor: wbLog.length + 2, kind: 'message', data });
      return response(data, 202);
    },
  });
  const form = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const field = () => composerInputs(form())[0];
  const byLabel = label => [...form().walk()].find(node => node.attributes.get('aria-label') === label);
  const previews = () => form().querySelectorAll('img');
  const paste = (files, items = []) => field().dispatchEvent(Object.assign(new Event('paste', { cancelable: true }),
    { clipboardData: { files, items } }));
  const enter = () => field().dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key: 'Enter' }));

  assert.ok(byLabel('添加图片'));
  assert.equal(field().attributes.has('aria-required'), false);
  assert.equal(paste([new File(['text'], 'text.txt', { type: 'text/plain' })]), false);
  assert.match(form().textContent, /请选择 PNG/);
  assert.equal(previews().length, 0);
  assert.equal(paste([], [{ kind: 'file', getAsFile: () => png }]), false);
  const firstPreview = previews()[0];
  assert.match(firstPreview.attributes.get('src'), /^blob:/);
  assert.ok(form().querySelectorAll('div').find(node => hasClass(node, 'composer-images')).contains(firstPreview));

  const picker = form().querySelectorAll('input')[0];
  picker.files = [gif];
  picker.dispatchEvent(new Event('change'));
  assert.equal(previews().length, 2);
  byLabel('移除图片 1').dispatchEvent(new Event('click'));
  assert.equal(previews().length, 1);
  assert.equal(byLabel('发送消息').disabled, false);
  assert.equal(enter(), false);
  await flush();
  assert.equal(messages[0].draft.text, '');
  assert.deepEqual(messages[0].files.map(file => file.name), ['sample.gif']);
  assert.equal(previews().length, 0);
  assert.equal(byLabel('发送消息').disabled, true);
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-user') && node.querySelectorAll('img').length);
  assert.equal(bubble.querySelectorAll('img')[0].attributes.get('src'),
    '/v1/collab/workbench/spaces/space-a/messages/message-image-1/images/image-0');

  paste([png]);
  wb.ids.main.querySelectorAll('button').find(button => button.dataset.focus === 'quote-message:1')
    .dispatchEvent(new Event('click'));
  assert.equal(previews().length, 1);
  field().textContent = '说明';
  field().dispatchEvent(new Event('input'));
  enter();
  await flush();
  assert.equal(field().attributes.get('contenteditable'), 'true');
  assert.equal(field().attributes.get('aria-readonly'), undefined);
  assert.equal(previews().length, 0);
  const retry = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-retry'));
  assert.match(retry.attributes.get('aria-label'), /结果待核实/);
  assert.match(retry.parentNode.querySelectorAll('img')[0].attributes.get('src'), /^blob:/);
  assert.equal(retry.parentNode.querySelectorAll('blockquote')[0].textContent, source.data.text);
  retry.dispatchEvent(new Event('click'));
  await flush();
  assert.deepEqual(messages[2].draft, messages[1].draft);
  assert.equal(messages[2].draft.text, '说明');
  assert.equal(messages[2].draft.reply_to_cursor, source.cursor);
  assert.deepEqual(messages[2].files.map(file => file.name), ['sample.png']);
  assert.equal(previews().length, 0);
  assert.equal(field().textContent, '');
});

test('PMO mixed paste inserts caption at selection even when files are rejected', async t => {
  const wb = await workbench(t);
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  const paste = (caption, files) => area.dispatchEvent(Object.assign(new Event('paste', { cancelable: true }),
    { clipboardData: { files, getData: type => type === 'text/plain' ? caption : '' } }));
  const png = new File(['image'], 'sample.png', { type: 'image/png' });
  const txt = new File(['text'], 'sample.txt', { type: 'text/plain' });
  area.textContent = 'before OLD after';
  area.dispatchEvent(new Event('input'));
  area.setSelectionRange(7, 10);

  // Plain-text paste without files is intercepted by the contenteditable editor to insert plain text only.
  assert.equal(paste('plain', []), false);
  assert.equal(area.textContent, 'before plain after');
  assert.equal(area.selectionStart, 12);
  assert.equal(area.selectionEnd, 12);
  area.setSelectionRange(7, 12);
  assert.equal(paste('caption', [txt]), false);
  assert.equal(area.textContent, 'before caption after');
  assert.equal(area.selectionStart, 14);
  assert.equal(area.selectionEnd, 14);
  assert.equal(form.querySelectorAll('img').length, 0);
  assert.match(form.textContent, /请选择 PNG/);

  assert.equal(paste(' and image', [png]), false);
  assert.equal(area.textContent, 'before caption and image after');
  assert.equal(form.querySelectorAll('img').length, 1);
  assert.equal(paste(' plus text', [png, png, png, png]), false);
  assert.equal(area.textContent, 'before caption and image plus text after');
  assert.equal(form.querySelectorAll('img').length, 1);
  assert.match(form.textContent, /最多发送 4 张图片/);
  const send = form.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');
  assert.equal(send.disabled, false);
});

test('PMO user bubble shows an application placeholder when one image fails to load', async t => {
  const wb = await workbench(t);
  wb.log.push({ cursor: 999, kind: 'message', data: {
    message_id: 'message-with-images', space_id: 'space-a', text: '',
    images: ['first', 'second'].map(image_id => ({ image_id, media_type: 'image/png', size: 4 })),
  } });
  await wb.tick();
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-user') && node.querySelectorAll('img').length);
  const [first, second] = bubble.querySelectorAll('img');
  const placeholders = [...bubble.walk()].filter(node => hasClass(node, 'message-image-error'));
  assert.equal(placeholders.length, 2);
  assert.ok(placeholders.every(node => node.hidden));
  second.dispatchEvent(new Event('error'));
  assert.ok(second.hidden);
  assert.ok(!first.hidden);
  assert.ok(placeholders[0].hidden);
  assert.ok(!placeholders[1].hidden);
  assert.equal(placeholders[1].textContent, '图片加载失败');
});

test('linkify helpers detect http/https URLs safely, exclude dangerous schemes and trailing punctuation, and preserve @ mentions and newlines', () => {
  assert.equal(safeHttpHref('https://example.com/docs'), 'https://example.com/docs');
  assert.equal(safeHttpHref('http://127.0.0.1:8080/workbench/#/p/space-a'), 'http://127.0.0.1:8080/workbench/#/p/space-a');
  assert.equal(safeHttpHref('http://[::1]:8080/health'), 'http://[::1]:8080/health');
  assert.equal(safeHttpHref('HTTPS://Example.COM/Path?a=1#sec'), 'https://Example.COM/Path?a=1#sec');
  for (const unsafe of [
    'javascript:alert(1)',
    'JAVASCRIPT:void(0)',
    'data:text/html,<script>alert(1)</script>',
    'vbscript:msgbox(1)',
    'file:///etc/passwd',
    'ftp://files.example.com/a.tar.gz',
    'mailto:ops@example.com',
    '//example.com/path',
    'example.com/path',
    'https://',
    'http://-bad.example.com',
    'http://example.com:99999',
    'https://example.com:123456/a',
  ]) {
    assert.equal(safeHttpHref(unsafe), null, unsafe);
  }

  // Trailing English/Chinese punctuation, unbalanced closing brackets, and newlines stay outside links while balanced parentheses stay inside.
  const punctuated = '请看（https://example.com/zh），以及 (https://en.wikipedia.org/wiki/Foo_(bar)).\n还有 https://example.com/a, https://example.com/b?';
  const segments = parseLinkSegments(punctuated);
  assert.deepEqual(segments, [
    { type: 'text', value: '请看（' },
    { type: 'link', text: 'https://example.com/zh', href: 'https://example.com/zh' },
    { type: 'text', value: '），以及 (' },
    { type: 'link', text: 'https://en.wikipedia.org/wiki/Foo_(bar)', href: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
    { type: 'text', value: ').\n还有 ' },
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ', ' },
    { type: 'link', text: 'https://example.com/b', href: 'https://example.com/b' },
    { type: 'text', value: '?' },
  ]);
  assert.equal(segments.map(seg => seg.type === 'link' ? seg.text : seg.value).join(''), punctuated);

  // Overlong/invalid ports and IDN/non-ASCII hosts must not be truncated into shorter valid links.
  for (const untruncatable of [
    'https://example.com:123456/a',
    'https://example.com:99999/a',
    'https://example.com.测试/a',
    'https://www.中国',
    'https://www.bücher.de',
    'https://例子.测试/path',
  ]) {
    assert.deepEqual(parseLinkSegments(untruncatable), [{ type: 'text', value: untruncatable }], untruncatable);
  }
  assert.deepEqual(parseLinkSegments('bad https://example.com:123456/a ok https://example.com/ok'), [
    { type: 'text', value: 'bad https://example.com:123456/a ok ' },
    { type: 'link', text: 'https://example.com/ok', href: 'https://example.com/ok' },
  ]);
  const asciiHostLink = { type: 'link', text: 'https://example.com', href: 'https://example.com' };
  for (const separator of ['．', '。', '｡']) {
    for (const suffix of ['/a', '?q=1', '#section']) {
      const literal = `https://example.com${separator}测试${suffix}`;
      assert.equal(new URL(literal).host, 'example.com.xn--0zwm56d');
      assert.notEqual(new URL(literal).host, new URL(asciiHostLink.href).host);
      assert.deepEqual(parseLinkSegments(literal), [{ type: 'text', value: literal }]);
    }
    const userinfoLiteral = `${asciiHostLink.text}${separator}测试@other.example/a`;
    assert.equal(new URL(userinfoLiteral).host, 'other.example');
    assert.deepEqual(parseLinkSegments(userinfoLiteral), [{ type: 'text', value: userinfoLiteral }]);
    for (const delimiter of [',', ';', ' ']) {
      for (const scheme of ['http', 'https']) {
        const nextUrl = `${scheme}://third.example/x`;
        assert.deepEqual(parseLinkSegments(`${userinfoLiteral}${delimiter}${nextUrl}`), [
          { type: 'text', value: userinfoLiteral + delimiter },
          { type: 'link', text: nextUrl, href: nextUrl },
        ]);
      }
    }
    for (const scheme of ['http', 'https']) {
      const nextUrl = `${scheme}://other.example/a`;
      assert.deepEqual(parseLinkSegments(`${asciiHostLink.text}${separator}${nextUrl}`), [
        asciiHostLink,
        { type: 'text', value: separator },
        { type: 'link', text: nextUrl, href: nextUrl },
      ]);
    }
    assert.deepEqual(parseLinkSegments(`见 https://example.com${separator}`), [
      { type: 'text', value: '见 ' },
      asciiHostLink,
      { type: 'text', value: separator },
    ]);
  }
  assert.deepEqual(parseLinkSegments('请看https://example.com。还有'), [
    { type: 'text', value: '请看' },
    asciiHostLink,
    { type: 'text', value: '。还有' },
  ]);
  assert.deepEqual(parseLinkSegments('bad https://example.com。测试/a ok https://example.com/ok'), [
    { type: 'text', value: 'bad https://example.com。测试/a ok ' },
    { type: 'link', text: 'https://example.com/ok', href: 'https://example.com/ok' },
  ]);

  // Bracket trimming checks opener/closer pairing rather than raw character totals across (), [], and {}.
  assert.deepEqual(parseLinkSegments('https://example.com/a)(b)'), [
    { type: 'link', text: 'https://example.com/a)(b)', href: 'https://example.com/a)(b)' },
  ]);
  assert.deepEqual(parseLinkSegments('(https://example.com/a)(b))'), [
    { type: 'text', value: '(' },
    { type: 'link', text: 'https://example.com/a)(b)', href: 'https://example.com/a)(b)' },
    { type: 'text', value: ')' },
  ]);
  assert.deepEqual(parseLinkSegments('https://en.wikipedia.org/wiki/Foo_(bar)'), [
    { type: 'link', text: 'https://en.wikipedia.org/wiki/Foo_(bar)', href: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a)'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ')' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a][b]'), [
    { type: 'link', text: 'https://example.com/a][b]', href: 'https://example.com/a][b]' },
  ]);
  assert.deepEqual(parseLinkSegments('[https://example.com/a][b]]'), [
    { type: 'text', value: '[' },
    { type: 'link', text: 'https://example.com/a][b]', href: 'https://example.com/a][b]' },
    { type: 'text', value: ']' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a]'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ']' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a}{b}'), [
    { type: 'link', text: 'https://example.com/a}{b}', href: 'https://example.com/a}{b}' },
  ]);
  assert.deepEqual(parseLinkSegments('{https://example.com/a}{b}}'), [
    { type: 'text', value: '{' },
    { type: 'link', text: 'https://example.com/a}{b}', href: 'https://example.com/a}{b}' },
    { type: 'text', value: '}' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a}'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: '}' },
  ]);
  assert.deepEqual(parseLinkSegments('[http://[::1]]'), [
    { type: 'text', value: '[' },
    { type: 'link', text: 'http://[::1]', href: 'http://[::1]' },
    { type: 'text', value: ']' },
  ]);

  // Dangerous schemes (including ones wrapping http/https) and protocol-less text remain plain text.
  const unsafeText = '别点 javascript:alert(1) javascript:https://evil.example/ data:text/html,https://evil.example/ file:///tmp/a example.com/raw foohttps://example.com';
  assert.deepEqual(parseLinkSegments(unsafeText), [{ type: 'text', value: unsafeText }]);

  // @ mentions and URLs containing @ do not break each other.
  assert.deepEqual(parseLinkSegments('@前端会话 请看 https://example.com/@alice/pr/44'), [
    { type: 'text', value: '@前端会话 请看 ' },
    { type: 'link', text: 'https://example.com/@alice/pr/44', href: 'https://example.com/@alice/pr/44' },
  ]);
  assert.deepEqual(parseLinkSegments('@https://example.com'), [{ type: 'text', value: '@https://example.com' }]);
  assert.equal(mentionQuery('请看 https://example.com/@alice', 29), null);
  assert.deepEqual(mentionQuery('请看 https://example.com/docs @前', 30), { start: 28, end: 30, query: '前' });

  // Editor DOM plain-text extraction and caret offset mapping handle <a>, <br>, sentinel <br>, <div>, and NBSP consistently.
  const doc = new EventTarget();
  const root = new TestNode('div', doc);
  const link = new TestNode('a', doc);
  link.setAttribute('href', 'https://example.com');
  link.append('https://example.com');
  const sentinel = new TestNode('br', doc);
  sentinel.setAttribute('data-composer-sentinel', 'true');
  root.append('看\u00a0', link, '\n', sentinel);
  assert.equal(readEditorText(root), '看 https://example.com\n');
  assert.equal(domPositionToTextOffset(root, link.childNodes[0], 5), 7);
  assert.equal(domPositionToTextOffset(root, root, 3), 22);
  assert.deepEqual(textOffsetToDomPosition(root, 7), { node: link.childNodes[0], offset: 5 });
  assert.deepEqual(textOffsetToDomPosition(root, 22), { node: root.childNodes[2], offset: 1 });

  const blockRoot = new TestNode('div', doc);
  const line1 = new TestNode('div', doc);
  line1.append('第一行');
  const line2 = new TestNode('div', doc);
  line2.append(new TestNode('br', doc));
  const line3 = new TestNode('div', doc);
  line3.append('第三行');
  blockRoot.append(line1, line2, line3);
  assert.equal(readEditorText(blockRoot), '第一行\n\n第三行');

  const emptyBrRoot = new TestNode('div', doc);
  emptyBrRoot.append(new TestNode('br', doc));
  assert.equal(readEditorText(emptyBrRoot), '');
});

test('all conversation bubbles render http/https URLs as safe links while leaving dangerous protocols as plain text', async t => {
  const events = [
    {
      cursor: 1,
      kind: 'message',
      data: {
        message_id: 'msg-link-1',
        text: '请看 https://example.com/user-doc，以及 javascript:alert(1) 和 data:text/html,<script>x</script>',
      },
    },
    {
      cursor: 2,
      kind: 'reply',
      data: {
        item_id: 'msg-link-1',
        work_id: 'reply-link-1',
        text: '已核对（http://127.0.0.1:8080/workbench/#/p/space-a）。\n详情见 https://example.com/router?ok=1!',
      },
    },
    {
      cursor: 3,
      kind: 'message',
      data: {
        work_id: 'wmsg-link-1',
        worker_id: 'worker-a',
        text: 'Worker 请查收 https://example.com/worker-task.',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 4,
      kind: 'question',
      data: {
        work_id: 'q-link-1',
        question: '是否采用 (https://example.com/spec_(v2))？不要访问 file:///etc/passwd 或 example.com',
      },
    },
    {
      cursor: 5,
      kind: 'decision',
      data: {
        work_id: 'd-link-1',
        question: '请确认发布单 https://example.com/release/44，谢谢',
      },
    },
    {
      cursor: 6,
      kind: 'result',
      data: {
        task_id: 'task-a',
        summary: '任务摘要见 https://example.com/report/1；产物已就绪。',
      },
    },
    {
      cursor: 7,
      kind: 'blocked',
      data: {
        task_id: 'task-a',
        reason: '缺少权限，详见 https://example.com/perm-guide',
      },
    },
    {
      cursor: 8,
      kind: 'spawn_requested',
      data: {
        spawn_id: 'spawn-link-1',
        reason: '执行脚本见 https://example.com/runbook',
      },
    },
  ];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/approvals') {
        return response({
          items: [{
            spawn_id: 'spawn-link-1',
            space_id: 'space-a',
            state: 'pending',
            binding_hash: 'binding-link',
            role: '脚本会话',
            reason: '执行脚本见 https://example.com/runbook',
          }],
        });
      }
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const inlineLinks = root => [...root.walk()].filter(node => node.localName === 'a' && hasClass(node, 'inline-link'));
  const assertSafeLinks = (node, expected) => {
    const links = inlineLinks(node);
    assert.deepEqual(
      links.map(link => [
        link.textContent,
        link.attributes.get('href'),
        link.attributes.get('target'),
        link.attributes.get('rel'),
      ]),
      expected.map(([text, href = text]) => [text, href, '_blank', 'noopener noreferrer']),
    );
    assert.equal([...node.walk()].some(el => el.localName === 'script'), false);
  };

  const bubbleWith = snippet => [...stream().walk()].find(node =>
    node.localName === 'article' && (hasClass(node, 'chat-bubble') || hasClass(node, 'approval')) && node.textContent.includes(snippet));

  assertSafeLinks(bubbleWith('user-doc'), [['https://example.com/user-doc']]);
  assert.ok(bubbleWith('user-doc').textContent.includes('javascript:alert(1)'));
  assert.ok(bubbleWith('user-doc').textContent.includes('data:text/html,<script>x</script>'));

  assertSafeLinks(bubbleWith('已核对'), [
    ['http://127.0.0.1:8080/workbench/#/p/space-a'],
    ['https://example.com/router?ok=1'],
  ]);
  const workerSummary = bubbleWith('查看 主会话 A 的会话');
  assert.ok(workerSummary);
  assert.equal(
    workerSummary.querySelectorAll('a').some(link => link.attributes.get('href') === '#/p/space-a/w/worker-a'),
    true,
  );
  assertSafeLinks(bubbleWith('是否采用'), [['https://example.com/spec_(v2)']]);
  assertSafeLinks(bubbleWith('请确认发布单'), [['https://example.com/release/44']]);
  assertSafeLinks(bubbleWith('任务摘要见'), [['https://example.com/report/1']]);
  assertSafeLinks(bubbleWith('缺少权限'), [['https://example.com/perm-guide']]);
  assertSafeLinks(bubbleWith('执行脚本见'), [['https://example.com/runbook']]);

  // Task result card still keeps its separate route link "查看任务" alongside inline links.
  const resultLinks = bubbleWith('任务摘要见').querySelectorAll('a');
  assert.equal(resultLinks.some(link => link.textContent === '查看任务' && link.attributes.get('href') === '#/p/space-a/tasks/task-a'), true);

  // Optimistic submitting bubble and failed/unknown retry bubble also linkify http/https URLs safely.
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  pendingPost = deferred();
  area.textContent = '乐观发送 https://example.com/optimistic，别点 javascript:alert(2)';
  area.dispatchEvent(new Event('input'));
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  const submittingBubble = bubbleWith('乐观发送');
  assert.equal(submittingBubble.attributes.get('data-delivery-state'), 'submitting');
  assertSafeLinks(submittingBubble, [['https://example.com/optimistic']]);

  pendingPost.reject(new Error('network drop'));
  await flush();
  const retryBubble = bubbleWith('乐观发送');
  assert.equal(retryBubble.attributes.get('data-delivery-state'), 'unknown');
  assertSafeLinks(retryBubble, [['https://example.com/optimistic']]);

  // Worker conversation view renders the full Worker message body with safe http/https links.
  await wb.goto(routeHash({ ...base, workerId: 'worker-a' }));
  assertSafeLinks(bubbleWith('Worker 请查收'), [['https://example.com/worker-task']]);

  const css = readFileSync(new URL('./workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.inline-link\s*\{[^}]*color:\s*var\(--accent\);/);
  assert.match(css, /\.inline-link:hover\s*\{\s*color:\s*var\(--accent-hover\);\s*\}/);
});

test('bottom composer and inline reply composer render clickable http/https links, preserve @ mentions/IME/shortcuts/drafts, and submit plain text only', async t => {
  const opened = [];
  const originalOpen = Object.getOwnPropertyDescriptor(globalThis, 'open');
  Object.defineProperty(globalThis, 'open', {
    configurable: true,
    value: (url, target, features) => { opened.push({ url, target, features }); },
  });
  t.after(() => {
    if (originalOpen) Object.defineProperty(globalThis, 'open', originalOpen);
    else delete globalThis.open;
  });

  const events = [{ cursor: 1, kind: 'question', data: { work_id: 'q-reply-link', question: '请提供链接' } }];
  const workers = [
    { worker_id: 'w-frontend', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
  ];
  let pendingReply;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        return response({ space_id: 'space-a', message_id: 'msg-sent-link' }, 202);
      }
      if (path === '/spaces/space-a/inbox/q-reply-link/replies' && options.method === 'POST') {
        return pendingReply.promise;
      }
    },
  });

  const pmoForm = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const pmoInput = () => composerInputs(pmoForm())[0];
  const listbox = () => [...wb.ids.main.walk()].find(node => node.attributes.get('role') === 'listbox');
  const options = () => [...listbox().walk()].filter(node => node.attributes.get('role') === 'option');
  const postMessages = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const postReplies = () => wb.calls.filter(call => call.path === '/spaces/space-a/inbox/q-reply-link/replies' && call.options.method === 'POST');
  const keydown = (node, key, init = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...init });
    node.dispatchEvent(event);
    return event;
  };

  // Bottom PMO composer linkifies http/https URLs while keeping dangerous protocols as plain text.
  const field = pmoInput();
  field.focus();
  field.textContent = '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));

  const links = field.querySelectorAll('a');
  assert.equal(links.length, 1);
  assert.equal(links[0].textContent, 'https://example.com/docs');
  assert.equal(links[0].attributes.get('href'), 'https://example.com/docs');
  assert.equal(links[0].attributes.get('target'), '_blank');
  assert.equal(links[0].attributes.get('rel'), 'noopener noreferrer');

  // Clicking the link inside the editable composer opens it safely in a new tab.
  const linkClick = new Event('click', { cancelable: true });
  links[0].dispatchEvent(linkClick);
  assert.equal(linkClick.defaultPrevented, true);
  assert.deepEqual(opened, [{ url: 'https://example.com/docs', target: '_blank', features: 'noopener,noreferrer' }]);

  // Switching tabs and returning restores the draft with its clickable link intact.
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  const restoredField = pmoInput();
  assert.equal(restoredField.textContent, '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi');
  assert.equal(restoredField.querySelectorAll('a').length, 1);
  assert.equal(restoredField.querySelectorAll('a')[0].attributes.get('href'), 'https://example.com/docs');

  // Paste inserts plain text only (no HTML), linkifies pasted URLs, and beforeinput insertLineBreak appends newline cleanly.
  restoredField.focus();
  restoredField.setSelectionRange(restoredField.textContent.length, restoredField.textContent.length);
  const lineBreak = Object.assign(new Event('beforeinput', { cancelable: true }), { inputType: 'insertLineBreak' });
  restoredField.dispatchEvent(lineBreak);
  assert.equal(lineBreak.defaultPrevented, true);
  assert.equal(readEditorText(restoredField), '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi\n');

  const pasteEvent = Object.assign(new Event('paste', { cancelable: true }), {
    clipboardData: {
      getData: type => type === 'text/plain' ? '第二行 http://localhost:8080/log @' : '<b>evil</b>',
    },
  });
  restoredField.dispatchEvent(pasteEvent);
  assert.equal(pasteEvent.defaultPrevented, true);
  assert.equal(restoredField.querySelectorAll('b').length, 0);
  assert.deepEqual(
    restoredField.querySelectorAll('a').map(link => link.attributes.get('href')),
    ['https://example.com/docs', 'http://localhost:8080/log'],
  );

  // @ mention menu still opens beside links, inserts cleanly, and preserves every link.
  assert.equal(listbox().hidden, false);
  assert.equal(options().length, 1);
  assert.equal(keydown(restoredField, 'Enter').defaultPrevented, true);
  assert.equal(listbox().hidden, true);
  assert.equal(postMessages().length, 0);
  assert.deepEqual(
    restoredField.querySelectorAll('a').map(link => link.attributes.get('href')),
    ['https://example.com/docs', 'http://localhost:8080/log'],
  );
  assert.match(readEditorText(restoredField), /@前端会话 $/);

  // Shift+Enter and IME composition Enter do not submit prematurely.
  assert.equal(keydown(restoredField, 'Enter', { shiftKey: true }).defaultPrevented, false);
  restoredField.dispatchEvent(new Event('compositionstart'));
  assert.equal(keydown(restoredField, 'Enter', { isComposing: true }).defaultPrevented, false);
  restoredField.dispatchEvent(new Event('compositionend'));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(postMessages().length, 0);

  // Pressing Enter submits pure plain text (zero HTML tags) and clears the editor.
  assert.equal(keydown(restoredField, 'Enter').defaultPrevented, true);
  await flush();
  assert.equal(postMessages().length, 1);
  const postedText = JSON.parse(postMessages()[0].options.body).text;
  assert.equal(postedText, '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi\n第二行 http://localhost:8080/log @前端会话');
  assert.doesNotMatch(postedText, /<a\b|<br\b/i);
  assert.equal(readEditorText(pmoInput()), '');
  assert.equal(pmoInput().querySelectorAll('a').length, 0);

  // Inline reply composer under a question card also linkifies http/https URLs and submits plain text only.
  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const replyForm = () => [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  const replyField = composerInputs(replyForm())[0];
  replyField.focus();
  replyField.textContent = '参考 https://example.com/reply-doc。不要用 javascript:void(0)';
  replyField.dispatchEvent(new Event('input'));

  const replyLinks = replyField.querySelectorAll('a');
  assert.equal(replyLinks.length, 1);
  assert.equal(replyLinks[0].attributes.get('href'), 'https://example.com/reply-doc');
  assert.equal(replyLinks[0].attributes.get('target'), '_blank');
  assert.equal(replyLinks[0].attributes.get('rel'), 'noopener noreferrer');

  replyLinks[0].dispatchEvent(new Event('click', { cancelable: true }));
  assert.equal(opened.at(-1).url, 'https://example.com/reply-doc');

  pendingReply = deferred();
  replyForm().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(postReplies().length, 1);
  const replyPayload = JSON.parse(postReplies()[0].options.body);
  assert.equal(replyPayload.text, '参考 https://example.com/reply-doc。不要用 javascript:void(0)');
  assert.doesNotMatch(replyPayload.text, /<a\b|<br\b/i);

  // While submitting, the inline reply composer is read-only yet keeps displaying its link.
  const submittingReplyField = composerInputs(replyForm())[0];
  assert.equal(submittingReplyField.attributes.get('contenteditable'), 'false');
  assert.equal(submittingReplyField.attributes.get('aria-readonly'), 'true');
  assert.equal(submittingReplyField.querySelectorAll('a')[0].attributes.get('href'), 'https://example.com/reply-doc');

  pendingReply.resolve(response({ reply_id: 'r-link-1', item_id: 'q-reply-link', space_id: 'space-a' }, 202));
  await flush();
});
