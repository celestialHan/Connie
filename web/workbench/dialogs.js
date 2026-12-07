import { createSpaceErrorMessage, notices, themeOptions } from './constants.js';
import { memberListNodes, selectTheme } from './members.js';
import { navigate, whileWriting } from './polling.js';
import { resolveTheme } from './preferences.js';
import { render, restoreFocus } from './render.js';
import { routeHash, workbenchHash } from './routing.js';
import { sessionPickerContent, showLayer } from './session-picker.js';

export function listenToDialog(workbench) {
  workbench.layer.addEventListener('close', () => {
    workbench.sessionPicker?.controller.abort();
    workbench.sessionPicker = undefined;
    workbench.memberEdit = undefined;
    workbench.memberGroupRefs.drawer.clear();
    workbench.$('layer-content').replaceChildren();
    workbench.renderedLayer = undefined;
    workbench.$('close').disabled = false;
    if (workbench.createForm.state !== 'submitting' && workbench.createForm.state !== 'unknown') {
      workbench.createForm.state = 'idle';
      workbench.createForm.message = '';
      workbench.createForm.body = undefined;
    }
    workbench.opener?.setAttribute('aria-expanded', 'false');
    let returnTarget = workbench.opener;
    const key = returnTarget?.dataset?.focus;
    const root = key === 'attach-session:rail' || key?.startsWith('member:') ? workbench.$('members') : workbench.main;
    if (key === 'attach-session:drawer') returnTarget = workbench.$('menu');
    else if (key && !root.contains(returnTarget)) {
      returnTarget = [...root.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === key && !node.disabled) ?? null;
    }
    if (returnTarget && returnTarget !== workbench.opener) returnTarget.setAttribute('aria-expanded', 'false');
    if (returnTarget && !returnTarget.hidden) returnTarget.focus();
    else workbench.main.focus({ preventScroll: true });
  });
  const layerSubmitting = () => workbench.layer.dataset.mode === 'delete' && workbench.deletion?.state === 'submitting' ||
    workbench.layer.dataset.mode === 'attach' && workbench.sessionPicker?.state === 'submitting' ||
    workbench.layer.dataset.mode === 'member' && workbench.memberEdit?.pending;
  const dismissLayer = () => {
    if (layerSubmitting()) return;
    if (workbench.layer.dataset.mode === 'member') closeMemberLayer(workbench);
    else workbench.layer.close();
  };
  workbench.layer.addEventListener('cancel', event => {
    event.preventDefault();
    dismissLayer();
  });
  workbench.layer.addEventListener('click', event => { if (event.target === workbench.layer) dismissLayer(); });
  workbench.$('close').addEventListener('click', dismissLayer);
}

