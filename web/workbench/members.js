import { applyTheme } from './appearance.js';
import { stateLabels } from './constants.js';
import { agentLogos, memberAgent, memberGroups, memberName, memberStatus } from './domain.js';
import { normalizeTheme } from './preferences.js';
import { restoreFocus } from './render.js';
import { labels, routeHash, tabs, validID } from './routing.js';
import { showLayer, showSessionPicker } from './session-picker.js';

export function selectTheme(workbench, nextPreference, label) {
  workbench.themePreference = normalizeTheme(nextPreference);
  workbench.writeTheme(workbench.themePreference);
  applyTheme(workbench);
  workbench.announce('外观已切换为' + label + '。');
  if (workbench.layer.open) workbench.layer.close();
}

export function agentAvatar(workbench, tool, label) {
  const logo = agentLogos.get(tool);
  return workbench.make('span', {
    class: 'member-agent-icon', role: label ? 'img' : undefined, title: label,
    'aria-label': label, 'aria-hidden': label ? undefined : 'true',
  }, logo ? workbench.make('img', { src: '/workbench/agent-icons/' + logo, alt: '' }) : workbench.icon('terminal', 13));
}

function memberRow(workbench, worker) {
  const sessionName = memberName(worker);
  const agent = memberAgent(worker);
  return workbench.make('article', { class: 'member-row', 'data-worker-id': worker.worker_id || undefined, role: 'listitem' },
    workbench.routeLink(workbench.make('div', { class: 'member-row-main' },
      statusDot(workbench, memberStatus(worker)),
      agentAvatar(workbench, worker.tool, agent),
      workbench.make('h3', { class: 'member-name', title: sessionName, 'data-field': 'session' }, sessionName)),
    { ...workbench.base(), workerId: worker.worker_id }, {
      class: 'member-conversation-link',
      'aria-current': workbench.route.tab === 'pmo' && workbench.route.workerId === worker.worker_id ? 'page' : undefined,
      on: { click: () => focusCurrentConversation(workbench, worker.worker_id) },
    }),
    validID(worker.worker_id) && workbench.make('div', { class: 'member-actions' },
      memberActionButton(workbench, '改名', 'rename', worker.worker_id, sessionName),
      memberActionButton(workbench, '删除', 'delete', worker.worker_id, sessionName)),
    worker.activity_state === 'offline' && worker.activity_reason === 'daemon_unreachable' &&
      workbench.make('span', { class: 'member-activity-reason' }, '电脑不可达'));
}

function memberActionButton(workbench, label, action, id, name) {
  const trigger = workbench.button(label, () => {
    workbench.memberEdit = {
      action, name, draft: name, id, project: workbench.route.projectId,
      fromNav: workbench.layer.open && workbench.layer.dataset.mode === 'nav',
    };
    showLayer(workbench, 'member', trigger);
  }, { 'aria-haspopup': 'dialog', 'aria-label': label + '「' + name + '」',
    'data-focus': 'member:' + (id ? 'worker:' + id : 'router') + ':' + action });
  return trigger;
}

export function focusConversation(workbench) {
  const heading = [...workbench.main.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === 'conversation-title');
  (heading || workbench.main).focus({ preventScroll: true });
}

function focusCurrentConversation(workbench, workerId) {
  if (workbench.route.tab === 'pmo' && workbench.route.workerId === workerId) queueMicrotask(() => {
    if (!workbench.layer.open && location.hash === routeHash(workbench.route)) focusConversation(workbench);
  });
}

export function statusDot(workbench, status) {
  const label = stateLabels[status];
  return workbench.make('span', { class: 'status-dot ' + status, title: label },
    workbench.make('span', { class: 'sr-only' }, label));
}

