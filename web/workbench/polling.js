import { isRouterWelcome, loadView } from './api.js';
import { applyTheme, finishRailDrag } from './appearance.js';
import { prunePmoDeliveries, recordSpaceLogBaseline } from './deliveries.js';
import { fillLayer } from './dialogs.js';
import { focusConversation, setProjectMenuOpen } from './members.js';
import { render } from './render.js';
import {
  approvalEntry, parseRoute, returnRoute, routeHash, routeState, routerWelcomeDelay, validID,
  workerUnavailable,
} from './routing.js';
import { showLayer } from './session-picker.js';
import { renderTaskDrawer } from './tasks.js';

export function initializePolling(workbench) {
  workbench.pollInterval = 2000;
  workbench.maxPollInterval = 15000;
  workbench.delay = workbench.pollInterval;
  workbench.retryAt = 0;
  workbench.writing = 0;
  workbench.resumePending = false;
  workbench.hidden = () => document.hidden || document.visibilityState === 'hidden';
}

function schedulePoll(workbench, wait = workbench.delay) {
  workbench.clearTimer(workbench.timer);
  if (workbench.paused || workbench.hidden() || workbench.writing || workbench.viewRequest?.current()) return;
  workbench.timer = workbench.setTimer(() => void navigate(workbench, { poll: true }), wait);
}

function resumePolling(workbench) {
  if (workbench.paused || workbench.hidden() || workbench.writing) return;
  if (workbench.pollRequest) {
    workbench.resumePending = true;
    return;
  }
  const remaining = workbench.retryAt - workbench.now();
  if (remaining > 0) schedulePoll(workbench, remaining);
  else void navigate(workbench, { poll: true });
}

export async function navigate(workbench, { poll = false, focus = false } = {}) {
  if (workbench.paused || workbench.hidden() || poll && workbench.writing) return;
  if (poll && workbench.pollRequest) {
    workbench.resumePending = true;
    return;
  }
  workbench.clearTimer(workbench.timer);
  workbench.resumePending = false;
  if (!poll) stopApprovalReads(workbench);
  const request = workbench.reads.begin();
  workbench.viewRequest = request;
  if (poll) workbench.pollRequest = request;
  try {
    const failed = await syncView(workbench, request, poll, focus);
    if (!request.current()) return;
    workbench.delay = failed ? Math.min(workbench.delay * 2, workbench.maxPollInterval) : workbench.pollInterval;
    workbench.retryAt = failed ? workbench.now() + workbench.delay : 0;
  } finally {
    if (workbench.viewRequest === request) workbench.viewRequest = undefined;
    if (workbench.pollRequest === request) workbench.pollRequest = undefined;
    if (request.current()) schedulePoll(workbench);
    else if (poll && workbench.resumePending) resumePolling(workbench);
  }
}

export async function whileWriting(workbench, operation) {
  workbench.writing++;
  if (workbench.pollRequest?.current()) workbench.reads.cancel();
  workbench.clearTimer(workbench.timer);
  try {
    return await operation();
  } finally {
    if (--workbench.writing === 0) schedulePoll(workbench, Math.max(workbench.delay, workbench.retryAt - workbench.now()));
  }
}

export function listenToLifecycle(workbench) {
  globalThis.addEventListener('hashchange', () => void navigate(workbench, { focus: true }));
  globalThis.addEventListener('popstate', () => {
    if (location.hash === workbench.handledHash) void navigate(workbench, { focus: true });
  });
  document.addEventListener('visibilitychange', () => {
    if (workbench.hidden()) stopPolling(workbench);
    else resumePolling(workbench);
  });
  globalThis.addEventListener('pagehide', () => {
    finishRailDrag(workbench, { commit: true });
    workbench.paused = true;
    workbench.clearTimer(workbench.welcomeTimer);
    workbench.pendingWelcomeProject = undefined;
    workbench.welcomeTimer = undefined;
    stopPolling(workbench);
  });
  globalThis.addEventListener('pageshow', event => {
    if (event.persisted) {
      workbench.paused = false;
      resumePolling(workbench);
    }
  });
  void workbench.fetcher('/workbench/host.json', { credentials: 'omit', signal: AbortSignal.timeout(4000) })
    .then(response => response.ok ? response.json() : null)
    .then(host => {
      if (host?.host_mode === 'real') {
        workbench.routerApprovals = true;
        if (!workbench.paused) void navigate(workbench);
        return;
      }
      if (host?.host_mode !== 'mock') return;
      workbench.mockRouter = true;
      if (workbench.paused) return;
      render(workbench);
      if (workbench.layer.open && workbench.layer.dataset.mode === 'nav') fillLayer(workbench, 'nav');
    }).catch(() => {});
  void navigate(workbench);
}

