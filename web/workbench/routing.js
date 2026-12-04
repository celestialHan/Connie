export const tabs = ['pmo', 'tasks', 'settings'];
export const routerWelcomeDelay = 1000;
export const labels = { pmo: '会话', tasks: '任务', settings: '设置' };
export const workbenchHash = '#/workbench';
export const validID = value => typeof value === 'string' && value !== '.' && value !== '..' &&
  // biome-ignore lint/suspicious/noControlCharactersInRegex: Reject literal control characters in IDs.
  value.length > 0 && new TextEncoder().encode(value).length <= 1024 && !/[\u0000-\u001f\u007f]/u.test(value);
export const esc = encodeURIComponent;
export const workerUnavailable = '该 Worker 不可用，已返回 Router';
export const directWorker = data => [data.worker_id, data.task?.worker_id].find(validID);
export const approvalEntry = entry => (entry.kind === 'spawn_requested' || entry.kind === 'spawn') &&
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
