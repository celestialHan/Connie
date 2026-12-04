const tabs = ['pmo', 'tasks', 'settings'];
const routerWelcomeDelay = 1000;
const labels = { pmo: '会话', tasks: '任务', settings: '设置' };
const workbenchHash = '#/workbench';
const validID = value => typeof value === 'string' && value !== '.' && value !== '..' &&
  // biome-ignore lint/suspicious/noControlCharactersInRegex: Reject literal control characters in IDs.
  value.length > 0 && new TextEncoder().encode(value).length <= 1024 && !/[\u0000-\u001f\u007f]/u.test(value);
const esc = encodeURIComponent;
const workerUnavailable = '该 Worker 不可用，已返回 Router';
const directWorker = data => [data.worker_id, data.task?.worker_id].find(validID);
const approvalEntry = entry => (entry.kind === 'spawn_requested' || entry.kind === 'spawn') &&
  entry.data.auto_approved !== true && validID(entry.data.spawn_id);

export function routeHash({ projectId, tab = 'pmo', item, workerId }) {
  const targetTab = tabs.includes(tab) ? tab : 'pmo';
  const base = '#/p/' + esc(projectId);
  if (targetTab === 'pmo') return workerId ? base + '/w/' + esc(workerId) : base;
  if (targetTab === 'tasks' && item) return base + '/tasks/' + esc(item);
  return base + '/' + targetTab;
}

export function routeState(route) {
  return route?.tab === 'tasks' && route.item && route.from === 'pmo'
    ? { from: 'pmo', projectId: route.projectId, item: route.item,
      ...(validID(route.fromWorkerId) && { worker_id: route.fromWorkerId }) }
    : null;
}

const readHistoryFrom = (historyState, projectId, item) =>
  historyState && typeof historyState === 'object' &&
  historyState.from === 'pmo' &&
  historyState.projectId === projectId &&
  historyState.item === item
    ? 'pmo'
    : undefined;

export function parseRoute(hash, serverId, projects, historyState) {
  if (hash === workbenchHash) return { state: 'home' };
  const first = projects[0]?.project_id;
  if (!hash || hash === '#') return first ? { state: 'ready', serverId, projectId: first, tab: 'pmo', warnings: [] } : { state: 'empty' };
  const [, serverPart, projectPart, rest = '', raw = ''] =
    hash.match(/^#(?:\/s\/([^/?#]+))?\/p\/([^/?#]+)((?:\/[^/?#]+)*)(?:\?([^#]*))?$/) ?? [];
  if (!projectPart) return { state: 'invalid' };
  let server, project;
  try {
    project = decodeURIComponent(projectPart);
    if (serverPart !== undefined) server = decodeURIComponent(serverPart);
  } catch { return { state: 'invalid' }; }
  if ((serverPart !== undefined && server !== serverId) || !projects.some(p => p.project_id === project)) {
    return { state: 'unavailable' };
  }
  const segments = rest ? rest.slice(1).split('/') : [];
  const params = new URLSearchParams(raw);
  const warnings = [];
  const single = name => params.getAll(name).length === 1 ? params.get(name) : null;
  const result = { state: 'ready', serverId, projectId: project, tab: 'pmo' };

  const applyQueryFrom = () => {
    if (!params.has('from') && !params.has('fromItem')) return;
    const from = single('from');
    if (result.item && from === 'pmo' && !params.has('fromItem')) {
      result.from = 'pmo';
    } else {
      warnings.push('返回来源无效，可返回任务列表。');
    }
  };

  if (segments[0] === 'tab') {
    if (segments.length > 2) return { state: 'invalid' };
    const tabPart = segments[1];
    if (tabPart === 'pmo') {
      result.tab = 'pmo';
      if (params.has('item') || params.has('from') || params.has('view') || params.has('fromItem')) {
        warnings.push('参数无效，已打开「会话」。');
      }
    } else if (tabPart === 'tasks') {
      result.tab = 'tasks';
      if (params.has('item')) {
        const item = single('item');
        if (validID(item)) result.item = item;
        else warnings.push('条目地址无效，已显示任务列表。');
      }
      applyQueryFrom();
    } else if (tabPart === 'settings') {
      result.tab = 'settings';
      if (raw) warnings.push('参数无效，已打开「设置」。');
    } else if (tabPart === 'router') {
      if (params.has('view')) {
        if (single('view') === 'tasks') {
          result.tab = 'tasks';
          if (params.has('item')) {
            const item = single('item');
            if (validID(item)) result.item = item;
            else warnings.push('条目地址无效，已显示任务列表。');
          }
        } else {
          warnings.push('视图参数无效，已打开「会话」。');
        }
      } else if (!params.has('item') && params.has('goal')) {
        const goal = single('goal');
        if (validID(goal)) Object.assign(result, { tab: 'tasks', item: goal });
        else warnings.push('旧任务地址无效，已打开「会话」。');
      }
    } else if (tabPart === 'members' || tabPart === 'library') {
      warnings.push('旧视图地址已调整，已打开「会话」。');
    } else {
      warnings.push('视图地址无效，已打开「会话」。');
    }
  } else if (segments.length === 0) {
    result.tab = 'pmo';
    if (params.has('item') || params.has('from') || params.has('view') || params.has('fromItem')) {
      warnings.push('参数无效，已打开「会话」。');
    }
  } else if (segments[0] === 'w') {
    if (segments.length > 2) return { state: 'invalid' };
    let worker;
    try { worker = segments[1] && decodeURIComponent(segments[1]); }
    catch { worker = undefined; }
    if (validID(worker)) result.workerId = worker;
    else result.invalidWorker = true;
  } else if (segments[0] === 'tasks') {
    if (segments.length > 2) return { state: 'invalid' };
    result.tab = 'tasks';
    if (segments.length === 2) {
      let item = null;
      try { item = decodeURIComponent(segments[1]); }
      catch { item = null; }
      if (validID(item)) result.item = item;
      else warnings.push('条目地址无效，已显示任务列表。');
      if (params.has('item')) warnings.push('参数无效，已打开「任务」。');
      applyQueryFrom();
    } else {
      if (params.has('item')) {
        const item = single('item');
        if (validID(item)) {
          result.item = item;
        } else {
          warnings.push('条目地址无效，已显示任务列表。');
        }
      }
      applyQueryFrom();
    }
  } else if (segments[0] === 'settings') {
    if (segments.length > 1) return { state: 'invalid' };
    result.tab = 'settings';
    if (raw) warnings.push('参数无效，已打开「设置」。');
  } else if (segments.length === 1) {
    warnings.push('视图地址无效，已打开「会话」。');
  } else {
    return { state: 'invalid' };
  }

  if (result.tab === 'tasks' && result.item && !result.from && !params.has('from') && !params.has('fromItem')) {
    const historyFrom = readHistoryFrom(historyState, project, result.item);
    if (historyFrom) {
      result.from = historyFrom;
      if (validID(historyState.worker_id)) result.fromWorkerId = historyState.worker_id;
    }
  }

  if (!result.invalidWorker && hash !== routeHash(result)) result.canonical = true;

  return { ...result, warnings };
}

export function returnRoute(route, validSources = ['pmo']) {
  const { serverId, projectId, tab, item, from } = route;
  const scope = serverId !== undefined ? { serverId, projectId } : { projectId };
  const base = { ...scope, tab: tab === 'tasks' ? 'tasks' : 'pmo' };
  const allowed = typeof validSources === 'boolean'
    ? validSources && from === 'pmo'
    : Array.isArray(validSources) && from === 'pmo' && validSources.includes(from);
  if (base.tab === 'tasks' && item && allowed) {
    return { ...scope, tab: 'pmo', ...(route.fromWorkerId && { workerId: route.fromWorkerId }) };
  }
  return base;
}

export function requestGate() {
  let last = 0, controller;
  return {
    begin() {
      controller?.abort();
      controller = new AbortController();
      const sequence = ++last;
      return { signal: controller.signal, current: () => sequence === last };
    },
    cancel() { ++last; controller?.abort(); },
  };
}

const spaceFields = ['space_id', 'project_id', 'name', 'state', 'summary', 'session_name', 'display_name', 'auto_approve_spawn'];
const taskFields = ['task_id', 'space_id', 'worker_id', 'title', 'instruction', 'state', 'queued', 'cancel_requested',
  'result_received', 'execution_stopped', 'result_conflict', 'execution_mode', 'completion_basis', 'self_reported_finished',
  'created_at', 'started_at', 'finished_at', 'result_at'];
const taskColumns = [['queued', '待执行'], ['active', '进行中'], ['finished', '已结束']];
const taskGroups = new Map([
  ['accepted', 'queued'], ['running', 'active'], ['unknown', 'active'],
  ['succeeded', 'finished'], ['failed', 'finished'], ['cancelled', 'finished'],
]);
const primaryTaskStates = new Set(['accepted', 'running', 'succeeded']);
const workerFields = ['session_name', 'display_name', 'worker_id', 'space_id', 'tool', 'state', 'activity_state', 'activity_reason', 'attach_mode', 'last_seen_at', 'role'];
const agentLogos = new Map([['codex', 'codex.svg'], ['claude_code', 'claude.svg'], ['trae', 'trae.svg']]);
const safeLabel = value => typeof value === 'string' && value.trim() && !/[a-f0-9]{64}/i.test(value) ? value.trim() : '';

export const memberStatus = worker => worker?.activity_state === 'online' ? 'online' : 'offline';
export const memberAgent = worker => {
  if (worker?.tool === 'codex') return 'Codex';
  if (worker?.tool === 'claude_code') return 'Claude Code';
  if (worker?.tool === 'trae') return 'TRAE CLI';
  return safeLabel(worker?.tool) || '未知';
};
export const memberUser = worker => {
  const session = safeLabel(worker?.session_name);
  const display = safeLabel(worker?.display_name);
  if (session && display && display !== session) return display;
  return '未知';
};
export function memberGroups(workers) {
  const grouped = new Map();
  for (const worker of workers) {
    const key = memberUser(worker);
    const bucket = grouped.get(key);
    if (bucket) bucket.push(worker);
    else grouped.set(key, [worker]);
  }
  const ordered = [];
  let unknown;
  for (const [key, items] of grouped) {
    const group = { key, label: key === '未知' ? '未知用户' : key, workers: items };
    if (key === '未知') unknown = group;
    else ordered.push(group);
  }
  if (unknown) ordered.push(unknown);
  return ordered;
}
export const themeStorageKey = 'connie-workbench-theme';
export const normalizeTheme = value => ['light', 'dark', 'system'].includes(value) ? value : 'system';
export const resolveTheme = (preference, prefersDark = false) => {
  const mode = normalizeTheme(preference);
  return mode === 'system' ? (prefersDark ? 'dark' : 'light') : mode;
};
export const railWidthStorageKey = 'connie-workbench-rail-width';
export const railDefaultWidth = 272;
export const railCompactDefaultWidth = 240;
export const railCollapsedWidth = 52;
export const railMinWidth = 180;
export const railMaxWidthCap = 560;
export const railMinMainWidth = 400;
export const railWidthStep = 4;
export const railKeyStep = 16;
export const railDefaultForViewport = viewportWidth =>
  Number.isFinite(viewportWidth) && viewportWidth > 0 && viewportWidth <= 950
    ? railCompactDefaultWidth
    : railDefaultWidth;
export const railMaxWidth = viewportWidth => {
  if (!Number.isFinite(viewportWidth) || viewportWidth <= 0) return railMaxWidthCap;
  const available = Math.min(railMaxWidthCap, viewportWidth - railMinMainWidth, Math.floor(viewportWidth * 0.5));
  return Math.max(railMinWidth, Math.floor(available / railWidthStep) * railWidthStep);
};
export const clampRailWidth = (value, viewportWidth) => {
  const max = railMaxWidth(viewportWidth);
  const raw = Number.isFinite(value) ? value : railDefaultForViewport(viewportWidth);
  const snapped = Math.round(raw / railWidthStep) * railWidthStep;
  return Math.max(railMinWidth, Math.min(max, snapped));
};
export const parseRailWidth = raw => {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!/^\d+(?:\.\d+)?$/.test(trimmed)) return null;
  const value = Number(trimmed);
  if (!Number.isFinite(value) || value < railMinWidth || value > railMaxWidthCap) return null;
  return clampRailWidth(value);
};
export const pinBottomThreshold = 48;
export const isPinnedToBottom = (scrollY, bottomY, threshold = pinBottomThreshold) =>
  Number.isFinite(scrollY) && Number.isFinite(bottomY) && bottomY - scrollY <= threshold;
export const completionNote = task => {
  if (task.completion_basis === 'self_report' && task.self_reported_finished) return '已结束（会话自报）';
  if (task.result_received && !task.execution_stopped) return '已收到结果摘要，等待执行停止证据。';
  if (task.execution_stopped && !task.result_received) return '执行已停止，等待结果摘要。';
};

const messageImageTypes = ['image/png', 'image/jpeg', 'image/gif', 'image/webp'];
const messageImageAccept = messageImageTypes.join(',');
const MiB = 1024 * 1024;
const emptyImageSelection = Object.freeze([]);
const messageImagePath = (space, message, image) =>
  '/spaces/' + esc(space) + '/messages/' + esc(message) + '/images/' + esc(image);
const clipboardImages = data => {
  const files = Array.from(data?.files ?? []);
  return files.length ? files : Array.from(data?.items ?? [])
    .filter(item => item.kind === 'file').map(item => item.getAsFile()).filter(Boolean);
};
function imageSelectionError(files) {
  if (files.some(file => !messageImageTypes.includes(file.type) || file.size === 0)) return '请选择 PNG、JPEG、GIF 或 WebP 图片。';
  if (files.length > 4) return '每条消息最多发送 4 张图片。';
  if (files.some(file => file.size > 4 * MiB)) return '单张图片不能超过 4 MiB。';
  if (files.reduce((total, file) => total + file.size, 0) > 8 * MiB) return '图片合计不能超过 8 MiB。';
  return '';
}

const artifactFields = ['artifact_id', 'task_id', 'hash', 'size', 'type', 'published'];
const spawnFields = ['spawn_id', 'space_id', 'daemon_id', 'role', 'cwd', 'tool', 'reason', 'state', 'expires_at', 'binding_hash', 'launch_state', 'worker_id', 'ticket_state'];
const eventFields = ['work_id', 'item_id', 'reply_id', 'message_id', 'space_id', 'created_at', 'text', 'images', 'question', 'worker_id', 'summary', 'instruction', 'reason', 'task_id', 'artifact_ids', 'spawn_id', 'session_name', 'delivery_id', 'delivery_state', 'delivery_reason', 'router_intro', 'auto_approved', 'sender_role', 'outcome', 'origin_channel', 'mentions'];
const isRouterWelcome = event => event.kind === 'reply' && event.data.router_intro === true;
const writes = ['images', 'work_id', 'worker_id', 'sender_role', 'message_id', 'reply_id', 'item_id', 'space_id', 'kind', 'text', 'created_at', 'delivery_id', 'delivery_state', 'mentions'];

export function readState(status) {
  if (status === 401 || status === 403) return 'forbidden';
  if ([405, 501].includes(status)) return 'unconnected';
  if (status === 404) return 'missing';
  if (status === 409) return 'conflict';
  if (status === 410) return 'expired';
  return 'failed';
}
const safeFailure = state => ({ state });
export const listState = result => result.state === 'ready' && !result.value.length ? 'empty' : result.state;

export function createAPI(fetcher = globalThis.fetch, timeout = () => AbortSignal.timeout(8000)) {
  function pick(value, fields) {
    if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error();
    const out = {};
    for (const key of fields) {
      const field = value[key];
      if (key === 'images') {
        if (Array.isArray(field)) out.images = field.filter(image => validID(image?.image_id) && messageImageTypes.includes(image.media_type))
          .map(image => pick(image, ['image_id', 'media_type', 'size', 'hash']));
      } else if (typeof field === 'string' || typeof field === 'boolean' || Number.isFinite(field)) out[key] = field;
      else if (key === 'artifact_ids' && Array.isArray(field)) {
        out[key] = field.filter(item => typeof item === 'string');
      } else if (key === 'mentions' && Array.isArray(field)) {
        out[key] = field.filter(item => validID(item?.worker_id)).map(({ worker_id }) => ({ worker_id }));
      }
    }
    return out;
  }
  const list = (value, field, project) => value[field].map(project);
  const project = fields => value => pick(value, fields);
  const listOf = (field, fields) => value => list(value, field, project(fields));
  async function request(path, projectValue, { signal, body, detail = false, readError = false, uncertainOnServerError = false } = {}) {
    const deadline = timeout();
    try {
      const response = await fetcher('/v1/collab/workbench' + path, {
        method: body ? 'POST' : 'GET', credentials: 'omit', redirect: 'error', cache: 'no-store',
        signal: signal ? AbortSignal.any([deadline, signal]) : deadline,
        ...(body instanceof FormData ? { body } : body && { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }),
      });
      if (!response.ok) {
        if (uncertainOnServerError && response.status >= 500) return safeFailure('unknown');
        const baseState = response.status === 404 && !detail ? 'unconnected' : readState(response.status);
        if (!readError) return safeFailure(baseState);
        let errorBody;
        try { errorBody = await response.json(); }
        catch { errorBody = null; }
        const isObject = Boolean(errorBody && typeof errorBody === 'object' && !Array.isArray(errorBody));
        const code = isObject && typeof errorBody.code === 'string' && errorBody.code.trim() ? errorBody.code.trim() : undefined;
        const message = isObject && typeof errorBody.message === 'string' && errorBody.message.trim() ? errorBody.message.trim() : undefined;
        const state = response.status === 409 && code === 'not_ready' ? 'not_ready' : baseState;
        return {
          state,
          ...(code ? { code } : {}),
          ...(message ? { message } : {}),
        };
      }
      return { state: 'ready', value: projectValue(await response.json()) };
    } catch {
      if (signal?.aborted) return safeFailure('cancelled');
      return safeFailure(body ? 'unknown' : 'failed');
    }
  }
  const space = id => '/spaces/' + esc(id);
  const worker = (id, key) => space(id) + '/workers/' + esc(key);
  const log = value => list(value, 'items', entry => {
    const data = pick(entry.data, eventFields);
    if (entry.data.task) data.task = pick(entry.data.task, taskFields);
    return { ...pick(entry, ['cursor', 'kind', 'seq']), data };
  });
  const im = value => ({
    channels: listOf('channels', ['id', 'display_name', 'chat_hint', 'sender_hint', 'reactions'])(value),
    bots: listOf('bots', ['provider', 'id', 'display_name'])(value),
    binding: value.binding ? {
      ...pick(value.binding, ['provider', 'bot_id', 'chat_id', 'chat_name', 'disable_reactions']),
      allowed_senders: pick(value.binding.allowed_senders, Object.keys(value.binding.allowed_senders)),
    } : null,
  });
  return Object.freeze({
    spaces: signal => request('/spaces', listOf('items', spaceFields), { signal }),
    createSpace: ({ request_id, name }) => request('/spaces', value => {
      const created = pick(value, spaceFields);
      if (!validID(created.project_id) || typeof created.name !== 'string' || !created.name.trim()) throw new Error();
      return created;
    }, { body: { request_id, name }, readError: true }),
    renameSpace: (id, { request_id, name }) => request(space(id) + '/rename', value => {
      if (value?.project_id !== id || typeof value.name !== 'string' || !value.name.trim()) throw new Error();
      return pick(value, ['project_id', 'name']);
    }, { body: { request_id, name }, detail: true, readError: true }),
    deleteSpace: (id, { request_id }) => request(space(id) + '/delete', value => {
      if (value?.space_id !== id || value.deleted !== true) throw new Error();
      return value.deleted;
    }, { body: { request_id }, readError: true }),
    localSessions: (id, requestId, signal) => request(space(id) + '/local-sessions',
      listOf('items', ['id', 'tool', 'title', 'directory', 'updated_at', 'availability']), { body: { request_id: requestId }, signal, readError: true }),
    attachLocalSession: (id, { request_id, session_id }) => request(space(id) + '/local-sessions/attach', value => {
      if (value?.session_id !== session_id || value.state !== 'attached' || !validID(value.worker_id)) throw new Error();
      return pick(value, ['session_id', 'worker_id', 'execution_eligible']);
    }, { body: { request_id, session_id }, readError: true }),
    renameRouter: (id, body) => request(space(id) + '/router/rename', value => {
      if (value?.project_id !== id || typeof value.session_name !== 'string') throw new Error();
      return pick(value, ['session_name', 'display_name']);
    }, { body, detail: true, readError: true }),
    renameWorker: (id, key, body) => request(worker(id, key) + '/rename', value => {
      if (value?.worker_id !== key || typeof value.session_name !== 'string') throw new Error();
      return pick(value, workerFields);
    }, { body, detail: true, readError: true }),
    deleteWorker: (id, key, body) => request(worker(id, key) + '/delete', value => {
      if (value?.worker_id !== key || value.deleted !== true) throw new Error();
      return value.deleted;
    }, { body, detail: true, readError: true }),
    overview: (id, signal) => request(space(id), value => ({
      space: pick(value.space, spaceFields), tasks: listOf('tasks', taskFields)(value),
      router_activity_state: value.router_activity_state === 'online' ? 'online' : 'offline',
    }), { signal, detail: true }),
    im: (id, signal) => request(space(id) + '/im', im, { signal, detail: true }),
    saveIM: (id, { request_id, provider, bot_id, chat_id, chat_name, allowed_senders, disable_reactions }) =>
      request(space(id) + '/im', im, { body: { request_id, provider, bot_id, chat_id, chat_name, allowed_senders, disable_reactions },
        readError: true, detail: true }),
    log: (id, signal, after = 0) => request(space(id) + '/log?after=' + String(after), log, { signal }),
    tasks: (id, signal) => request(space(id) + '/tasks', listOf('items', taskFields), { signal }),
    task: (id, task, signal) => request(space(id) + '/tasks/' + esc(task), value => ({
      task: pick(value.task, taskFields), artifacts: listOf('artifacts', artifactFields)(value),
      result: value.result ? pick(value.result, ['summary', 'artifact_ids']) : null,
    }), { signal, detail: true }),
    workers: (id, signal) => request(space(id) + '/workers', listOf('workers', workerFields), { signal }),
    artifacts: (id, signal) => request(space(id) + '/artifacts', listOf('artifacts', artifactFields), { signal }),
    approvals: signal => request('/approvals', listOf('items', spawnFields), { signal }),
    routerApproval: (id, signal) => request(space(id) + '/router/command-approval', value => ({
      pending: value.pending ? pick(value.pending, ['id', 'command', 'cwd', 'expires_at']) : null,
      workerPending: Array.isArray(value.worker_pending)
        ? value.worker_pending.map(request => pick(request, ['id', 'command', 'cwd', 'expires_at', 'worker_id', 'task_id'])) : [],
      sessionApprovalID: validID(value.session_approval_id) ? value.session_approval_id : null,
      workerSessionApprovals: Array.isArray(value.worker_session_approvals)
        ? value.worker_session_approvals.filter(grant => validID(grant?.id) && validID(grant.worker_id))
          .map(grant => pick(grant, ['id', 'worker_id'])) : [],
    }), { signal }),
    respondToRouterApproval: (id, body) => request(space(id) + '/router/command-approval', value => value,
      { body, detail: true, readError: true }),
    spawn: (id, spawn, signal) => request(space(id) + '/spawns/' + esc(spawn), project(spawnFields), { signal, detail: true }),
    decision: (spawn, body) => request('/approvals/' + esc(spawn), project(spawnFields),
      { body: pick(body, ['request_id', 'decision', 'binding_hash', 'auto_approve_spawn']), detail: true }),
    setSpawnAutoApproval: (id, enabled, request_id) => request(space(id) + '/spawn-auto-approval/' + (enabled ? 'enable' : 'disable'), value => {
      if (value?.space_id !== id || value.auto_approve_spawn !== enabled) throw new Error();
      return pick(value, ['space_id', 'auto_approve_spawn']);
    }, { body: { request_id } }),
    message: (id, { request_id, text, images, mentions }) => {
      const metadata = { request_id, text, ...(mentions?.length && { mentions }) };
      if (!images?.length) return request(space(id) + '/messages', project(writes), { body: metadata });
      const body = new FormData();
      body.append('message', JSON.stringify(metadata));
      for (const image of images) body.append('images', image);
      return request(space(id) + '/messages', project(writes), { body, readError: true });
    },
    workerMessage: (id, worker, { request_id, text }) => request(space(id) + '/workers/' + esc(worker) + '/messages', value => {
      const result = pick(value, writes);
      if (!validID(result.work_id) || result.space_id !== id || result.worker_id !== worker ||
          result.sender_role !== 'user' || result.kind !== 'message') throw new Error();
      return result;
    }, { body: { request_id, text }, detail: true, readError: true, uncertainOnServerError: true }),
    reply: (id, item, { request_id, text }) => request(space(id) + '/inbox/' + esc(item) + '/replies', project(writes),
      { body: { request_id, text }, detail: true }),
  });
}