export function fillLayer(workbench, mode) {
  const content = workbench.$('layer-content');
  const snapshot = JSON.stringify(
    mode === 'create'
      ? [mode, workbench.createForm.state, workbench.createForm.message]
      : mode === 'member' ? [mode, workbench.memberEdit?.id, workbench.memberEdit?.action, workbench.memberEdit?.pending, workbench.memberEdit?.message]
      : mode === 'delete' ? [mode, workbench.deletion?.id, workbench.deletion?.state, workbench.deletion?.message]
      : mode === 'attach' ? [mode, workbench.sessionPicker?.id, workbench.sessionPicker?.state, workbench.sessionPicker?.tool]
      : [
        mode,
        workbench.route,
        mode === 'nav' ? [workbench.route.tab, workbench.route.workerId, workbench.route.invalidWorker, workbench.mockRouter,
          workbench.view?.overview?.state, workbench.routerStatus(), workbench.routerName(), workbench.currentWorkers()]
          : mode === 'appearance' ? [workbench.themePreference, resolveTheme(workbench.themePreference, Boolean(workbench.colorSchemeQuery?.matches))]
            : workbench.projects,
      ],
  );
  if (workbench.layer.open && workbench.renderedLayer === snapshot) return;
  workbench.renderedLayer = snapshot;
  const scroll = [workbench.layer.scrollLeft, workbench.layer.scrollTop];
  const active = content.contains(document.activeElement) ? document.activeElement : null;
  if (mode === 'nav') {
    content.replaceChildren(...(workbench.route?.state === 'ready'
      ? memberListNodes(workbench, 'drawer')
      : [workbench.text('请选择可访问的项目。')]));
  } else if (mode === 'appearance') {
    content.replaceChildren(workbench.make('div', { class: 'stack appearance-options', role: 'radiogroup', 'aria-label': '外观' },
      themeOptions.map(([value, label]) => {
        const selected = workbench.themePreference === value;
        return workbench.button([
          workbench.make('span', {}, label),
          workbench.make('span', { class: 'appearance-check', 'aria-hidden': 'true' }, selected ? workbench.icon('check', 18) : null),
        ], () => selectTheme(workbench, value, label), {
          class: 'action list-link appearance-option',
          role: 'radio',
          'aria-checked': String(selected),
          'data-theme-option': value,
          'data-focus': 'theme:' + value,
        });
      })));
  } else if (mode === 'create') {
    const submitting = workbench.createForm.state === 'submitting';
    const field = workbench.make('input', {
      type: 'text',
      id: 'create-project-name',
      name: 'name',
      required: true,
      readonly: submitting,
      'data-focus': 'create-name',
      value: workbench.createForm.draft,
    });
    field.readOnly = submitting;
    field.addEventListener('input', () => { workbench.createForm.draft = field.value; });
    const submit = workbench.make('button', {
      type: 'submit',
      class: 'primary',
      'data-focus': 'create-submit',
      disabled: submitting,
    }, '创建项目');
    submit.disabled = submitting;
    const form = workbench.make('form', {
      class: 'stack create-form',
      on: { submit: event => void submitCreateProject(workbench, event, field) },
    },
      workbench.make('label', { class: 'row', for: 'create-project-name' }, '项目名称', field),
      workbench.createForm.message && workbench.make('p', { class: 'callout create-status', role: 'alert' }, workbench.createForm.message),
      submitting && workbench.text('正在提交…', 'muted'),
      workbench.make('div', { class: 'row form-actions' }, submit));
    content.replaceChildren(form);
  } else if (mode === 'member') {
    content.replaceChildren(memberEditForm(workbench));
  } else if (mode === 'delete') {
    const pending = workbench.deletion.state === 'submitting';
    workbench.$('close').disabled = pending;
    content.replaceChildren(...[
      workbench.make('p', { class: 'prose' }, `确定删除「${workbench.projectList().find(project => project.project_id === workbench.deletion.id)?.name ?? workbench.deletion.id}」？项目及其会话和任务记录将无法再访问。`),
      workbench.deletion.message && workbench.make('p', { class: 'callout create-status', role: 'alert' }, workbench.deletion.message),
      pending && workbench.text('正在删除…', 'muted'),
      workbench.make('div', { class: 'row form-actions' },
        workbench.button('取消', () => workbench.layer.close(), { 'data-focus': 'delete-cancel', disabled: pending }),
        workbench.button('确认删除', submitDeleteProject.bind(null, workbench), { class: 'danger', 'data-focus': 'delete-confirm', disabled: pending })),
    ].filter(Boolean));
  } else if (mode === 'attach') {
    workbench.$('close').disabled = workbench.sessionPicker.state === 'submitting';
    content.replaceChildren(sessionPickerContent(workbench, workbench.sessionPicker));
  } else {
    content.replaceChildren(
      workbench.facts([['当前源站', workbench.serverId, true], ['项目读取', workbench.projects?.state === 'ready' ? '已连接' : notices[workbench.projects?.state ?? 'loading']]]),
      workbench.text('启动状态会自动更新。消息和回复保存在会话中。产物仅显示元数据，下载尚未接通。'),
      workbench.text('观察页使用独立认证。'), workbench.make('a', { class: 'action', href: '/observe/', 'data-focus': 'observe' }, '打开观察页'));
  }
  restoreFocus(workbench, content, active);
  [workbench.layer.scrollLeft, workbench.layer.scrollTop] = scroll;
}


