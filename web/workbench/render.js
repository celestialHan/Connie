import { codexSettings } from './codex-settings.js';
import { finishRailDrag } from './appearance.js';
import { composer } from './composer.js';
import { conversation, workerConversation } from './conversation.js';
import { isPinnedToBottom } from './domain.js';
import { captureEditorSelection } from './editor-selection.js';
import { memberListNodes, renderProjectMenu, tabLinks } from './members.js';
import { workerUnavailable } from './routing.js';
import { showLayer } from './session-picker.js';
import { accountSettings, settingsView } from './settings.js';
import { renderTaskDrawer, tasksView } from './tasks.js';

export function restoreFocus(workbench, container, active, savedSelection = null) {
  const key = active?.dataset?.focus;
  if (!key || container.contains(active)) return;
  const candidates = [...container.querySelectorAll('[data-focus]')];
  const next = candidates.find(node => node.dataset.focus === key && !node.disabled) ??
    candidates.find(node => key.startsWith(node.dataset.focus + ':'));
  next?.focus({ preventScroll: true });
  const nextController = next && workbench.editorControllers.get(next);
  if (nextController && savedSelection) {
    nextController.setSelection(savedSelection.start, savedSelection.end, savedSelection.direction);
    [next.scrollLeft, next.scrollTop] = [active.scrollLeft, active.scrollTop];
  } else if (typeof active.setSelectionRange === 'function' && active.selectionStart !== null) {
    next?.setSelectionRange?.(active.selectionStart, active.selectionEnd, active.selectionDirection);
    if (next) [next.scrollLeft, next.scrollTop] = [active.scrollLeft, active.scrollTop];
  }
}