export async function loadView(api, route, signal, routerApprovals = false) {
  const id = route.projectId;
  const jobs = {
    overview: api.overview(id, signal),
    workers: api.workers(id, signal),
  };
  if (routerApprovals && (route.tab === 'pmo' || route.tab === 'settings')) {
    jobs.routerApproval = api.routerApproval(id, signal);
  }
  if (route.tab === 'pmo') {
    Object.assign(jobs, { log: api.log(id, signal), approvals: api.approvals(signal) });
  } else if (route.tab === 'tasks') {
    jobs.tasks = api.tasks(id, signal);
    if (route.item) jobs.task = api.task(id, route.item, signal);
  } else if (route.tab === 'settings') {
    jobs.im = api.im(id, signal);
  }
  const entries = await Promise.all(Object.entries(jobs).map(async ([key, pending]) => [key, await pending]));
  const result = Object.fromEntries(entries);
  if (result.approvals?.state === 'ready') result.approvals.value = result.approvals.value.filter(spawn => spawn.space_id === id);
  return result;
}

export function associateConversationEvents(events, tasks = []) {
  const timeline = [...new Map(events.map(entry => [entry.cursor, entry])).values()].sort((a, b) => a.cursor - b.cursor);
  const taskWorkers = new Map();
  const questionWorkers = new Map();
  const workItems = new Map();
  const deliveryItems = new Map();
  const receipts = new Map();

  for (const task of tasks) if (validID(task.worker_id)) taskWorkers.set(task.task_id, task.worker_id);
  for (const { data } of timeline) {
    const task = data.task_id ?? data.task?.task_id;
    if (validID(task) && directWorker(data)) taskWorkers.set(task, directWorker(data));
  }
  const taskWorker = data => taskWorkers.get(data.task_id ?? data.task?.task_id);
  for (const { kind, data } of timeline) {
    if (kind === 'question') {
      const worker = directWorker(data) ?? taskWorker(data);
      if (worker) {
        for (const id of [data.work_id, data.item_id].filter(validID)) questionWorkers.set(id, worker);
      }
    }
  }
  const ownerOf = ({ kind, data }) => directWorker(data) ??
    (kind === 'reply' ? questionWorkers.get(data.item_id) : undefined) ??
    (kind !== 'delivery_receipt' ? taskWorker(data) : undefined);
  for (const entry of timeline) {
    if (entry.kind === 'delivery_receipt') continue;
    if (validID(entry.data.work_id)) workItems.set(entry.data.work_id, entry);
    if (validID(entry.data.delivery_id)) deliveryItems.set(entry.data.delivery_id, entry);
  }
  const receiptSource = data => deliveryItems.get(data.delivery_id) ?? workItems.get(data.work_id);
  for (const { kind, data } of timeline) {
    if (kind !== 'delivery_receipt' || !data.delivery_state) continue;
    const source = receiptSource(data);
    if (source && receipts.get(source)?.delivery_state !== 'read') receipts.set(source, data);
  }
  return timeline.map(entry => {
    const source = entry.kind === 'delivery_receipt' ? receiptSource(entry.data) : undefined;
    const workerId = ownerOf(entry) ?? (source && ownerOf(source));
    const receipt = receipts.get(entry);
    const data = receipt?.delivery_state && entry.data.delivery_state !== 'read'
      ? { ...entry.data, delivery_state: receipt.delivery_state, delivery_reason: receipt.delivery_reason }
      : entry.data;
    return { ...entry, data, workerId };
  });
}

export function memberName(worker, id = worker?.worker_id) {
  for (const name of [worker?.session_name, worker?.display_name]) {
    const clean = safeLabel(name);
    if (clean) return clean;
  }
  return typeof id === 'string' && /^[a-f0-9]{64}$/i.test(id) ? '成员 #' + id.slice(-6) : '成员';
}

export function mentionQuery(value, cursor = typeof value === 'string' ? value.length : 0) {
  if (typeof value !== 'string') return null;
  const caret = Math.max(0, Math.min(cursor, value.length));
  const before = value.slice(0, caret);
  const at = before.lastIndexOf('@');
  if (at < 0) return null;
  if (at > 0 && /\S/.test(before[at - 1])) return null;
  const query = before.slice(at + 1);
  if (/[\s@]/.test(query)) return null;
  let end = caret;
  while (end < value.length && !/[\s@]/.test(value[end])) end++;
  return { start: at, end, query };
}

export function mentionCandidates(workers, query = '') {
  const eligible = Array.isArray(workers) ? workers.filter(worker =>
    validID(worker?.worker_id) && !['router', 'user'].includes(worker.role),
  ) : [];
  const ordered = memberGroups(eligible).flatMap(group => group.workers);
  const needle = typeof query === 'string' ? query.trim().toLowerCase() : '';
  const items = ordered.map(worker => ({
    worker,
    name: memberName(worker),
    user: memberUser(worker),
    agent: memberAgent(worker),
    status: memberStatus(worker),
  }));
  if (!needle) return items;
  return items.filter(item =>
    item.name.toLowerCase().includes(needle) ||
    (item.user !== '未知' && item.user.toLowerCase().includes(needle)) ||
    (item.agent !== '未知' && item.agent.toLowerCase().includes(needle)),
  );
}

export function applyMention(value, match, label) {
  const before = value.slice(0, match.start);
  const after = value.slice(match.end);
  const hasSpaceAfter = after.startsWith(' ');
  const inserted = '@' + label + (hasSpaceAfter ? '' : ' ');
  return {
    value: before + inserted + after,
    cursor: before.length + inserted.length + (hasSpaceAfter ? 1 : 0),
  };
}

// Keep ranges outside the edit and drop metadata for any token changed by native input.
function editMentionTokens(tokens, start, end, insertedLength) {
  const delta = insertedLength - (end - start);
  return tokens.flatMap(token => {
    if (token.end <= start) return [token];
    if (token.start >= end) return [{ ...token, start: token.start + delta, end: token.end + delta }];
    return [];
  });
}

export function approvalPhase(spawn) {
  if (spawn.ticket_state === 'expired' || spawn.state === 'expired') return '已过期';
  if (spawn.state !== 'approved') return undefined;
  return ({
    started: '已启动', failed: '启动失败', claimed: '已认领，等待启动证据',
    not_started: '已批准，启动结果未知',
    unknown: '已批准，启动结果未知',
  })[spawn.launch_state] ?? '已批准，启动结果未知或未接通';
}

export function approvalMachine(api, id = () => globalThis.crypto.randomUUID()) {
  const records = new Map();
  const checks = new Map();
  let sequence = 0;
  const key = spawn => JSON.stringify([spawn.space_id, spawn.spawn_id]);
  const read = spawn => records.get(key(spawn));
  async function submit(spawn, decision, remember = false) {
    if (!['approve', 'reject'].includes(decision) || spawn.state !== 'pending' || spawn.ticket_state === 'expired') return;
    const record = read(spawn);
    if (['submitting', 'expired'].includes(record?.state) || record?.spawn.ticket_state === 'expired' || record?.spawn.state && record.spawn.state !== 'pending') return;
    if (record?.body && (!['unknown', 'failed'].includes(record.state) || record.body.decision !== decision ||
      record.body.binding_hash !== spawn.binding_hash)) return;
    const body = record?.body ?? { request_id: id(), decision, binding_hash: spawn.binding_hash,
      ...(decision === 'approve' && remember ? { auto_approve_spawn: true } : {}) };
    const pending = { body, spawn, state: 'submitting' };
    records.set(key(spawn), pending);
    const result = await api.decision(spawn.spawn_id, body);
    const latest = read(spawn);
    if (latest !== pending) return latest;
    const next = { body, spawn: result.value ?? spawn, state: result.state };
    records.set(key(spawn), next);
    return next;
  }
  async function verify(spawn, signal) {
    const prior = read(spawn);
    if (prior?.state === 'submitting') return prior;
    const spawnKey = key(spawn);
    const check = { sequence: ++sequence, signal };
    checks.set(spawnKey, check);
    try {
      const result = await api.spawn(spawn.space_id, spawn.spawn_id, signal);
      if (checks.get(spawnKey)?.sequence !== check.sequence || read(spawn) !== prior || signal?.aborted) return read(spawn);
      const value = result.value;
      const next = result.state === 'ready'
        ? { body: prior?.body, spawn: value, state: value.state === 'pending' && prior ? prior.state : 'ready' }
        : { ...prior, spawn: prior?.spawn ?? spawn, state: prior?.state ?? result.state, check: result.state };
      records.set(spawnKey, next);
      return next;
    } finally {
      if (checks.get(spawnKey) === check) checks.delete(spawnKey);
    }
  }
  const needsCheck = spawn => {
    const active = checks.get(key(spawn));
    if (active && !active.signal?.aborted) return false;
    const record = read(spawn);
    if (record?.state === 'submitting') return false;
    const known = record?.spawn;
    return !known || !(['rejected', 'denied', 'expired'].includes(known.state) ||
      (known.state === 'approved' && (known.ticket_state === 'expired' ||
        ['failed', 'bound'].includes(known.launch_state) ||
        (known.launch_state === 'started' && Boolean(known.worker_id)))));
  };
  return { read, submit, verify, needsCheck, forSpace: id => [...records.values()].filter(r => r.spawn.space_id === id) };
}

const iconPaths = {
  menu: 'M4 6h16M4 12h16M4 18h16',
  railCollapse: 'M4 6h16M4 12h8M4 18h6M20 10l-4 4 4 4z',
  railExpand: 'M4 6h16M4 12h8M4 18h6M16 10l4 4-4 4z',
  close: 'M6 6l12 12M18 6L6 18',
  appearance: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18ZM12 3v18M12 7.5h7.8M12 12h9M12 16.5h7.8',
  help: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM9.5 9a2.5 2.5 0 1 1 4 2c-1 .7-1.5 1-1.5 2M12 16h.01',
  arrow: 'M19 12H5m7-7-7 7 7 7',
  add: 'M12 5v14M5 12h14',
  image: 'M4 4h16v16H4z M4 16l5-5 4 4 2-2 5 5 M15 8h1',
  send: 'M12 19V5m-6 6 6-6 6 6',
  chevron: 'm6 9 6 6 6-6',
  check: 'm5 12 4.5 4.5L19 7',
  person: 'M12 11.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7ZM5 19.5a7 7 0 0 1 14 0',
  terminal: 'M6 5h12a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Zm2 5 3 2.5L8 15m5 0h3',
  unknown: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM10 8.5a2 2 0 1 1 3 2c-.7.5-1 1-1 2M12 16h.01',
  alert: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM12 8v4.5M12 16h.01',
  offline: 'M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z',
};
const themeOptions = [
  ['light', '浅色'],
  ['dark', '深色'],
  ['system', '跟随系统'],
];
const stateLabels = {
  awaiting_attach: '等待挂载', ready: '就绪', running: '运行中', waiting_user: '等待用户', finished: '已结束',
  accepted: '已受理', succeeded: '已完成', failed: '失败', cancelled: '已取消',
  attached: '已挂载', detaching: '正在解除挂载', detached: '已解除挂载',
  online: '在线', offline: '离线', unknown: '未知', pending: '待审批', approved: '已批准', rejected: '已拒绝', expired: '已过期',
  denied: '已拒绝',
};
const eventNames = {
  message: '用户消息', reply: '用户回复', question: 'Worker 提问', decision: 'Router 待确认项',
  wake: 'Router 唤醒请求', result: '任务结果', blocked: '任务受阻', failed: '失败记录',
};
const routerReplyOutcomeLabels = new Map([
  ['failed', 'Router 回合失败'],
  ['cancelled', 'Router 回合已取消'],
  ['no_answer', 'Router 已结束，未生成回复'],
]);
const notices = {
  loading: '正在读取…',
  forbidden: '工作台访问被拒绝。请确认 Server 监听本机回环地址，并使用该地址打开工作台。',
  unconnected: '此服务尚未接通。', missing: '该条目不可用。', failed: '读取失败。请检查网络或 Server，工作台会自动重试。',
  empty: '暂无记录。', conflict: '发生冲突，请核对服务端现态。', expired: '服务端确认请求已过期。',
  unknown: '提交结果未知。请核对最新记录，或重试相同提交。',
};
export function createSpaceErrorMessage(result) {
  if (!result || result.state === 'ready' || result.state === 'submitting') return '';
  if (result.code === 'invalid_display_name') return '此名称不可用，请修改后重试。';
  if (result.state === 'not_ready') {
    const base = '无法创建项目：本机 Daemon 未就绪，或当前用户存在多台 Daemon 无法自动绑定。请检查本机 Daemon 状态后重试。';
    return result.message ? base + '（' + result.message + '）' : base;
  }
  return notices[result.state] ?? notices.failed;
}