export function stopApprovalReads(workbench) {
  workbench.approvalReads.cancel();
  workbench.approvalScope = undefined;
}

function stopPolling(workbench) {
  workbench.clearTimer(workbench.timer);
  workbench.resumePending = false;
  workbench.reads.cancel();
  stopApprovalReads(workbench);
}


export function listenToNavigationControls(workbench) {
  workbench.taskDrawerClose.addEventListener('click', closeTaskDrawer.bind(null, workbench));
  workbench.taskDrawer.addEventListener('cancel', event => {
    event.preventDefault();
    closeTaskDrawer(workbench);
  });
  workbench.taskDrawer.addEventListener('click', event => { if (event.target === workbench.taskDrawer) closeTaskDrawer(workbench); });
  for (const [id, mode] of [['menu', 'nav'], ['appearance', 'appearance'], ['help', 'help']]) {
    workbench.$(id)?.addEventListener('click', () => showLayer(workbench, mode, workbench.$(id)));
  }
  workbench.projectTrigger.addEventListener('click', () => setProjectMenuOpen(workbench, workbench.projectMenu.hidden));
  workbench.projectPicker.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !workbench.projectMenu.hidden) {
      event.preventDefault();
      setProjectMenuOpen(workbench, false);
      workbench.projectTrigger.focus({ preventScroll: true });
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      setProjectMenuOpen(workbench, true);
      const items = [...workbench.projectMenu.querySelectorAll('[data-focus]')];
      if (!items.length) return;
      const index = items.indexOf(document.activeElement);
      const next = event.key === 'ArrowDown' ? index + 1 : index < 0 ? items.length - 1 : index - 1;
      items[(next + items.length) % items.length].focus();
    }
  });
  workbench.projectPicker.addEventListener('focusout', event => {
    if (!workbench.projectMenu.hidden && event.relatedTarget && !workbench.projectPicker.contains(event.relatedTarget)) setProjectMenuOpen(workbench, false);
  });
  document.addEventListener('pointerdown', event => {
    if (!workbench.projectMenu.hidden && !workbench.projectPicker.contains(event.target)) setProjectMenuOpen(workbench, false);
    workbench.renderedPmoView?.mention?.dismissOutside(event.target);
  });
  workbench.wideScreen?.addEventListener?.('change', event => {
    if (event.matches && workbench.layer.open && workbench.layer.dataset.mode === 'nav') workbench.layer.close();
    workbench.syncRailViewport();
  });
  workbench.narrowMediaQuery?.addEventListener?.('change', workbench.syncRailViewport);
  globalThis.addEventListener?.('resize', workbench.syncRailViewport);
  workbench.colorSchemeQuery?.addEventListener?.('change', () => {
    if (workbench.themePreference !== 'system') return;
    applyTheme(workbench);
    if (workbench.layer.open && workbench.layer.dataset.mode === 'appearance') fillLayer(workbench, 'appearance');
  });
}

export function taskReturnRoute(workbench) {
  const source = workbench.route.fromWorkerId;
  return returnRoute(workbench.route, !source || workbench.workerList().some(worker => worker.worker_id === source));
}

function closeTaskDrawer(workbench) {
  if (workbench.route.fromWorkerId) {
    location.hash = routeHash(taskReturnRoute(workbench));
    return;
  }
  workbench.drawerReturnFocus = 'link:' + routeHash({ ...workbench.base(), tab: 'tasks', item: workbench.route.item });
  location.hash = routeHash({ ...workbench.base(), tab: 'tasks' });
}


