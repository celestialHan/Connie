const tabs = ['router', 'members', 'library'];
const pollInterval = 3000, maxPollInterval = 15000;
const labels = { router: 'Router 视角', members: '成员', library: '资料库' };
const validID = value => typeof value === 'string' && value !== '.' && value !== '..' &&
  value.length > 0 && new TextEncoder().encode(value).length <= 1024 && !/[\u0000-\u001f\u007f]/u.test(value);
const esc = encodeURIComponent;
function artifactParts(value) {
  try {
    const pair = JSON.parse(value);
    if (Array.isArray(pair) && pair.length === 2 && pair.every(validID)) return pair;
  } catch { /* A plain artifact ID may also be used. */ }
  return null;
}

export function routeHash({ serverId, projectId, tab = 'router', view, item, from, fromItem }) {
  const query = new URLSearchParams();
  if (tab === 'router' && view === 'tasks') query.set('view', view);
  if (item && (tab !== 'router' || view === 'tasks')) query.set('item', item);
  if (tab === 'library' && item && from) {
    query.set('from', from);
    if (from === 'router-tasks' && fromItem) query.set('fromItem', fromItem);
  }
  return '#/s/' + esc(serverId) + '/p/' + esc(projectId) + '/tab/' + tab + (query.size ? '?' + query : '');
}