export function render(workbench) {
  const active = document.activeElement;
  const activeSelection = captureEditorSelection(workbench, active);
  const [x, y] = [workbench.projectScroller?.scrollLeft ?? 0, workbench.projectScroller?.scrollTop ?? 0];
  const isProject = workbench.route?.state === 'ready';
  renderTaskDrawer(workbench);
  const name = isProject ? (workbench.activeProject()?.name ?? '选择项目') : '选择项目';
  const projectName = workbench.$('project-name');
  if (projectName.textContent !== name) projectName.textContent = name;
  if (isProject) projectName.setAttribute('title', name);
  else projectName.removeAttribute?.('title');
  renderProjectMenu(workbench);
  const workspace = workbench.$('workspace');
  if (workspace) workspace.dataset.page = isProject ? 'project' : 'workbench';
  if (!isProject) finishRailDrag(workbench, { commit: true });
  workbench.setHidden(workbench.$('rail'), !isProject);
  workbench.setHidden(workbench.$('menu'), !isProject);

  renderMembers(workbench, isProject, active);

  if (workbench.composing && workbench.view?.overview?.state !== 'forbidden') return;
  workbench.composing = undefined;
  const mainActive = workbench.main.contains(active) ? active : null;
  const imDraft = workbench.route?.tab === 'settings' ? workbench.imDrafts.get(workbench.route.projectId) : undefined;
  const replyCursor = workbench.route?.tab === 'pmo' ? workbench.replyTargets.get(workbench.composerKey(workbench.route))?.cursor : undefined;
  if (isProject && workbench.route.tab !== 'settings') workbench.codexPane = undefined;
  const snapshot = JSON.stringify([workbench.route, workbench.codexPane, isProject ? workbench.activeProject()?.name : workbench.projectList(), workbench.view, workbench.staleView, workbench.workerReadFailed, workbench.invalidWorkerHash, workbench.previousConversationWorker,
    workbench.approvals.forSpace(workbench.route?.projectId), [...workbench.commandApprovalForms], [...workbench.deliveries], workbench.welcomePending(), workbench.savingSpawnAutoApproval.get(workbench.route?.projectId),
    imDraft?.provider ?? workbench.view?.im?.value?.binding?.provider ?? 'none', imDraft?.state, imDraft?.message,
    workbench.projectEdit && [workbench.projectEdit.pending, workbench.projectEdit.message], replyCursor,
    workbench.loggingOut, workbench.logoutFailed]);
  if (workbench.renderedView === snapshot) return;
  workbench.renderedView = snapshot;
  if (!isProject) {
    renderFallback(workbench, mainActive, activeSelection);
    return;
  }
  const overview = workbench.view?.overview;
  const space = overview?.value?.space;
  const projectTitle = workbench.activeProject()?.name ?? space?.name ?? workbench.route.projectId;
  const summary = space?.summary && workbench.text(space.summary, 'project-summary prose');
  const showingPmo = Boolean(workbench.route.tab === 'pmo' && workbench.visibleView() && overview.state !== 'forbidden');
  const currentViewKey = workbench.viewKey(workbench.route);
  const wasSamePmo = showingPmo && workbench.renderedPmoView?.key === currentViewKey;
  const previousBottom = wasSamePmo ? workbench.bottomScrollY() : undefined;
  const pinnedToBottom = previousBottom !== undefined && isPinnedToBottom(y, previousBottom);
  const pageAttrs = { class: 'page project-detail stack section', 'data-page-view': 'project' };
  const heading = [
    workbench.make('header', { class: 'page-head stack' },
      workbench.route.tab !== 'pmo' && workbench.make('h1', { class: 'sr-only' }, projectTitle),
      workbench.make('nav', { class: 'tab-bar', 'aria-label': '项目视图' }, tabLinks(workbench))),
    workbench.route.tab === 'pmo' && workbench.make('h1', {
      class: workbench.route.workerId ? 'conversation-title' : 'sr-only', tabindex: '-1', 'data-focus': 'conversation-title',
    }, workbench.route.workerId ? workbench.nameOf(workbench.route.workerId) : projectTitle),
    workbench.route.tab === 'pmo' && workbench.invalidWorkerHash === location.hash && workbench.notice('invalid', workerUnavailable),
    ...(workbench.route.warnings ?? []).map(warning => workbench.notice('invalid', warning)),
    workbench.staleView && workbench.notice('failed', '同步失败，仍显示上次读取的数据。将自动重试。'),
    overview && overview.state !== 'ready' && workbench.notice(overview.state),
  ].filter(Boolean);
  if (showingPmo) {
    if (!wasSamePmo) {
      const header = workbench.make('div', { class: 'stack' });
      const events = workbench.make('div', { class: 'project-scroll' });
      const editor = workbench.make('div');
      workbench.renderedPmoView = { key: currentViewKey, header, events, editor };
      workbench.projectScroller = events;
      workbench.main.replaceChildren(workbench.make('div', pageAttrs, header, workbench.make('div', { class: 'pmo-layout' }, events, editor)));
    }
    const { stream, writable } = workbench.route.workerId || workbench.route.invalidWorker ? workerConversation(workbench) : conversation(workbench);
    workbench.renderedPmoView.header.replaceChildren(...heading);
    workbench.renderedPmoView.events.replaceChildren(...[summary, stream].filter(Boolean));
    const editorKey = JSON.stringify([writable, workbench.route.workerId && workbench.nameOf(workbench.route.workerId),
      workbench.route.workerId && workbench.deliveries.get(workbench.composerKey(workbench.route))?.state, replyCursor]);
    if (workbench.renderedPmoView.editorKey !== editorKey) {
      const nextComposer = writable ? composer(workbench) : undefined;
      workbench.renderedPmoView.editor.replaceChildren(...(nextComposer ? [nextComposer] : []));
      workbench.renderedPmoView.mention = nextComposer ? workbench.mentionControllers.get(nextComposer) : undefined;
      workbench.renderedPmoView.editorKey = editorKey;
    } else {
      workbench.renderedPmoView.mention?.refresh();
    }
  } else {
    workbench.renderedPmoView = undefined;
    const content = workbench.route.tab === 'settings'
      ? overview?.state === 'ready' && settingsView(workbench, projectTitle)
      : !workbench.visibleView() ? workbench.notice('loading') : overview.state !== 'forbidden' && tasksView(workbench);
    workbench.projectScroller = workbench.make('div', { class: 'project-scroll' },
      workbench.route.tab !== 'settings' && summary, content);
    workbench.main.replaceChildren(workbench.make('div', pageAttrs, workbench.make('div', { class: 'stack' }, heading), workbench.projectScroller));
  }
  restoreFocus(workbench, workbench.main, mainActive, activeSelection);
  const nextBottom = pinnedToBottom ? workbench.bottomScrollY() : undefined;
  const targetY = pinnedToBottom && nextBottom > previousBottom && workbench.hasPmoBottomContent() ? nextBottom : y;
  [workbench.projectScroller.scrollLeft, workbench.projectScroller.scrollTop] = [x, targetY];
}