export function memberListNodes(workbench, scopePrefix) {
  workbench.memberGroupRefs[scopePrefix].clear();
  if (workbench.view?.overview?.state === 'forbidden') return [workbench.notice('forbidden')];
  const workersResult = workbench.currentWorkers();
  const workers = workbench.workerList();
  const routerLabel = workbench.routerName();
  return [
    workbench.make('section', { class: 'member-section', 'aria-label': 'Router' },
      workbench.make('h2', { class: 'member-section-head' }, 'Router'),
      workbench.make('div', { class: 'router-row' },
        workbench.routeLink([
          statusDot(workbench, workbench.routerStatus()),
          agentAvatar(workbench, workbench.mockRouter ? undefined : 'codex'),
          workbench.make('span', { class: 'router-name', title: routerLabel }, routerLabel),
        ], workbench.base(), {
          class: 'router-agent member-conversation-link',
          'aria-current': workbench.route.tab === 'pmo' && !workbench.route.workerId && !workbench.route.invalidWorker ? 'page' : undefined,
          on: { click: () => focusCurrentConversation(workbench) },
        }),
        workbench.make('div', { class: 'member-actions' },
          memberActionButton(workbench, '改名', 'rename', undefined, routerLabel)))),
    workbench.make('section', { class: 'member-section', 'aria-label': 'Worker' },
      workbench.make('header', { class: 'row spread member-section-head' },
        workbench.make('h2', {}, 'Worker'),
        workbench.make('div', { class: 'row worker-actions' },
          workers.length > 0 && workbench.make('span', { class: 'member-group-count' }, String(workers.length)),
          workbench.view?.overview?.state === 'ready' && attachSessionButton(workbench, scopePrefix))),
      workerListNode(workbench, scopePrefix, workersResult, workers)),
  ];
}

function attachSessionButton(workbench, scopePrefix) {
  const entry = workbench.button(workbench.icon('add', 16), () => void showSessionPicker(workbench, entry), {
    class: 'member-attach',
    'data-focus': 'attach-session:' + scopePrefix,
    'aria-haspopup': 'dialog',
    'aria-label': '接入已有会话',
    title: '接入已有会话',
  });
  return entry;
}

function workerListNode(workbench, scopePrefix, result, workers) {
  if (!workers.length) return result?.state === 'ready'
    ? workbench.make('p', { class: 'worker-empty muted', role: 'status' }, '暂无会话')
    : workbench.failure(result);
  const groups = memberGroups(workers);
  if (groups.length === 1) {
    return workbench.make('div', { class: 'member-list', role: 'list', 'aria-label': 'Worker 会话' }, workers.map(memberRow.bind(null, workbench)));
  }
  const anyOnline = groups.some(group => group.workers.some(worker => memberStatus(worker) === 'online'));
  const groupNodes = groups.map((group, index) => {
    const stateKey = workbench.serverId + ':' + workbench.route.projectId + ':member-group:' + group.key;
    let isOpen = workbench.expanded.get(stateKey);
    if (isOpen === undefined) {
      isOpen = anyOnline ? group.workers.some(worker => memberStatus(worker) === 'online') : index === 0;
      workbench.expanded.set(stateKey, isOpen);
    }
    const sessionsId = 'member-group-' + scopePrefix + '-' + index;
    const sessions = workbench.make('div', { id: sessionsId, class: 'member-group-sessions', role: 'list' },
      group.workers.map(memberRow.bind(null, workbench)));
    workbench.setHidden(sessions, !isOpen);
    const head = workbench.make('button', {
      type: 'button',
      class: 'member-group-head',
      'aria-expanded': String(isOpen),
      'aria-controls': sessionsId,
      'data-focus': 'member-group:' + group.key,
      on: {
        click: () => {
          const nextOpen = !(workbench.expanded.get(stateKey) ?? isOpen);
          workbench.expanded.set(stateKey, nextOpen);
          for (const scopeMap of Object.values(workbench.memberGroupRefs)) {
            const ref = scopeMap.get(stateKey);
            if (!ref) continue;
            ref.head.setAttribute('aria-expanded', String(nextOpen));
            workbench.setHidden(ref.sessions, !nextOpen);
          }
        },
      },
    },
      workbench.make('span', { class: 'member-group-chevron', 'aria-hidden': 'true' }, workbench.icon('chevron', 14)),
      workbench.make('span', { class: 'member-group-icon', 'aria-hidden': 'true' }, workbench.icon('person', 16)),
      workbench.make('span', { class: 'member-group-name', title: group.label }, group.label),
      workbench.make('span', { class: 'member-group-count' }, String(group.workers.length)));
    workbench.memberGroupRefs[scopePrefix].set(stateKey, { head, sessions });
    return workbench.make('section', { class: 'member-group', 'data-user-key': group.key }, head, sessions);
  });
  return workbench.make('div', { class: 'member-list' }, groupNodes);
}