export async function syncView(workbench, request, poll, focus) {
  if (!poll && workbench.route?.state === 'ready' && workbench.view && workbench.projectScroller) {
    workbench.positions.set(workbench.scrollKey(workbench.route), [workbench.projectScroller.scrollLeft, workbench.projectScroller.scrollTop]);
  }
  let projectFailed = false;
  if (poll || workbench.projects?.state !== 'ready') {
    if (!workbench.projects) render(workbench);
    const found = await workbench.api.spaces(request.signal);
    if (!request.current()) return;
    projectFailed = found.state !== 'ready';
    if (poll && found.state === 'failed' && workbench.projects?.state === 'ready') {
      workbench.staleView = true;
      render(workbench);
      return true;
    }
    workbench.projects = found;
  }
  if (location.hash !== workbench.handledHash) workbench.invalidWorkerHash = undefined;
  const next = workbench.projects.state === 'ready'
    ? parseRoute(location.hash, workbench.serverId, workbench.projects.value, globalThis.history?.state)
    : { state: workbench.projects.state };
  if ((next.tab !== 'pmo' || next.workerId) && workbench.$('announcement').textContent === workerUnavailable) workbench.announce('');
  if (next.state === 'ready' && (!location.hash || location.hash === '#' || next.canonical)) {
    globalThis.history?.replaceState(routeState(next), '', routeHash(next));
  }
  workbench.handledHash = location.hash;
  const wasProject = workbench.route?.state === 'ready';
  const sameView = next.state === 'ready' && wasProject && workbench.viewKey(next) === workbench.viewKey(workbench.route);
  const sameProject = next.state === 'ready' && wasProject && next.projectId === workbench.route.projectId;
  const sameTasks = sameProject && next.tab === 'tasks' && workbench.route.tab === 'tasks';
  applyRoute(workbench, next, { sameView, sameProject, sameTasks, focus });
  if (workbench.route.state !== 'ready') return projectFailed;
  let scope = workbench.route;
  const loaded = await loadView(workbench.api, scope, request.signal, workbench.routerApprovals);
  if (!request.current()) return;
  const readFailed = Object.entries(loaded).some(([key, result]) =>
    result.state !== 'ready' && !(key === 'task' && result.state === 'missing'));
  workbench.workerReadFailed = loaded.workers.state !== 'ready';
  let fellBack = false;
  if (!workbench.workerReadFailed && (scope.invalidWorker || scope.workerId &&
      !loaded.workers.value.some(worker => worker.worker_id === scope.workerId))) {
    const { workerId: _workerId, invalidWorker: _invalidWorker, ...router } = scope;
    scope = workbench.route = router;
    workbench.invalidWorkerHash = workbench.handledHash = routeHash(router);
    globalThis.history?.replaceState(null, '', workbench.handledHash);
    fellBack = true;
    workbench.announce(workerUnavailable);
  }
  const previousView = workbench.view;
  workbench.view = { ...loaded };
  if (loaded.routerApproval?.state === 'ready') {
    const { pending, workerPending, sessionApprovalID, workerSessionApprovals } = loaded.routerApproval.value;
    const activeApprovals = new Set([
      pending?.id, sessionApprovalID, ...workerPending.map(request => request.id),
      ...workerSessionApprovals.map(grant => grant.id),
    ]);
    for (const id of workbench.commandApprovalForms.keys()) {
      if (!activeApprovals.has(id)) workbench.commandApprovalForms.delete(id);
    }
  }
  // Keep the current view usable during a transient read failure.
  const failed = sameView && previousView ? Object.keys(loaded).filter(key => loaded[key].state === 'failed' &&
    previousView[key]?.state === 'ready') : [];
  for (const key of failed) workbench.view[key] = previousView[key];
  if (workbench.view.workers?.state === 'ready') workbench.retainedWorkers = workbench.view.workers;
  if (scope.tab === 'pmo' && workbench.view.log?.state === 'ready') {
    const workIds = new Set(workbench.view.log.value.map(entry => entry.data.work_id).filter(validID));
    for (const [key, record] of workbench.deliveries) {
      if (record.kind === 'worker-message' && record.spaceId === scope.projectId && workIds.has(record.response.work_id)) {
        workbench.deliveries.delete(key);
      }
    }
    const { reconciledUnknown } = prunePmoDeliveries(workbench, scope.projectId, workbench.view.log.value);
    recordSpaceLogBaseline(workbench, scope.projectId, workbench.view.log.value);
    if (reconciledUnknown && !workbench.pmoDeliveriesForSpace(scope.projectId).some(([, record]) => record.state === 'unknown')) {
      workbench.announce('消息已保存。');
    }
  }
  workbench.staleView = projectFailed || failed.length > 0;
  if (workbench.welcomePending() && workbench.welcomeTimer === undefined && loaded.log?.state === 'ready') {
    if (loaded.log.value.some(isRouterWelcome)) {
      workbench.welcomeTimer = workbench.setTimer(() => {
        const showWelcome = workbench.welcomePending() && workbench.route.tab === 'pmo' && !workbench.paused && !workbench.hidden();
        workbench.pendingWelcomeProject = undefined;
        workbench.welcomeTimer = undefined;
        if (showWelcome) render(workbench);
      }, routerWelcomeDelay);
    } else {
      workbench.pendingWelcomeProject = undefined;
    }
  }
  render(workbench);
  if (workbench.layer.open && workbench.layer.dataset.mode === 'nav') fillLayer(workbench, 'nav');
  if ((fellBack || !sameView) && workbench.projectScroller) {
    [workbench.projectScroller.scrollLeft, workbench.projectScroller.scrollTop] = workbench.positions.get(workbench.scrollKey(scope)) ?? [0, workbench.defaultScrollY(scope.tab)];
  }
  if ((focus || fellBack) && scope.tab === 'pmo' && !workbench.layer.open && !workbench.taskDrawer.open &&
      (document.activeElement === workbench.main || fellBack || !sameView && !workbench.main.contains(document.activeElement))) focusConversation(workbench);
  refreshApprovalChecks(workbench, scope, loaded, sameView, previousView);
  return projectFailed || readFailed;
}

