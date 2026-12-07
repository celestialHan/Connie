import { gitHubAuthHint } from './conversation-cards.js';
import { completionNote, primaryTaskStates, taskColumns, taskGroups } from './domain.js';
import { taskReturnRoute } from './polling.js';
import { restoreFocus } from './render.js';

function artifactCard(workbench, asset) {
  return workbench.make('article', { class: 'artifact-item stack' },
    workbench.make('div', { class: 'row spread' },
      workbench.make('span', { class: 'mono' }, asset.artifact_id),
      asset.published ? workbench.badge('ready', '服务端已发布') : workbench.badge('unknown', '字节尚未发布')),
    workbench.facts([
      ['媒体类型', asset.type],
      ['字节数', Number.isFinite(asset.size) ? String(asset.size) : undefined],
      ['摘要', asset.hash, true],
    ]),
    workbench.text('当前仅提供元数据。正文与下载尚未接通。', 'muted'));
}

export function tasksView(workbench) {
  const dest = { ...workbench.base(), tab: 'tasks' };
  const source = workbench.view.tasks;
  if (source?.state !== 'ready') return workbench.failure(source);
  const groups = { queued: [], active: [], finished: [] };
  for (const task of source.value) groups[taskGroups.get(task.state) ?? 'active'].push(task);
  return workbench.make('section', { class: 'task-board', 'aria-label': '任务看板' },
    taskColumns.map(([key, label]) => workbench.make('section', { class: 'task-column', 'data-group': key, 'aria-label': label },
      workbench.make('header', { class: 'row task-column-heading' },
        workbench.make('h2', { class: 'task-column-label' }, label),
        workbench.make('span', { class: 'muted', 'aria-label': groups[key].length + ' 项任务' }, String(groups[key].length))),
      groups[key].map(task => workbench.routeLink([
        workbench.make('span', { class: 'task-card-name' }, task.title || task.instruction),
        !primaryTaskStates.has(task.state) && workbench.badge(task.state, task.state === 'unknown' ? '状态待核实' : undefined),
        task.cancel_requested && key !== 'finished' && workbench.badge('pending', '已请求取消'),
      ], { ...dest, item: task.task_id }, {
        class: 'task-card', title: task.instruction, 'aria-current': task.task_id === workbench.route.item ? 'page' : undefined,
      })))));
}

export function renderTaskDrawer(workbench) {
  const key = workbench.route?.state === 'ready' && workbench.route.tab === 'tasks' && workbench.route.item &&
    workbench.view?.overview?.state !== 'forbidden' ? workbench.viewKey(workbench.route) : undefined;
  if (!key) {
    if (workbench.renderedTaskDrawer !== undefined) workbench.taskDrawerContent.replaceChildren();
    workbench.drawerItem = workbench.renderedTaskDrawer = undefined;
    if (workbench.taskDrawer.open) workbench.taskDrawer.close();
    return;
  }
  const item = workbench.view?.task?.value;
  const detail = item?.task;
  const worker = detail && workbench.nameOf(detail.worker_id);
  const note = detail && completionNote(detail);
  const snapshot = JSON.stringify([key, workbench.route.from, workbench.route.fromWorkerId, workbench.currentWorkers(), workbench.view?.task, worker]);
  if (snapshot !== workbench.renderedTaskDrawer) {
    const y = workbench.drawerItem === key ? workbench.taskDrawerContent.scrollTop : 0;
    const active = document.activeElement;
    const backTarget = taskReturnRoute(workbench);
    workbench.taskDrawerContent.replaceChildren(...[
      backTarget.tab === 'pmo' && workbench.make('div', {}, workbench.back(backTarget)),
      detail ? workbench.card(
      workbench.make('div', { class: 'row' }, workbench.badge(detail.state)),
      workbench.text(detail.instruction),
      workbench.facts([
        ['任务', detail.task_id, true],
        ['成员', worker],
        ['派发时间', workbench.date(detail.created_at)],
        ['开始时间', workbench.date(detail.started_at)],
        ['结束时间', workbench.date(detail.finished_at)],
        ['结果回传', workbench.date(detail.result_at)],
        ['排队', detail.queued ? '等待领取' : undefined],
        ['取消请求', detail.cancel_requested ? '已请求' : undefined],
      ]),
      detail.result_conflict && workbench.text('结果摘要与执行停止证据的终态不一致。', 'muted'),
      note && workbench.text(note, 'muted'),
      item.result?.summary && workbench.text(item.result.summary),
      gitHubAuthHint(workbench, item.result?.summary),
      workbench.make('h3', {}, '关联产物'),
      item.artifacts.length
        ? workbench.make('div', { class: 'stack' }, item.artifacts.map(artifactCard.bind(null, workbench)))
        : workbench.text('暂无关联产物。', 'muted'))
      : workbench.failure(workbench.view?.task),
    ].filter(Boolean));
    restoreFocus(workbench, workbench.taskDrawerContent, active);
    workbench.taskDrawerContent.scrollTop = y;
    workbench.drawerItem = key;
    workbench.renderedTaskDrawer = snapshot;
  }
  if (!workbench.taskDrawer.open) {
    workbench.taskDrawer.showModal();
    workbench.taskDrawerClose.focus({ preventScroll: true });
  }
}