export function tabLinks(workbench) {
  return tabs.map(tab => {
    const destination = { ...workbench.base(), tab };
    if (tab === 'pmo') {
      const workerId = workbench.route.tab === 'pmo' ? workbench.route.workerId : workbench.route.fromWorkerId ?? workbench.previousConversationWorker;
      if (workerId && (workbench.currentWorkers()?.state !== 'ready' || workbench.workerList().some(worker => worker.worker_id === workerId))) {
        destination.workerId = workerId;
      }
    }
    const hash = routeHash(destination);
    return workbench.routeLink(labels[tab], destination, {
      class: 'tab-link',
      'aria-current': tab === workbench.route.tab ? 'page' : undefined,
      on: {
        click: () => {
          if (location.hash === hash) {
            workbench.positions.delete(workbench.scrollKey(destination));
            if (workbench.projectScroller) workbench.projectScroller.scrollTop = workbench.defaultScrollY(tab);
          }
        },
      },
    });
  });
}

export function renderProjectMenu(workbench) {
  if (workbench.projectMenu.hidden) return;
  const snapshot = JSON.stringify([workbench.projects, workbench.route?.projectId]);
  if (workbench.renderedProjectMenu === snapshot) return;
  workbench.renderedProjectMenu = snapshot;
  const active = workbench.projectMenu.contains(document.activeElement) ? document.activeElement : null;
  const scrollTop = workbench.projectMenu.scrollTop;
  const options = workbench.projectList().map(project => {
    const destination = { serverId: workbench.serverId, projectId: project.project_id, tab: 'pmo' };
    const current = project.project_id === workbench.route?.projectId;
    return workbench.routeLink([
      workbench.make('span', { class: 'project-option-label', title: project.name }, project.name),
      current && workbench.icon('check', 16),
    ], destination, {
      class: 'action list-link', 'aria-current': current ? 'page' : undefined,
      on: { click: () => {
        workbench.positions.delete(workbench.scrollKey(destination));
        setProjectMenuOpen(workbench, false);
        workbench.projectTrigger.focus({ preventScroll: true });
      } },
    });
  });
  const canCreate = workbench.projects && !['loading', 'forbidden'].includes(workbench.projects.state);
  workbench.projectMenu.replaceChildren(
    options.length ? workbench.make('nav', { 'aria-label': '项目列表' }, options) : workbench.failure(workbench.projects, '此用户暂无项目。'),
    ...(canCreate ? [workbench.make('div', { class: 'project-menu-actions' },
      workbench.button([workbench.icon('add', 16), '创建项目'], () => showLayer(workbench, 'create', workbench.projectTrigger), {
        class: 'list-link', 'data-focus': 'projects-create', 'aria-haspopup': 'dialog',
      }))] : []),
  );
  restoreFocus(workbench, workbench.projectMenu, active);
  workbench.projectMenu.scrollTop = scrollTop;
}

export function setProjectMenuOpen(workbench, open) {
  workbench.setHidden(workbench.projectMenu, !open);
  workbench.projectTrigger.setAttribute('aria-expanded', String(open));
  if (open) renderProjectMenu(workbench);
}