function refreshApprovalChecks(workbench, scope, loaded, sameView, previousView) {
  if (scope.tab === 'pmo' && !scope.workerId && loaded.overview.state !== 'forbidden') {
    const historical = workbench.list('log').filter(approvalEntry);
    const pending = new Set(workbench.list('approvals').map(spawn => spawn.spawn_id));
    const known = new Map([
      ...historical.map(entry => [entry.data.spawn_id, { spawn_id: entry.data.spawn_id, space_id: scope.projectId }]),
      ...(sameView ? previousView?.approvals?.value ?? [] : []).map(spawn => [spawn.spawn_id, spawn]),
      ...workbench.approvals.forSpace(scope.projectId).map(({ spawn }) => [spawn.spawn_id, spawn]),
    ]);
    workbench.approvalScope ??= workbench.approvalReads.begin();
    const check = workbench.approvalScope;
    for (const spawn of known.values()) {
      if (pending.has(spawn.spawn_id) || !workbench.approvals.needsCheck(spawn)) continue;
      const prior = workbench.approvals.read(spawn);
      void workbench.approvals.verify(spawn, check.signal).then(outcome => {
        if (check.current() && outcome !== prior) render(workbench);
      });
    }
  } else {
    stopApprovalReads(workbench);
  }
}

function applyRoute(workbench, next, { sameView, sameProject, sameTasks, focus }) {
  const previousFrom = workbench.route?.from;
  if (!sameProject) workbench.previousConversationWorker = undefined;
  else if (workbench.route.tab === 'pmo' && next.tab !== 'pmo') workbench.previousConversationWorker = workbench.route.workerId;
  if (workbench.projectEdit && (next.projectId !== workbench.projectEdit.id || next.tab !== 'settings')) workbench.projectEdit = undefined;
  workbench.route = next;
  if (sameView && workbench.route.from !== previousFrom) renderTaskDrawer(workbench);
  if (!sameProject) {
    workbench.retainedWorkers = undefined;
    for (const key of [...workbench.expanded.keys()]) {
      if (key.includes(':member-group:')) workbench.expanded.delete(key);
    }
  }
  if (!sameView) {
    stopApprovalReads(workbench);
    if (sameProject && workbench.view?.workers?.state === 'ready') workbench.retainedWorkers = workbench.view.workers;
    workbench.view = sameTasks && workbench.view ? { ...workbench.view, task: undefined } : undefined;
    workbench.staleView = false;
    workbench.composing = undefined;
    render(workbench);
  }
  if (workbench.layer.open && (workbench.route.state !== 'ready' && workbench.layer.dataset.mode === 'nav' ||
      workbench.layer.dataset.mode === 'delete' && workbench.route.projectId !== workbench.deletion?.id ||
      workbench.layer.dataset.mode === 'attach' && workbench.route.projectId !== workbench.sessionPicker?.id ||
      workbench.layer.dataset.mode === 'member' && workbench.route.projectId !== workbench.memberEdit?.project)) workbench.layer.close();
  else if (workbench.layer.open) fillLayer(workbench, workbench.layer.dataset.mode);
  if (focus && !workbench.layer.open && !workbench.taskDrawer.open) {
    const returnFocus = workbench.drawerReturnFocus && [...workbench.main.querySelectorAll('[data-focus]')]
      .find(node => node.dataset.focus === workbench.drawerReturnFocus);
    if (next.tab === 'pmo') focusConversation(workbench);
    else (returnFocus || workbench.main).focus({ preventScroll: true });
    workbench.drawerReturnFocus = undefined;
  }
}
