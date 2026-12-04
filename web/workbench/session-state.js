import { createAPI, listState, requestGate } from './api.js';
import { approvalMachine } from './approval.js';
import { memberName, safeLabel } from './domain.js';

export function initializeSession(workbench) {
  workbench.reads = requestGate();
  workbench.approvalReads = requestGate();
  workbench.api = createAPI(workbench.fetcher);
  workbench.approvals = approvalMachine(workbench.api);
  workbench.mockRouter = false;
  workbench.routerApprovals = false;
  workbench.commandApprovalForms = new Map();
  workbench.handledHash = location.hash;
  workbench.imageDrafts = new Map();
  workbench.drafts = new Map();
  workbench.positions = new Map();
  workbench.expanded = new Map();
  workbench.deliveries = new Map();
  workbench.replyTargets = new Map();
  workbench.imDrafts = new Map();
  workbench.messageOwners = new Map();
  workbench.spaceLogBaselines = new Map();
  workbench.mentionControllers = new WeakMap();
  workbench.editorControllers = new WeakMap();
  workbench.composerUid = 0;
  workbench.mentionDrafts = new Map();
  workbench.memberGroupRefs = { rail: new Map(), drawer: new Map() };
  workbench.createForm = { draft: '', state: 'idle', message: '', body: undefined };
  const approvalDrafts = new Set();
  workbench.savingSpawnAutoApproval = new Map();
  workbench.welcomePending = () => workbench.pendingWelcomeProject !== undefined && workbench.route?.projectId === workbench.pendingWelcomeProject;
  workbench.wideScreen = globalThis.matchMedia?.('(min-width: 768px)');
}


export function initializeProjectReaders(workbench) {
  workbench.base = () => ({ serverId: workbench.serverId, projectId: workbench.route.projectId });
  workbench.projectList = () => workbench.projects?.state === 'ready' ? workbench.projects.value : [];
  workbench.activeProject = () => workbench.projectList().find(item => item.project_id === workbench.route?.projectId);
  workbench.currentWorkers = () => workbench.view?.workers ?? workbench.retainedWorkers;
  workbench.routerName = () => {
    const space = workbench.view?.overview?.value?.space ?? workbench.activeProject();
    return safeLabel(space?.session_name) || safeLabel(space?.display_name) || (workbench.mockRouter ? '模拟 Agent' : 'Codex');
  };
  workbench.routerStatus = () => workbench.view?.overview?.value?.router_activity_state ?? 'offline';
  workbench.list = key => workbench.view?.[key]?.state === 'ready' ? workbench.view[key].value : [];
  workbench.selectedWorker = () => workbench.workerList().find(worker => worker.worker_id === workbench.route?.workerId);
  workbench.workerList = () => workbench.currentWorkers()?.state === 'ready' ? workbench.currentWorkers().value : [];
  workbench.nameOf = id => id && memberName(workbench.workerList().find(worker => worker.worker_id === id), id);
  workbench.announce = value => { workbench.$('announcement').textContent = value; };
  workbench.failure = (result, empty) => workbench.notice(result ? listState(result) : 'loading',
    result?.state === 'ready' ? empty : undefined);
  workbench.visibleView = () => workbench.route?.state === 'ready' && workbench.view;
  workbench.bottomScrollY = () => Math.max(0, (workbench.projectScroller?.scrollHeight ?? 0) - (workbench.projectScroller?.clientHeight ?? 0));
  workbench.hasPmoBottomContent = () => Boolean(workbench.visibleView() && (
    workbench.route.workerId && workbench.view.log?.state === 'ready' || workbench.list('log').length > 0 || workbench.list('approvals').length > 0 || workbench.approvals.forSpace(workbench.route.projectId).length > 0 ||
    workbench.pmoDeliveriesForSpace(workbench.route.projectId).length > 0
  ));
  workbench.defaultScrollY = tab => tab === 'pmo' && workbench.view?.overview?.state !== 'forbidden' && workbench.hasPmoBottomContent()
    ? workbench.bottomScrollY() : 0;
}