export async function submitCreateProject(workbench, event, field) {
  event.preventDefault();
  if (workbench.createForm.state === 'submitting') return;
  const name = field.value.trim();
  if (!name) {
    workbench.createForm.state = 'invalid';
    workbench.createForm.message = '请输入项目名称。';
    if (workbench.layer.open && workbench.layer.dataset.mode === 'create') {
      fillLayer(workbench, 'create');
      [...workbench.$('layer-content').querySelectorAll('[data-focus]')]
        .find(node => node.dataset.focus === 'create-name')?.focus();
    }
    workbench.announce(workbench.createForm.message);
    return;
  }
  const body = workbench.createForm.body && workbench.createForm.state === 'unknown' && workbench.createForm.body.name === name
    ? workbench.createForm.body
    : { request_id: crypto.randomUUID(), name };
  workbench.createForm.state = 'submitting';
  workbench.createForm.message = '';
  workbench.createForm.body = body;
  if (workbench.layer.open && workbench.layer.dataset.mode === 'create') fillLayer(workbench, 'create');

  const result = await whileWriting(workbench, async () => {
    const created = await workbench.api.createSpace(body);
    if (created.state !== 'ready') return { created };
    const refreshed = await workbench.api.spaces();
    return { created, refreshed };
  });

  if (result.created.state !== 'ready') {
    workbench.createForm.state = result.created.state;
    workbench.createForm.message = createSpaceErrorMessage(result.created);
    if (workbench.layer.open && workbench.layer.dataset.mode === 'create') fillLayer(workbench, 'create');
    workbench.announce(workbench.createForm.message);
    return;
  }

  const createdSpace = result.created.value;
  const baseSpaces = result.refreshed?.state === 'ready' ? result.refreshed.value : workbench.projectList();
  const mergedSpaces = baseSpaces.some(item => item.project_id === createdSpace.project_id)
    ? baseSpaces
    : [...baseSpaces, createdSpace];
  workbench.projects = { state: 'ready', value: mergedSpaces };

  workbench.createForm.draft = '';
  workbench.createForm.state = 'idle';
  workbench.createForm.message = '';
  workbench.createForm.body = undefined;

  const targetHash = routeHash({ serverId: workbench.serverId, projectId: createdSpace.project_id, tab: 'pmo' });
  workbench.clearTimer(workbench.welcomeTimer);
  workbench.welcomeTimer = undefined;
  workbench.pendingWelcomeProject = createdSpace.project_id;
  workbench.positions.delete(targetHash);
  workbench.announce('项目已创建。');
  if (workbench.layer.open) workbench.layer.close();
  let pushed = false;
  if (typeof globalThis.history?.pushState === 'function') {
    try {
      globalThis.history.pushState(null, '', targetHash);
      pushed = true;
    } catch { /* fallback to location.hash */ }
  }
  if (!pushed) location.hash = targetHash;
  await navigate(workbench, { focus: true });
}

export async function submitDeleteProject(workbench) {
  const current = workbench.deletion;
  if (!current || current.state === 'submitting' || workbench.route?.projectId !== current.id) return;
  current.requestId ??= crypto.randomUUID();
  current.state = 'submitting';
  current.message = '';
  fillLayer(workbench, 'delete');
  const result = await whileWriting(workbench, () => workbench.api.deleteSpace(current.id, { request_id: current.requestId }));
  if (workbench.deletion !== current) return;
  if (result.state !== 'ready') {
    current.state = 'failed';
    current.message = result.state === 'not_ready'
      ? '项目仍有执行中的任务或 Worker 正在启动。请等待结束后再删除。'
      : result.state === 'unknown' ? notices.unknown
        : result.state === 'forbidden' ? '当前用户无法删除此项目。'
          : '删除失败，请重试。';
    if (workbench.layer.open && workbench.layer.dataset.mode === 'delete') fillLayer(workbench, 'delete');
    workbench.announce(current.message);
    return;
  }

  workbench.projects = { state: 'ready', value: workbench.projectList().filter(project => project.project_id !== current.id) };
  workbench.imDrafts.delete(current.id);
  workbench.deletion = undefined;
  if (workbench.layer.open && workbench.layer.dataset.mode === 'delete') workbench.layer.close();
  workbench.announce('项目已删除。');
  if (workbench.route?.projectId !== current.id) {
    render(workbench);
    return;
  }
  if (typeof globalThis.history?.replaceState === 'function') globalThis.history.replaceState(null, '', workbenchHash);
  else location.hash = workbenchHash;
  await navigate(workbench, { focus: true });
}

export function closeMemberLayer(workbench) {
  const current = workbench.memberEdit;
  workbench.memberEdit = undefined;
  if (current?.fromNav && !workbench.wideScreen?.matches && workbench.route?.projectId === current.project) {
    const trigger = workbench.opener;
    workbench.$('close').disabled = false;
    showLayer(workbench, 'nav', workbench.$('menu'));
    restoreFocus(workbench, workbench.$('layer-content'), trigger);
    if (!workbench.$('layer-content').contains(document.activeElement)) workbench.$('close').focus();
  } else {
    workbench.layer.close();
  }
}

