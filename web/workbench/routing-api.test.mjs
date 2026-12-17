import assert from 'node:assert/strict';
import test from 'node:test';
import {
  approvalMachine, approvalPhase, createAPI, listState, loadView, memberAgent, memberName, memberStatus,
  memberUser, parseRoute, requestGate, returnRoute, routeHash, routeState,
} from '../workbench.js';
import { serverId, base, browserMethod, parse, response, workbench } from './test-helpers.mjs';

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

test('createAPI defaults to fetch with the browser global receiver', async t => {
  const fetch = t.mock.method(globalThis, 'fetch', browserMethod('fetch', () => response({ items: [] })));
  const result = await createAPI().spaces();
  assert.equal(fetch.mock.callCount(), 1);
  assert.ifError(fetch.mock.calls[0].error);
  assert.deepEqual(result, { state: 'ready', value: [] });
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

test('Passkey approvals preserve the request and never retry cancellation or prompt on rejection', async t => {
  const saved = ['location', 'PublicKeyCredential', 'navigator'].map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]);
  t.after(() => {
    for (const [key, descriptor] of saved) {
      if (descriptor) Object.defineProperty(globalThis, key, descriptor);
      else delete globalThis[key];
    }
  });
  const options = { challenge: 'one-time', rpId: 'localhost', userVerification: 'required' };
  let count = 0, cancel = false;
  class Key {
    static parseRequestOptionsFromJSON(value) { return value; }
    toJSON() { return { id: 'key' }; }
  }
  Object.defineProperties(globalThis, {
    location: { configurable: true, value: { hostname: 'localhost' } },
    PublicKeyCredential: { configurable: true, value: Key },
    navigator: { configurable: true, value: { credentials: { get: async ({ publicKey }) => {
      count++;
      assert.deepEqual(publicKey, options);
      if (cancel) throw new Error();
      return new Key();
    } } } },
  });
  const calls = [];
  const api = createAPI((path, init) => {
    const body = JSON.parse(init.body);
    calls.push(body);
    return body.proof ? response({ state: 'approved' }) : response({ code: 'passkey_required', options }, 428);
  });
  const req = { action: 'approve', id: 'original', request_id: 'same' };
  assert.equal((await api.respondToRouterApproval('s', req)).state, 'ready');
  assert.deepEqual(calls, [req, { ...req, proof: { challenge: options.challenge, credential: { id: 'key' } } }]);
  cancel = true;
  assert.equal((await api.respondToRouterApproval('s', { ...req, action: 'approve_session' })).state, 'passkey_cancelled');
  assert.equal((await api.setSpawnAutoApproval('s', true, 'r')).state, 'passkey_cancelled');
  assert.equal((await api.decision('spawn', { decision: 'approve' })).state, 'passkey_cancelled');
  await api.respondToRouterApproval('s', { ...req, action: 'reject' });
  assert.equal(count, 4);
  assert.equal(calls.length, 6);
  globalThis.location.hostname = '127.0.0.1';
  assert.equal((await api.respondToRouterApproval('s', req)).state, 'passkey_origin');
  assert.equal(count, 4);
});

test('Google session applies only to Workbench API calls and 401 never replays a write', async () => {
  const { authenticatedFetch } = await import('./login.js');
  const calls = [];
  let expired = 0;
  const send = authenticatedFetch(async (path, options) => {
    calls.push({ path, options });
    return response({}, 401);
  }, 'test-session', () => expired++);
  await send('/workbench/host.json', {});
  await send('https://example.org', {});
  await send('/v1/collab/workbench/approvals/spawn', { method: 'POST', headers: { 'Content-Type': 'application/json' } });
  assert.equal(expired, 1);
  assert.equal(calls.length, 3);
  assert.equal(calls[0].options.headers, undefined);
  assert.equal(calls[1].options.headers, undefined);
  assert.equal(calls[2].options.headers['X-Connie-Session'], 'test-session');
  assert.equal(calls[2].options.redirect, 'error');
  assert.equal(calls[2].options.credentials, 'same-origin');
});

test('session renewal requires visible use, throttles, and cannot revive an expired session', async t => {
  const { activityRenewal } = await import('./login.js');
  const key = 'connie.workbench.session';
  const token = 'a'.repeat(32);
  const wb = await workbench(t, { storage: { [key]: token } });
  const calls = [];
  const redirects = [];
  wb.location.replace = url => redirects.push(url);
  let now = 0;
  const activity = activityRenewal(token, () => now);
  t.mock.method(globalThis, 'fetch', async (url, options) => {
    calls.push([url, options.credentials, options.headers['X-Connie-Session'], JSON.parse(options.body).action]);
    return response({ authenticated: calls.length === 1 });
  });
  wb.doc.visibilityState = 'hidden';
  await activity();
  await activity({ isTrusted: true });
  assert.equal(calls.length, 0);
  wb.doc.visibilityState = 'visible';
  await activity();
  await activity({ isTrusted: true });
  assert.deepEqual(calls, [['/workbench/session', 'same-origin', token, 'renew']]);
  now += 16 * 60_000;
  await activity({ isTrusted: false });
  assert.equal(calls.length, 1);
  assert.equal(wb.storage.get(key), token);
  await activity({ isTrusted: true });
  assert.equal(calls.length, 2);
  assert.equal(wb.storage.has(key), false);
  assert.deepEqual(redirects, ['/workbench/login/' + wb.location.hash]);
});
