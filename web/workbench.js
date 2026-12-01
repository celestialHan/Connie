const tabs = ['pmo', 'tasks'];
const labels = { pmo: 'PMO对话', tasks: '任务视图' };
const validID = value => typeof value === 'string' && value !== '.' && value !== '..' &&
  // biome-ignore lint/suspicious/noControlCharactersInRegex: Reject literal control characters in IDs.
  value.length > 0 && new TextEncoder().encode(value).length <= 1024 && !/[\u0000-\u001f\u007f]/u.test(value);
const esc = encodeURIComponent;

export function routeHash({ serverId, projectId, tab = 'pmo', item, from }) {
  const targetTab = tab === 'tasks' ? 'tasks' : 'pmo';
  const query = new URLSearchParams();
  if (targetTab === 'tasks' && item) {
    query.set('item', item);
    if (from === 'pmo') query.set('from', 'pmo');
  }
  return '#/s/' + esc(serverId) + '/p/' + esc(projectId) + '/tab/' + targetTab + (query.size ? '?' + query : '');
}

export function parseRoute(hash, serverId, projects) {
  const first = projects[0]?.project_id;
  if (!hash || hash === '#') return first ? { state: 'ready', serverId, projectId: first, tab: 'pmo', warnings: [] } : { state: 'empty' };
  const [, serverPart, projectPart, tabPart, raw = ''] =
    hash.match(/^#\/s\/([^/?]+)\/p\/([^/?]+)(?:\/tab(?:\/([^/?]+))?)?(?:\?([^#]*))?$/) ?? [];
  if (!serverPart) return { state: 'invalid' };
  let server, project;
  try { [server, project] = [serverPart, projectPart].map(decodeURIComponent); }
  catch { return { state: 'invalid' }; }
  if (server !== serverId || !projects.some(p => p.project_id === project)) return { state: 'unavailable' };
  const params = new URLSearchParams(raw);
  const warnings = [];
  const single = name => params.getAll(name).length === 1 ? params.get(name) : null;
  const result = { state: 'ready', serverId, projectId: project, tab: 'pmo' };

  if (tabPart === 'pmo') {
    result.tab = 'pmo';
    if (params.has('item') || params.has('from') || params.has('view') || params.has('fromItem')) {
      warnings.push('PMO对话参数无效，已显示PMO对话。');
    }
  } else if (tabPart === 'tasks') {
    result.tab = 'tasks';
    if (params.has('item')) {
      const item = single('item');
      if (validID(item)) result.item = item;
      else warnings.push('条目地址无效，已显示任务视图。');
    }
    if (params.has('from') || params.has('fromItem')) {
      const from = single('from');
      if (result.item && from === 'pmo' && !params.has('fromItem')) result.from = 'pmo';
      else warnings.push('返回来源无效，可返回任务视图。');
    }
  } else if (tabPart === 'router') {
    result.canonical = true;
    if (params.has('view')) {
      if (single('view') === 'tasks') {
        result.tab = 'tasks';
        if (params.has('item')) {
          const item = single('item');
          if (validID(item)) result.item = item;
          else warnings.push('条目地址无效，已显示任务视图。');
        }
      } else {
        warnings.push('视图参数无效，已显示PMO对话。');
      }
    } else if (!params.has('item') && params.has('goal')) {
      const goal = single('goal');
      if (validID(goal)) Object.assign(result, { tab: 'tasks', item: goal });
      else warnings.push('旧任务地址无效，已显示PMO对话。');
    }
  } else if (tabPart === 'members' || tabPart === 'library') {
    result.canonical = true;
    warnings.push('旧视图地址已调整，已显示PMO对话。');
  } else {
    warnings.push('视图地址无效，已显示PMO对话。');
  }

  return { ...result, warnings };
}

export function returnRoute(route, validSources = ['pmo']) {
  const { serverId, projectId, tab, item, from } = route;
  const base = { serverId, projectId, tab: tab === 'tasks' ? 'tasks' : 'pmo' };
  const allowed = typeof validSources === 'boolean'
    ? validSources && from === 'pmo'
    : Array.isArray(validSources) && from === 'pmo' && validSources.includes(from);
  if (base.tab === 'tasks' && item && allowed) return { serverId, projectId, tab: 'pmo' };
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

const spaceFields = ['space_id', 'project_id', 'goal', 'state', 'summary'];
const taskFields = ['task_id', 'space_id', 'worker_id', 'instruction', 'state', 'queued', 'cancel_requested', 'result_received', 'execution_stopped', 'result_conflict', 'execution_mode', 'completion_basis', 'self_reported_finished'];
const workerFields = ['session_name', 'display_name', 'worker_id', 'space_id', 'tool', 'state', 'activity_state', 'activity_reason', 'attach_mode', 'last_seen_at'];
const safeLabel = value => typeof value === 'string' && value.trim() && !/[a-f0-9]{64}/i.test(value) ? value.trim() : '';

export const memberMode = worker => {
  if (worker.attach_mode === 'controlled') return '受控 · controlled';
  if (worker.attach_mode === 'cooperative') return '自主协作 · cooperative';
  return '模式未知';
};
export const memberStatus = worker => worker?.activity_state === 'online' ? 'online' : 'offline';
export const memberAgent = worker => {
  if (worker?.tool === 'codex') return 'Codex';
  if (worker?.tool === 'claude_code') return 'Claude Code';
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
export const pinBottomThreshold = 48;
export const isPinnedToBottom = (scrollY, bottomY, threshold = pinBottomThreshold) =>
  Number.isFinite(scrollY) && Number.isFinite(bottomY) && bottomY - scrollY <= threshold;
export const completionNote = task => {
  if (task.completion_basis === 'self_report' && task.self_reported_finished) return '已结束（会话自报）';
  if (task.result_received && !task.execution_stopped) return '已收到结果摘要，等待执行停止证据。';
  if (task.execution_stopped && !task.result_received) return '执行已停止，等待结果摘要。';
};

const artifactFields = ['artifact_id', 'task_id', 'hash', 'size', 'type', 'published'];
const spawnFields = ['spawn_id', 'space_id', 'daemon_id', 'role', 'cwd', 'tool', 'reason', 'state', 'expires_at', 'binding_hash', 'launch_state', 'worker_id', 'ticket_state'];
const eventFields = ['work_id', 'item_id', 'reply_id', 'message_id', 'space_id', 'created_at', 'text', 'question', 'worker_id', 'summary', 'instruction', 'reason', 'task_id', 'artifact_ids', 'spawn_id', 'delivery_id', 'delivery_state', 'delivery_reason'];
const writes = ['message_id', 'reply_id', 'item_id', 'space_id', 'kind', 'text', 'created_at', 'delivery_id', 'delivery_state'];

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
      if (typeof field === 'string' || typeof field === 'boolean' || Number.isFinite(field)) out[key] = field;
      else if (key === 'artifact_ids' && Array.isArray(field)) {
        out[key] = field.filter(item => typeof item === 'string');
      }
    }
    return out;
  }
  const list = (value, field, project) => value[field].map(project);
  const project = fields => value => pick(value, fields);
  const listOf = (field, fields) => value => list(value, field, project(fields));
  async function request(path, projectValue, { signal, body, detail = false, readError = false } = {}) {
    const deadline = timeout();
    try {
      const response = await fetcher('/v1/collab/workbench' + path, {
        method: body ? 'POST' : 'GET', credentials: 'omit', redirect: 'error', cache: 'no-store',
        signal: signal ? AbortSignal.any([deadline, signal]) : deadline,
        ...(body && { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }),
      });
      if (!response.ok) {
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
  const log = value => list(value, 'items', entry => {
    const data = pick(entry.data, eventFields);
    if (entry.data.task) data.task = pick(entry.data.task, taskFields);
    return { ...pick(entry, ['cursor', 'kind', 'seq']), data };
  });
  return Object.freeze({
    spaces: signal => request('/spaces', listOf('items', spaceFields), { signal }),
    createSpace: ({ request_id, goal }) => request('/spaces', value => {
      const created = pick(value, spaceFields);
      if (!validID(created.project_id)) throw new Error();
      return created;
    }, { body: { request_id, goal }, readError: true }),
    overview: (id, signal) => request(space(id), value => ({
      space: pick(value.space, spaceFields), tasks: listOf('tasks', taskFields)(value),
    }), { signal, detail: true }),
    log: (id, signal, after = 0) => request(space(id) + '/log?after=' + String(after), log, { signal }),
    tasks: (id, signal) => request(space(id) + '/tasks', listOf('items', taskFields), { signal }),
    task: (id, task, signal) => request(space(id) + '/tasks/' + esc(task), value => ({
      task: pick(value.task, taskFields), artifacts: listOf('artifacts', artifactFields)(value),
      result: value.result ? pick(value.result, ['summary', 'artifact_ids']) : null,
    }), { signal, detail: true }),
    workers: (id, signal) => request(space(id) + '/workers', listOf('workers', workerFields), { signal }),
    artifacts: (id, signal) => request(space(id) + '/artifacts', listOf('artifacts', artifactFields), { signal }),
    approvals: signal => request('/approvals', listOf('items', spawnFields), { signal }),
    spawn: (id, spawn, signal) => request(space(id) + '/spawns/' + esc(spawn), project(spawnFields), { signal, detail: true }),
    decision: (spawn, { request_id, decision, binding_hash }) => request('/approvals/' + esc(spawn), project(spawnFields),
      { body: { request_id, decision, binding_hash }, detail: true }),
    message: (id, { request_id, text }) => request(space(id) + '/messages', project(writes), { body: { request_id, text } }),
    reply: (id, item, { request_id, text }) => request(space(id) + '/inbox/' + esc(item) + '/replies', project(writes),
      { body: { request_id, text }, detail: true }),
  });
}

export async function loadView(api, route, signal) {
  const id = route.projectId;
  const jobs = {
    overview: api.overview(id, signal),
    workers: api.workers(id, signal),
  };
  if (route.tab === 'pmo') {
    Object.assign(jobs, { log: api.log(id, signal), approvals: api.approvals(signal) });
  } else if (route.tab === 'tasks') {
    jobs.tasks = api.tasks(id, signal);
    if (route.item) jobs.task = api.task(id, route.item, signal);
  }
  const entries = await Promise.all(Object.entries(jobs).map(async ([key, pending]) => [key, await pending]));
  const result = Object.fromEntries(entries);
  if (result.approvals?.state === 'ready') result.approvals.value = result.approvals.value.filter(spawn => spawn.space_id === id);
  return result;
}

export function memberName(worker, id = worker?.worker_id) {
  for (const name of [worker?.session_name, worker?.display_name]) {
    const clean = safeLabel(name);
    if (clean) return clean;
  }
  return typeof id === 'string' && /^[a-f0-9]{64}$/i.test(id) ? '成员 #' + id.slice(-6) : '成员';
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
  async function submit(spawn, decision) {
    if (!['approve', 'reject'].includes(decision) || spawn.state !== 'pending' || spawn.ticket_state === 'expired') return;
    const record = read(spawn);
    if (['submitting', 'expired'].includes(record?.state) || record?.spawn.ticket_state === 'expired' || record?.spawn.state && record.spawn.state !== 'pending') return;
    if (record?.body && (!['unknown', 'failed'].includes(record.state) || record.body.decision !== decision ||
      record.body.binding_hash !== spawn.binding_hash)) return;
    const body = record?.body ?? { request_id: id(), decision, binding_hash: spawn.binding_hash };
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
  close: 'M6 6l12 12M18 6L6 18',
  appearance: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18ZM12 3v18M12 7.5h7.8M12 12h9M12 16.5h7.8',
  help: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM9.5 9a2.5 2.5 0 1 1 4 2c-1 .7-1.5 1-1.5 2M12 16h.01',
  arrow: 'M19 12H5m7-7-7 7 7 7',
  chevron: 'm6 9 6 6 6-6',
  check: 'm5 12 4.5 4.5L19 7',
  person: 'M12 11.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7ZM5 19.5a7 7 0 0 1 14 0',
  'agent-codex': 'M6 5h12a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Zm2 5 3 2.5L8 15m5 0h3',
  'agent-claude': 'M12 4v16M5.1 8l13.8 8M18.9 8 5.1 16',
  unknown: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM10 8.5a2 2 0 1 1 3 2c-.7.5-1 1-1 2M12 16h.01',
  offline: 'M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z',
  verify: 'M20 11a8 8 0 1 0-2 6m2-12v6h-6',
};
const themeOptions = [
  ['light', '浅色'],
  ['dark', '深色'],
  ['system', '跟随系统'],
];
const agentIconName = worker => worker?.tool === 'codex' ? 'agent-codex'
  : worker?.tool === 'claude_code' ? 'agent-claude' : 'unknown';
const stateLabels = {
  awaiting_attach: '等待挂载', ready: '就绪', running: '运行中', waiting_user: '等待用户', finished: '已结束',
  accepted: '已受理', succeeded: '已完成', failed: '失败', cancelled: '已取消',
  attached: '已挂载', detaching: '正在解除挂载', detached: '已解除挂载',
  online: '在线', offline: '离线', unknown: '未知', pending: '待审批', approved: '已批准', rejected: '已拒绝', expired: '已过期',
  denied: '已拒绝',
};
const eventNames = {
  delivery_receipt: '宿主投递回执', result_available: '任务结果已就绪', message: '用户消息', reply: '用户回复', question: 'Worker 提问', decision: 'Router 待确认项', task: '任务派发',
  wake: 'Router 唤醒请求', spawn: 'Worker 启动审批', progress: '任务进展', result: '任务结果', blocked: '任务受阻',
  started: '启动记录', bound: '绑定记录', stopped: '停止记录', reconcile: '对账记录', unknown: '状态未知',
  failed: '失败记录', resumed: '恢复记录', cancel_ack: '取消回执', cancel: '取消请求', steer: '引导记录',
};
const notices = {
  loading: '正在读取…',
  forbidden: '工作台访问被拒绝。请确认 Server 监听本机回环地址，并使用该地址打开工作台。',
  unconnected: '此服务尚未接通。', missing: '该条目不可用。', failed: '读取失败。请检查网络或 Server，工作台会自动重试。',
  empty: '暂无记录。', conflict: '发生冲突，请核对服务端现态。', expired: '服务端确认请求已过期。',
  unknown: '提交结果未知。请核对最新记录，或重试相同提交。',
};
export function createSpaceErrorMessage(result) {
  if (!result || result.state === 'ready' || result.state === 'submitting') return '';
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
  const main = $('main'), layer = $('layer');
  const routeLink = (label, destination, attrs = {}) => {
    const { on, ...rest } = attrs;
    const href = routeHash(destination);
    return make('a', {
      href, ...rest,
      'data-focus': rest['data-focus'] ?? 'link:' + href,
      on: {
        ...on,
        click: event => {
          on?.click?.(event);
          if (layer.open) layer.close();
        },
      },
    }, label);
  };
  const back = destination => routeLink(
    [icon('arrow'), destination.tab === 'pmo' ? '返回PMO对话' : '返回列表'],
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
  $('server-name').textContent = location.host;
  void fetcher('/workbench/host.json', { credentials: 'omit', signal: AbortSignal.timeout(4000) })
    .then(response => response.ok ? response.json() : null)
    .then(host => {
      if (host?.host_mode === 'mock') $('server-name').textContent = location.host + ' · Mock 模拟';
      if (host?.host_mode === 'real') $('server-name').textContent = location.host + ' · Real Codex';
    }).catch(() => {});
  $('projects').append(icon('chevron'));
  for (const name of ['menu', 'appearance', 'help', 'close']) $(name)?.append(icon(name, 20));
  const reads = requestGate(), approvalReads = requestGate();
  const api = createAPI(fetcher), approvals = approvalMachine(api);
  let approvalScope;
  let projects, route, view, retainedWorkers, opener, timer, composing, paused;
  let renderedView, renderedRail, renderedLayer, renderedPmoView, staleView;
  const drafts = new Map(), positions = new Map(), expanded = new Map(), deliveries = new Map();
  const memberGroupRefs = { rail: new Map(), drawer: new Map() };
  const createForm = { draft: '', state: 'idle', message: '', body: undefined };

  const viewKey = current => routeHash(current);
  const base = () => ({ serverId, projectId: route.projectId });
  const projectList = () => projects?.state === 'ready' ? projects.value : [];
  const activeProject = () => projectList().find(item => item.project_id === route?.projectId);
  const currentWorkers = () => view?.workers ?? retainedWorkers;
  const list = key => view?.[key]?.state === 'ready' ? view[key].value : [];
  const workerList = () => currentWorkers()?.state === 'ready' ? currentWorkers().value : [];
  const nameOf = id => id && memberName(workerList().find(worker => worker.worker_id === id), id);
  const announce = value => { $('announcement').textContent = value; };
  const failure = (result, empty) => notice(result ? listState(result) : 'loading',
    result?.state === 'ready' ? empty : undefined);
  const visibleView = () => route?.state === 'ready' && view;
  const activeTasks = () => view?.overview?.value?.tasks ?? [];
  const scrollerElement = () => document.scrollingElement ?? document.documentElement;
  const canMeasureScroll = () => Number.isFinite(scrollerElement()?.scrollHeight);
  const bottomScrollY = () => {
    const scroller = scrollerElement();
    if (!scroller || !Number.isFinite(scroller.scrollHeight)) return 0;
    const viewport = Number.isFinite(globalThis.innerHeight) ? globalThis.innerHeight
      : Number.isFinite(scroller.clientHeight) ? scroller.clientHeight : 0;
    return Math.max(0, scroller.scrollHeight - viewport);
  };
  const hasPmoBottomContent = () => Boolean(visibleView() && (
    list('log').length > 0 || list('approvals').length > 0 || approvals.forSpace(route.projectId).length > 0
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

  function details(title, key, ...children) {
    return scopedDetails(viewKey(route) + ':' + key, title, {}, ...children);
  }

  function scopedDetails(id, title, attrs, ...children) {
    const result = make('details', attrs, make('summary', { 'data-focus': 'details:' + id }, title), children);
    result.open = expanded.get(id) ?? false;
    result.addEventListener('toggle', () => expanded.set(id, result.open));
    return result;
  }

  function memberRow(worker, scopePrefix) {
    const sessionName = memberName(worker);
    const status = memberStatus(worker);
    const statusLabel = stateLabels[status];
    const agent = memberAgent(worker);
    const key = scopePrefix + ':' + serverId + ':' + route.projectId + ':member:' + (worker.worker_id ?? sessionName);
    const extraFacts = facts([
      ['Worker ID', worker.worker_id, true],
      ['模式', memberMode(worker)],
      ['挂载状态', stateLabels[worker.state] ?? '未知'],
      ['最近交互', Number.isFinite(worker.last_seen_at) ? date(worker.last_seen_at) : undefined],
    ]);
    return make('article', { class: 'member-row', 'data-worker-id': worker.worker_id || undefined, role: 'listitem' },
      make('div', { class: 'member-row-main' },
        make('span', { class: 'member-agent-icon', role: 'img', title: agent, 'aria-label': agent },
          icon(agentIconName(worker), 16),
          make('span', { class: 'sr-only' }, agent)),
        make('span', { class: 'status-dot ' + status, title: statusLabel },
          make('span', { class: 'sr-only' }, statusLabel)),
        make('h3', { class: 'member-name', title: sessionName, 'data-field': 'session' }, sessionName)),
      worker.activity_state === 'offline' && worker.activity_reason === 'daemon_unreachable' &&
        make('span', { class: 'member-activity-reason' }, '电脑不可达'),
      scopedDetails(key, '详细信息', { class: 'member-details' },
        make('div', { class: 'stack member-details-body' },
          extraFacts,
          worker.attach_mode === 'cooperative' && text('通过 CLI 自主领取任务。远程输入和强制中断不可用。', 'muted'))));
  }

  function memberListNodes(scopePrefix, showHeading) {
    memberGroupRefs[scopePrefix].clear();
    const workersResult = currentWorkers();
    const workers = workerList();
    const nodes = [];
    if (showHeading) {
      nodes.push(make('header', { class: 'row spread rail-head' },
        make('h2', {}, '成员列表'),
        workersResult?.state === 'ready' && make('span', { class: 'member-group-count' }, String(workers.length))));
    }
    if (view?.overview?.state === 'forbidden') {
      nodes.push(notice('forbidden'));
      return nodes;
    }
    if (!workersResult) {
      nodes.push(notice('loading'));
      return nodes;
    }
    if (workersResult.state !== 'ready') {
      nodes.push(failure(workersResult, '暂无成员。'));
      return nodes;
    }
    if (!workers.length) {
      nodes.push(notice('empty', '暂无成员。'));
      return nodes;
    }
    const groups = memberGroups(workers);
    const anyOnline = groups.some(group => group.workers.some(worker => memberStatus(worker) === 'online'));
    const groupNodes = groups.map((group, index) => {
      const stateKey = serverId + ':' + route.projectId + ':member-group:' + group.key;
      let isOpen = expanded.get(stateKey);
      if (isOpen === undefined) {
        isOpen = groups.length === 1 ? true
          : anyOnline ? group.workers.some(worker => memberStatus(worker) === 'online')
            : index === 0;
        expanded.set(stateKey, isOpen);
      }
      const sessionsId = 'member-group-' + scopePrefix + '-' + index;
      const sessions = make('div', { id: sessionsId, class: 'member-group-sessions', role: 'list' },
        group.workers.map(worker => memberRow(worker, scopePrefix)));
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
    nodes.push(make('section', { class: 'member-list', 'aria-label': '成员列表' }, groupNodes));
    return nodes;
  }

  function tabLinks() {
    return tabs.map(tab => {
      const destination = { ...base(), tab };
      const hash = routeHash(destination);
      return routeLink(labels[tab], destination, {
        class: 'tab-link',
        'aria-current': tab === route.tab ? 'page' : undefined,
        on: {
          click: () => {
            if (location.hash === hash) {
              positions.delete(hash);
              globalThis.scrollTo(0, defaultScrollY(tab));
            }
          },
        },
      });
    });
  }

  function showLayer(mode, trigger) {
    if (opener !== trigger) opener?.setAttribute('aria-expanded', 'false');
    opener = trigger;
    opener?.setAttribute('aria-expanded', 'true');
    layer.dataset.mode = mode;
    const titles = {
      nav: '成员列表',
      projects: '按源站选择项目',
      appearance: '外观',
      help: '工作台帮助',
      create: '创建项目',
    };
    $('layer-title').textContent = titles[mode];
    fillLayer(mode);
    if (!layer.open) layer.showModal();
    if (mode === 'create') {
      [...$('layer-content').querySelectorAll('[data-focus]')]
        .find(node => node.dataset.focus === 'create-goal')?.focus();
    }
  }

  async function submitCreateProject(event, field) {
    event.preventDefault();
    if (createForm.state === 'submitting') return;
    const goal = field.value.trim();
    if (!goal) {
      createForm.state = 'invalid';
      createForm.message = '请输入项目目标。';
      if (layer.open && layer.dataset.mode === 'create') {
        fillLayer('create');
        [...$('layer-content').querySelectorAll('[data-focus]')]
          .find(node => node.dataset.focus === 'create-goal')?.focus();
      }
      announce('请输入项目目标。');
      return;
    }
    const body = createForm.body && createForm.state === 'unknown' && createForm.body.goal === goal
      ? createForm.body
      : { request_id: crypto.randomUUID(), goal };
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

  function fillLayer(mode) {
    const content = $('layer-content');
    const snapshot = JSON.stringify(
      mode === 'create'
        ? [mode, createForm.state, createForm.message]
        : [
          mode,
          route,
          mode === 'nav' ? [view?.overview?.state, currentWorkers()]
            : mode === 'appearance' ? [themePreference, resolveTheme(themePreference, Boolean(colorSchemeQuery?.matches))]
              : projects,
        ],
    );
    if (layer.open && renderedLayer === snapshot) return;
    renderedLayer = snapshot;
    const scroll = [layer.scrollLeft, layer.scrollTop];
    const active = content.contains(document.activeElement) ? document.activeElement : null;
    if (mode === 'projects') {
      const createAction = projects?.state !== 'forbidden' && projects?.state !== 'loading'
        ? button('创建项目', () => showLayer('create', opener ?? $('projects')), {
          class: 'primary',
          'data-focus': 'projects-create',
        })
        : null;
      content.replaceChildren(make('h3', {}, '当前源站'), text(serverId, 'mono muted'),
        ...projectList().map(project => {
          const destination = { serverId, projectId: project.project_id, tab: 'pmo' };
          return routeLink(make('span', { class: 'project-option-label', title: project.goal }, project.goal), destination, {
            class: 'action list-link',
            'aria-current': project.project_id === route?.projectId ? 'page' : undefined,
            on: { click: () => { positions.delete(routeHash(destination)); } },
          });
        }),
        ...(projectList().length ? [] : [failure(projects, '此用户暂无项目。')]),
        createAction && make('div', { class: 'row layer-actions' }, createAction));
    } else if (mode === 'nav') {
      content.replaceChildren(...(route?.state === 'ready'
        ? memberListNodes('drawer', false)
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
      const field = make('textarea', {
        id: 'create-project-goal',
        name: 'goal',
        rows: 3,
        required: true,
        readonly: submitting,
        'data-focus': 'create-goal',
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
        make('label', { class: 'stack', for: 'create-project-goal' }, '项目目标', field),
        createForm.message && make('p', { class: 'callout create-status', role: 'alert' }, createForm.message),
        make('div', { class: 'row' }, submit, submitting && text('正在提交…', 'muted')));
      content.replaceChildren(form);
    } else {
      content.replaceChildren(
        facts([['当前源站', serverId, true], ['项目读取', projects?.state === 'ready' ? '已连接' : notices[projects?.state ?? 'loading']]]),
        text('批准后可回查启动状态。消息和回复保存在PMO对话中。产物仅显示元数据，下载尚未接通。'),
        text('观察页使用独立认证。'), make('a', { class: 'action', href: '/observe/', 'data-focus': 'observe' }, '打开观察页'));
    }
    restoreFocus(content, active);
    [layer.scrollLeft, layer.scrollTop] = scroll;
  }

  layer.addEventListener('close', () => {
    memberGroupRefs.drawer.clear();
    $('layer-content').replaceChildren();
    renderedLayer = undefined;
    if (createForm.state !== 'submitting' && createForm.state !== 'unknown') {
      createForm.state = 'idle';
      createForm.message = '';
      createForm.body = undefined;
    }
    opener?.setAttribute('aria-expanded', 'false');
    let returnTarget = opener;
    if (returnTarget?.dataset?.focus && !main.contains(returnTarget)) {
      returnTarget = [...main.querySelectorAll('[data-focus]')].find(
        node => node.dataset.focus === returnTarget.dataset.focus && !node.disabled,
      ) ?? null;
    }
    if (returnTarget && returnTarget !== opener) returnTarget.setAttribute('aria-expanded', 'false');
    if (returnTarget && !returnTarget.hidden) returnTarget.focus();
    else main.focus({ preventScroll: true });
  });
  layer.addEventListener('click', event => { if (event.target === layer) layer.close(); });
  $('close').addEventListener('click', () => layer.close());
  for (const [id, mode] of [['menu', 'nav'], ['projects', 'projects'], ['appearance', 'appearance'], ['help', 'help']]) {
    $(id)?.addEventListener('click', () => showLayer(mode, $(id)));
  }
  globalThis.matchMedia?.('(min-width: 768px)')?.addEventListener?.('change', event => {
    if (event.matches && layer.open && layer.dataset.mode === 'nav') layer.close();
  });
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
    if (!poll && route?.state === 'ready' && view) positions.set(viewKey(route), globalThis.scrollY);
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
    const next = projects.state === 'ready' ? parseRoute(location.hash, serverId, projects.value) : { state: projects.state };
    if (next.state === 'ready' && (!location.hash || location.hash === '#' || next.canonical)) {
      globalThis.history?.replaceState(null, '', routeHash(next));
    }
    const wasProject = route?.state === 'ready';
    const sameView = next.state === 'ready' && wasProject && viewKey(next) === viewKey(route);
    const sameProject = next.state === 'ready' && wasProject && next.projectId === route.projectId;
    route = next;
    if (!sameProject) {
      retainedWorkers = undefined;
      for (const key of [...expanded.keys()]) {
        if (key.includes(':member-group:')) expanded.delete(key);
      }
    }
    if (!sameView) {
      stopApprovalReads();
      if (sameProject && view?.workers?.state === 'ready') retainedWorkers = view.workers;
      view = undefined;
      staleView = false;
      composing = undefined;
      render();
    }
    if (route.state !== 'ready' && layer.open && layer.dataset.mode === 'nav') layer.close();
    else if (layer.open) fillLayer(layer.dataset.mode);
    if (focus && !layer.open) main.focus({ preventScroll: true });
    if (route.state !== 'ready') return projectFailed;
    const scope = route;
    const loaded = await loadView(api, scope, request.signal);
    if (!request.current()) return;
    const readFailed = Object.entries(loaded).some(([key, result]) =>
      result.state !== 'ready' && !(key === 'task' && result.state === 'missing'));
    const previousView = view;
    view = loaded;
    // Keep the current view usable during a transient read failure.
    const failed = sameView && previousView ? Object.keys(loaded).filter(key => loaded[key].state === 'failed' &&
      previousView[key]?.state === 'ready') : [];
    for (const key of failed) view[key] = previousView[key];
    if (view.workers?.state === 'ready') retainedWorkers = view.workers;
    staleView = projectFailed || failed.length > 0;
    render();
    if (layer.open && layer.dataset.mode === 'nav') fillLayer('nav');
    if (!sameView && (!poll || !wasProject)) globalThis.scrollTo(0, positions.get(viewKey(scope)) ?? defaultScrollY(scope.tab));
    if (scope.tab === 'pmo' && loaded.overview.state !== 'forbidden') {
      const historical = list('log').filter(entry => entry.kind === 'spawn' && validID(entry.data.spawn_id));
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

  function composer(item) {
    const scope = viewKey(route), id = route.projectId;
    const key = JSON.stringify([scope, item ?? 'message']);
    const delivery = deliveries.get(key);
    const area = make('textarea', { rows: 2, required: true, 'aria-label': item ? '回复内容' : '消息内容',
      'data-focus': key, value: drafts.get(key) ?? '' });
    if (delivery?.state === 'submitting') area.readOnly = true;
    const send = make('button', { class: 'primary', 'data-focus': key + ':send', disabled: delivery?.state === 'submitting' },
      delivery?.state === 'unknown' ? '重试相同提交' : item ? '发送回复' : '发送消息');
    const form = make('form', { class: 'card composer stack', on: { submit: async event => {
      event.preventDefault();
      const content = area.value.trim();
      const prior = deliveries.get(key);
      if (!content || prior?.state === 'submitting') return;
      if (prior?.state === 'unknown' && prior.body.text !== content) {
        announce('请先核对提交结果。');
        return;
      }
      const body = prior?.state !== 'ready' && prior?.body.text === content
        ? prior.body : { request_id: crypto.randomUUID(), text: content };
      deliveries.set(key, { state: 'submitting', body });
      render();
      const result = await whileWriting(() => item ? api.reply(id, item, body) : api.message(id, body));
      if (result.state === 'ready') {
        if (drafts.get(key)?.trim() === content) drafts.delete(key);
        deliveries.set(key, { state: 'ready', body, response: result.value });
        if (route?.state === 'ready' && scope === viewKey(route)) {
          announce(item ? '回复已保存。' : '消息已保存。');
          void navigate();
        }
      } else {
        deliveries.set(key, { state: result.state, body });
        if (route?.state === 'ready' && scope === viewKey(route)) render();
      }
    } } }, make('label', { class: 'stack' }, item ? '回复待确认项' : '发送消息', area),
    make('div', { class: 'row' }, send, delivery && !['ready', 'submitting'].includes(delivery.state) &&
      text(notices[delivery.state] ?? notices.failed, 'muted')));
    if (delivery?.state === 'unknown') area.readOnly = true;
    area.addEventListener('input', () => drafts.set(key, area.value));
    area.addEventListener('compositionstart', () => { composing = area; });
    area.addEventListener('compositionend', () => {
      if (composing !== area) return;
      composing = undefined;
      drafts.set(key, area.value);
      // Let the browser dispatch the final input event before replacing the editor.
      queueMicrotask(() => render());
    });
    return form;
  }

  function approvalCard(spawn) {
    const record = approvals.read(spawn);
    const recorded = record?.spawn;
    const current = spawn.ticket_state === 'expired' || (!record?.body && recorded?.state === 'pending')
      ? spawn : recorded ?? spawn;
    const phase = approvalPhase(current);
    const focusKey = 'approval:' + spawn.spawn_id;
    const update = async decision => {
      const machine = approvals, context = viewKey(route);
      const pending = decision ? whileWriting(() => machine.submit(current, decision)) : machine.verify(current);
      render();
      const outcome = await pending;
      if (route?.state !== 'ready' || viewKey(route) !== context) return;
      if (outcome?.check) announce(notices[outcome.check] ?? notices.failed);
      if (outcome?.state === 'ready') announce(stateLabels[outcome.spawn.ticket_state === 'expired' ? 'expired' : outcome.spawn.state] ?? '');
      render();
    };
    const retry = record?.body && ['unknown', 'failed'].includes(record.state);
    const canDecide = record?.state !== 'expired' && current.ticket_state !== 'expired' && current.state === 'pending' && current.binding_hash && (!record?.body || retry);
    return make('article', { class: 'card stack approval', tabindex: '-1', 'data-focus': focusKey },
      make('div', { class: 'row spread' }, make('h3', {}, 'Worker 启动申请'), badge(record?.state === 'expired' || current.ticket_state === 'expired' ? 'expired' : current.state)),
      facts([['空间', current.space_id, true], ['成员', nameOf(current.worker_id)], ['角色', current.role], ['目录', current.cwd, true],
        ['工具', current.tool], ['原因', current.reason], ['期限', date(current.expires_at)],
        ['绑定摘要', current.binding_hash, true]]),
      phase && text(phase),
      phase === '已过期' && current.launch_state === 'started' && text('另有已启动记录，请核对票据与启动状态。', 'muted'),
      record && !['ready', 'submitting'].includes(record.state) && text(notices[record.state] ?? notices.failed, 'muted'),
      record?.state === 'submitting' && text('正在提交…', 'muted'),
      record?.check && record.check !== record.state && text(notices[record.check] ?? notices.failed, 'muted'),
      make('div', { class: 'row' },
        canDecide && (!retry || record.body?.decision === 'approve') && button(retry && record.body ? '重试批准' : '批准', () => update('approve'), { class: 'primary', 'data-focus': focusKey + ':approve' }),
        canDecide && (!retry || record.body?.decision === 'reject') && button(retry && record.body ? '重试拒绝' : '拒绝', () => update('reject'), { 'data-focus': focusKey + ':reject' }),
        record?.state !== 'submitting' && button([icon('verify'), '回查状态'], () => update(), { 'data-focus': focusKey + ':verify' })));
  }

  function eventCard(event, allowReply, replied, chatRole) {
    const data = event.data;
    const body = data.text ?? data.question ?? data.summary ?? data.instruction ?? data.reason ?? data.task?.instruction;
    const label = chatRole === 'agent' && event.kind === 'reply' ? 'Router 回复' : eventNames[event.kind] ?? '协作事件';
    const timestamp = Number.isFinite(data.created_at) && make('time', { class: 'meta' }, date(data.created_at));
    const references = data.artifact_ids?.filter(validID).map(id => make('span', { class: 'badge mono' }, '产物 ' + id));
    const taskID = data.task_id ?? data.task?.task_id;
    const workerID = data.worker_id ?? data.task?.worker_id ??
      (taskID && activeTasks().find(task => task.task_id === taskID)?.worker_id);
    const delivery = ({ queued: event.kind === 'reply' && !data.delivery_id ? '等待成员确认' : '等待宿主接收', read: '成员已确认接收', delivered: '已送入会话', unsupported: '宿主不支持此操作',
      failed: '投递失败', unknown: '投递结果待核实', answered: '已收到回复' })[data.delivery_state];
    const reason = ({ host_unavailable: '宿主缺少投递能力', host_rejected: '宿主拒绝投递',
      host_unconfirmed: '宿主未返回可验证回执', target_stopped: '目标任务已停止' })[data.delivery_reason];
    const member = nameOf(workerID);
    const eventFacts = facts([['事件序号', String(event.cursor)], ['任务', taskID, true], ['成员', member]]);
    const content = [
      body && text(body),
      delivery && badge(data.delivery_state, delivery),
      reason && text(reason, 'muted'),
      references?.length ? make('div', { class: 'row' }, references) : null,
      taskID && routeLink('查看任务', { ...base(), tab: 'tasks', item: taskID, from: 'pmo' },
        { class: 'action', 'data-focus': 'event-task:' + event.cursor }),
    ];
    if (chatRole === 'system') {
      return make('article', { class: 'entry chat-system' },
        details([make('span', {}, label), member && make('span', { class: 'member-name' }, '· ' + member),
          delivery && make('span', {}, '· ' + delivery)], event.cursor,
        make('div', { class: 'stack system-details' }, timestamp, content, eventFacts)));
    }
    const heading = chatRole
      ? make('div', { class: 'row meta' }, make('h3', { class: 'meta' }, label), timestamp)
      : make('div', { class: 'row spread' }, make('h3', {}, label), timestamp);
    const entryClass = chatRole ? 'stack entry chat-bubble chat-' + chatRole :
      'card stack entry' + (event.kind === 'message' ? ' message' : '');
    return make('article', { class: entryClass },
      heading, content, details('事件记录', event.cursor, eventFacts),
      allowReply && ['question', 'decision'].includes(event.kind) && validID(data.work_id) &&
        (replied.has(data.work_id) ? badge('ready', '已回复') : composer(data.work_id)));
  }

  function conversation() {
    const events = list('log');
    const project = activeProject();
    const messageIDs = new Set(events.filter(e => e.kind === 'message').map(e => e.data.message_id).filter(validID));
    const replied = new Set(events.filter(e => e.kind === 'reply').map(e => e.data.item_id));
    // Also hold a confirmed reply while a refresh is unavailable.
    for (const delivery of deliveries.values()) if (delivery.state === 'ready' && delivery.response?.space_id === route.projectId && delivery.response.item_id) replied.add(delivery.response.item_id);
    const spawns = new Map(approvals.forSpace(route.projectId).map(r => [r.spawn.spawn_id, r.spawn]));
    for (const spawn of list('approvals')) spawns.set(spawn.spawn_id, spawn);
    const receipts = new Map(events.filter(e => e.kind === 'delivery_receipt').map(e => [e.data.delivery_id, e.data]));
    const timeline = events.filter(entry => entry.kind !== 'spawn' || !spawns.has(entry.data.spawn_id)).map(entry => {
      const receipt = entry.kind !== 'delivery_receipt' && receipts.get(entry.data.delivery_id);
      const answered = entry.kind === 'message' && replied.has(entry.data.message_id);
      if (!receipt && !answered) return entry;
      return { ...entry, data: { ...entry.data, delivery_state: answered ? 'answered' : receipt.delivery_state,
        delivery_reason: answered ? undefined : receipt.delivery_reason } };
    });
    const spaceState = view.overview.value?.space.state ?? project?.state;
    const writable = view.log.state === 'ready' && spaceState !== 'finished' && (events.length || list('approvals').length);
    return make('div', { class: 'stack section reading' },
      make('section', { class: 'stack', 'aria-label': '启动审批' },
        make('h2', {}, '启动审批'), view.approvals.state !== 'ready' && failure(view.approvals),
        spawns.size ? [...spawns.values()].map(approvalCard) : view.approvals.state === 'ready' && text('暂无待审批申请。', 'muted')),
      make('section', { class: 'stack chat-stream', 'aria-label': '会话记录' },
        timeline.length ? timeline.map(e => {
          // Router replies reference a user message or use a work item without a user reply ID.
          const routerReply = e.kind === 'reply' && (messageIDs.has(e.data.item_id) || (e.data.work_id && !e.data.reply_id));
          const userEvent = e.kind === 'message' || (e.kind === 'reply' && !routerReply);
          const agentEvent = routerReply || ['question', 'decision', 'result', 'blocked', 'failed'].includes(e.kind) ||
            e.data.delivery_state === 'failed';
          const role = userEvent ? 'user' : agentEvent ? 'agent' : 'system';
          return eventCard(e, writable, replied, role);
        }) :
          failure(view.log, events.length ? '暂无其他会话记录。' : '暂无会话记录。')),
      writable && composer());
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
    const records = list('tasks');
    const item = view.task?.value;
    const detail = item?.task;
    const note = detail && completionNote(detail);
    const backTarget = returnRoute(route);
    const content = make('section', { class: 'stack detail-pane' },
      make('div', {}, back(backTarget)),
      detail ? card(
        make('div', { class: 'row spread' }, make('h2', {}, '任务详情'), badge(detail.state)),
        text(detail.instruction),
        facts([
          ['任务', detail.task_id, true],
          ['成员', nameOf(detail.worker_id)],
          ['排队', detail.queued ? '等待领取' : undefined],
          ['取消请求', detail.cancel_requested ? '已请求' : undefined],
        ]),
        detail.result_conflict && text('结果摘要与执行停止证据的终态不一致。', 'muted'),
        note && text(note, 'muted'),
        item.result?.summary && text(item.result.summary),
        make('h3', {}, '关联产物'),
        item.artifacts.length
          ? make('div', { class: 'stack' }, item.artifacts.map(artifactCard))
          : text('暂无关联产物。', 'muted'))
        : failure(view.task));
    return make('div', { class: 'split' + (route.item ? ' with-detail' : '') },
      make('section', { class: 'stack list-pane', 'aria-label': '任务列表' },
        records.length ? records.map(task => routeLink([
          text(task.instruction, 'list-label'),
          badge(task.state),
          task.cancel_requested && badge('pending', '已请求取消'),
        ], { ...dest, item: task.task_id }, {
          class: 'action list-link', 'aria-current': task.task_id === route.item ? 'page' : undefined,
        })) : failure(source, '暂无任务。')),
      route.item
        ? content
        : records.length ? make('div', { class: 'detail-placeholder' }, notice('empty', '选择一条任务查看详情。')) : null);
  }

  function restoreFocus(container, active) {
    const key = active?.dataset?.focus;
    if (!key) return;
    const candidates = [...container.querySelectorAll('[data-focus]')];
    const next = candidates.find(node => node.dataset.focus === key && !node.disabled) ??
      candidates.find(node => key.startsWith(node.dataset.focus + ':'));
    next?.focus({ preventScroll: true });
    if (typeof active.setSelectionRange === 'function') {
      next?.setSelectionRange?.(active.selectionStart, active.selectionEnd, active.selectionDirection);
      if (next) [next.scrollLeft, next.scrollTop] = [active.scrollLeft, active.scrollTop];
    }
  }

  function render() {
    const active = document.activeElement;
    const [x, y] = [globalThis.scrollX, globalThis.scrollY];
    const isProject = route?.state === 'ready';
    const goal = isProject ? (activeProject()?.goal ?? '选择项目') : '选择项目';
    const projectName = $('project-name');
    if (projectName.textContent !== goal) projectName.textContent = goal;
    if (isProject) projectName.setAttribute('title', goal);
    else projectName.removeAttribute?.('title');
    const workspace = $('workspace');
    if (workspace) workspace.dataset.page = isProject ? 'project' : 'workbench';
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
        const railSnapshot = JSON.stringify([route.projectId, view?.overview?.state, currentWorkers()]);
        if (renderedRail !== railSnapshot) {
          const railActive = members.contains(active) ? active : null;
          const railScroll = [members.scrollLeft, members.scrollTop];
          renderedRail = railSnapshot;
          members.replaceChildren(...memberListNodes('rail', true));
          restoreFocus(members, railActive);
          [members.scrollLeft, members.scrollTop] = railScroll;
        }
      }
    }

    if (composing && view?.overview?.state !== 'forbidden') return;
    composing = undefined;
    const mainActive = main.contains(active) ? active : null;
    const snapshot = JSON.stringify([route, activeProject()?.goal, view, staleView, approvals.forSpace(route?.projectId), [...deliveries]]);
    if (renderedView === snapshot) return;
    renderedView = snapshot;
    if (!isProject) {
      renderedPmoView = undefined;
      const state = route?.state ?? 'loading';
      const message = ({ empty: '此用户暂无项目。', unavailable: '该源站或项目不可用，请选择有权访问的项目。',
        invalid: '工作台地址无效，请重新选择项目。' })[state];
      const createBtn = button('创建项目', () => showLayer('create', createBtn), {
        class: 'primary',
        'data-focus': 'create-project',
        'aria-haspopup': 'dialog',
        'aria-expanded': String(Boolean(layer.open && layer.dataset.mode === 'create' && opener?.dataset?.focus === 'create-project')),
      });
      main.replaceChildren(make('section', { class: 'page workbench-fallback stack reading', 'data-page-view': 'workbench' },
        make('h1', {}, '项目工作台'), notice(state, message),
        state !== 'forbidden' && state !== 'loading' && make('div', { class: 'row' },
          button('选择项目', () => showLayer('projects', $('projects')), { 'data-focus': 'choose-project' }),
          createBtn)));
      restoreFocus(main, mainActive);
      if (globalThis.scrollX !== x || globalThis.scrollY !== y) globalThis.scrollTo(x, y);
      return;
    }
    const overview = view?.overview;
    const space = overview?.value?.space;
    const projectTitle = space?.goal ?? activeProject()?.goal ?? route.projectId;
    const showingPmo = Boolean(route.tab === 'pmo' && visibleView() && overview.state !== 'forbidden');
    const currentViewKey = viewKey(route);
    const wasSamePmo = showingPmo && renderedPmoView === currentViewKey;
    const previousBottom = wasSamePmo && canMeasureScroll() ? bottomScrollY() : undefined;
    const pinnedToBottom = previousBottom !== undefined && isPinnedToBottom(y, previousBottom);
    const page = make('div', { class: 'page project-detail stack section', 'data-page-view': 'project' },
      make('header', { class: 'page-head stack' },
        make('div', { class: 'project-meta stack' },
          make('div', { class: 'row project-title-row' },
            make('h1', { class: 'project-title', title: projectTitle }, projectTitle),
            space && badge(space.state)),
          space?.summary && text(space.summary, 'muted')),
        make('nav', { class: 'tab-bar', 'aria-label': '项目视图' }, tabLinks())),
      route.warnings?.map(warning => notice('invalid', warning)),
      staleView && notice('failed', '同步失败，仍显示上次读取的数据。将自动重试。'),
      overview && overview.state !== 'ready' && notice(overview.state),
      !visibleView() ? notice('loading') : overview.state === 'forbidden' ? null :
        route.tab === 'pmo' ? conversation() : tasksView());
    main.replaceChildren(page);
    renderedPmoView = showingPmo ? currentViewKey : undefined;
    restoreFocus(main, mainActive);
    const nextBottom = pinnedToBottom ? bottomScrollY() : undefined;
    const targetY = pinnedToBottom && nextBottom > previousBottom && hasPmoBottomContent() ? nextBottom : y;
    if (globalThis.scrollX !== x || globalThis.scrollY !== targetY) globalThis.scrollTo(x, targetY);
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
  document.addEventListener('visibilitychange', () => {
    if (hidden()) stopPolling();
    else resumePolling();
  });
  globalThis.addEventListener('pagehide', () => {
    paused = true;
    stopPolling();
  });
  globalThis.addEventListener('pageshow', event => {
    if (event.persisted) {
      paused = false;
      resumePolling();
    }
  });
  void navigate();
}

if (typeof document !== 'undefined') startWorkbench();