async function submitMemberEdit(workbench, event) {
  event.preventDefault();
  const current = workbench.memberEdit;
  if (!current || current.pending || workbench.route?.projectId !== current.project) return;
  const renaming = current.action === 'rename';
  const name = current.draft.normalize('NFC').replace(/^ +| +$/g, '');
  if (renaming && (!/^[\p{L}\p{M}\p{N} ._·()-]+$/u.test(name) || [...name].length > 64 || new TextEncoder().encode(name).length > 256)) {
    current.message = '请输入 1 至 64 个字符的名称，可使用文字、数字、空格和 -_.·()。';
    fillLayer(workbench, 'member');
    return;
  }
  current.requestId ??= crypto.randomUUID();
  const body = { request_id: current.requestId, ...(renaming && { session_name: name }) };
  current.pending = true;
  current.message = '';
  fillLayer(workbench, 'member');
  const result = await whileWriting(workbench, () => {
    if (!current.id) return workbench.api.renameRouter(current.project, body);
    return renaming ? workbench.api.renameWorker(current.project, current.id, body)
      : workbench.api.deleteWorker(current.project, current.id, body);
  });
  if (workbench.memberEdit !== current || workbench.route?.projectId !== current.project || !workbench.layer.open) return;
  current.pending = false;
  if (result.state !== 'ready') {
    current.message = result.state === 'not_ready' ? '成员仍有执行中的任务或正在启动，请稍后重试。'
      : result.code === 'invalid_display_name' ? '此名称不可用，请修改后重试。'
        : result.state === 'forbidden' ? '当前用户无法操作此成员。'
          : result.state === 'unknown' ? notices.unknown : '操作失败，请重试。';
    fillLayer(workbench, 'member');
    workbench.announce(current.message);
    return;
  }
  if (!current.id) {
    workbench.projects = { ...workbench.projects, value: workbench.projectList().map(project => project.project_id === current.project
      ? { ...project, ...result.value } : project) };
    if (workbench.view?.overview?.state === 'ready') {
      workbench.view.overview = { ...workbench.view.overview, value: { ...workbench.view.overview.value,
        space: { ...workbench.view.overview.value.space, ...result.value } } };
    }
  } else {
    const workers = { state: 'ready', value: workbench.workerList().flatMap(worker =>
      worker.worker_id !== current.id ? [worker] : renaming ? [result.value] : []) };
    workbench.retainedWorkers = workers;
    if (workbench.view) workbench.view = { ...workbench.view, workers };
  }
  render(workbench);
  closeMemberLayer(workbench);
  workbench.announce(renaming ? '成员已改名。' : '成员已删除。');
}

export function memberEditForm(workbench) {
  const { action, pending, message, draft, name } = workbench.memberEdit;
  const renaming = action === 'rename';
  const field = workbench.make('input', {
    id: 'worker-name', name: 'session_name', required: true, readonly: pending,
    value: draft, 'data-focus': 'worker-name', 'aria-describedby': 'worker-name-hint',
  });
  field.addEventListener('input', () => {
    workbench.memberEdit.draft = field.value;
    workbench.memberEdit.requestId = undefined;
  });
  workbench.$('close').disabled = Boolean(pending);
  return workbench.make('form', { class: 'stack create-form', on: { submit: event => void submitMemberEdit(workbench, event) } },
    renaming ? [
      workbench.make('label', { class: 'stack', for: 'worker-name' }, '成员名称', field),
      workbench.make('p', { id: 'worker-name-hint', class: 'muted' }, '最多 64 个字符'),
    ] : workbench.make('p', { class: 'prose' }, `确定从项目删除「${name}」？`),
    message && workbench.make('p', { class: 'callout create-status', role: 'alert' }, message),
    pending && workbench.text('正在提交…', 'muted'),
    workbench.make('div', { class: 'row form-actions' },
      workbench.button('取消', closeMemberLayer.bind(null, workbench), { 'data-focus': 'worker-cancel', disabled: pending }),
      workbench.make('button', { type: 'submit', class: renaming ? 'primary' : 'danger',
        'data-focus': 'worker-submit', disabled: pending }, renaming ? '保存' : '确认删除')));
}