export function parseRoute(hash, serverId, projects) {
  const first = projects[0]?.project_id;
  if (!hash || hash === '#') return first ? { state: 'ready', serverId, projectId: first, tab: 'router' } : { state: 'empty' };
  const [, serverPart, projectPart, tabPart, raw = ''] =
    hash.match(/^#\/s\/([^/?]+)\/p\/([^/?]+)(?:\/tab(?:\/([^/?]+))?)?(?:\?([^#]*))?$/) ?? [];
  if (!serverPart) return { state: 'invalid' };
  let server, project;
  try { [server, project] = [serverPart, projectPart].map(decodeURIComponent); }
  catch { return { state: 'invalid' }; }
  if (server !== serverId || !projects.some(p => p.project_id === project)) return { state: 'unavailable' };
  const params = new URLSearchParams(raw);
  const result = { state: 'ready', serverId, projectId: project, tab: tabs.includes(tabPart) ? tabPart : 'router' };
  const warnings = [];
  const single = name => params.getAll(name).length === 1 ? params.get(name) : null;
  if (!tabs.includes(tabPart)) warnings.push('视图地址无效，已显示会话流。');
  if (params.has('view') && result.tab === 'router') {
    if (single('view') === 'tasks' && tabs.includes(tabPart)) result.view = 'tasks';
    else warnings.push('Router 子视图无效，已显示会话流。');
  }
  if (result.tab === 'router' && tabPart === 'router' && !params.has('view') && !params.has('item') && params.has('goal')) {
    const goal = single('goal');
    if (validID(goal)) Object.assign(result, { view: 'tasks', item: goal, canonical: true });
    else warnings.push('旧任务地址无效，已显示会话流。');
  }
  if (params.has('item') && (result.tab !== 'router' || result.view === 'tasks')) {
    const item = single('item');
    if (validID(item) || result.tab === 'library' && item && item.length <= 12296 && artifactParts(item)) result.item = item;
    else warnings.push('条目地址无效，已显示列表。');
  }
  if (result.tab === 'library' && result.item && (params.has('from') || params.has('fromItem'))) {
    const from = single('from'), fromItem = single('fromItem');
    if (from === 'router' && !params.has('fromItem')) result.from = from;
    else if (from === 'router-tasks' && validID(fromItem)) Object.assign(result, { from, fromItem });
    else warnings.push('来源地址无效，可返回资料库列表。');
  }
  return { ...result, warnings };
}

export function returnRoute(route, taskIDs) {
  const { serverId, projectId, tab, view, from, fromItem } = route;
  const base = { serverId, projectId, tab, view };
  if (tab === 'library' && from === 'router') return { ...base, tab: 'router' };
  if (tab === 'library' && from === 'router-tasks') {
    return { ...base, tab: 'router', view: 'tasks', item: taskIDs.includes(fromItem) ? fromItem : undefined };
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

const spaceFields = ['space_id', 'project_id', 'goal', 'state', 'summary'];
const taskFields = ['task_id', 'space_id', 'worker_id', 'instruction', 'state', 'queued', 'cancel_requested', 'result_received', 'execution_stopped', 'result_conflict', 'execution_mode', 'completion_basis', 'self_reported_finished'];
const workerFields = ['session_name', 'display_name', 'worker_id', 'space_id', 'tool', 'state', 'activity_state', 'attach_mode', 'last_seen_at'];
export const memberMode = worker => {
  if (worker.attach_mode === 'controlled') return '受控 · controlled';
  if (worker.attach_mode === 'cooperative') return '自主协作 · cooperative';
  return '模式未知';
};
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
  async function request(path, projectValue, { signal, body, detail = false } = {}) {
    const deadline = timeout();
    try {
      const response = await fetcher('/v1/collab/workbench' + path, {
        method: body ? 'POST' : 'GET', credentials: 'omit', redirect: 'error', cache: 'no-store',
        signal: signal ? AbortSignal.any([deadline, signal]) : deadline,
        ...(body && { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }),
      });
      if (!response.ok) return safeFailure(response.status === 404 && !detail ? 'unconnected' : readState(response.status));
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
  const jobs = { overview: api.overview(id, signal) };
  if (['router', 'members'].includes(route.tab)) jobs.workers = api.workers(id, signal);
  if (route.tab === 'router' && route.view !== 'tasks') {
    Object.assign(jobs, { log: api.log(id, signal), approvals: api.approvals(signal) });
  } else if (route.tab === 'router') {
    jobs.tasks = api.tasks(id, signal);
    if (route.item) jobs.task = api.task(id, route.item, signal);
  } else if (route.tab === 'members') {
    if (route.item) jobs.log = api.log(id, signal);
  } else {
    jobs.artifacts = api.artifacts(id, signal);
    if (route.from === 'router-tasks') jobs.tasks = api.tasks(id, signal);
  }
  const entries = await Promise.all(Object.entries(jobs).map(async ([key, pending]) => [key, await pending]));
  const result = Object.fromEntries(entries);
  if (result.approvals?.state === 'ready') result.approvals.value = result.approvals.value.filter(spawn => spawn.space_id === id);
  return result;
}

export function memberName(worker, id = worker?.worker_id) {
  for (const name of [worker?.session_name, worker?.display_name]) {
    if (typeof name === 'string' && name.trim() && !/[a-f0-9]{64}/i.test(name)) return name.trim();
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
    const result = await api.spawn(spawn.space_id, spawn.spawn_id, signal);
    if (read(spawn) !== prior || signal?.aborted) return read(spawn);
    return applyVerification(spawn, result);
  }
  function applyVerification(spawn, result) {
    const prior = read(spawn);
    if (result.state === 'ready') {
      const value = result.value;
      const state = value.state === 'pending' && prior ? prior.state : 'ready';
      const next = { body: prior?.body, spawn: value, state };
      records.set(key(spawn), next);
      return next;
    }
    const next = { ...prior, spawn: prior?.spawn ?? spawn, state: prior?.state ?? result.state, check: result.state };
    records.set(key(spawn), next);
    return next;
  }
  return { read, submit, verify, applyVerification, forSpace: id => [...records.values()].filter(r => r.spawn.space_id === id) };
}

const iconPaths = {
  menu: 'M4 6h16M4 12h16M4 18h16',
  close: 'M6 6l12 12M18 6L6 18',
  help: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM9.5 9a2.5 2.5 0 1 1 4 2c-1 .7-1.5 1-1.5 2M12 16h.01',
  arrow: 'M19 12H5m7-7-7 7 7 7',
  chevron: 'm6 9 6 6 6-6',
  router: 'M9 6h6m-3 3v5m0 0-6 2m6-2 6 2M9 3h6v6H9zM3 16h6v5H3zM15 16h6v5h-6z',
  members: 'M16 21v-2a4 4 0 0 0-4-4H7a4 4 0 0 0-4 4v2m18 0v-2a4 4 0 0 0-3-4m-1-11a4 4 0 0 1 0 8M9.5 4a4 4 0 1 0 0 8 4 4 0 0 0 0-8Z',
  library: 'M4 4h5v16H4zm5 0h5v16H9zm5 2 4-1 3 14-4 1z',
  unknown: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM10 8.5a2 2 0 1 1 3 2c-.7.5-1 1-1 2M12 16h.01',
  offline: 'M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z',
  refresh: 'M20 11a8 8 0 1 0-2 6m2-12v6h-6',
};
const stateLabels = {
  awaiting_attach: '等待挂载', ready: '就绪', running: '运行中', waiting_user: '等待用户', finished: '已结束',
  accepted: '已受理', succeeded: '已完成', failed: '失败', cancelled: '已取消',
  attached: '已挂载', detaching: '正在解除挂载', detached: '已解除挂载',
  online: '在线', offline: '离线', unknown: '未知', pending: '待审批', approved: '已批准', rejected: '已拒绝', expired: '已过期',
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
  unconnected: '此服务尚未接通。', missing: '该条目不可用。', failed: '读取失败。请检查网络或 Server 后重试。',
  empty: '暂无记录。', conflict: '发生冲突，请核对服务端现态。', expired: '服务端确认请求已过期。',
  unknown: '提交结果未知。请核对最新记录，或重试相同提交。',
};

export function startWorkbench({
  fetcher = globalThis.fetch, setTimer = globalThis.setTimeout, clearTimer = globalThis.clearTimeout, now = () => performance.now(),
} = {}) {
  const $ = id => document.getElementById(id);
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
  const facts = rows => make('dl', { class: 'facts' }, rows.filter(([, value]) => value != null && value !== '')
    .map(([label, value, mono]) => [make('dt', {}, label), make('dd', { class: mono ? 'mono' : 'prose' }, value)]));
  const badge = (state, caption) => make('span', { class: 'badge ' + (['online', 'offline', 'unknown', 'pending'].includes(state) ? state : '') },
    state === 'online' ? make('span', { class: 'dot', 'aria-hidden': 'true' }) :
      ['offline', 'unknown'].includes(state) ? icon(state, 16) : null,
    caption ?? stateLabels[state] ?? '未知');
  const date = value => Number.isFinite(value) ? new Date(value).toLocaleString('zh-CN') : '未知';
  const routeLink = (label, destination, attrs = {}) => make('a', {
    href: routeHash(destination), 'data-focus': routeHash(destination), ...attrs,
    on: { click: () => { if ($('layer').open) $('layer').close(); } } }, label);
  const back = destination => routeLink([icon('arrow'), destination.item ? '返回原任务' :
    destination.tab === 'router' && !destination.view ? '返回会话流' : '返回列表'], destination, { class: 'action' });
  const refresh = () => button([icon('refresh'), '刷新'], () => void navigate({ refreshProjects: true }), { class: 'quiet', 'data-focus': 'refresh' });
  const main = $('main'), layer = $('layer');
  const pollStatus = make('p', { class: 'page muted', role: 'status', hidden: true });
  function showPollStatus(message = '') {
    if (pollStatus.textContent !== message) pollStatus.textContent = message;
    pollStatus.hidden = !message;
  }
  const serverId = location.origin;
  $('server-name').textContent = location.host;
  void fetcher('/workbench/host.json', { credentials: 'omit', signal: AbortSignal.timeout(4000) })
    .then(response => response.ok ? response.json() : null)
    .then(host => {
      if (host?.host_mode === 'mock') $('server-name').textContent = location.host + ' · Mock 模拟';
      if (host?.host_mode === 'real') $('server-name').textContent = location.host + ' · Real Codex';
    }).catch(() => {});
  $('projects').append(icon('chevron'));
  for (const name of ['menu', 'help', 'close']) $(name).append(icon(name, 20));
  const reads = requestGate();
  const api = createAPI(fetcher), approvals = approvalMachine(api);
  let projects, route, view, opener;
  const drafts = new Map(), positions = new Map(), expanded = new Map(), deliveries = new Map();

  const viewKey = current => routeHash(current);
  const base = () => ({ serverId, projectId: route.projectId });
  const projectList = () => projects?.state === 'ready' ? projects.value : [];
  const activeProject = () => projectList().find(item => item.project_id === route?.projectId);
  const list = key => view?.[key]?.state === 'ready' ? view[key].value : [];
  const nameOf = id => id && memberName(list('workers').find(worker => worker.worker_id === id), id);
  const announce = value => { $('announcement').textContent = value; };
  const failure = (result, empty) => notice(result ? listState(result) : 'loading',
    result?.state === 'ready' ? empty : undefined);
  const visibleView = () => route?.state === 'ready' && view;

  function navLinks() {
    return tabs.map(tab => {
      const label = [icon(tab, 20), labels[tab]];
      if (route?.state !== 'ready') return make('button', { type: 'button', class: 'nav-link', disabled: true }, label);
      return routeLink(label, { ...base(), tab }, { class: 'nav-link', 'aria-current': tab === route.tab ? 'page' : undefined });
    });
  }

  function showLayer(mode, trigger) {
    if (opener !== trigger) opener?.setAttribute('aria-expanded', 'false');
    opener = trigger;
    opener.setAttribute('aria-expanded', 'true');
    layer.dataset.mode = mode;
    const titles = { nav: '工作台视图', projects: '按源站选择项目', help: '工作台帮助' };
    $('layer-title').textContent = titles[mode];
    fillLayer(mode);
    if (!layer.open) layer.showModal();
  }

  function fillLayer(mode, silent = false) {
    const content = $('layer-content');
    const update = (...nodes) => {
      if (silent) {
        const active = content.contains(document.activeElement) ? document.activeElement : null;
        patchChildren(content, nodes.flat());
        restoreFocus(content, active);
      } else content.replaceChildren(...nodes.flat());
    };
    if (mode === 'projects') {
      update(make('h3', {}, '当前源站'), text(serverId, 'mono muted'),
        projectList().map(project => routeLink(project.goal, { serverId, projectId: project.project_id },
          { class: 'action list-link', 'aria-current': project.project_id === route?.projectId ? 'page' : undefined })),
        ...(projectList().length ? [] : [failure(projects, '此用户暂无项目。')]),
        refresh());
    } else if (mode === 'nav') {
      update(make('nav', { 'aria-label': '工作台视图' }, navLinks()),
        ...(route?.state === 'ready' ? [] : [text('请选择可访问的项目。')]));
    } else {
      update(
        facts([['当前源站', serverId, true], ['项目读取', pollStatus.textContent || (projects?.state === 'ready' ? '已连接' : notices[projects?.state ?? 'loading'])]]),
        text('批准后可回查启动状态。消息和回复保存到会话流。资料库显示元数据，下载尚未接通。'),
        text('观察页使用独立认证。'), make('a', { class: 'action', href: '/observe/' }, '打开观察页'));
    }
  }

  layer.addEventListener('close', () => {
    $('layer-content').replaceChildren();
    opener?.setAttribute('aria-expanded', 'false');
    opener?.focus();
  });
  layer.addEventListener('click', event => { if (event.target === layer) layer.close(); });
  $('close').addEventListener('click', () => layer.close());
  for (const [id, mode] of [['menu', 'nav'], ['projects', 'projects'], ['help', 'help']]) {
    $(id).addEventListener('click', () => showLayer(mode, $(id)));
  }
  const desktop = globalThis.matchMedia('(min-width: 768px)');
  function desktopChanged(event) {
    if (event.matches && layer.open && layer.dataset.mode === 'nav') layer.close();
  }

  let navigating = 0, writing = 0;
  let polling, timer, stopped = false, pageHidden = false, immediate = false;
  let delay = pollInterval, retryAt = 0;
  function backOff(failures = []) {
    delay = Math.min(delay * 2, maxPollInterval);
    retryAt = now() + delay;
    showPollStatus(failures.some(result => result.state === 'forbidden')
      ? '工作台访问受限，当前为上次快照，正在重试…'
      : '自动刷新受阻，当前为上次快照，正在重试…');
  }
  const hidden = () => document.hidden || document.visibilityState === 'hidden';

  function schedule() {
    clearTimer(timer);
    timer = undefined;
    if (stopped || pageHidden || hidden() || polling || navigating || writing) return;
    const wait = retryAt - now();
    if (wait > 0) {
      timer = setTimer(poll, wait);
    } else if (immediate || retryAt) {
      immediate = false;
      void poll();
    } else {
      timer = setTimer(poll, delay);
    }
  }

  async function poll() {
    timer = undefined;
    if (stopped || pageHidden || hidden() || polling || navigating || writing) return;
    immediate = false;
    retryAt = 0;
    const controller = new AbortController();
    polling = controller;
    const { signal } = controller;
    const hash = location.hash;
    const current = () => !signal.aborted && hash === location.hash;
    try {
      const found = await api.spaces(signal);
      if (!current()) return;
      const next = found.state === 'ready' ? parseRoute(hash, serverId, found.value) : { state: found.state };
      if (found.state !== 'ready' || route?.state === 'ready' && next.state !== 'ready') {
        backOff([found]);
        return;
      }
      const loaded = next.state === 'ready' ? await loadView(api, next, signal) : undefined;
      if (!current()) return;
      // A missing addressed detail is a valid view. Other failed reads leave the previous snapshot intact.
      const failed = (key, result) => result.state !== 'ready' && !(key === 'task' && result.state === 'missing');
      const failures = Object.entries(loaded ?? {}).filter(([key, result]) => failed(key, result)).map(([, result]) => result);
      if (failures.length) {
        backOff(failures);
        return;
      }
      const checked = await Promise.all(verificationTargets(next, loaded, route?.projectId === next.projectId ? view : undefined).map(async spawn =>
        [spawn, await api.spawn(spawn.space_id, spawn.spawn_id, signal)]));
      if (!current()) return;
      const verificationFailures = checked.map(([, result]) => result)
        .filter(result => !['ready', 'missing', 'expired'].includes(result.state));
      if (verificationFailures.length) {
        backOff(verificationFailures);
        return;
      }
      for (const [spawn, result] of checked) {
        if (result.state === 'expired') {
          approvals.applyVerification(spawn, { state: 'ready', value: { ...spawn, state: 'expired' } });
        } else if (result.state === 'ready' || result.state === 'missing' && !spawn.state && !approvals.read(spawn)) {
          approvals.applyVerification(spawn, result);
        }
      }
      renderSnapshot(found, next, loaded);
      if (next.state === 'ready' && (!hash || next.canonical)) history.replaceState(null, '', routeHash(next));
      showPollStatus();
      if (layer.open) fillLayer(layer.dataset.mode, true);
      delay = pollInterval;
    } catch {
      if (!signal.aborted) backOff();
    } finally {
      polling = undefined;
      schedule();
    }
  }

  function renderSnapshot(found, next, loaded) {
    const previous = { projects, route, view };
    projects = found;
    route = next;
    view = loaded;
    try {
      render(true);
    } catch (error) {
      ({ projects, route, view } = previous);
      throw error;
    }
  }

  async function whileWriting(operation) {
    writing++;
    polling?.abort();
    schedule();
    try {
      return await operation();
    } finally {
      writing--;
      schedule();
    }
  }

  async function navigate(options) {
    navigating++;
    polling?.abort();
    schedule();
    try {
      await readRoute(options);
    } finally {
      navigating--;
      schedule();
    }
  }

  async function readRoute({ refreshProjects = false, focus = false } = {}) {
    const request = reads.begin();
    if (route?.state === 'ready' && view) positions.set(viewKey(route), globalThis.scrollY);
    if (refreshProjects || !projects) {
      if (!projects) render();
      const found = await api.spaces(request.signal);
      if (!request.current()) return;
      projects = found;
      if (layer.open && layer.dataset.mode === 'projects') fillLayer('projects');
    }
    const next = projects.state === 'ready' ? parseRoute(location.hash, serverId, projects.value) : { state: projects.state };
    if (next.state === 'ready' && (!location.hash || next.canonical)) history.replaceState(null, '', routeHash(next));
    const sameView = next.state === 'ready' && route?.state === 'ready' && viewKey(next) === viewKey(route);
    route = next;
    if (!sameView) view = undefined;
    render();
    if (focus) main.focus({ preventScroll: true });
    if (route.state !== 'ready') return;
    const scope = route;
    const loaded = await loadView(api, scope, request.signal);
    if (!request.current()) return;
    view = loaded;
    render();
    globalThis.scrollTo(0, positions.get(viewKey(scope)) ?? 0);
    await Promise.all(verificationTargets(scope, loaded).map(spawn => approvals.verify(spawn, request.signal)));
    if (request.current()) render();
  }

  function verificationTargets(scope, loaded, previous) {
    if (scope.state !== 'ready' || scope.tab !== 'router' || scope.view === 'tasks') return [];
    const pending = new Set((loaded.approvals.value ?? []).map(spawn => spawn.spawn_id));
    const targets = new Map(approvals.forSpace(scope.projectId).filter(record => !pending.has(record.spawn.spawn_id))
      .map(record => [record.spawn.spawn_id, record.spawn]));
    for (const spawn of previous?.approvals?.value ?? []) {
      if (validID(spawn.spawn_id) && !pending.has(spawn.spawn_id) && !targets.has(spawn.spawn_id)) {
        targets.set(spawn.spawn_id, spawn);
      }
    }
    for (const { kind, data } of loaded.log.value ?? []) {
      if (kind === 'spawn' && validID(data.spawn_id) && !pending.has(data.spawn_id) && !targets.has(data.spawn_id)) {
        targets.set(data.spawn_id, { spawn_id: data.spawn_id, space_id: scope.projectId });
      }
    }
    return [...targets.values()];
  }

  function details(title, key, ...children) {
    const id = viewKey(route) + ':' + key;
    const result = make('details', {}, make('summary', {}, title), children);
    result.open = expanded.get(id) ?? false;
    result.addEventListener('toggle', () => expanded.set(id, result.open));
    return result;
  }

  function composer(item) {
    const scope = viewKey(route), id = route.projectId;
    const key = JSON.stringify([scope, item ?? 'message']);
    const delivery = deliveries.get(key);
    const area = make('textarea', { rows: 2, required: true, 'aria-label': item ? '回复内容' : '消息内容',
      'data-focus': key, value: drafts.get(key) ?? '' });
    if (delivery?.state === 'submitting') area.readOnly = true;
    const send = make('button', { class: 'primary', disabled: delivery?.state === 'submitting' },
      delivery?.state === 'unknown' ? '重试相同提交' : item ? '发送回复' : '发送消息');
    const form = make('form', { class: 'card composer stack', 'data-poll-key': key, on: { submit: async event => {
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
    } } }, make('label', { class: 'stack' }, item ? '回复待确认项' : '写入会话流', area),
    make('div', { class: 'row' }, send, delivery && !['ready', 'submitting'].includes(delivery.state) &&
      text(notices[delivery.state] ?? notices.failed, 'muted')));
    if (delivery?.state === 'unknown') area.readOnly = true;
    area.addEventListener('input', () => drafts.set(key, area.value));
    return form;
  }

  function approvalCard(spawn) {
    const record = approvals.read(spawn);
    const current = approvalPhase(spawn) === '已过期' ? spawn : record?.spawn ?? spawn;
    const phase = approvalPhase(current);
    const focusKey = 'approval:' + spawn.spawn_id;
    const update = async decision => {
      const machine = approvals, context = viewKey(route);
      const pending = whileWriting(() => decision ? machine.submit(current, decision) : machine.verify(current));
      render();
      const outcome = await pending;
      if (route?.state !== 'ready' || viewKey(route) !== context) return;
      if (outcome?.check) announce(notices[outcome.check] ?? notices.failed);
      if (outcome?.state === 'ready') announce(stateLabels[outcome.spawn.ticket_state === 'expired' ? 'expired' : outcome.spawn.state] ?? '');
      render();
    };
    const retry = record?.body && ['unknown', 'failed'].includes(record.state);
    const canDecide = record?.state !== 'expired' && current.ticket_state !== 'expired' && current.state === 'pending' && current.binding_hash && (!record?.body || retry);
    return make('article', { class: 'card stack approval', 'data-poll-key': focusKey, tabindex: '-1', 'data-focus': focusKey },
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
        record?.state !== 'submitting' && button([icon('refresh'), '回查状态'], () => update(), { 'data-focus': focusKey + ':verify' })));
  }

  function artifactLink(artifactId, taskId) {
    // Storage keys artifacts per task. Preserve that binding in deep links.
    const item = taskId ? JSON.stringify([taskId, artifactId]) : artifactId;
    return routeLink(artifactId, { ...base(), tab: 'library', item,
      from: route.view === 'tasks' ? 'router-tasks' : 'router', fromItem: route.view === 'tasks' ? route.item : undefined }, { class: 'action mono' });
  }

  function eventCard(event, allowReply, replied) {
    const data = event.data;
    const body = data.text ?? data.question ?? data.summary ?? data.instruction ?? data.reason ?? data.task?.instruction;
    const heading = make('div', { class: 'row spread' }, make('h3', {}, eventNames[event.kind] ?? '协作事件'),
      Number.isFinite(data.created_at) && make('time', { class: 'meta' }, date(data.created_at)));
    const references = data.artifact_ids?.filter(validID).map(id => artifactLink(id, data.task_id));
    const taskID = data.task_id ?? data.task?.task_id;
    const workerID = data.worker_id ?? data.task?.worker_id ??
      (taskID && activeTasks().find(task => task.task_id === taskID)?.worker_id);
    const delivery = ({ queued: event.kind === 'reply' && !data.delivery_id ? '等待成员确认' : '等待宿主接收', read: '成员已确认接收', delivered: '已送入会话', unsupported: '宿主不支持此操作',
      failed: '投递失败', unknown: '投递结果待核实', answered: '已收到回复' })[data.delivery_state];
    const reason = ({ host_unavailable: '宿主缺少投递能力', host_rejected: '宿主拒绝投递',
      host_unconfirmed: '宿主未返回可验证回执', target_stopped: '目标任务已停止' })[data.delivery_reason];
    return make('article', { class: 'card stack entry ' + (event.kind === 'message' ? 'message' : ''), 'data-poll-key': 'event:' + event.cursor }, heading,
      body && text(body),
      delivery && badge(data.delivery_state, delivery),
      reason && text(reason, 'muted'),
      references?.length ? make('div', { class: 'row' }, references) : null,
      taskID && routeLink('查看任务', { ...base(), tab: 'router', view: 'tasks', item: taskID }, { class: 'action' }),
      details('事件记录', event.cursor, facts([['事件序号', String(event.cursor)], ['任务', taskID, true], ['成员', nameOf(workerID)]])),
      allowReply && ['question', 'decision'].includes(event.kind) && validID(data.work_id) &&
        (replied.has(data.work_id) ? badge('ready', '已回复') : composer(data.work_id)));
  }

  function conversation() {
    const events = list('log');
    const project = activeProject();
    const replied = new Set(events.filter(e => e.kind === 'reply').map(e => e.data.item_id));
    // Also hold a confirmed reply while a refresh is unavailable.
    for (const delivery of deliveries.values()) if (delivery.state === 'ready' && delivery.response?.space_id === route.projectId && delivery.response.item_id) replied.add(delivery.response.item_id);
    const spawns = new Map(approvals.forSpace(route.projectId).map(r => [r.spawn.spawn_id, r.spawn]));
    for (const spawn of list('approvals')) if (!spawns.has(spawn.spawn_id) || approvalPhase(spawn) === '已过期') spawns.set(spawn.spawn_id, spawn);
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
    return make('div', { class: 'stack section reading', 'data-poll-key': 'conversation' },
      make('section', { class: 'stack', 'data-poll-key': 'approvals', 'aria-label': '启动审批' },
        make('h2', {}, '启动审批'), view.approvals.state !== 'ready' && failure(view.approvals),
        spawns.size ? [...spawns.values()].map(approvalCard) : view.approvals.state === 'ready' && text('暂无待审批申请。', 'muted')),
      make('section', { class: 'stack', 'data-poll-key': 'timeline', 'aria-label': '会话记录' },
        timeline.length ? timeline.map(e => eventCard(e, writable, replied)) :
          failure(view.log, events.length ? '暂无其他会话记录。' : '暂无会话记录。')),
      writable && composer());
  }

  function masterDetail(items, title, itemKey, content, row) {
    const dest = { ...base(), tab: route.tab, view: route.view };
    const source = view[items];
    const records = list(items);
    return make('div', { class: 'split' + (route.item ? ' with-detail' : ''), 'data-poll-key': 'master-detail' },
      make('section', { class: 'stack list-pane', 'aria-label': title, 'data-poll-key': 'list-pane' },
        records.length ? records.map(item => {
          const key = itemKey(item);
          return routeLink(row(item), { ...dest, item: key }, {
            class: 'action list-link', 'data-poll-key': 'list-item:' + key, 'aria-current': key === route.item ? 'page' : undefined,
          });
        }) : failure(source, '暂无' + title + '。')),
      route.item ? content : records.length ? notice('empty', '选择一条' + title + '查看详情。') : null);
  }

  function tasksView() {
    const item = view.task?.value;
    const detail = item?.task;
    const note = detail && completionNote(detail);
    const content = make('section', { class: 'stack' }, make('div', {}, back(returnRoute(route, []))),
      detail ? card(make('div', { class: 'row spread' }, make('h2', {}, '任务详情'), badge(detail.state)),
        text(detail.instruction),
        facts([['任务', detail.task_id, true], ['成员', nameOf(detail.worker_id)], ['排队', detail.queued ? '等待领取' : undefined],
          ['取消请求', detail.cancel_requested ? '已请求' : undefined]]),
        detail.result_conflict && text('结果摘要与执行停止证据的终态不一致。', 'muted'),
        note && text(note, 'muted'),
        item.result?.summary && text(item.result.summary),
        make('h3', {}, '关联产物'),
        item.artifacts.length ? make('div', { class: 'row' }, item.artifacts.map(a => artifactLink(a.artifact_id, a.task_id))) : text('暂无关联产物。', 'muted'))
        : failure(view.task));
    return masterDetail('tasks', '任务', task => task.task_id, content, task => [
      text(task.instruction, 'list-label'), badge(task.state), task.cancel_requested && badge('pending', '已请求取消'),
    ]);
  }

  function memberView() {
    const selected = list('workers').find(worker => worker.worker_id === route.item);
    const events = selected && list('log').filter(e => e.data.worker_id === selected.worker_id || e.data.task?.worker_id === selected.worker_id ||
      activeTasks().some(task => task.worker_id === selected.worker_id && task.task_id === e.data.task_id));
    const content = make('section', { class: 'stack' }, make('div', {}, back(returnRoute(route, []))),
      selected ? [card(make('div', { class: 'row spread' }, make('h2', { class: 'prose' }, memberName(selected)), badge(selected.activity_state)),
        facts([['Worker ID', selected.worker_id, true], ['模式', memberMode(selected)], ['工具', selected.tool],
          ['挂载状态', stateLabels[selected.state] ?? '未知'],
          ['最近 CLI 交互', Number.isFinite(selected.last_seen_at) ? date(selected.last_seen_at) : undefined]]),
        selected.attach_mode === 'cooperative' && text('通过 CLI 自主领取任务。远程输入和强制中断不可用。', 'muted'),
        selected.activity_state === 'unknown' && text('暂无实时活动证据。', 'muted')),
      make('h2', {}, '工作动态 · 只读'), events.length ? events.map(e => eventCard(e, false)) : failure(view.log, '暂无可关联的成员动态。')]
        : view.workers.state === 'ready' ? notice('missing') : failure(view.workers));
    return masterDetail('workers', '成员', worker => worker.worker_id, content, worker => [
      text(memberName(worker), 'list-label member-name'), badge(worker.activity_state),
      text(memberMode(worker) + (list('workers').filter(member => memberName(member) === memberName(worker)).length > 1
        ? ' · ' + worker.worker_id.slice(0, 8) : ''), 'muted'),
    ]);
  }
  const activeTasks = () => view.overview?.value?.tasks ?? [];
  const artifactKey = item => JSON.stringify([item.task_id, item.artifact_id]);

  function libraryView() {
    const records = list('artifacts');
    const byID = records.filter(asset => asset.artifact_id === route.item);
    const selected = records.find(asset => artifactKey(asset) === route.item) ?? (byID.length === 1 ? byID[0] : undefined);
    const target = returnRoute(route, list('tasks').map(item => item.task_id));
    const content = make('section', { class: 'stack' }, make('div', {}, back(target)),
      selected ? card(make('div', { class: 'row spread' }, make('h2', {}, selected.artifact_id),
        selected.published ? badge('ready', '服务端已发布') : badge('unknown', '字节尚未发布')),
        facts([['关联任务', selected.task_id, true], ['媒体类型', selected.type], ['字节数', selected.size],
          ['摘要', selected.hash, true]]),
        text('当前仅提供元数据。正文与下载尚未接通。', 'muted'),
        make('div', { class: 'row' }, make('button', { disabled: true, type: 'button' }, '下载'),
          routeLink('查看关联任务', { ...base(), tab: 'router', view: 'tasks', item: selected.task_id }, { class: 'action' })))
        : view.artifacts.state === 'ready' ? notice('missing', byID.length > 1 ? '多个任务有同名产物，请从列表选择。' : undefined) : failure(view.artifacts));
    return masterDetail('artifacts', '产物', artifactKey, content, asset => [
      text(asset.artifact_id, 'list-label'), badge(asset.published ? 'ready' : 'unknown', asset.published ? '已发布' : '待发布'),
    ]);
  }

  function patchChildren(parent, children) {
    const previous = [...parent.childNodes];
    const keyed = new Map(previous.filter(node => node.dataset?.pollKey).map(node => [node.dataset.pollKey, node]));
    const unkeyed = previous.filter(node => !node.dataset?.pollKey);
    let index = 0;
    const updated = children.map(next => {
      const key = next.dataset?.pollKey;
      const old = key ? keyed.get(key) : unkeyed[index++];
      let node = next;
      if (old?.nodeName === next.nodeName) {
        if (next.localName === 'details') next.open = old.open;
        if (old.isEqualNode(next)) node = old;
        else if (next.localName !== 'form' && next.localName !== 'details' &&
          ((key && (['timeline', 'approvals', 'conversation', 'master-detail', 'list-pane'].includes(key) ||
            key.startsWith('event:') || key.startsWith('list-item:'))) ||
            !key && ['page stack section', 'stack section reading'].includes(next.className) && old.className === next.className)) {
          patchChildren(old, [...next.childNodes]);
          node = old;
        }
      }
      return node;
    });
    const retained = new Set(updated);
    for (const old of previous) if (!retained.has(old)) old.remove();

    // When cards reorder, leave the focused subtree attached and move its siblings.
    const anchor = updated.findIndex(node => node.parentNode === parent && node.contains(document.activeElement));
    let position = parent.firstChild;
    if (anchor >= 0) {
      position = updated[anchor];
      for (let i = anchor - 1; i >= 0; i--) {
        if (updated[i].nextSibling !== position) parent.insertBefore(updated[i], position);
        position = updated[i];
      }
      position = updated[anchor].nextSibling;
    }
    for (const node of updated.slice(anchor + 1)) {
      if (node !== position) parent.insertBefore(node, position);
      position = node.nextSibling;
    }
  }

  function render(silent = false) {
    const active = document.activeElement;
    const focusKey = active?.dataset.focus;
    const nav = $('nav');
    const focusScope = main.contains(active) ? main : silent && nav.contains(active) ? nav : null;
    const selection = focusKey && typeof active.setSelectionRange === 'function' ? [active.selectionStart, active.selectionEnd] : null;
    const projectName = activeProject()?.goal ?? '选择项目';
    if ($('project-name').textContent !== projectName) $('project-name').textContent = projectName;
    if (silent) patchChildren(nav, navLinks());
    else nav.replaceChildren(...navLinks());
    if (route?.state !== 'ready') {
      const state = route?.state ?? 'loading';
      const message = ({ empty: '此用户暂无项目。', unavailable: '该源站或项目不可用，请选择有权访问的项目。',
        invalid: '工作台地址无效，请重新选择项目。' })[state];
      const page = make('div', { class: 'page stack reading' }, make('h1', {}, '项目工作台'), notice(state, message),
        state !== 'forbidden' && state !== 'loading' && make('div', { class: 'row' },
          button('选择项目', () => showLayer('projects', $('projects'))), refresh()));
      if (silent) patchChildren(main, [pollStatus, page]);
      else main.replaceChildren(pollStatus, page);
      return;
    }
    const conversationView = route.tab === 'router' && route.view !== 'tasks';
    const title = conversationView ? 'Router 会话流' : route.tab === 'router' ? '项目任务' : labels[route.tab];
    const overview = view?.overview;
    const space = overview?.value?.space;
    const page = make('div', { class: 'page stack section' },
      make('header', { class: 'page-head stack' },
        make('div', { class: 'row spread' }, make('h1', {}, title), refresh()),
        space && make('div', { class: 'row' }, badge(space.state), space.summary && text(space.summary, 'muted')),
        route.tab === 'router' && make('nav', { class: 'subnav', 'aria-label': 'Router 子视图' },
          routeLink('会话流', base(), { class: 'nav-link', 'aria-current': conversationView ? 'page' : undefined }),
          routeLink('任务', { ...base(), view: 'tasks' }, { class: 'nav-link', 'aria-current': conversationView ? undefined : 'page' }))),
      route.warnings?.map(warning => notice('invalid', warning)),
      overview && overview.state !== 'ready' && notice(overview.state),
      !visibleView() ? notice('loading') : overview.state === 'forbidden' ? null :
        conversationView ? conversation() : route.tab === 'router' ? tasksView() : route.tab === 'members' ? memberView() : libraryView());
    if (silent) {
      const scroll = document.scrollingElement;
      const top = scroll.scrollTop;
      const height = scroll.scrollHeight;
      const nearBottom = height > scroll.clientHeight && height - scroll.clientHeight - top <= 48;
      patchChildren(main, [pollStatus, page]);
      const target = nearBottom && scroll.scrollHeight > height ? scroll.scrollHeight - scroll.clientHeight : top;
      if (scroll.scrollTop !== target) globalThis.scrollTo(0, target);
    } else {
      main.replaceChildren(pollStatus, page);
    }
    if (focusScope && (focusScope !== main || !layer.open)) {
      restoreFocus(focusScope, active, focusKey, selection);
    }
  }

  function restoreFocus(scope, active, key = active?.dataset.focus, selection) {
    if (!key || scope.contains(active)) return;
    const candidates = [...scope.querySelectorAll('[data-focus]')];
    const next = candidates.find(node => node.dataset.focus === key) ??
      candidates.find(node => node.dataset.focus.startsWith('approval:') && key.startsWith(node.dataset.focus + ':'));
    next?.focus({ preventScroll: true });
    if (selection) next?.setSelectionRange?.(...selection);
  }

  function syncRoute() { void navigate({ focus: true }); }
  function visibilityChanged() {
    if (hidden()) {
      immediate = false;
      polling?.abort();
    } else {
      immediate = true;
    }
    schedule();
  }
  function pageHiding() {
    pageHidden = true;
    immediate = false;
    polling?.abort();
    schedule();
  }
  function pageShowing() {
    if (!pageHidden) return;
    pageHidden = false;
    visibilityChanged();
  }
  function stop() {
    stopped = true;
    polling?.abort();
    reads.cancel();
    schedule();
    document.removeEventListener('visibilitychange', visibilityChanged);
    desktop.removeEventListener('change', desktopChanged);
    globalThis.removeEventListener('hashchange', syncRoute);
    globalThis.removeEventListener('beforeunload', stop);
    globalThis.removeEventListener('pagehide', pageHiding);
    globalThis.removeEventListener('pageshow', pageShowing);
    globalThis.addEventListener('pageshow', restoreAfterUnload);
  }
  function restoreAfterUnload(event) {
    if (!event.persisted) return;
    globalThis.removeEventListener('pageshow', restoreAfterUnload);
    stopped = false;
    pageHidden = true;
    listen();
    pageShowing();
  }
  function listen() {
    document.addEventListener('visibilitychange', visibilityChanged);
    desktop.addEventListener('change', desktopChanged);
    globalThis.addEventListener('beforeunload', stop);
    globalThis.addEventListener('pagehide', pageHiding);
    globalThis.addEventListener('pageshow', pageShowing);
    globalThis.addEventListener('hashchange', syncRoute);
  }
  listen();
  void navigate();
}

if (typeof document !== 'undefined') startWorkbench();
