let validID, directWorker;

export function configureDomain(dependencies) {
  ({ validID, directWorker } = dependencies);
}

export const spaceFields = ['space_id', 'project_id', 'name', 'state', 'summary', 'session_name', 'display_name', 'auto_approve_spawn'];
export const taskFields = ['task_id', 'space_id', 'worker_id', 'title', 'instruction', 'state', 'queued', 'cancel_requested',
  'result_received', 'execution_stopped', 'result_conflict', 'execution_mode', 'completion_basis', 'self_reported_finished',
  'created_at', 'started_at', 'finished_at', 'result_at'];
export const taskColumns = [['queued', '待执行'], ['active', '进行中'], ['finished', '已结束']];
export const taskGroups = new Map([
  ['accepted', 'queued'], ['running', 'active'], ['unknown', 'active'],
  ['succeeded', 'finished'], ['failed', 'finished'], ['cancelled', 'finished'],
]);
export const primaryTaskStates = new Set(['accepted', 'running', 'succeeded']);
export const workerFields = ['session_name', 'display_name', 'worker_id', 'space_id', 'tool', 'state', 'activity_state', 'activity_reason', 'attach_mode', 'last_seen_at', 'role'];
export const agentLogos = new Map([['codex', 'codex.svg'], ['claude_code', 'claude.svg'], ['trae', 'trae.svg']]);
export const safeLabel = value => typeof value === 'string' && value.trim() && !/[a-f0-9]{64}/i.test(value) ? value.trim() : '';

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

export const pinBottomThreshold = 48;
export const isPinnedToBottom = (scrollY, bottomY, threshold = pinBottomThreshold) =>
  Number.isFinite(scrollY) && Number.isFinite(bottomY) && bottomY - scrollY <= threshold;
export const completionNote = task => {
  if (task.completion_basis === 'self_report' && task.self_reported_finished) return '已结束（会话自报）';
  if (task.result_received && !task.execution_stopped) return '已收到结果摘要，等待执行停止证据。';
  if (task.execution_stopped && !task.result_received) return '执行已停止，等待结果摘要。';
};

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
export function editMentionTokens(tokens, start, end, insertedLength) {
  const delta = insertedLength - (end - start);
  return tokens.flatMap(token => {
    if (token.end <= start) return [token];
    if (token.start >= end) return [{ ...token, start: token.start + delta, end: token.end + delta }];
    return [];
  });
}