export function startWorkbench({
  now = Date.now, setTimer = setTimeout, clearTimer = clearTimeout, fetcher = globalThis.fetch,
} = {}) {
  const $ = id => document.getElementById(id);
  const setHidden = (node, hidden) => {
    if (!node) return;
    node.hidden = hidden;
    if (hidden) node.setAttribute('hidden', '');
    else node.removeAttribute?.('hidden');
  };
  const make = (tag, attrs = {}, ...children) => {
    const node = document.createElement(tag);
    for (const [name, value] of Object.entries(attrs)) {
      if (value === undefined || value === false) continue;
      if (name === 'on') for (const [event, listener] of Object.entries(value)) node.addEventListener(event, listener);
      else if (name === 'value') node.value = value;
      else node.setAttribute(name, value === true ? '' : String(value));
    }
    for (const child of children.flat(Infinity)) if (child != null && child !== false) node.append(child);
    return node;
  };
  const icon = (name, size = 18) => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    const path = document.createElementNS(ns, 'path');
    for (const [key, value] of Object.entries({ class: 'icon', width: size, height: size, viewBox: '0 0 24 24',
      fill: 'none', stroke: 'currentColor', 'stroke-width': '1.5', 'stroke-linecap': 'round',
      'stroke-linejoin': 'round', 'aria-hidden': 'true', focusable: 'false' })) svg.setAttribute(key, value);
    path.setAttribute('d', iconPaths[name]);
    svg.append(path);
    return svg;
  };
  const button = (label, click, options = {}) => make('button', { type: 'button', on: { click }, ...options }, label);
  const text = (value, className = 'prose') => make('p', { class: className }, value);
  const card = (...children) => make('section', { class: 'card stack' }, children);
  const notice = (state, message = notices[state]) => make('p', { class: 'card callout', role: 'status' }, message);
  const facts = (rows, className = 'facts') => make('dl', { class: className }, rows.filter(([, value]) => value != null && value !== '')
    .map(([label, value, mono]) => [make('dt', {}, label), make('dd', { class: mono ? 'mono' : 'prose' }, value)]));
  const badge = (state, caption) => make('span', { class: 'badge ' + (['online', 'offline', 'unknown', 'pending'].includes(state) ? state : '') },
    state === 'online' ? make('span', { class: 'dot', 'aria-hidden': 'true' }) :
      ['offline', 'unknown'].includes(state) ? icon(state, 16) : null,
    caption ?? stateLabels[state] ?? '未知');
  const date = value => Number.isFinite(value) ? new Date(value).toLocaleString('zh-CN') : '未知';
  const main = $('main'), layer = $('layer'), messageTime = $('message-time');
  const taskDrawer = $('task-drawer'), taskDrawerContent = $('task-drawer-content'), taskDrawerClose = $('task-drawer-close');
  const routeLink = (label, destination, attrs = {}) => {
    const { on, ...rest } = attrs;
    const href = routeHash(destination);
    const navState = routeState(destination);
    return make('a', {
      href, ...rest,
      'data-focus': rest['data-focus'] ?? 'link:' + href,
      on: {
        ...on,
        click: event => {
          on?.click?.(event);
          if (layer.open) layer.close();
          if (navState && !event.defaultPrevented && !(event.button > 0) &&
              !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey &&
              typeof globalThis.history?.pushState === 'function') {
            try {
              globalThis.history.pushState(navState, '', href);
              event.preventDefault();
              void navigate({ focus: true });
            } catch { /* fallback to default hash navigation */ }
          }
        },
      },
    }, label);
  };
  const back = destination => routeLink(
    [icon('arrow'), destination.tab === 'pmo' ? '返回会话' : '返回列表'],
    destination,
    { class: 'action' },
  );
  const readTheme = () => {
    try { return normalizeTheme(globalThis.localStorage?.getItem?.(themeStorageKey)); }
    catch { return 'system'; }
  };
  const writeTheme = value => {
    try { globalThis.localStorage?.setItem?.(themeStorageKey, normalizeTheme(value)); }
    catch { /* ignore unavailable storage */ }
  };
  const colorSchemeQuery = globalThis.matchMedia?.('(prefers-color-scheme: dark)');
  let themePreference = readTheme();
  function applyTheme() {
    const resolved = resolveTheme(themePreference, Boolean(colorSchemeQuery?.matches));
    const root = document.documentElement;
    if (root) {
      if (root.dataset) root.dataset.theme = resolved;
      root.setAttribute?.('data-theme', resolved);
      if (root.style) root.style.colorScheme = resolved;
    }
    return resolved;
  }
  applyTheme();

  const serverId = location.origin;
  const projectPicker = $('project-picker'), projectTrigger = $('projects'), projectMenu = $('project-menu');
  projectTrigger.append(icon('chevron'));
  setHidden(projectMenu, true);
  for (const name of ['menu', 'appearance', 'help', 'close']) $(name)?.append(icon(name, 20));
  taskDrawerClose.append(icon('close', 20));
  const setStyleProp = (node, name, value) => {
    if (!node?.style) return;
    if (typeof node.style.setProperty === 'function') node.style.setProperty(name, value);
    else node.style[name] = value;
  };
  const removeStyleProp = (node, name) => {
    if (!node?.style) return;
    if (typeof node.style.removeProperty === 'function') node.style.removeProperty(name);
    else delete node.style[name];
  };
  const readRailWidth = () => {
    try { return parseRailWidth(globalThis.localStorage?.getItem?.(railWidthStorageKey)); }
    catch { return null; }
  };
  const writeRailWidth = value => {
    const parsed = parseRailWidth(String(value));
    if (parsed === null) return;
    try { globalThis.localStorage?.setItem?.(railWidthStorageKey, String(parsed)); }
    catch { /* ignore unavailable storage */ }
  };
  const clearRailWidth = () => {
    try { globalThis.localStorage?.removeItem?.(railWidthStorageKey); }
    catch { /* ignore unavailable storage */ }
  };
  const narrowMediaQuery = globalThis.matchMedia?.('(max-width: 767px)');
  const currentViewportWidth = () => {
    const workspaceWidth = $('workspace')?.getBoundingClientRect?.()?.width;
    if (Number.isFinite(workspaceWidth) && workspaceWidth > 0) return workspaceWidth;
    const docWidth = document.documentElement?.clientWidth;
    if (Number.isFinite(docWidth) && docWidth > 0) return docWidth;
    const winWidth = globalThis.innerWidth;
    if (Number.isFinite(winWidth) && winWidth > 0) return winWidth;
    return undefined;
  };
  const isNarrowViewport = () => {
    if (narrowMediaQuery?.matches) return true;
    const width = currentViewportWidth();
    return Number.isFinite(width) && width > 0 && width <= 767;
  };

  const railToggle = $('rail-toggle');
  const railResize = $('rail-resize');
  let railCollapsed = false;
  let railExpandedWidth = readRailWidth();
  let railDrag = null;
  let lastRailPointerEvent;

  function effectiveRailWidth(viewportWidth = currentViewportWidth()) {
    if (railExpandedWidth !== null) return clampRailWidth(railExpandedWidth, viewportWidth);
    return clampRailWidth(railDefaultForViewport(viewportWidth), viewportWidth);
  }

  function applyRailWidth() {
    const workspace = $('workspace');
    const viewportWidth = currentViewportWidth();
    const maxWidth = railMaxWidth(viewportWidth);
    const narrow = isNarrowViewport();
    const effective = effectiveRailWidth(viewportWidth);
    if (workspace) {
      if (!railCollapsed && !narrow && railExpandedWidth !== null) {
        setStyleProp(workspace, '--rail-user-width', effective + 'px');
      } else {
        removeStyleProp(workspace, '--rail-user-width');
      }
    }
    if (railResize) {
      setHidden(railResize, railCollapsed || narrow);
      railResize.setAttribute('aria-valuemin', String(railMinWidth));
      railResize.setAttribute('aria-valuemax', String(maxWidth));
      railResize.setAttribute('aria-valuenow', String(effective));
    }
    return effective;
  }

  function setRailResizing(active) {
    const root = document.documentElement;
    if (root) {
      if (active) {
        if (root.dataset) root.dataset.railResizing = 'true';
        root.setAttribute?.('data-rail-resizing', 'true');
      } else {
        if (root.dataset) delete root.dataset.railResizing;
        root.removeAttribute?.('data-rail-resizing');
      }
    }
    if (railResize) {
      if (active) railResize.setAttribute('data-resizing', 'true');
      else railResize.removeAttribute?.('data-resizing');
    }
  }

  function onRailPointerMove(event) {
    if (!railDrag || event === lastRailPointerEvent) return;
    if (railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== railDrag.pointerId) return;
    lastRailPointerEvent = event;
    const delta = event.clientX - railDrag.startX;
    if (!Number.isFinite(delta)) return;
    if (!railDrag.moved) {
      if (delta === 0) return;
      railDrag.moved = true;
    }
    const nextWidth = clampRailWidth(railDrag.startWidth + delta, currentViewportWidth());
    if (nextWidth !== railDrag.width) {
      railDrag.width = nextWidth;
      railDrag.changed = true;
      railExpandedWidth = nextWidth;
      applyRailWidth();
    }
  }

  function finishRailDrag({ commit = true } = {}) {
    const active = railDrag;
    if (!active) return;
    railDrag = null;
    lastRailPointerEvent = undefined;
    setRailResizing(false);
    globalThis.removeEventListener?.('pointermove', onRailPointerMove);
    globalThis.removeEventListener?.('pointerup', onRailPointerUp);
    globalThis.removeEventListener?.('pointercancel', onRailPointerCancel);
    globalThis.removeEventListener?.('blur', onRailWindowBlur);
    if (active.pointerId !== undefined) {
      try {
        if (railResize?.hasPointerCapture?.(active.pointerId)) {
          railResize.releasePointerCapture?.(active.pointerId);
        }
      } catch { /* ignore */ }
    }
    if (!commit) {
      railExpandedWidth = active.previousExpandedWidth;
      applyRailWidth();
    } else if (active.changed && railExpandedWidth !== null) {
      writeRailWidth(railExpandedWidth);
    }
  }

  function onRailPointerUp(event) {
    if (!railDrag) return;
    if (railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== railDrag.pointerId) return;
    if (Number.isFinite(event.clientX)) onRailPointerMove(event);
    finishRailDrag({ commit: true });
  }

  function onRailPointerCancel(event) {
    if (!railDrag) return;
    if (railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== railDrag.pointerId) return;
    finishRailDrag({ commit: false });
  }

  function onRailWindowBlur() {
    finishRailDrag({ commit: true });
  }

  function onRailPointerDown(event) {
    if (railCollapsed || isNarrowViewport() || $('workspace')?.dataset?.page !== 'project') return;
    if (event.button !== undefined && event.button !== 0) return;
    if (!Number.isFinite(event.clientX)) return;
    event.preventDefault?.();
    if (railDrag) finishRailDrag({ commit: true });
    const viewportWidth = currentViewportWidth();
    const measured = $('rail')?.getBoundingClientRect?.()?.width;
    const startWidth = Number.isFinite(measured) && measured > 0
      ? clampRailWidth(measured, viewportWidth)
      : effectiveRailWidth(viewportWidth);
    railDrag = {
      pointerId: event.pointerId,
      startX: event.clientX,
      startWidth,
      width: startWidth,
      previousExpandedWidth: railExpandedWidth,
      moved: false,
      changed: false,
    };
    setRailResizing(true);
    if (event.pointerId !== undefined) {
      try { railResize?.setPointerCapture?.(event.pointerId); }
      catch { /* ignore synthetic or unsupported pointer capture */ }
    }
    globalThis.addEventListener?.('pointermove', onRailPointerMove);
    globalThis.addEventListener?.('pointerup', onRailPointerUp);
    globalThis.addEventListener?.('pointercancel', onRailPointerCancel);
    globalThis.addEventListener?.('blur', onRailWindowBlur);
  }

  function resetRailWidth() {
    if (railCollapsed || isNarrowViewport() || $('workspace')?.dataset?.page !== 'project') return;
    finishRailDrag({ commit: false });
    railExpandedWidth = null;
    clearRailWidth();
    const width = applyRailWidth();
    announce(`成员列表宽度已恢复默认（${width}px）。`);
  }

  function onRailKeyDown(event) {
    if (railCollapsed || isNarrowViewport() || $('workspace')?.dataset?.page !== 'project') return;
    const viewportWidth = currentViewportWidth();
    const current = effectiveRailWidth(viewportWidth);
    const step = event.shiftKey ? railKeyStep * 2 : railKeyStep;
    let next;
    if (event.key === 'ArrowLeft') next = clampRailWidth(current - step, viewportWidth);
    else if (event.key === 'ArrowRight') next = clampRailWidth(current + step, viewportWidth);
    else if (event.key === 'Home') next = railMinWidth;
    else if (event.key === 'End') next = railMaxWidth(viewportWidth);
    else if (event.key === 'Enter') {
      event.preventDefault?.();
      resetRailWidth();
      return;
    } else return;
    event.preventDefault?.();
    if (next === current) return;
    railExpandedWidth = next;
    const applied = applyRailWidth();
    writeRailWidth(applied);
  }

  const syncRailViewport = () => {
    if (isNarrowViewport()) finishRailDrag({ commit: true });
    applyRailWidth();
  };

  if (railResize) {
    railResize.addEventListener('pointerdown', onRailPointerDown);
    railResize.addEventListener('pointermove', onRailPointerMove);
    railResize.addEventListener('pointerup', onRailPointerUp);
    railResize.addEventListener('pointercancel', onRailPointerCancel);
    railResize.addEventListener('lostpointercapture', () => finishRailDrag({ commit: true }));
    railResize.addEventListener('keydown', onRailKeyDown);
    railResize.addEventListener('dblclick', resetRailWidth);
  }
  applyRailWidth();

  railToggle?.append(icon('railCollapse', 20));
  railToggle?.addEventListener('click', () => {
    finishRailDrag({ commit: true });
    railCollapsed = !railCollapsed;
    $('workspace').dataset.rail = railCollapsed ? 'collapsed' : 'expanded';
    setHidden($('members'), railCollapsed);
    const label = railCollapsed ? '展开会话列表' : '收起会话列表';
    railToggle.setAttribute('aria-expanded', String(!railCollapsed));
    railToggle.setAttribute('aria-label', label);
    railToggle.setAttribute('title', label);
    railToggle.replaceChildren(icon(railCollapsed ? 'railExpand' : 'railCollapse', 20));
    applyRailWidth();
  });
  const reads = requestGate(), approvalReads = requestGate();
  const api = createAPI(fetcher), approvals = approvalMachine(api);
  let approvalScope;
  let mockRouter = false;
  let routerApprovals = false;
  const commandApprovalForms = new Map();
  let projects, route, view, retainedWorkers, opener, timer, composing, paused;
  let renderedView, renderedRail, renderedLayer, renderedProjectMenu, renderedPmoView, projectScroller, staleView;
  let renderedTaskDrawer, drawerItem, drawerReturnFocus, handledHash = location.hash;
  const imageDrafts = new Map();
  const drafts = new Map(), positions = new Map(), expanded = new Map(), deliveries = new Map();
  const imDrafts = new Map();
  const messageOwners = new Map(), spaceLogBaselines = new Map();
  const mentionControllers = new WeakMap();
  const mentionDrafts = new Map();
  const memberGroupRefs = { rail: new Map(), drawer: new Map() };
  const createForm = { draft: '', state: 'idle', message: '', body: undefined };
  let deletion, memberEdit, projectEdit, previousConversationWorker, invalidWorkerHash, workerReadFailed;
  const approvalDrafts = new Set();
  const savingSpawnAutoApproval = new Map();
  let sessionPicker;
  let pendingWelcomeProject, welcomeTimer;
  const welcomePending = () => pendingWelcomeProject !== undefined && route?.projectId === pendingWelcomeProject;
  const wideScreen = globalThis.matchMedia?.('(min-width: 768px)');

  const viewKey = current => current.invalidWorker ? routeHash(current) + '/w/' : routeHash(current);
  const scrollKey = current => JSON.stringify([serverId,
    current.tab === 'tasks' ? routeHash({ ...current, item: undefined }) : viewKey(current),
  ]);
  const composerKey = (current, item) => JSON.stringify([
    serverId, current.projectId, current.workerId ? 'worker' : 'router', current.workerId ?? null, item ?? null,
  ]);
  // Both conversation views answer the same inbox item.
  const replyDeliveryKey = (id, item) => JSON.stringify([serverId, id, 'reply', item]);
  const pmoDeliveryKey = (scope, requestId) => JSON.stringify([serverId, scope, 'message', requestId]);
  const messageOwnerKey = (spaceId, messageId) => JSON.stringify([spaceId, messageId]);
  const terminalDeliveryStates = new Set(['answered', 'failed', 'unsupported', 'unknown']);
  const isWorkerMessage = entry => entry.kind === 'message' && Boolean(directWorker(entry.data));
  const isUserMessage = entry => entry.kind === 'message' && !directWorker(entry.data);
  const pmoDeliveriesForSpace = spaceId => [...deliveries.entries()]
    .filter(([, record]) => record.kind === 'pmo-message' && record.spaceId === spaceId);
  function recordSpaceLogBaseline(spaceId, events) {
    let maxCursor = 0;
    const messageIds = new Set();
    for (const entry of events) {
      if (Number.isFinite(entry.cursor) && entry.cursor > maxCursor) maxCursor = entry.cursor;
      if (isUserMessage(entry) && validID(entry.data.message_id)) messageIds.add(entry.data.message_id);
    }
    spaceLogBaselines.set(spaceId, { maxCursor, messageIds });
  }
  function capturePmoBaseline(spaceId) {
    const seen = spaceLogBaselines.get(spaceId);
    const knownMessageIds = new Set(seen?.messageIds ?? []);
    for (const [, existing] of pmoDeliveriesForSpace(spaceId)) {
      if (validID(existing.response?.message_id)) knownMessageIds.add(existing.response.message_id);
    }
    return {
      baselineCursor: seen?.maxCursor ?? 0,
      knownMessageIds: [...knownMessageIds],
    };
  }
  function matchPmoDeliveries(spaceId, events, pmoDeliveries) {
    const messages = events.filter(entry => isUserMessage(entry) && !validID(entry.data.origin_channel));
    const matches = new Map();
    const claimedEntries = new Set();

    // Pass 1: exact identity matches (message_id / delivery_id) take strict priority.
    for (const [deliveryKey, record] of pmoDeliveries) {
      const responseMsgId = record.response?.message_id;
      const responseDeliveryId = record.response?.delivery_id;
      if (!validID(responseMsgId) && !validID(responseDeliveryId)) continue;
      const matched = messages.find(entry => !claimedEntries.has(entry) && (
        (validID(responseMsgId) && entry.data.message_id === responseMsgId) ||
        (validID(responseDeliveryId) && entry.data.delivery_id === responseDeliveryId)
      ));
      if (matched) {
        matches.set(deliveryKey, matched);
        claimedEntries.add(matched);
      }
    }

    // Pass 2: reconcile `unknown` sends against realistic /log projections (no request_id)
    // using message_id ownership, space_id, cursor/known-message baseline, and text.
    const submittingTexts = new Set(
      pmoDeliveries
        .filter(([, record]) => record.state === 'submitting')
        .map(([, record]) => record.body?.text)
        .filter(value => typeof value === 'string'),
    );
    const unknownsByText = new Map();
    for (const [deliveryKey, record] of pmoDeliveries) {
      // Captions alone cannot identify a multipart submission.
      if (matches.has(deliveryKey) || record.state !== 'unknown' || record.body.images?.length) continue;
      const text = record.body?.text;
      if (typeof text !== 'string' || submittingTexts.has(text)) continue;
      const bucket = unknownsByText.get(text);
      if (bucket) bucket.push([deliveryKey, record]);
      else unknownsByText.set(text, [[deliveryKey, record]]);
    }

    const isEligibleCandidate = (entry, deliveryKey, record) => {
      if (claimedEntries.has(entry)) return false;
      const msgId = entry.data.message_id;
      if (!validID(msgId)) return false;
      if (entry.data.space_id !== undefined && entry.data.space_id !== record.spaceId) return false;
      if (entry.data.text !== record.body?.text || entry.data.images?.length) return false;
      const mentionIDs = value => JSON.stringify((value?.mentions ?? []).map(mention => mention.worker_id));
      if (mentionIDs(entry.data) !== mentionIDs(record.body)) return false;
      const owner = messageOwners.get(messageOwnerKey(spaceId, msgId));
      if (owner && owner !== deliveryKey) return false;
      if (record.knownMessageIds?.includes(msgId)) return false;
      if (Number.isFinite(entry.cursor) && Number.isFinite(record.baselineCursor) &&
          entry.cursor <= record.baselineCursor) return false;
      return true;
    };

    for (const [text, unknownRecords] of unknownsByText) {
      const remainingRecords = [...unknownRecords];
      const remainingCandidates = messages
        .filter(entry =>
          !claimedEntries.has(entry) &&
          validID(entry.data.message_id) &&
          (entry.data.space_id === undefined || entry.data.space_id === spaceId) &&
          entry.data.text === text &&
          remainingRecords.some(([deliveryKey, record]) => isEligibleCandidate(entry, deliveryKey, record)),
        )
        .sort((a, b) => (Number.isFinite(a.cursor) ? a.cursor : Infinity) - (Number.isFinite(b.cursor) ? b.cursor : Infinity));
      if (!remainingCandidates.length) continue;

      let progress = true;
      while (progress) {
        progress = false;
        for (let i = 0; i < remainingCandidates.length; i++) {
          const entry = remainingCandidates[i];
          const eligible = remainingRecords.filter(([deliveryKey, record]) => isEligibleCandidate(entry, deliveryKey, record));
          if (eligible.length !== 1) continue;
          const [deliveryKey] = eligible[0];
          matches.set(deliveryKey, entry);
          claimedEntries.add(entry);
          remainingCandidates.splice(i, 1);
          remainingRecords.splice(remainingRecords.indexOf(eligible[0]), 1);
          progress = true;
          break;
        }
      }

      const activeRecords = remainingRecords
        .filter(([deliveryKey, record]) => remainingCandidates.some(entry => isEligibleCandidate(entry, deliveryKey, record)))
        .sort(([, a], [, b]) => (a.baselineCursor ?? 0) - (b.baselineCursor ?? 0));
      if (!activeRecords.length || remainingCandidates.length < activeRecords.length) continue;

      const tentative = [];
      const used = new Set();
      for (const [deliveryKey, record] of activeRecords) {
        const entry = remainingCandidates.find(candidate => !used.has(candidate) && isEligibleCandidate(candidate, deliveryKey, record));
        if (!entry) break;
        used.add(entry);
        tentative.push([deliveryKey, entry]);
      }
      if (tentative.length === activeRecords.length) {
        for (const [deliveryKey, entry] of tentative) {
          matches.set(deliveryKey, entry);
          claimedEntries.add(entry);
        }
      }
    }

    return matches;
  }
  const pmoFailureAnnouncement = state => state === 'unknown'
    ? '消息提交结果待核实，可点击消息左侧感叹号重新发送。'
    : '消息投递失败，可点击消息左侧感叹号重新发送。';
  const base = () => ({ serverId, projectId: route.projectId });
  const projectList = () => projects?.state === 'ready' ? projects.value : [];
  const activeProject = () => projectList().find(item => item.project_id === route?.projectId);
  const currentWorkers = () => view?.workers ?? retainedWorkers;
  const routerName = () => {
    const space = view?.overview?.value?.space ?? activeProject();
    return safeLabel(space?.session_name) || safeLabel(space?.display_name) || (mockRouter ? '模拟 Agent' : 'Codex');
  };
  const routerStatus = () => view?.overview?.value?.router_activity_state ?? 'offline';
  const list = key => view?.[key]?.state === 'ready' ? view[key].value : [];
  const selectedWorker = () => workerList().find(worker => worker.worker_id === route?.workerId);
  const workerList = () => currentWorkers()?.state === 'ready' ? currentWorkers().value : [];
  const nameOf = id => id && memberName(workerList().find(worker => worker.worker_id === id), id);
  const announce = value => { $('announcement').textContent = value; };
  const failure = (result, empty) => notice(result ? listState(result) : 'loading',
    result?.state === 'ready' ? empty : undefined);
  const visibleView = () => route?.state === 'ready' && view;
  const bottomScrollY = () => Math.max(0, (projectScroller?.scrollHeight ?? 0) - (projectScroller?.clientHeight ?? 0));
  const hasPmoBottomContent = () => Boolean(visibleView() && (
    route.workerId && view.log?.state === 'ready' || list('log').length > 0 || list('approvals').length > 0 || approvals.forSpace(route.projectId).length > 0 ||
    pmoDeliveriesForSpace(route.projectId).length > 0
  ));
  const defaultScrollY = tab => tab === 'pmo' && view?.overview?.state !== 'forbidden' && hasPmoBottomContent()
    ? bottomScrollY() : 0;

  function selectTheme(nextPreference, label) {
    themePreference = normalizeTheme(nextPreference);
    writeTheme(themePreference);
    applyTheme();
    announce('外观已切换为' + label + '。');
    if (layer.open) layer.close();
  }

  function agentAvatar(tool, label) {
    const logo = agentLogos.get(tool);
    return make('span', {
      class: 'member-agent-icon', role: label ? 'img' : undefined, title: label,
      'aria-label': label, 'aria-hidden': label ? undefined : 'true',
    }, logo ? make('img', { src: '/workbench/agent-icons/' + logo, alt: '' }) : icon('terminal', 13));
  }

  function memberRow(worker) {
    const sessionName = memberName(worker);
    const agent = memberAgent(worker);
    return make('article', { class: 'member-row', 'data-worker-id': worker.worker_id || undefined, role: 'listitem' },
      routeLink(make('div', { class: 'member-row-main' },
        statusDot(memberStatus(worker)),
        agentAvatar(worker.tool, agent),
        make('h3', { class: 'member-name', title: sessionName, 'data-field': 'session' }, sessionName)),
      { ...base(), workerId: worker.worker_id }, {
        class: 'member-conversation-link',
        'aria-current': route.tab === 'pmo' && route.workerId === worker.worker_id ? 'page' : undefined,
        on: { click: () => focusCurrentConversation(worker.worker_id) },
      }),
      validID(worker.worker_id) && make('div', { class: 'member-actions' },
        memberActionButton('改名', 'rename', worker.worker_id, sessionName),
        memberActionButton('删除', 'delete', worker.worker_id, sessionName)),
      worker.activity_state === 'offline' && worker.activity_reason === 'daemon_unreachable' &&
        make('span', { class: 'member-activity-reason' }, '电脑不可达'));
  }

  function memberActionButton(label, action, id, name) {
    const trigger = button(label, () => {
      memberEdit = {
        action, name, draft: name, id, project: route.projectId,
        fromNav: layer.open && layer.dataset.mode === 'nav',
      };
      showLayer('member', trigger);
    }, { 'aria-haspopup': 'dialog', 'aria-label': label + '「' + name + '」',
      'data-focus': 'member:' + (id ? 'worker:' + id : 'router') + ':' + action });
    return trigger;
  }

  function focusConversation() {
    const heading = [...main.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === 'conversation-title');
    (heading || main).focus({ preventScroll: true });
  }

  function focusCurrentConversation(workerId) {
    if (route.tab === 'pmo' && route.workerId === workerId) queueMicrotask(() => {
      if (!layer.open && location.hash === routeHash(route)) focusConversation();
    });
  }

  function statusDot(status) {
    const label = stateLabels[status];
    return make('span', { class: 'status-dot ' + status, title: label },
      make('span', { class: 'sr-only' }, label));
  }

  function memberListNodes(scopePrefix) {
    memberGroupRefs[scopePrefix].clear();
    if (view?.overview?.state === 'forbidden') return [notice('forbidden')];
    const workersResult = currentWorkers();
    const workers = workerList();
    const routerLabel = routerName();
    return [
      make('section', { class: 'member-section', 'aria-label': 'Router' },
        make('h2', { class: 'member-section-head' }, 'Router'),
        make('div', { class: 'router-row' },
          routeLink([
            statusDot(routerStatus()),
            agentAvatar(mockRouter ? undefined : 'codex'),
            make('span', { class: 'router-name', title: routerLabel }, routerLabel),
          ], base(), {
            class: 'router-agent member-conversation-link',
            'aria-current': route.tab === 'pmo' && !route.workerId && !route.invalidWorker ? 'page' : undefined,
            on: { click: () => focusCurrentConversation() },
          }),
          make('div', { class: 'member-actions' },
            memberActionButton('改名', 'rename', undefined, routerLabel)))),
      make('section', { class: 'member-section', 'aria-label': 'Worker' },
        make('header', { class: 'row spread member-section-head' },
          make('h2', {}, 'Worker'),
          make('div', { class: 'row worker-actions' },
            workers.length > 0 && make('span', { class: 'member-group-count' }, String(workers.length)),
            view?.overview?.state === 'ready' && attachSessionButton(scopePrefix))),
        workerListNode(scopePrefix, workersResult, workers)),
    ];
  }

  function attachSessionButton(scopePrefix) {
    const entry = button(icon('add', 16), () => void showSessionPicker(entry), {
      class: 'member-attach',
      'data-focus': 'attach-session:' + scopePrefix,
      'aria-haspopup': 'dialog',
      'aria-label': '接入已有会话',
      title: '接入已有会话',
    });
    return entry;
  }

  function workerListNode(scopePrefix, result, workers) {
    if (!workers.length) return result?.state === 'ready'
      ? make('p', { class: 'worker-empty muted', role: 'status' }, '暂无会话')
      : failure(result);
    const groups = memberGroups(workers);
    if (groups.length === 1) {
      return make('div', { class: 'member-list', role: 'list', 'aria-label': 'Worker 会话' }, workers.map(memberRow));
    }
    const anyOnline = groups.some(group => group.workers.some(worker => memberStatus(worker) === 'online'));
    const groupNodes = groups.map((group, index) => {
      const stateKey = serverId + ':' + route.projectId + ':member-group:' + group.key;
      let isOpen = expanded.get(stateKey);
      if (isOpen === undefined) {
        isOpen = anyOnline ? group.workers.some(worker => memberStatus(worker) === 'online') : index === 0;
        expanded.set(stateKey, isOpen);
      }
      const sessionsId = 'member-group-' + scopePrefix + '-' + index;
      const sessions = make('div', { id: sessionsId, class: 'member-group-sessions', role: 'list' },
        group.workers.map(memberRow));
      setHidden(sessions, !isOpen);
      const head = make('button', {
        type: 'button',
        class: 'member-group-head',
        'aria-expanded': String(isOpen),
        'aria-controls': sessionsId,
        'data-focus': 'member-group:' + group.key,
        on: {
          click: () => {
            const nextOpen = !(expanded.get(stateKey) ?? isOpen);
            expanded.set(stateKey, nextOpen);
            for (const scopeMap of Object.values(memberGroupRefs)) {
              const ref = scopeMap.get(stateKey);
              if (!ref) continue;
              ref.head.setAttribute('aria-expanded', String(nextOpen));
              setHidden(ref.sessions, !nextOpen);
            }
          },
        },
      },
        make('span', { class: 'member-group-chevron', 'aria-hidden': 'true' }, icon('chevron', 14)),
        make('span', { class: 'member-group-icon', 'aria-hidden': 'true' }, icon('person', 16)),
        make('span', { class: 'member-group-name', title: group.label }, group.label),
        make('span', { class: 'member-group-count' }, String(group.workers.length)));
      memberGroupRefs[scopePrefix].set(stateKey, { head, sessions });
      return make('section', { class: 'member-group', 'data-user-key': group.key }, head, sessions);
    });
    return make('div', { class: 'member-list' }, groupNodes);
  }

  function tabLinks() {
    return tabs.map(tab => {
      const destination = { ...base(), tab };
      if (tab === 'pmo') {
        const workerId = route.tab === 'pmo' ? route.workerId : route.fromWorkerId ?? previousConversationWorker;
        if (workerId && (currentWorkers()?.state !== 'ready' || workerList().some(worker => worker.worker_id === workerId))) {
          destination.workerId = workerId;
        }
      }
      const hash = routeHash(destination);
      return routeLink(labels[tab], destination, {
        class: 'tab-link',
        'aria-current': tab === route.tab ? 'page' : undefined,
        on: {
          click: () => {
            if (location.hash === hash) {
              positions.delete(scrollKey(destination));
              if (projectScroller) projectScroller.scrollTop = defaultScrollY(tab);
            }
          },
        },
      });
    });
  }

  function renderProjectMenu() {
    if (projectMenu.hidden) return;
    const snapshot = JSON.stringify([projects, route?.projectId]);
    if (renderedProjectMenu === snapshot) return;
    renderedProjectMenu = snapshot;
    const active = projectMenu.contains(document.activeElement) ? document.activeElement : null;
    const scrollTop = projectMenu.scrollTop;
    const options = projectList().map(project => {
      const destination = { serverId, projectId: project.project_id, tab: 'pmo' };
      const current = project.project_id === route?.projectId;
      return routeLink([
        make('span', { class: 'project-option-label', title: project.name }, project.name),
        current && icon('check', 16),
      ], destination, {
        class: 'action list-link', 'aria-current': current ? 'page' : undefined,
        on: { click: () => {
          positions.delete(scrollKey(destination));
          setProjectMenuOpen(false);
          projectTrigger.focus({ preventScroll: true });
        } },
      });
    });
    const canCreate = projects && !['loading', 'forbidden'].includes(projects.state);
    projectMenu.replaceChildren(
      options.length ? make('nav', { 'aria-label': '项目列表' }, options) : failure(projects, '此用户暂无项目。'),
      ...(canCreate ? [make('div', { class: 'project-menu-actions' },
        button([icon('add', 16), '创建项目'], () => showLayer('create', projectTrigger), {
          class: 'list-link', 'data-focus': 'projects-create', 'aria-haspopup': 'dialog',
        }))] : []),
    );
    restoreFocus(projectMenu, active);
    projectMenu.scrollTop = scrollTop;
  }

  function setProjectMenuOpen(open) {
    setHidden(projectMenu, !open);
    projectTrigger.setAttribute('aria-expanded', String(open));
    if (open) renderProjectMenu();
  }

  function showLayer(mode, trigger) {
    setProjectMenuOpen(false);
    if (opener !== trigger) opener?.setAttribute('aria-expanded', 'false');
    opener = trigger;
    if (opener !== projectTrigger) opener?.setAttribute('aria-expanded', 'true');
    layer.dataset.mode = mode;
    const titles = {
      nav: '成员列表',
      appearance: '外观',
      help: '工作台帮助',
      create: '创建项目',
      delete: '删除项目',
      attach: '接入已有会话',
      member: memberEdit?.action === 'rename' ? '改名' : '删除成员',
    };
    $('layer-title').textContent = titles[mode];
    fillLayer(mode);
    if (!layer.open) layer.showModal();
    if (mode === 'create' || mode === 'delete' || mode === 'member') {
      const focusKey = { create: 'create-name', delete: 'delete-cancel',
        member: memberEdit?.action === 'rename' ? 'worker-name' : 'worker-cancel' }[mode];
      [...$('layer-content').querySelectorAll('[data-focus]')]
        .find(node => node.dataset.focus === focusKey)?.focus();
    }
  }

  async function showSessionPicker(trigger) {
    if (sessionPicker?.state === 'submitting') return;
    sessionPicker?.controller.abort();
    const current = { id: route.projectId, state: 'loading', controller: new AbortController(),
      selected: new Set(), requests: new Map(), failures: [] };
    sessionPicker = current;
    showLayer('attach', trigger);
    const result = await api.localSessions(current.id, crypto.randomUUID(), current.controller.signal);
    if (sessionPicker !== current) return;
    current.state = result.state;
    current.items = result.value?.filter(session => /^cs_[a-f0-9]{64}$/.test(session.id)) ?? [];
    fillLayer('attach');
  }

  async function attachSessions(event) {
    event.preventDefault();
    const current = sessionPicker;
    if (current?.state !== 'ready' || route?.projectId !== current.id) return;
    const selected = current.items.filter(item => item.tool === current.tool &&
      current.selected.has(item.id) && !pickerUnavailableReason(item));
    if (!selected.length) return;
    current.state = 'submitting';
    current.failures = [];
    fillLayer('attach');
    const attached = new Set();
    let ineligible = 0;
    await whileWriting(async () => {
      for (const item of selected) {
        if (sessionPicker !== current || route?.projectId !== current.id) return;
        const requestId = current.requests.get(item.id) ?? crypto.randomUUID();
        current.requests.set(item.id, requestId);
        const result = await api.attachLocalSession(current.id, { request_id: requestId, session_id: item.id });
        if (result.state === 'ready') {
          attached.add(item.id);
          if (result.value.execution_eligible === false) ineligible++;
          current.selected.delete(item.id);
          current.requests.delete(item.id);
        } else {
          const reason = result.code === 'binding_conflict' ? '会话已绑定到其他项目。'
            : result.code === 'not_found' ? '未找到会话，请重新打开列表。'
              : result.state === 'unknown' ? '暂未确认接入结果，可重试。'
                : '接入失败，请确认本机 Daemon 与原会话可用。';
          current.failures.push({ item, reason });
        }
      }
    });
    if (sessionPicker !== current) return;
    current.items = current.items.filter(item => !attached.has(item.id));
    current.state = 'ready';
    if (current.failures.length) fillLayer('attach');
    else layer.close();
    if (attached.size) {
      const permissionNote = ineligible ? `其中 ${ineligible} 个会话的目录超出项目授权范围。` : '';
      announce(`已接入 ${attached.size} 个会话。${permissionNote}`);
      void navigate();
    }
  }

  const pickerSessionTitle = item => item.title || '未命名会话';
  const pickerUnavailableReason = item => item.availability === 'attached_to_current'
    ? '已接入当前项目' : item.availability === 'bound_to_other' ? '已绑定到其他项目' : '';

  function sessionAgentPicker(current, pending) {
    const label = [
      current.tool ? [agentAvatar(current.tool), memberAgent({ tool: current.tool })] : '请选择 Agent',
      icon('chevron', 16),
    ];
    if (pending) return make('button', { class: 'session-select', type: 'button', disabled: true }, label);
    const summary = make('summary', { class: 'session-select', 'data-focus': 'session-agent' }, label);
    const dropdown = make('details', { class: 'session-dropdown' }, summary,
      make('div', { class: 'session-options agent-options', role: 'group', 'aria-label': '选择 Agent' },
        ['codex', 'claude_code', 'trae'].map(tool => {
          const selected = current.tool === tool;
          return button([agentAvatar(tool), make('span', {}, memberAgent({ tool })), selected && icon('check', 16)], () => {
            dropdown.open = false;
            summary.focus();
            if (selected) return;
            current.tool = tool;
            current.selected.clear();
            current.failures = [];
            fillLayer('attach');
          }, { class: 'list-link', 'aria-pressed': String(selected),
            disabled: !current.items.some(item => item.tool === tool) });
        })));
    dropdown.addEventListener('keydown', event => {
      if (event.key !== 'Escape' || !dropdown.open) return;
      event.preventDefault();
      dropdown.open = false;
      summary.focus();
    });
    dropdown.addEventListener('focusout', event => {
      if (event.relatedTarget && !dropdown.contains(event.relatedTarget)) dropdown.open = false;
    });
    return dropdown;
  }

  function sessionPickerContent(current) {
    if (current.state === 'loading') return text('正在查找本机会话…', 'muted');
    if (!current.items.length) {
      return text(current.state === 'ready'
        ? '未找到本机已保存的 Codex、Claude Code 或 TRAE CLI 会话。'
        : '无法读取本机会话。请在启动 Connie 的电脑上打开工作台。', 'muted');
    }
    const pending = current.state === 'submitting';
    for (const item of current.items) {
      if (pickerUnavailableReason(item)) current.selected.delete(item.id);
    }
    const selectionLabel = () => current.selected.size ? `已选 ${current.selected.size} 个会话` : '请选择会话';
    const selection = make('span', {}, selectionLabel());
    const submit = make('button', { type: 'submit', class: 'primary', 'data-focus': 'attach-confirm',
      disabled: pending || !current.selected.size }, pending ? '正在接入…' : '接入项目');
    const sessions = current.tool && make('details', { class: 'session-dropdown' },
      make('summary', { class: 'session-select', 'data-focus': 'session-list' },
        make('span', { class: 'sr-only' }, '会话：'), selection, icon('chevron', 16)),
      make('fieldset', { class: 'session-options stack' },
        make('legend', { class: 'sr-only' }, '选择会话'),
        current.items.filter(item => item.tool === current.tool).map(item => {
          const reason = pickerUnavailableReason(item);
          return make('label', { class: reason ? 'session-option session-option-unavailable' : 'session-option' },
            make('input', { type: 'checkbox', name: 'local-session', value: item.id,
              'data-focus': 'session:' + item.id, checked: current.selected.has(item.id), disabled: pending || Boolean(reason),
              on: { change: event => {
                if (current.state !== 'ready' || reason) return;
                if (event.target.checked) current.selected.add(item.id);
                else current.selected.delete(item.id);
                selection.textContent = selectionLabel();
                submit.disabled = !current.selected.size;
              } } }),
            agentAvatar(item.tool),
            make('span', { class: 'stack session-option-label' },
              make('strong', { class: 'session-title' }, pickerSessionTitle(item)),
              make('small', { class: 'muted session-meta' }, [item.directory, date(item.updated_at)].filter(Boolean).join(' · ')),
              reason && make('small', { class: 'muted' }, reason)));
        })));
    return make('form', { class: 'stack', on: { submit: event => void attachSessions(event) } },
      make('div', { class: 'session-field' }, make('span', {}, 'Agent'), sessionAgentPicker(current, pending)),
      sessions && make('div', { class: 'session-field' }, make('span', {}, '会话'), sessions),
      current.failures.length > 0 && make('ul', { class: 'callout session-failures', role: 'alert' },
        current.failures.map(({ item, reason }) => make('li', {}, `未能接入「${pickerSessionTitle(item)}」。${reason}`))),
      make('div', { class: 'row form-actions' },
        button('取消', () => layer.close(), { disabled: pending }), submit));
  }

  async function submitCreateProject(event, field) {
    event.preventDefault();
    if (createForm.state === 'submitting') return;
    const name = field.value.trim();
    if (!name) {
      createForm.state = 'invalid';
      createForm.message = '请输入项目名称。';
      if (layer.open && layer.dataset.mode === 'create') {
        fillLayer('create');
        [...$('layer-content').querySelectorAll('[data-focus]')]
          .find(node => node.dataset.focus === 'create-name')?.focus();
      }
      announce(createForm.message);
      return;
    }
    const body = createForm.body && createForm.state === 'unknown' && createForm.body.name === name
      ? createForm.body
      : { request_id: crypto.randomUUID(), name };
    createForm.state = 'submitting';
    createForm.message = '';
    createForm.body = body;
    if (layer.open && layer.dataset.mode === 'create') fillLayer('create');

    const result = await whileWriting(async () => {
      const created = await api.createSpace(body);
      if (created.state !== 'ready') return { created };
      const refreshed = await api.spaces();
      return { created, refreshed };
    });

    if (result.created.state !== 'ready') {
      createForm.state = result.created.state;
      createForm.message = createSpaceErrorMessage(result.created);
      if (layer.open && layer.dataset.mode === 'create') fillLayer('create');
      announce(createForm.message);
      return;
    }

    const createdSpace = result.created.value;
    const baseSpaces = result.refreshed?.state === 'ready' ? result.refreshed.value : projectList();
    const mergedSpaces = baseSpaces.some(item => item.project_id === createdSpace.project_id)
      ? baseSpaces
      : [...baseSpaces, createdSpace];
    projects = { state: 'ready', value: mergedSpaces };

    createForm.draft = '';
    createForm.state = 'idle';
    createForm.message = '';
    createForm.body = undefined;

    const targetHash = routeHash({ serverId, projectId: createdSpace.project_id, tab: 'pmo' });
    clearTimer(welcomeTimer);
    welcomeTimer = undefined;
    pendingWelcomeProject = createdSpace.project_id;
    positions.delete(targetHash);
    announce('项目已创建。');
    if (layer.open) layer.close();
    let pushed = false;
    if (typeof globalThis.history?.pushState === 'function') {
      try {
        globalThis.history.pushState(null, '', targetHash);
        pushed = true;
      } catch { /* fallback to location.hash */ }
    }
    if (!pushed) location.hash = targetHash;
    await navigate({ focus: true });
  }

  async function submitDeleteProject() {
    const current = deletion;
    if (!current || current.state === 'submitting' || route?.projectId !== current.id) return;
    current.requestId ??= crypto.randomUUID();
    current.state = 'submitting';
    current.message = '';
    fillLayer('delete');
    const result = await whileWriting(() => api.deleteSpace(current.id, { request_id: current.requestId }));
    if (deletion !== current) return;
    if (result.state !== 'ready') {
      current.state = 'failed';
      current.message = result.state === 'not_ready'
        ? '项目仍有执行中的任务或 Worker 正在启动。请等待结束后再删除。'
        : result.state === 'unknown' ? notices.unknown
          : result.state === 'forbidden' ? '当前用户无法删除此项目。'
            : '删除失败，请重试。';
      if (layer.open && layer.dataset.mode === 'delete') fillLayer('delete');
      announce(current.message);
      return;
    }

    projects = { state: 'ready', value: projectList().filter(project => project.project_id !== current.id) };
    imDrafts.delete(current.id);
    deletion = undefined;
    if (layer.open && layer.dataset.mode === 'delete') layer.close();
    announce('项目已删除。');
    if (route?.projectId !== current.id) {
      render();
      return;
    }
    if (typeof globalThis.history?.replaceState === 'function') globalThis.history.replaceState(null, '', workbenchHash);
    else location.hash = workbenchHash;
    await navigate({ focus: true });
  }

  function closeMemberLayer() {
    const current = memberEdit;
    memberEdit = undefined;
    if (current?.fromNav && !wideScreen?.matches && route?.projectId === current.project) {
      const trigger = opener;
      $('close').disabled = false;
      showLayer('nav', $('menu'));
      restoreFocus($('layer-content'), trigger);
      if (!$('layer-content').contains(document.activeElement)) $('close').focus();
    } else {
      layer.close();
    }
  }

  async function submitMemberEdit(event) {
    event.preventDefault();
    const current = memberEdit;
    if (!current || current.pending || route?.projectId !== current.project) return;
    const renaming = current.action === 'rename';
    const name = current.draft.normalize('NFC').replace(/^ +| +$/g, '');
    if (renaming && (!/^[\p{L}\p{M}\p{N} ._·()-]+$/u.test(name) || [...name].length > 64 || new TextEncoder().encode(name).length > 256)) {
      current.message = '请输入 1 至 64 个字符的名称，可使用文字、数字、空格和 -_.·()。';
      fillLayer('member');
      return;
    }
    current.requestId ??= crypto.randomUUID();
    const body = { request_id: current.requestId, ...(renaming && { session_name: name }) };
    current.pending = true;
    current.message = '';
    fillLayer('member');
    const result = await whileWriting(() => {
      if (!current.id) return api.renameRouter(current.project, body);
      return renaming ? api.renameWorker(current.project, current.id, body)
        : api.deleteWorker(current.project, current.id, body);
    });
    if (memberEdit !== current || route?.projectId !== current.project || !layer.open) return;
    current.pending = false;
    if (result.state !== 'ready') {
      current.message = result.state === 'not_ready' ? '成员仍有执行中的任务或正在启动，请稍后重试。'
        : result.code === 'invalid_display_name' ? '此名称不可用，请修改后重试。'
          : result.state === 'forbidden' ? '当前用户无法操作此成员。'
            : result.state === 'unknown' ? notices.unknown : '操作失败，请重试。';
      fillLayer('member');
      announce(current.message);
      return;
    }
    if (!current.id) {
      projects = { ...projects, value: projectList().map(project => project.project_id === current.project
        ? { ...project, ...result.value } : project) };
      if (view?.overview?.state === 'ready') {
        view.overview = { ...view.overview, value: { ...view.overview.value,
          space: { ...view.overview.value.space, ...result.value } } };
      }
    } else {
      const workers = { state: 'ready', value: workerList().flatMap(worker =>
        worker.worker_id !== current.id ? [worker] : renaming ? [result.value] : []) };
      retainedWorkers = workers;
      if (view) view = { ...view, workers };
    }
    render();
    closeMemberLayer();
    announce(renaming ? '成员已改名。' : '成员已删除。');
  }

  function memberEditForm() {
    const { action, pending, message, draft, name } = memberEdit;
    const renaming = action === 'rename';
    const field = make('input', {
      id: 'worker-name', name: 'session_name', required: true, readonly: pending,
      value: draft, 'data-focus': 'worker-name', 'aria-describedby': 'worker-name-hint',
    });
    field.addEventListener('input', () => {
      memberEdit.draft = field.value;
      memberEdit.requestId = undefined;
    });
    $('close').disabled = Boolean(pending);
    return make('form', { class: 'stack create-form', on: { submit: event => void submitMemberEdit(event) } },
      renaming ? [
        make('label', { class: 'stack', for: 'worker-name' }, '成员名称', field),
        make('p', { id: 'worker-name-hint', class: 'muted' }, '最多 64 个字符'),
      ] : make('p', { class: 'prose' }, `确定从项目删除「${name}」？`),
      message && make('p', { class: 'callout create-status', role: 'alert' }, message),
      pending && text('正在提交…', 'muted'),
      make('div', { class: 'row form-actions' },
        button('取消', closeMemberLayer, { 'data-focus': 'worker-cancel', disabled: pending }),
        make('button', { type: 'submit', class: renaming ? 'primary' : 'danger',
          'data-focus': 'worker-submit', disabled: pending }, renaming ? '保存' : '确认删除')));
  }

  function fillLayer(mode) {
    const content = $('layer-content');
    const snapshot = JSON.stringify(
      mode === 'create'
        ? [mode, createForm.state, createForm.message]
        : mode === 'member' ? [mode, memberEdit?.id, memberEdit?.action, memberEdit?.pending, memberEdit?.message]
        : mode === 'delete' ? [mode, deletion?.id, deletion?.state, deletion?.message]
        : mode === 'attach' ? [mode, sessionPicker?.id, sessionPicker?.state, sessionPicker?.tool]
        : [
          mode,
          route,
          mode === 'nav' ? [route.tab, route.workerId, route.invalidWorker, mockRouter,
            view?.overview?.state, routerStatus(), routerName(), currentWorkers()]
            : mode === 'appearance' ? [themePreference, resolveTheme(themePreference, Boolean(colorSchemeQuery?.matches))]
              : projects,
        ],
    );
    if (layer.open && renderedLayer === snapshot) return;
    renderedLayer = snapshot;
    const scroll = [layer.scrollLeft, layer.scrollTop];
    const active = content.contains(document.activeElement) ? document.activeElement : null;
    if (mode === 'nav') {
      content.replaceChildren(...(route?.state === 'ready'
        ? memberListNodes('drawer')
        : [text('请选择可访问的项目。')]));
    } else if (mode === 'appearance') {
      content.replaceChildren(make('div', { class: 'stack appearance-options', role: 'radiogroup', 'aria-label': '外观' },
        themeOptions.map(([value, label]) => {
          const selected = themePreference === value;
          return button([
            make('span', {}, label),
            make('span', { class: 'appearance-check', 'aria-hidden': 'true' }, selected ? icon('check', 18) : null),
          ], () => selectTheme(value, label), {
            class: 'action list-link appearance-option',
            role: 'radio',
            'aria-checked': String(selected),
            'data-theme-option': value,
            'data-focus': 'theme:' + value,
          });
        })));
    } else if (mode === 'create') {
      const submitting = createForm.state === 'submitting';
      const field = make('input', {
        type: 'text',
        id: 'create-project-name',
        name: 'name',
        required: true,
        readonly: submitting,
        'data-focus': 'create-name',
        value: createForm.draft,
      });
      field.readOnly = submitting;
      field.addEventListener('input', () => { createForm.draft = field.value; });
      const submit = make('button', {
        type: 'submit',
        class: 'primary',
        'data-focus': 'create-submit',
        disabled: submitting,
      }, '创建项目');
      submit.disabled = submitting;
      const form = make('form', {
        class: 'stack create-form',
        on: { submit: event => void submitCreateProject(event, field) },
      },
        make('label', { class: 'row', for: 'create-project-name' }, '项目名称', field),
        createForm.message && make('p', { class: 'callout create-status', role: 'alert' }, createForm.message),
        submitting && text('正在提交…', 'muted'),
        make('div', { class: 'row form-actions' }, submit));
      content.replaceChildren(form);
    } else if (mode === 'member') {
      content.replaceChildren(memberEditForm());
    } else if (mode === 'delete') {
      const pending = deletion.state === 'submitting';
      $('close').disabled = pending;
      content.replaceChildren(...[
        make('p', { class: 'prose' }, `确定删除「${projectList().find(project => project.project_id === deletion.id)?.name ?? deletion.id}」？项目及其会话和任务记录将无法再访问。`),
        deletion.message && make('p', { class: 'callout create-status', role: 'alert' }, deletion.message),
        pending && text('正在删除…', 'muted'),
        make('div', { class: 'row form-actions' },
          button('取消', () => layer.close(), { 'data-focus': 'delete-cancel', disabled: pending }),
          button('确认删除', submitDeleteProject, { class: 'danger', 'data-focus': 'delete-confirm', disabled: pending })),
      ].filter(Boolean));
    } else if (mode === 'attach') {
      $('close').disabled = sessionPicker.state === 'submitting';
      content.replaceChildren(sessionPickerContent(sessionPicker));
    } else {
      content.replaceChildren(
        facts([['当前源站', serverId, true], ['项目读取', projects?.state === 'ready' ? '已连接' : notices[projects?.state ?? 'loading']]]),
        text('启动状态会自动更新。消息和回复保存在会话中。产物仅显示元数据，下载尚未接通。'),
        text('观察页使用独立认证。'), make('a', { class: 'action', href: '/observe/', 'data-focus': 'observe' }, '打开观察页'));
    }
    restoreFocus(content, active);
    [layer.scrollLeft, layer.scrollTop] = scroll;
  }

  layer.addEventListener('close', () => {
    sessionPicker?.controller.abort();
    sessionPicker = undefined;
    memberEdit = undefined;
    memberGroupRefs.drawer.clear();
    $('layer-content').replaceChildren();
    renderedLayer = undefined;
    $('close').disabled = false;
    if (createForm.state !== 'submitting' && createForm.state !== 'unknown') {
      createForm.state = 'idle';
      createForm.message = '';
      createForm.body = undefined;
    }
    opener?.setAttribute('aria-expanded', 'false');
    let returnTarget = opener;
    const key = returnTarget?.dataset?.focus;
    const root = key === 'attach-session:rail' || key?.startsWith('member:') ? $('members') : main;
    if (key === 'attach-session:drawer') returnTarget = $('menu');
    else if (key && !root.contains(returnTarget)) {
      returnTarget = [...root.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === key && !node.disabled) ?? null;
    }
    if (returnTarget && returnTarget !== opener) returnTarget.setAttribute('aria-expanded', 'false');
    if (returnTarget && !returnTarget.hidden) returnTarget.focus();
    else main.focus({ preventScroll: true });
  });
  const layerSubmitting = () => layer.dataset.mode === 'delete' && deletion?.state === 'submitting' ||
    layer.dataset.mode === 'attach' && sessionPicker?.state === 'submitting' ||
    layer.dataset.mode === 'member' && memberEdit?.pending;
  const dismissLayer = () => {
    if (layerSubmitting()) return;
    if (layer.dataset.mode === 'member') closeMemberLayer();
    else layer.close();
  };
  layer.addEventListener('cancel', event => {
    event.preventDefault();
    dismissLayer();
  });
  layer.addEventListener('click', event => { if (event.target === layer) dismissLayer(); });
  $('close').addEventListener('click', dismissLayer);

  function taskReturnRoute() {
    const source = route.fromWorkerId;
    return returnRoute(route, !source || workerList().some(worker => worker.worker_id === source));
  }

  function closeTaskDrawer() {
    if (route.fromWorkerId) {
      location.hash = routeHash(taskReturnRoute());
      return;
    }
    drawerReturnFocus = 'link:' + routeHash({ ...base(), tab: 'tasks', item: route.item });
    location.hash = routeHash({ ...base(), tab: 'tasks' });
  }
  taskDrawerClose.addEventListener('click', closeTaskDrawer);
  taskDrawer.addEventListener('cancel', event => {
    event.preventDefault();
    closeTaskDrawer();
  });
  taskDrawer.addEventListener('click', event => { if (event.target === taskDrawer) closeTaskDrawer(); });
  for (const [id, mode] of [['menu', 'nav'], ['appearance', 'appearance'], ['help', 'help']]) {
    $(id)?.addEventListener('click', () => showLayer(mode, $(id)));
  }
  projectTrigger.addEventListener('click', () => setProjectMenuOpen(projectMenu.hidden));
  projectPicker.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !projectMenu.hidden) {
      event.preventDefault();
      setProjectMenuOpen(false);
      projectTrigger.focus({ preventScroll: true });
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      setProjectMenuOpen(true);
      const items = [...projectMenu.querySelectorAll('[data-focus]')];
      if (!items.length) return;
      const index = items.indexOf(document.activeElement);
      const next = event.key === 'ArrowDown' ? index + 1 : index < 0 ? items.length - 1 : index - 1;
      items[(next + items.length) % items.length].focus();
    }
  });
  projectPicker.addEventListener('focusout', event => {
    if (!projectMenu.hidden && event.relatedTarget && !projectPicker.contains(event.relatedTarget)) setProjectMenuOpen(false);
  });
  document.addEventListener('pointerdown', event => {
    if (!projectMenu.hidden && !projectPicker.contains(event.target)) setProjectMenuOpen(false);
    renderedPmoView?.mention?.dismissOutside(event.target);
  });
  wideScreen?.addEventListener?.('change', event => {
    if (event.matches && layer.open && layer.dataset.mode === 'nav') layer.close();
    syncRailViewport();
  });
  narrowMediaQuery?.addEventListener?.('change', syncRailViewport);
  globalThis.addEventListener?.('resize', syncRailViewport);
  colorSchemeQuery?.addEventListener?.('change', () => {
    if (themePreference !== 'system') return;
    applyTheme();
    if (layer.open && layer.dataset.mode === 'appearance') fillLayer('appearance');
  });

  const pollInterval = 2000;
  const maxPollInterval = 15000;
  let delay = pollInterval, retryAt = 0, writing = 0;
  let viewRequest, pollRequest, resumePending = false;
  const hidden = () => document.hidden || document.visibilityState === 'hidden';
  function schedulePoll(wait = delay) {
    clearTimer(timer);
    if (paused || hidden() || writing || viewRequest?.current()) return;
    timer = setTimer(() => void navigate({ poll: true }), wait);
  }

  function resumePolling() {
    if (paused || hidden() || writing) return;
    if (pollRequest) {
      resumePending = true;
      return;
    }
    const remaining = retryAt - now();
    if (remaining > 0) schedulePoll(remaining);
    else void navigate({ poll: true });
  }

  async function navigate({ poll = false, focus = false } = {}) {
    if (paused || hidden() || poll && writing) return;
    if (poll && pollRequest) {
      resumePending = true;
      return;
    }
    clearTimer(timer);
    resumePending = false;
    if (!poll) stopApprovalReads();
    const request = reads.begin();
    viewRequest = request;
    if (poll) pollRequest = request;
    try {
      const failed = await syncView(request, poll, focus);
      if (!request.current()) return;
      delay = failed ? Math.min(delay * 2, maxPollInterval) : pollInterval;
      retryAt = failed ? now() + delay : 0;
    } finally {
      if (viewRequest === request) viewRequest = undefined;
      if (pollRequest === request) pollRequest = undefined;
      if (request.current()) schedulePoll();
      else if (poll && resumePending) resumePolling();
    }
  }

  async function whileWriting(operation) {
    writing++;
    if (pollRequest?.current()) reads.cancel();
    clearTimer(timer);
    try {
      return await operation();
    } finally {
      if (--writing === 0) schedulePoll(Math.max(delay, retryAt - now()));
    }
  }

  async function syncView(request, poll, focus) {
    if (!poll && route?.state === 'ready' && view && projectScroller) {
      positions.set(scrollKey(route), [projectScroller.scrollLeft, projectScroller.scrollTop]);
    }
    let projectFailed = false;
    if (poll || projects?.state !== 'ready') {
      if (!projects) render();
      const found = await api.spaces(request.signal);
      if (!request.current()) return;
      projectFailed = found.state !== 'ready';
      if (poll && found.state === 'failed' && projects?.state === 'ready') {
        staleView = true;
        render();
        return true;
      }
      projects = found;
    }
    if (location.hash !== handledHash) invalidWorkerHash = undefined;
    const next = projects.state === 'ready'
      ? parseRoute(location.hash, serverId, projects.value, globalThis.history?.state)
      : { state: projects.state };
    if ((next.tab !== 'pmo' || next.workerId) && $('announcement').textContent === workerUnavailable) announce('');
    if (next.state === 'ready' && (!location.hash || location.hash === '#' || next.canonical)) {
      globalThis.history?.replaceState(routeState(next), '', routeHash(next));
    }
    handledHash = location.hash;
    const wasProject = route?.state === 'ready';
    const sameView = next.state === 'ready' && wasProject && viewKey(next) === viewKey(route);
    const sameProject = next.state === 'ready' && wasProject && next.projectId === route.projectId;
    const sameTasks = sameProject && next.tab === 'tasks' && route.tab === 'tasks';
    const previousFrom = route?.from;
    if (!sameProject) previousConversationWorker = undefined;
    else if (route.tab === 'pmo' && next.tab !== 'pmo') previousConversationWorker = route.workerId;
    if (projectEdit && (next.projectId !== projectEdit.id || next.tab !== 'settings')) projectEdit = undefined;
    route = next;
    if (sameView && route.from !== previousFrom) renderTaskDrawer();
    if (!sameProject) {
      retainedWorkers = undefined;
      for (const key of [...expanded.keys()]) {
        if (key.includes(':member-group:')) expanded.delete(key);
      }
    }
    if (!sameView) {
      stopApprovalReads();
      if (sameProject && view?.workers?.state === 'ready') retainedWorkers = view.workers;
      view = sameTasks && view ? { ...view, task: undefined } : undefined;
      staleView = false;
      composing = undefined;
      render();
    }
    if (layer.open && (route.state !== 'ready' && layer.dataset.mode === 'nav' ||
        layer.dataset.mode === 'delete' && route.projectId !== deletion?.id ||
        layer.dataset.mode === 'attach' && route.projectId !== sessionPicker?.id ||
        layer.dataset.mode === 'member' && route.projectId !== memberEdit?.project)) layer.close();
    else if (layer.open) fillLayer(layer.dataset.mode);
    if (focus && !layer.open && !taskDrawer.open) {
      const returnFocus = drawerReturnFocus && [...main.querySelectorAll('[data-focus]')]
        .find(node => node.dataset.focus === drawerReturnFocus);
      if (next.tab === 'pmo') focusConversation();
      else (returnFocus || main).focus({ preventScroll: true });
      drawerReturnFocus = undefined;
    }
    if (route.state !== 'ready') return projectFailed;
    let scope = route;
    const loaded = await loadView(api, scope, request.signal, routerApprovals);
    if (!request.current()) return;
    const readFailed = Object.entries(loaded).some(([key, result]) =>
      result.state !== 'ready' && !(key === 'task' && result.state === 'missing'));
    workerReadFailed = loaded.workers.state !== 'ready';
    let fellBack = false;
    if (!workerReadFailed && (scope.invalidWorker || scope.workerId &&
        !loaded.workers.value.some(worker => worker.worker_id === scope.workerId))) {
      const { workerId: _workerId, invalidWorker: _invalidWorker, ...router } = scope;
      scope = route = router;
      invalidWorkerHash = handledHash = routeHash(router);
      globalThis.history?.replaceState(null, '', handledHash);
      fellBack = true;
      announce(workerUnavailable);
    }
    const previousView = view;
    view = { ...loaded };
    if (loaded.routerApproval?.state === 'ready') {
      const { pending, workerPending, sessionApprovalID, workerSessionApprovals } = loaded.routerApproval.value;
      const activeApprovals = new Set([
        pending?.id, sessionApprovalID, ...workerPending.map(request => request.id),
        ...workerSessionApprovals.map(grant => grant.id),
      ]);
      for (const id of commandApprovalForms.keys()) {
        if (!activeApprovals.has(id)) commandApprovalForms.delete(id);
      }
    }
    // Keep the current view usable during a transient read failure.
    const failed = sameView && previousView ? Object.keys(loaded).filter(key => loaded[key].state === 'failed' &&
      previousView[key]?.state === 'ready') : [];
    for (const key of failed) view[key] = previousView[key];
    if (view.workers?.state === 'ready') retainedWorkers = view.workers;
    if (scope.tab === 'pmo' && view.log?.state === 'ready') {
      const workIds = new Set(view.log.value.map(entry => entry.data.work_id).filter(validID));
      for (const [key, record] of deliveries) {
        if (record.kind === 'worker-message' && record.spaceId === scope.projectId && workIds.has(record.response.work_id)) {
          deliveries.delete(key);
        }
      }
      const { reconciledUnknown } = prunePmoDeliveries(scope.projectId, view.log.value);
      recordSpaceLogBaseline(scope.projectId, view.log.value);
      if (reconciledUnknown && !pmoDeliveriesForSpace(scope.projectId).some(([, record]) => record.state === 'unknown')) {
        announce('消息已保存。');
      }
    }
    staleView = projectFailed || failed.length > 0;
    if (welcomePending() && welcomeTimer === undefined && loaded.log?.state === 'ready') {
      if (loaded.log.value.some(isRouterWelcome)) {
        welcomeTimer = setTimer(() => {
          const showWelcome = welcomePending() && route.tab === 'pmo' && !paused && !hidden();
          pendingWelcomeProject = undefined;
          welcomeTimer = undefined;
          if (showWelcome) render();
        }, routerWelcomeDelay);
      } else {
        pendingWelcomeProject = undefined;
      }
    }
    render();
    if (layer.open && layer.dataset.mode === 'nav') fillLayer('nav');
    if ((fellBack || !sameView) && projectScroller) {
      [projectScroller.scrollLeft, projectScroller.scrollTop] = positions.get(scrollKey(scope)) ?? [0, defaultScrollY(scope.tab)];
    }
    if ((focus || fellBack) && scope.tab === 'pmo' && !layer.open && !taskDrawer.open &&
        (document.activeElement === main || fellBack || !sameView && !main.contains(document.activeElement))) focusConversation();
    if (scope.tab === 'pmo' && !scope.workerId && loaded.overview.state !== 'forbidden') {
      const historical = list('log').filter(approvalEntry);
      const pending = new Set(list('approvals').map(spawn => spawn.spawn_id));
      const known = new Map([
        ...historical.map(entry => [entry.data.spawn_id, { spawn_id: entry.data.spawn_id, space_id: scope.projectId }]),
        ...(sameView ? previousView?.approvals?.value ?? [] : []).map(spawn => [spawn.spawn_id, spawn]),
        ...approvals.forSpace(scope.projectId).map(({ spawn }) => [spawn.spawn_id, spawn]),
      ]);
      approvalScope ??= approvalReads.begin();
      const check = approvalScope;
      for (const spawn of known.values()) {
        if (pending.has(spawn.spawn_id) || !approvals.needsCheck(spawn)) continue;
        const prior = approvals.read(spawn);
        void approvals.verify(spawn, check.signal).then(outcome => {
          if (check.current() && outcome !== prior) render();
        });
      }
    } else {
      stopApprovalReads();
    }
    return projectFailed || readFailed;
  }

  function prunePmoDeliveries(spaceId, events) {
    const repliedIds = new Set(events.filter(e => e.kind === 'reply').map(e => e.data.item_id).filter(validID));
    const receiptStates = new Map(events
      .filter(e => e.kind === 'delivery_receipt' && validID(e.data.delivery_id))
      .map(e => [e.data.delivery_id, e.data.delivery_state]));
    const pmoDeliveries = pmoDeliveriesForSpace(spaceId);
    const matches = matchPmoDeliveries(spaceId, events, pmoDeliveries);
    let reconciledUnknown = false;
    for (const [key, record] of pmoDeliveries) {
      if (record.state === 'submitting') continue;
      const matched = matches.get(key);
      if (!matched) continue;
      if (validID(matched.data.message_id)) {
        messageOwners.set(messageOwnerKey(spaceId, matched.data.message_id), key);
      }
      const effectiveState = validID(matched.data.message_id) && repliedIds.has(matched.data.message_id)
        ? 'answered'
        : ((validID(matched.data.delivery_id) ? receiptStates.get(matched.data.delivery_id) : undefined) ?? matched.data.delivery_state);
      if (record.state !== 'ready' || effectiveState === 'delivered' || terminalDeliveryStates.has(effectiveState)) {
        if (record.state === 'unknown') reconciledUnknown = true;
        deliveries.delete(key);
      }
    }
    return { reconciledUnknown };
  }

  async function submitPmoMessage({ scope, spaceId, deliveryKey, body, selection }) {
    const recordKey = deliveryKey ?? pmoDeliveryKey(scope, body.request_id);
    const prior = deliveries.get(recordKey);
    if (prior?.state === 'submitting') return;
    const payload = prior?.body ?? body;
    if (!payload) return;
    const baseline = prior?.state === 'unknown'
      ? { baselineCursor: prior.baselineCursor ?? 0, knownMessageIds: prior.knownMessageIds ?? [] }
      : capturePmoBaseline(spaceId);
    const record = {
      kind: 'pmo-message',
      scope,
      spaceId,
      state: 'submitting',
      body: payload,
      selection: prior?.selection ?? selection,
      ...baseline,
    };
    deliveries.set(recordKey, record);
    if (route?.state === 'ready' && scope === viewKey(route)) render();
    const result = await whileWriting(() => api.message(spaceId, payload));
    if (deliveries.get(recordKey) !== record) return;
    if (result.state === 'ready') {
      if (validID(result.value?.message_id)) {
        messageOwners.set(messageOwnerKey(spaceId, result.value.message_id), recordKey);
      }
      for (const { url } of record.selection ?? []) URL.revokeObjectURL(url);
      deliveries.set(recordKey, { ...record, selection: undefined, state: 'ready', response: result.value });
      if (route?.state === 'ready' && scope === viewKey(route)) {
        announce('消息已保存。');
        render();
        void navigate();
      }
    } else {
      const message = result.code === 'too_large' ? '图片或消息超出发送大小限制。'
        : result.code === 'invalid' && payload.images?.length ? '无法发送图片。请确认图片格式后重试。' : undefined;
      deliveries.set(recordKey, { ...record, state: result.state, message });
      const activeView = route?.state === 'ready' && scope === viewKey(route);
      if (result.state === 'unknown' && activeView && view?.log?.state === 'ready') {
        const { reconciledUnknown } = prunePmoDeliveries(spaceId, view.log.value);
        if (reconciledUnknown && !deliveries.has(recordKey)) {
          if (!pmoDeliveriesForSpace(spaceId).some(([, item]) => item.state === 'unknown')) {
            announce('消息已保存。');
          }
          render();
          return;
        }
      }
      if (activeView) {
        announce(message ?? pmoFailureAnnouncement(result.state));
        render();
      }
    }
  }

  function composer(item) {
    const scope = viewKey(route), id = route.projectId, workerId = route.workerId;
    const key = composerKey(route, item);
    const pendingKey = item ? replyDeliveryKey(id, item) : key;
    const delivery = deliveries.get(pendingKey);
    const workerLabel = workerId ? '发给' + nameOf(workerId) : undefined;
    let selected = (item || workerId) ? emptyImageSelection : imageDrafts.get(key) ?? emptyImageSelection;
    const mentionId = 'pmo-mention-listbox';
    const mentionMenu = !item && !workerId && make('div', {
      id: mentionId,
      class: 'mention-menu',
      role: 'listbox',
      'aria-label': '可提及成员',
    });
    if (mentionMenu) setHidden(mentionMenu, true);
    const area = make('textarea', {
      rows: item ? 2 : 1, required: Boolean(item || workerId), 'aria-label': item ? '回复内容' : workerLabel ?? '消息内容',
      'aria-describedby': !item ? 'pmo-composer-shortcuts' : undefined,
      placeholder: !item ? workerLabel ?? '发送消息给 PMO' : undefined, 'data-focus': key,
      value: delivery?.state === 'unknown' ? delivery.body.text : drafts.get(key) ?? '',
      ...(mentionMenu && {
        role: 'combobox',
        'aria-multiline': 'true',
        'aria-haspopup': 'listbox',
        'aria-autocomplete': 'list',
        'aria-expanded': 'false',
        'aria-controls': mentionId,
      }),
    });
    area.readOnly = ['submitting', 'unknown'].includes(delivery?.state);
    const sendLabel = delivery?.state === 'unknown' ? '重试相同提交' : item ? '发送回复' : '发送消息';
    const send = make('button', {
      type: 'submit', class: item ? 'primary' : 'primary composer-send',
      'data-focus': key + ':send', 'aria-label': !item ? sendLabel : undefined, title: !item ? sendLabel : undefined,
    }, item ? sendLabel : icon('send', 22));
    const hasContent = () => Boolean(area.value.trim() || (!workerId && selected.length));
    const updateSend = () => { send.disabled = delivery?.state === 'submitting' || (!item && !hasContent()); };
    updateSend();
    const sendErrors = { not_ready: '当前无法发送，请等待成员与项目状态更新。', too_large: '消息过长，请缩短后重试。' };
    const status = delivery && !['ready', 'submitting'].includes(delivery.state) &&
      make('p', { class: 'composer-warning', role: 'status' },
        sendErrors[delivery.code ?? delivery.state] ?? notices[delivery.state] ?? '发送失败，请重试。');
    const shortcuts = 'Enter 发送 · Shift+Enter 换行';

    let tokens = mentionMenu ? mentionDrafts.get(key) ?? [] : [];
    let previousText = area.value;
    let editSelection;
    let mentionMatch = null;
    let mentionItems = [];
    let mentionOptionNodes = [];
    let mentionIndex = 0;
    let mentionDismissedAt = null;

    function closeMention({ dismiss = false } = {}) {
      if (!mentionMenu) return;
      if (dismiss && mentionMatch) mentionDismissedAt = mentionMatch.start;
      mentionMatch = null;
      mentionItems = [];
      mentionOptionNodes = [];
      mentionIndex = 0;
      setHidden(mentionMenu, true);
      mentionMenu.replaceChildren();
      area.setAttribute('aria-expanded', 'false');
      area.removeAttribute?.('aria-activedescendant');
    }

    function syncMentionSelection() {
      if (!mentionMenu) return;
      for (let i = 0; i < mentionOptionNodes.length; i++) {
        mentionOptionNodes[i].setAttribute('aria-selected', String(i === mentionIndex));
      }
      const activeOption = mentionOptionNodes[mentionIndex];
      if (activeOption) {
        area.setAttribute('aria-activedescendant', 'pmo-mention-option-' + mentionIndex);
        activeOption.scrollIntoView?.({ block: 'nearest' });
      } else {
        area.removeAttribute?.('aria-activedescendant');
      }
    }

    function saveDraft() {
      if (mentionMenu) {
        if (tokens.length) mentionDrafts.set(key, tokens);
        else mentionDrafts.delete(key);
      }
      previousText = area.value;
      drafts.set(key, area.value);
      if (!item && !area.readOnly) updateSend();
    }

    function syncMentionTokens() {
      const next = area.value;
      if (previousText !== next && tokens.length) {
        let [start, end] = editSelection ?? [0, previousText.length];
        let nextEnd = next.length - (previousText.length - end);
        if (!editSelection || nextEnd < start ||
            next.slice(0, start) !== previousText.slice(0, start) ||
            next.slice(nextEnd) !== previousText.slice(end)) {
          start = 0;
          end = previousText.length;
          nextEnd = next.length;
          while (start < end && start < nextEnd && previousText[start] === next[start]) start++;
          while (end > start && nextEnd > start && previousText[end - 1] === next[nextEnd - 1]) {
            end--;
            nextEnd--;
          }
        }
        tokens = editMentionTokens(tokens, start, end, nextEnd - start);
      }
      editSelection = undefined;
    }

    function deleteMention(backward) {
      let start = area.selectionStart;
      let end = area.selectionEnd;
      if (start === end) {
        if (backward) {
          start--;
          // Selection inserts a separating space and places the caret after it.
          if (area.value[start] === ' ' && tokens.some(token => token.end === start)) start--;
        } else end++;
      }
      const touched = tokens.filter(token => token.start < end && token.end > start);
      if (!touched.length) return false;
      start = Math.min(start, ...touched.map(token => token.start));
      end = Math.max(end, ...touched.map(token => token.end));
      tokens = editMentionTokens(tokens, start, end, 0);
      area.value = area.value.slice(0, start) + area.value.slice(end);
      area.setSelectionRange(start, start);
      saveDraft();
      updateMention();
      return true;
    }

    function selectMention(index) {
      const chosen = mentionItems[index];
      if (!chosen || !mentionMatch || composing?.area === area || area.readOnly) return;
      const { start, end } = mentionMatch;
      const applied = applyMention(area.value, mentionMatch, chosen.name);
      tokens = [...editMentionTokens(tokens, start, end, applied.value.length - area.value.length + end - start),
        { start, end: start + chosen.name.length + 1, worker_id: chosen.worker.worker_id }];
      area.value = applied.value;
      area.setSelectionRange?.(applied.cursor, applied.cursor);
      saveDraft();
      mentionDismissedAt = null;
      closeMention();
      area.focus?.();
    }

    function updateMention() {
      if (!mentionMenu) return;
      if (area.readOnly || composing?.area === area) {
        closeMention();
        return;
      }
      const start = Number.isInteger(area.selectionStart) ? area.selectionStart : area.value.length;
      const end = Number.isInteger(area.selectionEnd) ? area.selectionEnd : start;
      if (start !== end) {
        closeMention();
        return;
      }
      const nextMatch = mentionQuery(area.value, start);
      if (!nextMatch || tokens.some(token => token.start < nextMatch.end && token.end > nextMatch.start)) {
        mentionDismissedAt = null;
        closeMention();
        return;
      }
      if (mentionDismissedAt === nextMatch.start) {
        closeMention();
        return;
      }
      mentionDismissedAt = null;
      const previousWorker = mentionItems[mentionIndex]?.worker;
      const workers = workerList();
      mentionMatch = nextMatch;
      mentionItems = mentionCandidates(workers, nextMatch.query);
      const kept = previousWorker?.worker_id
        ? mentionItems.findIndex(candidate => candidate.worker.worker_id === previousWorker.worker_id)
        : -1;
      mentionIndex = kept >= 0 ? kept : Math.min(mentionIndex, Math.max(0, mentionItems.length - 1));
      if (mentionItems.length > 0) {
        mentionOptionNodes = mentionItems.map((candidate, index) => {
          const metaText = [
            candidate.user !== '未知' ? candidate.user : null,
            candidate.agent !== '未知' ? candidate.agent : null,
          ].filter(Boolean).join(' · ');
          return make('div', {
            id: 'pmo-mention-option-' + index,
            class: 'mention-option',
            role: 'option',
            'aria-selected': String(index === mentionIndex),
            'data-mention-index': String(index),
            on: {
              pointerdown: event => { event.preventDefault(); },
              mousedown: event => { event.preventDefault(); },
              pointerenter: () => {
                if (mentionIndex === index) return;
                mentionIndex = index;
                syncMentionSelection();
              },
              click: () => selectMention(index),
            },
          },
            statusDot(candidate.status),
            agentAvatar(candidate.worker.tool, candidate.agent),
            make('span', { class: 'mention-name' }, candidate.name),
            metaText && make('span', { class: 'mention-meta muted' }, metaText));
        });
        mentionMenu.replaceChildren(...mentionOptionNodes);
        area.setAttribute('aria-activedescendant', 'pmo-mention-option-' + mentionIndex);
      } else {
        mentionOptionNodes = [];
        mentionMenu.replaceChildren(
          make('p', { class: 'mention-empty muted', role: 'status' }, mentionCandidates(workers).length ? '无匹配成员' : '暂无可提及成员'),
        );
        area.removeAttribute?.('aria-activedescendant');
      }
      setHidden(mentionMenu, false);
      area.setAttribute('aria-expanded', 'true');
    }

    const imageStatus = !item && !workerId && make('p', { class: 'muted', role: 'status', hidden: true });
    const preview = !item && !workerId && make('div', { class: 'composer-images' });
    function renderImages() {
      setHidden(preview, !selected.length);
      preview.replaceChildren(...selected.map(({ url }, index) => make('div', { class: 'composer-image' },
        make('img', { src: url, alt: '待发送图片 ' + (index + 1) }),
        button('×', () => {
          URL.revokeObjectURL(url);
          selected = selected.filter((_, i) => i !== index);
          if (selected.length) imageDrafts.set(key, selected);
          else {
            imageDrafts.delete(key);
            selected = emptyImageSelection;
          }
          showImageError('');
          renderImages();
          updateSend();
          area.focus();
        }, { class: 'composer-image-remove', 'aria-label': '移除图片 ' + (index + 1), disabled: area.readOnly }),
      )));
    }

    function showImageError(message) {
      imageStatus.textContent = message;
      setHidden(imageStatus, !message);
    }

    function addImages(files) {
      if (area.readOnly || !files.length) return;
      const error = imageSelectionError([...selected.map(image => image.file), ...files]);
      showImageError(error);
      if (error) return;
      selected = [...selected, ...files.map(file => ({ file, url: URL.createObjectURL(file) }))];
      imageDrafts.set(key, selected);
      renderImages();
      updateSend();
    }

    const picker = !item && !workerId && make('input', { type: 'file', hidden: true, multiple: true,
      accept: messageImageAccept, disabled: area.readOnly, on: { change: event => {
        addImages(Array.from(event.target.files));
        event.target.value = '';
        area.focus();
      } } });
    const choose = !item && !workerId && button(icon('image'), () => picker.click(), {
      class: 'composer-choose-image', 'aria-label': '添加图片', title: '添加图片', disabled: area.readOnly,
      'data-focus': key + ':image',
    });
    if (preview) renderImages();
    const syncDraft = () => {
      if (mentionMenu) syncMentionTokens();
      saveDraft();
      updateMention();
    };
    const form = make('form', { class: item ? 'card composer stack' : 'pmo-composer', on: { submit: async event => {
      event.preventDefault();
      closeMention();
      const content = area.value.trim();
      if (!item && !workerId) {
        if (!hasContent() || composing?.area === area) return;
        const selection = selected;
        const mentions = [...new Set(tokens.map(token => token.worker_id))].map(worker_id => ({ worker_id }));
        const body = { request_id: crypto.randomUUID(), text: content,
          ...(selection.length && { images: selection.map(image => image.file) }),
          ...(mentions.length && { mentions }) };
        drafts.delete(key);
        imageDrafts.delete(key);
        selected = emptyImageSelection;
        mentionDrafts.delete(key);
        tokens = [];
        previousText = area.value = '';
        renderImages();
        showImageError('');
        updateSend();
        void submitPmoMessage({ scope, spaceId: id, body, selection });
        return;
      }
      const prior = deliveries.get(pendingKey);
      if (!content || composing?.area === area || prior?.state === 'submitting' || item && prior?.state === 'ready') return;
      if (prior?.state === 'unknown' && prior.body.text !== content) {
        announce('请先核对提交结果。');
        return;
      }
      const body = prior?.state !== 'ready' && prior?.body.text === content
        ? prior.body : { request_id: crypto.randomUUID(), text: content };
      deliveries.set(pendingKey, { state: 'submitting', body });
      render();
      const result = await whileWriting(() => item ? api.reply(id, item, body) : api.workerMessage(id, workerId, body));
      if (result.state === 'ready') {
        if (drafts.get(key)?.trim() === content || prior?.state === 'unknown') drafts.delete(key);
        const record = { state: 'ready', body, response: result.value };
        if (item) deliveries.set(pendingKey, record);
        else {
          deliveries.delete(pendingKey);
          deliveries.set(pmoDeliveryKey(scope, body.request_id), { ...record, kind: 'worker-message', spaceId: id, workerId });
        }
      } else {
        deliveries.set(pendingKey, { state: result.state, code: result.code, body });
      }
      const active = route?.state === 'ready' && scope === viewKey(route);
      if (active || item && route?.projectId === id && route.tab === 'pmo') {
        render();
        if (result.state === 'ready') {
          if (active) announce(item ? '回复已保存。' : '消息已入收件箱。');
          void navigate();
        }
      }
    } } }, item
      ? [make('label', { class: 'stack' }, '回复待确认项', area),
        !area.readOnly && text(shortcuts, 'meta'), status,
        make('div', { class: 'row form-actions' }, send)]
      : [imageStatus, mentionMenu, status, make('div', { class: 'composer-bar' }, preview, area, picker, choose, send),
        make('span', { class: 'sr-only', id: 'pmo-composer-shortcuts' }, shortcuts)]);
    if (!item && !workerId) {
      area.addEventListener('paste', event => {
        const files = clipboardImages(event.clipboardData);
        if (!files.length) return;
        event.preventDefault();
        const caption = event.clipboardData.getData?.('text/plain');
        if (caption && !area.readOnly) {
          editSelection = [area.selectionStart, area.selectionEnd];
          area.setRangeText(caption, area.selectionStart, area.selectionEnd, 'end');
          syncDraft();
        }
        addImages(files);
      });
      form.addEventListener('dragover', event => {
        if (Array.from(event.dataTransfer?.types ?? []).includes('Files')) event.preventDefault();
      });
      form.addEventListener('drop', event => {
        const files = Array.from(event.dataTransfer?.files ?? []);
        if (!files.length) return;
        event.preventDefault();
        addImages(files);
      });
    }
    area.addEventListener('input', syncDraft);
    if (mentionMenu) {
      area.addEventListener('beforeinput', event => {
        editSelection = [area.selectionStart, area.selectionEnd];
        if (event.cancelable && !event.isComposing && composing?.area !== area &&
            ['deleteContentBackward', 'deleteContentForward'].includes(event.inputType) &&
            deleteMention(event.inputType === 'deleteContentBackward')) {
          editSelection = undefined;
          event.preventDefault();
        }
      });
      area.addEventListener('click', () => updateMention());
      area.addEventListener('keyup', event => {
        if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) updateMention();
      });
      form.addEventListener('focusout', event => {
        if (!mentionMenu.hidden && event.relatedTarget && !form.contains(event.relatedTarget)) closeMention();
      });
      mentionControllers.set(form, {
        refresh: () => { if (!mentionMenu.hidden) updateMention(); },
        dismissOutside: target => { if (!mentionMenu.hidden && !form.contains(target)) closeMention(); },
      });
    }
    area.addEventListener('keydown', event => {
      if (event.isComposing || event.keyCode === 229 || composing?.area === area || area.readOnly) return;
      if (mentionMenu && ['Backspace', 'Delete'].includes(event.key) && deleteMention(event.key === 'Backspace')) {
        event.preventDefault();
        return;
      }
      if (mentionMenu && !mentionMenu.hidden) {
        if (event.key === 'Escape') {
          event.preventDefault();
          closeMention({ dismiss: true });
          return;
        }
        if (mentionItems.length > 0) {
          if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
            event.preventDefault();
            mentionIndex = (mentionIndex + (event.key === 'ArrowDown' ? 1 : mentionItems.length - 1)) % mentionItems.length;
            syncMentionSelection();
            return;
          }
          if ((event.key === 'Enter' || event.key === 'Tab') &&
              !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey) {
            event.preventDefault();
            if (!event.repeat) selectMention(mentionIndex);
            return;
          }
        }
        if (event.key === 'Enter' && !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey) {
          event.preventDefault();
          return;
        }
      }
      if (event.key !== 'Enter' || event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
      event.preventDefault();
      if (!event.repeat && hasContent()) form.requestSubmit(send);
    });
    area.addEventListener('compositionstart', () => { composing = { area }; });
    area.addEventListener('compositionend', () => {
      const composition = composing;
      if (composition?.area !== area) return;
      // Let the IME commit and its Enter/input events finish before rendering.
      setTimeout(() => {
        if (composing !== composition) return;
        if (mentionMenu) syncMentionTokens();
        saveDraft();
        composing = undefined;
        render();
        if (main.contains(area)) updateMention();
      }, 0);
    });
    return form;
  }

  function approvalCard(spawn) {
    const record = approvals.read(spawn);
    const recorded = record?.spawn;
    const current = spawn.ticket_state === 'expired' || (!record?.body && recorded?.state === 'pending')
      ? spawn : recorded ?? spawn;
    const phase = approvalPhase(current);
    const worker = current.worker_id && workerList().find(item => item.worker_id === current.worker_id);
    const sessionName = (worker && memberName(worker)) || safeLabel(current.role) || 'Worker';
    const focusKey = 'approval:' + spawn.spawn_id;
    const update = async (decision, remember) => {
      const machine = approvals, context = viewKey(route);
      const pending = whileWriting(() => machine.submit(current, decision, remember));
      render();
      const outcome = await pending;
      if (route?.state !== 'ready' || viewKey(route) !== context) return;
      if (outcome?.check) announce(notices[outcome.check] ?? notices.failed);
      if (outcome?.state === 'ready') announce(stateLabels[outcome.spawn.ticket_state === 'expired' ? 'expired' : outcome.spawn.state] ?? '');
      render();
    };
    const retry = record?.body && ['unknown', 'failed'].includes(record.state);
    const retryApprove = retry && record.body.decision === 'approve';
    const retryAutoApprove = retryApprove && record.body.auto_approve_spawn === true;
    const canDecide = record?.state !== 'expired' && current.ticket_state !== 'expired' && current.state === 'pending' && current.binding_hash && (!record?.body || retry);
    return make('article', { class: 'card stack approval', tabindex: '-1', 'data-focus': focusKey },
      make('div', { class: 'row spread' },
        make('h3', {}, 'Router 请求创建新的 Worker'),
        current.state && badge(record?.state === 'expired' || current.ticket_state === 'expired' ? 'expired' : current.state)),
      facts([['Worker 名', sessionName], ['原因', current.reason]]),
      phase && phase !== '已启动' && phase !== '已过期' && text(phase, 'muted'),
      record && !['ready', 'submitting'].includes(record.state) && text(notices[record.state] ?? notices.failed, 'muted'),
      record?.state === 'submitting' && text('正在提交…', 'muted'),
      record?.check && record.check !== record.state && text(notices[record.check] ?? notices.failed, 'muted'),
      canDecide && make('div', { class: 'row form-actions' },
        (!retry || retryAutoApprove) && button(retry ? '重试始终确认' : '始终确认', () => update('approve', true), { 'data-focus': focusKey + ':auto-approve' }),
        (!retry || (retryApprove && !retryAutoApprove)) && button(retry ? '重试批准' : '批准', () => update('approve', false), { class: 'primary', 'data-focus': focusKey + ':approve' }),
        (!retry || record.body.decision === 'reject') && button(retry ? '重试拒绝' : '拒绝', () => update('reject', false), { 'data-focus': focusKey + ':reject' })));
  }

  function hideMessageTime() {
    setHidden(messageTime, true);
  }

  function showMessageTime(event, label) {
    if (event.pointerType === 'touch') return;
    messageTime.textContent = label;
    setHidden(messageTime, false);
    const { width, height } = messageTime.getBoundingClientRect();
    const { clientWidth, clientHeight } = document.documentElement;
    const margin = 8, offset = 12;
    const above = event.clientY - height - offset;
    const top = above >= margin ? above : event.clientY + offset;
    messageTime.style.top = Math.max(margin, Math.min(top, clientHeight - height - margin)) + 'px';
    messageTime.style.left = Math.max(margin, Math.min(event.clientX - width / 2, clientWidth - width - margin)) + 'px';
  }

  function gitHubAuthHint(body) {
    if (typeof body !== 'string') return null;
    const httpsFailure = /(?:could not read username for|authentication failed for) ['"]https:\/\/github\.com(?:[/'"]|$)/i.test(body)
      || /Git 无法读取 GitHub 用户名|Git 需要 GitHub 登录信息，但当前环境无法提供/.test(body);
    const sshFailure = /git@github\.com: permission denied \(publickey\)/i.test(body);
    if (!httpsFailure && !sshFailure) return null;
    return make('section', { class: 'stack' },
      make('strong', {}, '需要 GitHub 仓库授权'),
      text(httpsFailure
        ? '在运行 Connie 的电脑上打开终端。若已安装 GitHub CLI，运行 gh auth login，选择 GitHub.com 和 HTTPS，并同意为 Git 设置认证。也可以使用系统的 Git 凭据管理器。'
        : '在运行 Connie 的电脑上打开终端，确认 GitHub 账号已绑定 SSH 公钥，且该账号有权访问这个仓库。'),
      text('在终端用同一个仓库地址运行 git ls-remote 验证访问权限，然后回到会话请 Connie 重试。请在 GitHub 或终端的认证界面输入凭据。'),
      make('a', {
        href: 'https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-authentication-to-github#authenticating-with-the-command-line',
        target: '_blank', rel: 'noopener noreferrer',
      }, 'GitHub 命令行授权指南'));
  }

  function messageImages(sources) {
    if (!sources?.length) return null;
    return make('div', { class: 'message-images' }, sources.map((src, index) => {
      const label = '消息图片 ' + (index + 1);
      const placeholder = make('span', { class: 'message-image-error', hidden: true,
        role: 'img', 'aria-label': label + '加载失败' }, '图片加载失败');
      const image = make('img', { alt: label, decoding: 'async', on: { error: () => {
        setHidden(image, true);
        setHidden(placeholder, false);
      } } });
      image.setAttribute('src', src);
      return [image, placeholder];
    }));
  }

  function eventCard(event, allowReply, replied, chatRole, { summary = false } = {}) {
    const data = event.data;
    const body = data.text ?? data.question ?? data.summary ?? data.instruction ?? data.reason ?? data.task?.instruction;
    const routerReply = chatRole === 'agent' && event.kind === 'reply';
    const message = chatRole === 'user' || routerReply;
    const workerMessage = isWorkerMessage(event);
    const userDirect = workerMessage && data.sender_role === 'user';
    const workerId = workerMessage ? directWorker(data) : undefined;
    const label = routerReply ? 'Router 回复' : userDirect ? '用户发给 Worker 的消息' :
      workerMessage ? 'Router 给 Worker 的消息' : eventNames[event.kind];
    const timestamp = Number.isFinite(data.created_at) ? date(data.created_at) : undefined;
    const references = data.artifact_ids?.filter(validID).map(id => make('span', { class: 'badge mono' }, '产物 ' + id));
    const taskID = data.task_id ?? data.task?.task_id;
    const delivery = ({ unsupported: '宿主不支持此操作', failed: '投递失败', unknown: '投递结果待核实' })[data.delivery_state];
    const reason = ({ host_unavailable: '宿主缺少投递能力', host_rejected: '宿主拒绝投递',
      host_unconfirmed: '宿主未返回可验证回执', target_stopped: '目标任务已停止' })[data.delivery_reason];
    const replyOutcome = routerReplyOutcomeLabels.get(data.reply_outcome);
    const images = chatRole === 'user' && validID(data.message_id) && data.images?.map(image =>
      '/v1/collab/workbench' + messageImagePath(route.projectId, data.message_id, image.image_id));
    const workerStatus = route.workerId && userDirect &&
      ({ queued: '已入箱', delivered: '已提醒', read: '已读' })[data.delivery_state];
    const content = [
      summary
        ? routeLink('查看 ' + nameOf(workerId) + ' 的会话', { ...base(), workerId },
          { class: 'action', 'data-focus': 'worker-message:' + event.cursor })
        : [messageImages(images), body && text(body)],
      !summary && (routerReply || ['result', 'blocked', 'failed'].includes(event.kind)) && gitHubAuthHint(body),
      !summary && (!route.workerId || userDirect) && [
        delivery && badge(data.delivery_state, delivery),
        workerStatus && text(workerStatus, 'meta'),
        reason && text(reason, 'muted'),
        replyOutcome && badge(data.reply_outcome, replyOutcome),
      ],
      references?.length ? make('div', { class: 'row' }, references) : null,
      taskID && routeLink('查看任务', { ...base(), tab: 'tasks', item: taskID, from: 'pmo', fromWorkerId: route.workerId },
        { class: 'action', 'data-focus': 'event-task:' + event.cursor }),
    ];
    return make('article', {
      class: 'stack entry chat-bubble chat-' + chatRole,
      'aria-label': message ? [label, timestamp].filter(Boolean).join('，') : undefined,
      on: message && timestamp ? {
        pointerenter: event => showMessageTime(event, timestamp),
        pointerleave: hideMessageTime,
      } : undefined,
    }, (!message || userDirect) && make('div', { class: 'row meta' },
      make('h3', { class: 'meta' }, label), timestamp && make('time', { class: 'meta' }, timestamp)),
    content,
    allowReply && ['question', 'decision'].includes(event.kind) && validID(data.work_id) &&
      !replied.has(data.work_id) && composer(data.work_id));
  }

  function optimisticUserEntry(deliveryKey, record, { writable, replied, receipts }) {
    const localImages = record.selection?.map(({ url }) => url);
    const body = record.body.text && text(record.body.text);
    if (record.state === 'submitting') {
      return make('article', {
        class: 'stack entry chat-bubble chat-user',
        'aria-label': '用户消息',
        'data-request-id': record.body.request_id,
        'data-delivery-state': 'submitting',
      }, messageImages(localImages), body);
    }
    if (record.state === 'ready') {
      const receipt = record.response?.delivery_id && receipts.get(record.response.delivery_id);
      const answered = validID(record.response?.message_id) && replied.has(record.response.message_id);
      const effectiveState = answered ? 'answered' : (receipt?.delivery_state ?? record.response?.delivery_state);
      const cardNode = eventCard({
        cursor: 'optimistic:' + record.body.request_id,
        kind: 'message',
        data: {
          ...record.response,
          text: record.response?.text ?? record.body.text,
          delivery_state: effectiveState,
          delivery_reason: answered ? undefined : receipt?.delivery_reason,
        },
      }, writable, replied, 'user');
      cardNode.setAttribute('data-request-id', record.body.request_id);
      return cardNode;
    }
    const unknown = record.state === 'unknown';
    const retryLabel = unknown ? '投递失败，结果待核实，点击重新发送' : '投递失败，点击重新发送';
    const retryButton = make('button', {
      type: 'button',
      class: 'chat-retry',
      'aria-label': retryLabel,
      title: retryLabel,
      'data-focus': 'pmo-retry:' + record.body.request_id,
      'data-request-id': record.body.request_id,
      disabled: !writable,
      on: {
        click: () => {
          if (!writable) return;
          void submitPmoMessage({ scope: record.scope, spaceId: record.spaceId, deliveryKey });
        },
      },
    }, icon('alert', 20));
    retryButton.disabled = !writable;
    const bubble = make('article', {
      class: 'stack entry chat-bubble chat-user',
      'aria-label': unknown ? '用户消息，投递结果待核实' : '用户消息，投递失败',
      'data-request-id': record.body.request_id,
      'data-delivery-state': record.state,
    },
      messageImages(localImages), body,
      record.message && text(record.message, 'muted'),
      unknown && badge('unknown', '投递结果待核实'));
    return make('div', {
      class: 'chat-user-row',
      'data-request-id': record.body.request_id,
      'data-delivery-state': record.state,
    }, retryButton, bubble);
  }

  function repliedItems(events) {
    const replied = new Set(events.filter(entry => entry.kind === 'reply').map(entry => entry.data.item_id).filter(validID));
    for (const delivery of deliveries.values()) {
      if (delivery.state === 'ready' && delivery.response?.space_id === route.projectId && delivery.response.item_id) {
        replied.add(delivery.response.item_id);
      }
    }
    return replied;
  }

  function workerConversation() {
    const worker = route.workerId && selectedWorker();
    const space = view.overview.value?.space;
    const ready = view.overview.state === 'ready' && view.log.state === 'ready' && view.workers.state === 'ready';
    const writable = ready && worker?.state === 'attached' && ['ready', 'running', 'waiting_user'].includes(space?.state);
    const events = list('log');
    const replies = repliedItems(events);
    const timeline = associateConversationEvents(events, view.overview.value?.tasks);
    const scoped = timeline.filter(entry => route.workerId && entry.workerId === route.workerId);
    const workIds = new Set(scoped.map(entry => entry.data.work_id).filter(validID));
    const entries = scoped.flatMap(entry => {
      if (['started', 'bound'].includes(entry.kind) && validID(entry.data.spawn_id)) {
        return text('Worker 已启动', 'worker-started muted');
      }
      const message = isWorkerMessage(entry);
      if (!message && !['question', 'decision', 'reply', 'result', 'blocked', 'failed'].includes(entry.kind)) return [];
      const user = message ? entry.data.sender_role === 'user' : entry.kind === 'reply' && validID(entry.data.reply_id);
      return eventCard(entry, Boolean(writable), replies, user ? 'user' : 'agent');
    });
    for (const record of deliveries.values()) {
      if (record.kind === 'worker-message' && record.spaceId === route.projectId && record.workerId === route.workerId &&
          !workIds.has(record.response.work_id)) {
        entries.push(eventCard({ kind: 'message', data: record.response }, false, replies, 'user'));
      }
    }
    const pending = route.workerId && deliveries.get(composerKey(route));
    if (pending?.state === 'submitting') entries.push(text('正在提交…', 'muted'));
    const readOnly = worker && ready && !writable && (space?.state === 'finished'
      ? '项目已结束，仍可查看协作记录。'
      : worker.state === 'attached' ? '项目当前不可发送消息。' : '该 Worker 正在退出或已退出，仍可查看协作记录。');
    return { writable: Boolean(writable), stream: make('section', { class: 'stack chat-stream', 'aria-label': '会话记录' },
      text('这里只展示 Connie 协作内容。发送消息会写入 Worker 收件箱。', 'meta'),
      workerReadFailed && notice('failed', '成员读取失败，将自动重试。'),
      readOnly && notice('invalid', readOnly),
      entries.length ? entries : failure(view.log, '暂无协作消息')) };
  }

  function commandApprovalControls(kind, approval) {
    const session = kind === 'session' || kind === 'worker-session';
    const worker = kind === 'worker' || kind === 'worker-session';
    const id = approval?.id;
    if (!validID(id) || (!session && !(approval.expires_at > now()))) return null;
    const member = worker && workerList().find(candidate => candidate.worker_id === approval.worker_id);
    const workerName = worker && (memberName(member, approval.worker_id) ?? approval.worker_id);
    let form = commandApprovalForms.get(id);
    if (form?.kind !== kind) {
      form = { kind };
      commandApprovalForms.set(id, form);
    }
    const space = route.projectId;
    if (form.done) return null;
    const submit = async (action, expectedState, message) => {
      if (form.busy || form.done || (!session && approval.expires_at <= now())) return;
      form.busy = true;
      form.error = '';
      render();
      const result = await whileWriting(() => api.respondToRouterApproval(space, {
        request_id: crypto.randomUUID(), id, action,
      }));
      form.busy = false;
      form.done = result.state === 'ready' && result.value?.state === expectedState;
      if (route?.projectId === space) {
        if (form.done) announce(message);
        else form.error = result.code === 'expired' ? '审批状态已失效。' : '未能确认审批结果。';
        render();
        void navigate();
      }
    };
    const error = form.error && make('p', { role: 'status', class: 'muted' }, form.error);
    if (session) return make('div', { class: 'row' },
      text(worker ? 'Worker 命令审批 · ' + workerName + ' · 本会话始终批准' : 'Router 命令审批 · 本会话始终批准'),
      button('恢复逐次审批', () => submit('revoke_session', 'session_revoked',
        worker ? '已恢复该 Worker 命令的逐次审批。' : '已恢复 Router 命令的逐次审批。'),
      { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':revoke' }), error);

    const details = worker ? [
      ['Worker', workerName],
      ['任务', approval.task_id, true],
    ] : [];
    return make('article', { class: 'card stack approval' },
      make('h3', {}, worker ? 'Worker 命令审批' : 'Router 命令审批'),
      facts([...details, ['工作目录', approval.cwd, true]]),
      make('pre', { class: 'prose mono' }, approval.command),
      worker
        ? text('始终批准会自动放行该 Worker 本会话后续申请在沙箱外执行的命令。', 'muted')
        : text('始终批准会自动放行本会话后续申请在沙箱外执行的命令。', 'muted'),
      error,
      make('div', { class: 'row form-actions' },
        button('拒绝', () => submit('reject', 'rejected', '已拒绝这条命令。'),
          { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':reject' }),
        button('始终批准', () => submit('approve_session', 'session_approved',
          worker ? '已为该 Worker 会话启用始终批准。' : '已为本会话启用始终批准。'),
          { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':session' }),
        button('批准本次', () => submit('approve', 'approved', '已批准本次命令。'),
          { class: 'primary', disabled: form.busy, 'data-focus': 'command-approval:' + id + ':approve' })));
  }

  function conversation() {
    const waitingForWelcome = welcomePending() && welcomeTimer !== undefined;
    const events = waitingForWelcome ? list('log').filter(event => !isRouterWelcome(event)) : list('log');
    const project = activeProject();
    const pmoDeliveries = pmoDeliveriesForSpace(route.projectId);
    const messageIDs = new Set(events.filter(isUserMessage).map(e => e.data.message_id).filter(validID));
    for (const [, record] of pmoDeliveries) {
      if (record.state === 'ready' && validID(record.response?.message_id)) messageIDs.add(record.response.message_id);
    }
    const replied = repliedItems(events);
    const spawns = new Map(approvals.forSpace(route.projectId).map(r => [r.spawn.spawn_id, r.spawn]));
    for (const spawn of list('approvals')) spawns.set(spawn.spawn_id, spawn);
    const receipts = new Map(events
      .filter(e => e.kind === 'delivery_receipt' && validID(e.data.delivery_id))
      .map(e => [e.data.delivery_id, e.data]));
    const replyOutcomes = new Map(events.filter(e => e.kind === 'router_reply_closed' &&
      validID(e.data.item_id) && routerReplyOutcomeLabels.has(e.data.outcome)).map(e => [e.data.item_id, e.data.outcome]));
    const requests = new Set(events.filter(entry => entry.kind === 'spawn_requested').map(entry => entry.data.spawn_id));
    const timeline = events.filter(entry => entry.kind !== 'worker_removed' &&
      (entry.kind !== 'spawn' || !requests.has(entry.data.spawn_id))).map(entry => {
      const receipt = entry.kind !== 'delivery_receipt' && validID(entry.data.delivery_id) && receipts.get(entry.data.delivery_id);
      const answered = isUserMessage(entry) && validID(entry.data.message_id) && replied.has(entry.data.message_id);
      const replyOutcome = isUserMessage(entry) && !answered ? replyOutcomes.get(entry.data.message_id) : undefined;
      if ((!receipt && !answered && !replyOutcome) || entry.data.delivery_state === 'read') return entry;
      return { ...entry, data: { ...entry.data, reply_outcome: replyOutcome,
        delivery_state: answered ? 'answered' : (receipt?.delivery_state ?? entry.data.delivery_state),
        delivery_reason: answered ? undefined : (receipt ? receipt.delivery_reason : entry.data.delivery_reason) } };
    });
    const spaceState = view.overview.value?.space.state ?? project?.state;
    const writable = view.overview.state === 'ready' && view.log.state === 'ready' && spaceState !== 'finished';
    // A completed Workbench turn bounds the shared waiting indicator. Older
    // messages stay in history, and IM replies still match their own messages.
    const lastClosedWorkbenchTurn = timeline.findLastIndex(entry => isUserMessage(entry) && !validID(entry.data.origin_channel) &&
      (entry.data.delivery_state === 'answered' || entry.data.reply_outcome));
    const currentMessages = new Set(timeline.filter((entry, index) => isUserMessage(entry) &&
      (index > lastClosedWorkbenchTurn || validID(entry.data.origin_channel))));
    let optimisticAwaitingReply = false;
    const optimisticEntries = [];
    const matchedDeliveries = matchPmoDeliveries(route.projectId, timeline, pmoDeliveries);
    for (const [deliveryKey, record] of pmoDeliveries) {
      const matched = matchedDeliveries.get(deliveryKey);
      if (matched) {
        if ((record.state === 'submitting' || record.state === 'ready') && currentMessages.has(matched) &&
            !matched.data.reply_outcome && !terminalDeliveryStates.has(matched.data.delivery_state)) {
          optimisticAwaitingReply = true;
        }
        continue;
      }
      if (record.state === 'submitting') {
        optimisticAwaitingReply = true;
      } else if (record.state === 'ready') {
        const receipt = record.response?.delivery_id && receipts.get(record.response.delivery_id);
        const answered = validID(record.response?.message_id) && replied.has(record.response.message_id);
        const effectiveState = answered ? 'answered' : (receipt?.delivery_state ?? record.response?.delivery_state);
        if (!replyOutcomes.has(record.response?.message_id) && !terminalDeliveryStates.has(effectiveState)) {
          optimisticAwaitingReply = true;
        }
      }
      optimisticEntries.push(optimisticUserEntry(deliveryKey, record, { writable, replied, receipts }));
    }
    const awaitingReply = spaceState !== 'finished' && (optimisticAwaitingReply ||
      [...currentMessages].some(entry => entry.data.delivery_state === 'delivered' && validID(entry.data.message_id) && !entry.data.reply_outcome));
    const entries = timeline.flatMap(e => {
      if (approvalEntry(e)) {
        const { spawn_id, reason } = e.data;
        const spawn = spawns.get(spawn_id) ?? { spawn_id, space_id: route.projectId, reason };
        spawns.delete(spawn_id);
        return approvalCard(spawn);
      }
      if (['started', 'bound'].includes(e.kind) && validID(e.data.spawn_id)) {
        const sessionName = safeLabel(e.data.session_name);
        return text(sessionName ? 'Worker 已启动 · ' + sessionName : 'Worker 已启动', 'worker-started muted');
      }
      // Router replies reference a user message or use a work item without a user reply ID.
      const routerReply = e.kind === 'reply' && (messageIDs.has(e.data.item_id) || (e.data.work_id && !e.data.reply_id));
      const workerMessage = isWorkerMessage(e);
      const userEvent = isUserMessage(e) || (e.kind === 'reply' && !routerReply);
      const agentEvent = workerMessage || routerReply || ['question', 'decision', 'result', 'blocked', 'failed'].includes(e.kind) ||
        (e.kind === 'wake' && e.data.delivery_state === 'failed');
      return userEvent || agentEvent ? eventCard(e, writable, replied, userEvent ? 'user' : 'agent', { summary: workerMessage }) : [];
    });
    // Older pending applications may predate the request event.
    const approval = view.routerApproval?.value;
    const commandApprovals = [
      commandApprovalControls('router', approval?.pending),
      ...(approval?.workerPending ?? []).map(request => commandApprovalControls('worker', request)),
    ].filter(Boolean);
    entries.push(...[...spawns.values()].map(spawn => approvalCard(spawn)), ...optimisticEntries, ...commandApprovals);
    return { writable, stream: make('section', { class: 'stack chat-stream', 'aria-label': '会话记录' },
      entries.length ? entries : !waitingForWelcome && failure(view.log, '暂无会话记录。'),
      awaitingReply && make('div', { class: 'chat-bubble chat-agent reply-wait', role: 'status' },
        make('span', { class: 'sr-only' }, '正在等待 Router 回复'),
        make('span', { 'aria-hidden': 'true' }), make('span', { 'aria-hidden': 'true' }), make('span', { 'aria-hidden': 'true' })),
      view.approvals.state !== 'ready' && failure(view.approvals, '启动审批暂不可用。')) };
  }

  function artifactCard(asset) {
    return make('article', { class: 'artifact-item stack' },
      make('div', { class: 'row spread' },
        make('span', { class: 'mono' }, asset.artifact_id),
        asset.published ? badge('ready', '服务端已发布') : badge('unknown', '字节尚未发布')),
      facts([
        ['媒体类型', asset.type],
        ['字节数', Number.isFinite(asset.size) ? String(asset.size) : undefined],
        ['摘要', asset.hash, true],
      ]),
      text('当前仅提供元数据。正文与下载尚未接通。', 'muted'));
  }

  function tasksView() {
    const dest = { ...base(), tab: 'tasks' };
    const source = view.tasks;
    if (source?.state !== 'ready') return failure(source);
    const groups = { queued: [], active: [], finished: [] };
    for (const task of source.value) groups[taskGroups.get(task.state) ?? 'active'].push(task);
    return make('section', { class: 'task-board', 'aria-label': '任务看板' },
      taskColumns.map(([key, label]) => make('section', { class: 'task-column', 'data-group': key, 'aria-label': label },
        make('header', { class: 'row task-column-heading' },
          make('h2', { class: 'task-column-label' }, label),
          make('span', { class: 'muted', 'aria-label': groups[key].length + ' 项任务' }, String(groups[key].length))),
        groups[key].map(task => routeLink([
          make('span', { class: 'task-card-name' }, task.title || task.instruction),
          !primaryTaskStates.has(task.state) && badge(task.state, task.state === 'unknown' ? '状态待核实' : undefined),
          task.cancel_requested && key !== 'finished' && badge('pending', '已请求取消'),
        ], { ...dest, item: task.task_id }, {
          class: 'task-card', title: task.instruction, 'aria-current': task.task_id === route.item ? 'page' : undefined,
        })))));
  }

  function renderTaskDrawer() {
    const key = route?.state === 'ready' && route.tab === 'tasks' && route.item &&
      view?.overview?.state !== 'forbidden' ? viewKey(route) : undefined;
    if (!key) {
      if (renderedTaskDrawer !== undefined) taskDrawerContent.replaceChildren();
      drawerItem = renderedTaskDrawer = undefined;
      if (taskDrawer.open) taskDrawer.close();
      return;
    }
    const item = view?.task?.value;
    const detail = item?.task;
    const worker = detail && nameOf(detail.worker_id);
    const note = detail && completionNote(detail);
    const snapshot = JSON.stringify([key, route.from, route.fromWorkerId, currentWorkers(), view?.task, worker]);
    if (snapshot !== renderedTaskDrawer) {
      const y = drawerItem === key ? taskDrawerContent.scrollTop : 0;
      const active = document.activeElement;
      const backTarget = taskReturnRoute();
      taskDrawerContent.replaceChildren(...[
        backTarget.tab === 'pmo' && make('div', {}, back(backTarget)),
        detail ? card(
        make('div', { class: 'row' }, badge(detail.state)),
        text(detail.instruction),
        facts([
          ['任务', detail.task_id, true],
          ['成员', worker],
          ['派发时间', date(detail.created_at)],
          ['开始时间', date(detail.started_at)],
          ['结束时间', date(detail.finished_at)],
          ['结果回传', date(detail.result_at)],
          ['排队', detail.queued ? '等待领取' : undefined],
          ['取消请求', detail.cancel_requested ? '已请求' : undefined],
        ]),
        detail.result_conflict && text('结果摘要与执行停止证据的终态不一致。', 'muted'),
        note && text(note, 'muted'),
        item.result?.summary && text(item.result.summary),
        gitHubAuthHint(item.result?.summary),
        make('h3', {}, '关联产物'),
        item.artifacts.length
          ? make('div', { class: 'stack' }, item.artifacts.map(artifactCard))
          : text('暂无关联产物。', 'muted'))
        : failure(view?.task),
      ].filter(Boolean));
      restoreFocus(taskDrawerContent, active);
      taskDrawerContent.scrollTop = y;
      drawerItem = key;
      renderedTaskDrawer = snapshot;
    }
    if (!taskDrawer.open) {
      taskDrawer.showModal();
      taskDrawerClose.focus({ preventScroll: true });
    }
  }

  function restoreFocus(container, active) {
    const key = active?.dataset?.focus;
    if (!key || container.contains(active)) return;
    const candidates = [...container.querySelectorAll('[data-focus]')];
    const next = candidates.find(node => node.dataset.focus === key && !node.disabled) ??
      candidates.find(node => key.startsWith(node.dataset.focus + ':'));
    next?.focus({ preventScroll: true });
    if (typeof active.setSelectionRange === 'function' && active.selectionStart !== null) {
      next?.setSelectionRange?.(active.selectionStart, active.selectionEnd, active.selectionDirection);
      if (next) [next.scrollLeft, next.scrollTop] = [active.scrollLeft, active.scrollTop];
    }
  }

  async function submitProjectName(event, current) {
    event.preventDefault();
    if (projectEdit !== current || current.pending) return;
    const name = current.draft.trim();
    if (!name) {
      current.message = '请输入项目名称。';
      render();
      announce(current.message);
      return;
    }
    if (current.body?.name !== name) current.body = { request_id: crypto.randomUUID(), name };
    current.pending = true;
    current.message = '';
    render();
    const result = await whileWriting(() => api.renameSpace(current.id, current.body));
    current.pending = false;
    if (result.state === 'ready') {
      projects = { ...projects, value: projectList().map(project => project.project_id === current.id
        ? { ...project, name: result.value.name } : project) };
      if (route?.projectId === current.id && view?.overview?.state === 'ready') {
        view.overview.value.space.name = result.value.name;
      }
      current.draft = result.value.name;
      current.body = undefined;
      if (layer.open && layer.dataset.mode === 'delete' && deletion?.id === current.id && deletion.state !== 'submitting') {
        fillLayer('delete');
      }
      announce('项目已改名。');
    } else {
      if (result.state !== 'unknown') current.body = undefined;
      current.message = result.code === 'invalid_display_name' ? '此名称不可用，请修改后重试。'
        : result.state === 'unknown' ? notices.unknown : '改名失败，请重试。';
      announce(current.message);
    }
    render();
  }

  function projectNameForm(projectTitle) {
    const current = projectEdit;
    if (!current) {
      const edit = button('修改项目名称', () => {
        projectEdit = { id: route.projectId, draft: projectTitle };
        render();
        main.querySelectorAll('input')[0]?.focus();
      }, { 'data-focus': 'edit-project-name' });
      return make('div', { class: 'row' }, edit);
    }
    const field = make('input', {
      id: 'settings-project-name', name: 'name', readonly: current.pending,
      value: current.draft, 'data-focus': 'settings-project-name',
    });
    field.addEventListener('input', () => { current.draft = field.value; });
    const cancel = button('取消', () => {
      projectEdit = undefined;
      render();
      [...main.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === 'edit-project-name')?.focus();
    }, { disabled: current.pending, 'data-focus': 'cancel-project-name' });
    return make('form', { class: 'stack create-form', on: { submit: event => void submitProjectName(event, current) } },
      make('label', { class: 'stack', for: 'settings-project-name' }, '项目名称', field),
      current.message && make('p', { class: 'callout create-status', role: 'alert' }, current.message),
      current.pending && text('正在提交…', 'muted'),
      make('div', { class: 'row form-actions' }, cancel,
        make('button', { type: 'submit', class: 'primary', disabled: current.pending, 'data-focus': 'save-project-name' }, '保存')));
  }

  function settingsView(projectTitle) {
    const remove = button('删除项目', () => {
      if (deletion?.id !== route.projectId) deletion = { id: route.projectId };
      showLayer('delete', remove);
    }, { class: 'danger', 'data-focus': 'delete-project', 'aria-haspopup': 'dialog',
      'aria-expanded': String(Boolean(layer.open && layer.dataset.mode === 'delete')) });
    const id = route.projectId;
    const enabled = view.overview.value.space.auto_approve_spawn === true;
    const change = async event => {
      if (savingSpawnAutoApproval.has(id)) return;
      const next = event.currentTarget.value === 'true';
      savingSpawnAutoApproval.set(id, next);
      render();
      const result = await whileWriting(() => api.setSpawnAutoApproval(id, next, crypto.randomUUID()));
      savingSpawnAutoApproval.delete(id);
      if (route?.projectId !== id) return;
      if (result.state === 'ready' && view?.overview?.state === 'ready') {
        view.overview.value.space.auto_approve_spawn = result.value.auto_approve_spawn;
      }
      announce(result.state === 'ready' ? 'Worker 启动审批已设为' + (next ? '始终确认。' : '每次确认。') :
        notices[result.state] ?? notices.failed);
      render();
    };
    const select = make('select', {
      id: 'spawn-auto-approval', disabled: savingSpawnAutoApproval.has(id),
      'data-focus': 'spawn-auto-approval', on: { change },
    }, make('option', { value: 'false' }, '每次确认'), make('option', { value: 'true' }, '始终确认'));
    select.value = String(savingSpawnAutoApproval.get(id) ?? enabled);
    return make('div', { class: 'reading stack' },
      projectNameForm(projectTitle),
      make('label', { class: 'stack' }, 'Worker 启动审批', select),
      commandApprovalControls('session', { id: view.routerApproval?.value?.sessionApprovalID }),
      ...(view.routerApproval?.value?.workerSessionApprovals ?? []).map(grant => commandApprovalControls('worker-session', grant)),
      imSettings(), make('div', {}, remove));
  }

  function imSettings() {
    const project = route.projectId;
    const source = view.im;
    const heading = make('h2', {}, '关联 IM');
    if (source?.state !== 'ready') {
      return make('section', { class: 'card stack' }, heading, notice(source?.state ?? 'loading'));
    }
    const { binding, bots, channels } = source.value;
    const draft = imDrafts.get(project) ?? { provider: binding?.provider ?? 'none', bot_id: binding?.bot_id ?? '',
      chat_id: binding?.chat_id ?? '', chat_name: binding?.chat_name ?? '', disable_reactions: Boolean(binding?.disable_reactions),
      senders: Object.entries(binding?.allowed_senders ?? {}).map(([id, name]) => name ? `${id}=${name}` : id).join('\n') };
    const busy = draft.state === 'submitting';
    const channel = channels.find(item => item.id === draft.provider);
    const savedChannel = channels.find(item => item.id === binding?.provider);
    const availableBots = bots.filter(bot => bot.provider === draft.provider);
    const set = (key, value) => {
      imDrafts.set(project, draft);
      if (key === 'provider' && value !== draft.provider) {
        Object.assign(draft, { bot_id: '', chat_id: '', chat_name: '', senders: '', disable_reactions: false });
      }
      draft[key] = value;
      draft.message = '';
    };
    const select = (key, label, options, refresh = false) => {
      const field = make('select', { 'data-focus': 'im:' + key, disabled: busy, on: { change: event => {
        set(key, event.target.value);
        if (refresh) render();
      } } }, options.map(([value, label]) => make('option', { value, selected: value === draft[key] }, label)));
      field.value = draft[key];
      return make('label', { class: 'stack im-field' }, label, field);
    };
    const input = (key, label, tag = 'input', attrs = {}, description) => make('label', { class: 'stack im-field' }, label,
      make(tag, { value: draft[key], 'data-focus': 'im:' + key, disabled: busy,
        on: {
          input: event => set(key, event.target.value),
          compositionstart: event => { composing = event.target; },
          compositionend: event => { composing = undefined; set(key, event.target.value); render(); },
        }, ...attrs }), description);
    const showError = message => {
      draft.message = message;
      if (route?.projectId === project && route.tab === 'settings') {
        announce(message);
        render();
      }
    };
    const submit = async event => {
      event.preventDefault();
      if (busy || draft.state === 'submitting') return;
      imDrafts.set(project, draft);
      let settings = { provider: 'none' };
      if (draft.provider !== 'none') {
        const pairs = draft.senders.split('\n').map(line => line.trim()).filter(Boolean).map(line => {
          const separator = line.indexOf('=');
          return separator === -1 ? [line, ''] : [line.slice(0, separator).trim(), line.slice(separator + 1).trim()];
        });
        const senders = Object.fromEntries(pairs);
        const chat = draft.chat_id.trim(), name = draft.chat_name.trim();
        if (!channel || !availableBots.some(bot => bot.id === draft.bot_id) || !validID(chat) || [...name].length > 160 ||
            !pairs.length || pairs.length > 100 || Object.keys(senders).length !== pairs.length ||
            pairs.some(([id, label]) => !validID(id) || [...label].length > 160)) {
          return showError('请选择机器人，填写会话 ID 和至少一位授权成员。成员 ID 不能重复。');
        }
        settings = { provider: channel.id, bot_id: draft.bot_id, chat_id: chat, allowed_senders: senders,
          ...(name && { chat_name: name }), ...(channel.reactions && draft.disable_reactions && { disable_reactions: true }) };
      }
      const input = JSON.stringify(settings);
      if (draft.pending?.input !== input) draft.pending = { input, id: crypto.randomUUID() };
      draft.state = 'submitting';
      render();
      const result = await whileWriting(() => api.saveIM(project, { ...settings, request_id: draft.pending.id }));
      draft.state = 'idle';
      if (result.state === 'ready') {
        imDrafts.delete(project);
        if (route?.projectId === project && route.tab === 'settings' && view) {
          view.im = result;
          announce(result.value.binding ? 'IM 关联已保存。' : '已取消 IM 关联。');
          render();
        }
      } else {
        showError(result.state === 'conflict' ? '保存发生冲突，请确认该机器人和群是否已关联其他项目，以及当前项目的状态。'
          : result.state === 'unknown' ? notices.unknown : '保存失败，请检查关联配置后重试。');
      }
    };
    const channelOptions = [['none', '未关联'], ...channels.map(item => [item.id, item.display_name])];
    if (binding && !savedChannel) channelOptions.push([binding.provider, '原渠道已不可用']);
    const botOptions = [['', '请选择机器人'], ...availableBots.map(bot => [bot.id, bot.display_name])];
    if (binding?.provider === draft.provider && !availableBots.some(bot => bot.id === binding.bot_id)) {
      botOptions.push([binding.bot_id, '原机器人已不可用']);
    }
    return make('section', { class: 'card stack im-setting' }, heading,
      binding && text('已关联 ' + (savedChannel?.display_name ?? binding.provider) + ' · ' + (binding.chat_name || binding.chat_id), 'muted'),
      make('form', { class: 'stack', on: { submit } }, select('provider', '渠道', channelOptions, true),
        channel && [
          select('bot_id', '机器人', botOptions),
          !availableBots.length && text('请先在 Server 注册该渠道的机器人。', 'muted'),
          input('chat_id', '会话 ID', 'input', { placeholder: channel.chat_hint, required: true }),
          input('chat_name', '会话名称（可选）'),
          input('senders', '授权成员', 'textarea', { rows: 3, required: true },
            make('small', { class: 'muted' }, channel.sender_hint ?? '每行一个成员 ID，可写成 ID=显示名。')),
          channel.reactions && make('label', { class: 'row' }, make('input', { type: 'checkbox', checked: !draft.disable_reactions,
            'data-focus': 'im:reactions', disabled: busy, on: { change: event => set('disable_reactions', !event.target.checked) } }), '发送表情回执'),
        ],
        draft.message && make('p', { role: 'alert' }, draft.message),
        make('div', { class: 'row form-actions' }, make('button', { class: 'primary', type: 'submit', disabled: busy,
          'data-focus': 'im:save' }, busy ? '正在保存…' : '保存关联'))));
  }

  function render() {
    const active = document.activeElement;
    const [x, y] = [projectScroller?.scrollLeft ?? 0, projectScroller?.scrollTop ?? 0];
    const isProject = route?.state === 'ready';
    renderTaskDrawer();
    const name = isProject ? (activeProject()?.name ?? '选择项目') : '选择项目';
    const projectName = $('project-name');
    if (projectName.textContent !== name) projectName.textContent = name;
    if (isProject) projectName.setAttribute('title', name);
    else projectName.removeAttribute?.('title');
    renderProjectMenu();
    const workspace = $('workspace');
    if (workspace) workspace.dataset.page = isProject ? 'project' : 'workbench';
    if (!isProject) finishRailDrag({ commit: true });
    setHidden($('rail'), !isProject);
    setHidden($('menu'), !isProject);

    const members = $('members');
    if (members) {
      if (!isProject) {
        if (renderedRail !== undefined) {
          renderedRail = undefined;
          memberGroupRefs.rail.clear();
          members.replaceChildren();
        }
      } else {
        const railSnapshot = JSON.stringify([route.projectId, route.tab, route.workerId, route.invalidWorker, mockRouter, view?.overview?.state, routerStatus(), routerName(), currentWorkers()]);
        if (renderedRail !== railSnapshot) {
          const railActive = members.contains(active) ? active : null;
          const railScroll = [members.scrollLeft, members.scrollTop];
          renderedRail = railSnapshot;
          members.replaceChildren(...memberListNodes('rail'));
          restoreFocus(members, railActive);
          [members.scrollLeft, members.scrollTop] = railScroll;
        }
      }
    }

    if (composing && view?.overview?.state !== 'forbidden') return;
    composing = undefined;
    const mainActive = main.contains(active) ? active : null;
    const imDraft = route?.tab === 'settings' ? imDrafts.get(route.projectId) : undefined;
    const snapshot = JSON.stringify([route, isProject ? activeProject()?.name : projectList(), view, staleView, workerReadFailed, invalidWorkerHash, previousConversationWorker,
      approvals.forSpace(route?.projectId), [...commandApprovalForms], [...deliveries], welcomePending(), savingSpawnAutoApproval.get(route?.projectId),
      imDraft?.provider ?? view?.im?.value?.binding?.provider ?? 'none', imDraft?.state, imDraft?.message,
      projectEdit && [projectEdit.pending, projectEdit.message]]);
    if (renderedView === snapshot) return;
    renderedView = snapshot;
    hideMessageTime();
    if (!isProject) {
      renderedPmoView = undefined;
      projectScroller = undefined;
      const state = route?.state ?? 'loading';
      const available = projectList();
      const message = ({ empty: '此用户暂无项目。', unavailable: '该源站或项目不可用，请选择有权访问的项目。',
        invalid: '工作台地址无效，请重新选择项目。' })[state];
      const description = state === 'home'
        ? !available.length && notice('empty', '此用户暂无项目。')
        : notice(state, message);
      const createBtn = button('创建项目', () => showLayer('create', createBtn), {
        class: 'primary',
        'data-focus': 'create-project',
        'aria-haspopup': 'dialog',
        'aria-expanded': String(Boolean(layer.open && layer.dataset.mode === 'create' && opener?.dataset?.focus === 'create-project')),
      });
      main.replaceChildren(make('section', { class: 'page workbench-fallback stack reading', 'data-page-view': 'workbench' },
        make('header', { class: 'row spread' }, make('h1', {}, '项目工作台'),
          state !== 'forbidden' && state !== 'loading' && createBtn),
        description,
        available.length > 0 && make('nav', { class: 'workbench-projects stack', 'aria-label': '项目列表' },
          available.map(project => routeLink([
            make('span', { class: 'list-label' }, project.name),
            icon('chevron', 16),
          ], { serverId, projectId: project.project_id }, { class: 'action list-link' })))));
      restoreFocus(main, mainActive);
      return;
    }
    const overview = view?.overview;
    const space = overview?.value?.space;
    const projectTitle = activeProject()?.name ?? space?.name ?? route.projectId;
    const summary = space?.summary && text(space.summary, 'project-summary prose');
    const showingPmo = Boolean(route.tab === 'pmo' && visibleView() && overview.state !== 'forbidden');
    const currentViewKey = viewKey(route);
    const wasSamePmo = showingPmo && renderedPmoView?.key === currentViewKey;
    const previousBottom = wasSamePmo ? bottomScrollY() : undefined;
    const pinnedToBottom = previousBottom !== undefined && isPinnedToBottom(y, previousBottom);
    const pageAttrs = { class: 'page project-detail stack section', 'data-page-view': 'project' };
    const heading = [
      make('header', { class: 'page-head stack' },
        route.tab !== 'pmo' && make('h1', { class: 'sr-only' }, projectTitle),
        make('nav', { class: 'tab-bar', 'aria-label': '项目视图' }, tabLinks())),
      route.tab === 'pmo' && make('h1', {
        class: route.workerId ? 'conversation-title' : 'sr-only', tabindex: '-1', 'data-focus': 'conversation-title',
      }, route.workerId ? nameOf(route.workerId) : projectTitle),
      route.tab === 'pmo' && invalidWorkerHash === location.hash && notice('invalid', workerUnavailable),
      ...(route.warnings ?? []).map(warning => notice('invalid', warning)),
      staleView && notice('failed', '同步失败，仍显示上次读取的数据。将自动重试。'),
      overview && overview.state !== 'ready' && notice(overview.state),
    ].filter(Boolean);
    if (showingPmo) {
      if (!wasSamePmo) {
        const header = make('div', { class: 'stack' });
        const events = make('div', { class: 'project-scroll', on: { scroll: hideMessageTime } });
        const editor = make('div');
        renderedPmoView = { key: currentViewKey, header, events, editor };
        projectScroller = events;
        main.replaceChildren(make('div', pageAttrs, header, make('div', { class: 'pmo-layout' }, events, editor)));
      }
      const { stream, writable } = route.workerId || route.invalidWorker ? workerConversation() : conversation();
      renderedPmoView.header.replaceChildren(...heading);
      renderedPmoView.events.replaceChildren(...[summary, stream].filter(Boolean));
      const editorKey = JSON.stringify([writable, route.workerId && nameOf(route.workerId),
        route.workerId && deliveries.get(composerKey(route))?.state]);
      if (renderedPmoView.editorKey !== editorKey) {
        const nextComposer = writable ? composer() : undefined;
        renderedPmoView.editor.replaceChildren(...(nextComposer ? [nextComposer] : []));
        renderedPmoView.mention = nextComposer ? mentionControllers.get(nextComposer) : undefined;
        renderedPmoView.editorKey = editorKey;
      } else {
        renderedPmoView.mention?.refresh();
      }
    } else {
      renderedPmoView = undefined;
      const content = route.tab === 'settings'
        ? overview?.state === 'ready' && settingsView(projectTitle)
        : !visibleView() ? notice('loading') : overview.state !== 'forbidden' && tasksView();
      projectScroller = make('div', { class: 'project-scroll' },
        route.tab !== 'settings' && summary, content);
      main.replaceChildren(make('div', pageAttrs, make('div', { class: 'stack' }, heading), projectScroller));
    }
    restoreFocus(main, mainActive);
    const nextBottom = pinnedToBottom ? bottomScrollY() : undefined;
    const targetY = pinnedToBottom && nextBottom > previousBottom && hasPmoBottomContent() ? nextBottom : y;
    [projectScroller.scrollLeft, projectScroller.scrollTop] = [x, targetY];
  }

  function stopApprovalReads() {
    approvalReads.cancel();
    approvalScope = undefined;
  }

  function stopPolling() {
    clearTimer(timer);
    resumePending = false;
    reads.cancel();
    stopApprovalReads();
  }

  globalThis.addEventListener('hashchange', () => void navigate({ focus: true }));
  globalThis.addEventListener('popstate', () => {
    if (location.hash === handledHash) void navigate({ focus: true });
  });
  document.addEventListener('visibilitychange', () => {
    if (hidden()) stopPolling();
    else resumePolling();
  });
  globalThis.addEventListener('pagehide', () => {
    finishRailDrag({ commit: true });
    paused = true;
    clearTimer(welcomeTimer);
    pendingWelcomeProject = undefined;
    welcomeTimer = undefined;
    stopPolling();
  });
  globalThis.addEventListener('pageshow', event => {
    if (event.persisted) {
      paused = false;
      resumePolling();
    }
  });
  void fetcher('/workbench/host.json', { credentials: 'omit', signal: AbortSignal.timeout(4000) })
    .then(response => response.ok ? response.json() : null)
    .then(host => {
      if (host?.host_mode === 'real') {
        routerApprovals = true;
        if (!paused) void navigate();
        return;
      }
      if (host?.host_mode !== 'mock') return;
      mockRouter = true;
      if (paused) return;
      render();
      if (layer.open && layer.dataset.mode === 'nav') fillLayer('nav');
    }).catch(() => {});
  void navigate();
}

if (typeof document !== 'undefined') startWorkbench();