function renderMembers(workbench, isProject, active) {
  const members = workbench.$('members');
  if (members) {
    if (!isProject) {
      if (workbench.renderedRail !== undefined) {
        workbench.renderedRail = undefined;
        workbench.memberGroupRefs.rail.clear();
        members.replaceChildren();
      }
    } else {
      const railSnapshot = JSON.stringify([workbench.route.projectId, workbench.route.tab, workbench.route.workerId, workbench.route.invalidWorker, workbench.mockRouter, workbench.view?.overview?.state, workbench.routerStatus(), workbench.routerName(), workbench.currentWorkers()]);
      if (workbench.renderedRail !== railSnapshot) {
        const railActive = members.contains(active) ? active : null;
        const railScroll = [members.scrollLeft, members.scrollTop];
        workbench.renderedRail = railSnapshot;
        members.replaceChildren(...memberListNodes(workbench, 'rail'));
        restoreFocus(workbench, members, railActive);
        [members.scrollLeft, members.scrollTop] = railScroll;
      }
    }
  }
}

function renderFallback(workbench, mainActive, activeSelection) {
  workbench.renderedPmoView = undefined;
  workbench.projectScroller = undefined;
  const state = workbench.route?.state ?? 'loading';
  const available = workbench.projectList();
  const message = ({ empty: '此用户暂无项目。', unavailable: '该源站或项目不可用，请选择有权访问的项目。',
    invalid: '工作台地址无效，请重新选择项目。' })[state];
  const description = state === 'home'
    ? !available.length && workbench.notice('empty', '此用户暂无项目。')
    : workbench.notice(state, message);
  const createBtn = workbench.button('创建项目', () => showLayer(workbench, 'create', createBtn), {
    class: 'primary',
    'data-focus': 'create-project',
    'aria-haspopup': 'dialog',
    'aria-expanded': String(Boolean(workbench.layer.open && workbench.layer.dataset.mode === 'create' && workbench.opener?.dataset?.focus === 'create-project')),
  });
  workbench.main.replaceChildren(workbench.make('section', { class: 'page workbench-fallback stack reading', 'data-page-view': 'workbench' },
    workbench.make('header', { class: 'row spread' }, workbench.make('h1', {}, '项目工作台'),
      state !== 'forbidden' && state !== 'loading' && createBtn),
    description,
    workbench.signedIn && state !== 'loading' && !available.length &&
      workbench.make('details', { class: 'account-menu', open: workbench.loggingOut || workbench.logoutFailed },
        workbench.make('summary', {}, '账号设置'), accountSettings(workbench)),
    state !== 'loading' && !available.length && codexSettings(workbench),
    available.length > 0 && workbench.make('nav', { class: 'workbench-projects stack', 'aria-label': '项目列表' },
      available.map(project => workbench.routeLink([
        workbench.make('span', { class: 'list-label' }, project.name),
        workbench.icon('chevron', 16),
      ], { serverId: workbench.serverId, projectId: project.project_id }, { class: 'action list-link' })))));
  restoreFocus(workbench, workbench.main, mainActive, activeSelection);
}
