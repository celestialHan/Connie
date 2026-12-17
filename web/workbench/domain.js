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
  const conversationWorkers = new Map();
  const workItems = new Map();
  const deliveryItems = new Map();
  const receipts = new Map();

  for (const task of tasks) if (validID(task.worker_id)) taskWorkers.set(task.task_id, task.worker_id);
  for (const { data } of timeline) {
    const task = data.task_id ?? data.task?.task_id;
    if (validID(task) && directWorker(data)) taskWorkers.set(task, directWorker(data));
  }
  const taskWorker = data => taskWorkers.get(data.task_id ?? data.task?.task_id);
  const conversationItem = ({ kind, data }) => kind === 'question' || kind === 'reply' ||
    (kind === 'message' && !data.message_id && ['router', 'worker'].includes(data.sender_role));
  const directOwner = ({ kind, data }) => directWorker(data) ??
    (kind !== 'delivery_receipt' ? taskWorker(data) : undefined);
  for (const entry of timeline) {
    if (!conversationItem(entry)) continue;
    const { work_id, item_id } = entry.data;
    const worker = directOwner(entry);
    if (!worker) continue;
    if (validID(work_id)) conversationWorkers.set(work_id, worker);
    if (entry.kind === 'question' && validID(item_id)) conversationWorkers.set(item_id, worker);
  }
  const ownerOf = entry => directOwner(entry) ??
    (conversationItem(entry) ? conversationWorkers.get(entry.data.item_id) : undefined);
  for (const entry of timeline) {
    if (entry.kind === 'delivery_receipt') continue;
    if (validID(entry.data.work_id)) {
      workItems.set(entry.data.work_id, entry);
      const worker = ownerOf(entry);
      if (worker && conversationItem(entry)) conversationWorkers.set(entry.data.work_id, worker);
    }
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

const trailingUrlPunctuation = new Set(['.', ',', ';', ':', '!', '?', "'"]);
const balancedUrlClosers = new Map([[')', '('], [']', '['], ['}', '{']]);
// biome-ignore lint/suspicious/noControlCharactersInRegex: Exclude ASCII control characters from URL matches.
const urlCandidatePattern = /https?:\/\/[^\s<>"'`\\|^\u0000-\u001f\u007f\u2000-\u206f\u3000-\u303f\uff00-\uffef]+/gi;
// biome-ignore lint/suspicious/noControlCharactersInRegex: Keep URL token boundaries when checking an authority continuation.
const authorityContinuationPattern = /[\u3002\uff0e\uff61](?!https?:\/\/)[^\s<>"'`\\|^/?#\u0000-\u001f\u007f]+[/?#](?:(?![,;]https?:\/\/)[^\s<>"'`\\|^\u0000-\u001f\u007f\u2000-\u206f\u3000-\u303f\uff00-\uffef])*/iy;
const asciiUrlAuthorityPattern = /^(?:[A-Za-z0-9._~-]+(?::[A-Za-z0-9._~-]*)?@)?(?:\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*)(?::\d{1,5})?$/;
function hasUnmatchedTrailingCloser(value, end, opener, closer) {
  let depth = 0;
  for (let i = 0; i < end - 1; i++) {
    const ch = value[i];
    if (ch === opener) depth++;
    else if (ch === closer && depth > 0) depth--;
  }
  return depth === 0;
}

function trimUrlCandidate(candidate) {
  let end = candidate.length;
  while (end > 0) {
    const last = candidate[end - 1];
    if (trailingUrlPunctuation.has(last)) {
      end--;
      continue;
    }
    const opener = balancedUrlClosers.get(last);
    if (opener && hasUnmatchedTrailingCloser(candidate, end, opener, last)) {
      end--;
      continue;
    }
    break;
  }
  return candidate.slice(0, end);
}

function hasValidAsciiAuthority(raw) {
  const afterScheme = raw.replace(/^https?:\/\//i, '');
  const authEnd = afterScheme.search(/[/?#]/);
  const authority = authEnd === -1 ? afterScheme : afterScheme.slice(0, authEnd);
  return asciiUrlAuthorityPattern.test(authority);
}

export function safeHttpHref(raw) {
  if (typeof raw !== 'string') return null;
  // biome-ignore lint/suspicious/noControlCharactersInRegex: Reject ASCII control characters in URLs.
  if (!/^https?:\/\//i.test(raw) || /[\s\u0000-\u001f\u007f]/.test(raw)) return null;
  let parsed;
  try {
    parsed = new URL(raw);
  } catch {
    return null;
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return null;
  if (!parsed.hostname) return null;
  if (!parsed.hostname.startsWith('[')) {
    const labels = parsed.hostname.split('.');
    if (labels.some(label => !label || label.startsWith('-') || label.endsWith('-'))) return null;
  }
  return raw.replace(/^https?:/i, scheme => scheme.toLowerCase());
}

function hasExtendedHostname(raw, extended) {
  try {
    return new URL(extended).hostname.replace(/\.+$/, '') !== new URL(raw).hostname;
  } catch {
    return false;
  }
}

export function parseLinkSegments(value) {
  if (typeof value !== 'string' || !value) return [];
  const segments = [];
  let cursor = 0;
  let skippedUntil = 0;
  const pushText = chunk => {
    if (!chunk) return;
    const prev = segments.at(-1);
    if (prev?.type === 'text') prev.value += chunk;
    else segments.push({ type: 'text', value: chunk });
  };
  for (const match of value.matchAll(urlCandidatePattern)) {
    const start = match.index;
    if (start < skippedUntil) continue;
    const raw = match[0];
    const prevChar = start > 0 ? value[start - 1] : '';
    if (prevChar && /[A-Za-z0-9._+@-]/.test(prevChar)) continue;
    let tokenStart = start;
    while (tokenStart > 0 && !/\s/.test(value[tokenStart - 1])) tokenStart--;
    const tokenPrefix = value.slice(tokenStart, start);
    if (/^(?:javascript|vbscript|data):/i.test(tokenPrefix)) continue;

    const trimmed = trimUrlCandidate(raw);
    if (!hasValidAsciiAuthority(trimmed)) continue;
    const href = safeHttpHref(trimmed);
    if (!href) continue;

    // A Unicode dot inside the authority can change the destination, including through userinfo.
    if (!/[/?#]/.test(raw.slice(raw.indexOf('://') + 3))) {
      authorityContinuationPattern.lastIndex = start + raw.length;
      const continuation = authorityContinuationPattern.exec(value);
      if (continuation) {
        const extended = raw + continuation[0];
        if (hasExtendedHostname(href, extended)) {
          skippedUntil = start + extended.length;
          continue;
        }
      }
    }

    if (start > cursor) pushText(value.slice(cursor, start));
    segments.push({ type: 'link', text: trimmed, href });
    cursor = start + trimmed.length;
  }
  if (cursor < value.length) pushText(value.slice(cursor));
  return segments;
}

function rangedMentionSegments(body, mentions, workers) {
  const points = [...body];
  const byId = new Map(workers.map(worker => [worker.worker_id, worker]));
  const segments = [];
  let cursor = 0;
  let previousEnd = 0;
  for (const { worker_id, start, end, label } of mentions) {
    if (!Number.isInteger(start) || !Number.isInteger(end) || start < previousEnd ||
        end <= start + 1 || end > points.length || points[start] !== '@') return [{ text: body }];
    const text = points.slice(start, end).join('');
    if (label !== undefined && label !== text) return [{ text: body }];
    previousEnd = end;
    const worker = byId.get(worker_id);
    if (!worker) continue;
    if (cursor < start) segments.push({ text: points.slice(cursor, start).join('') });
    segments.push({ text, worker });
    cursor = end;
  }
  if (cursor < points.length) segments.push({ text: points.slice(cursor).join('') });
  return segments;
}

export function mentionSegments(body, mentions, workers) {
  if (typeof body !== 'string' || !mentions?.length) return [{ text: body }];
  if (mentions.some(item => 'start' in item || 'end' in item)) return rangedMentionSegments(body, mentions, workers);
  const ids = new Set(mentions.map(mention => mention.worker_id));
  const byLabel = new Map();
  for (const worker of workers) {
    const label = '@' + memberName(worker);
    if (!ids.has(worker.worker_id)) {
      // A longer current name still defines a boundary without a mention ID.
      if (!byLabel.has(label)) byLabel.set(label, undefined);
      continue;
    }
    // The message has no offsets to distinguish members with identical names.
    byLabel.set(label, byLabel.get(label) === undefined ? worker : null);
  }
  if (!byLabel.size) return [{ text: body }];
  const labels = [...byLabel.keys()].sort((a, b) => b.length - a.length);
  const links = [];
  let offset = 0;
  for (const segment of parseLinkSegments(body)) {
    if (segment.type === 'link') {
      links.push({ start: offset, end: offset + segment.text.length });
      offset += segment.text.length;
    } else {
      offset += segment.value.length;
    }
  }
  const matches = [];
  const matchedIDs = new Set();
  const standaloneLabels = new Set();
  const standaloneLabelsWithoutLink = new Set();
  const lastMatchByLabel = new Map();
  const nameContinuation = /^\p{White_Space}*[\p{L}\p{M}\p{N}_.·()-]/u;
  let matchEnd = 0;
  let linkIndex = 0;
  for (const { index } of body.matchAll(/@/g)) {
    if (index < matchEnd || (index > 0 && /\S/.test(body[index - 1]))) continue;
    while (links[linkIndex]?.end <= index) linkIndex++;
    const nextLink = links[linkIndex];
    const label = labels.find(value => body.startsWith(value, index) &&
      (!nextLink || index + value.length <= nextLink.start) &&
      !/^[\p{L}\p{M}\p{N}_]/u.test(body.slice(index + value.length)));
    if (!label) continue;
    matchEnd = index + label.length;
    const worker = byLabel.get(label);
    if (!worker) continue;
    const suffix = body.slice(matchEnd);
    // A single-word label can be the prefix of a name containing or ending in a hyphen.
    if (!/\s/.test(label) && /^-(?:[\p{L}\p{M}\p{N}_.·()\s-]|$)/u.test(suffix)) continue;
    // A URL immediately after the label cannot be a continuation of the member name.
    const followedByLink = nextLink && /^\p{White_Space}*$/u.test(body.slice(matchEnd, nextLink.start));
    const canContinueName = !followedByLink && nameContinuation.test(suffix);
    matches.push({ index, label, worker, suffix, canContinueName });
    matchedIDs.add(worker.worker_id);
    lastMatchByLabel.set(label, index);
    if (!canContinueName) {
      standaloneLabels.add(label);
      if (!followedByLink) standaloneLabelsWithoutLink.add(label);
    }
  }
  const hasUnmatchedMention = matchedIDs.size < ids.size;
  const segments = [];
  let end = 0;
  for (const { index, label, worker, suffix, canContinueName } of matches) {
    if (canContinueName && hasUnmatchedMention) continue;
    // A standalone occurrence or a later match can account for this label.
    // Check for a complete name-shaped fragment so prose joining two mentions stays renderable.
    if (canContinueName && ids.size > 1 &&
        (standaloneLabels.has(label) || lastMatchByLabel.get(label) > index) &&
        /^\p{White_Space}*[\p{L}\p{M}\p{N}_.·()-][\p{White_Space}\p{L}\p{M}\p{N}_.·()-]*(?:[\/,;.!:，。？、：．｡]|$)/u.test(suffix)) {
      // Keep the longest current name before a hyphen when its shorter prefix is also mentioned.
      // URL adjacency alone does not establish this shorter name boundary.
      const hasShorterMention = suffix.startsWith('-') &&
        [...standaloneLabelsWithoutLink].some(shorter => label.startsWith(shorter + ' '));
      if (!hasShorterMention) continue;
    }
    if (index > end) segments.push({ text: body.slice(end, index) });
    segments.push({ text: label, worker });
    end = index + label.length;
  }
  if (end < body.length || !segments.length) segments.push({ text: body.slice(end) });
  return segments;
}

export function mentionQuery(value, cursor = typeof value === 'string' ? value.length : 0) {
  if (typeof value !== 'string') return null;
  const caret = Math.max(0, Math.min(cursor, value.length));
  const before = value.slice(0, caret);
  const at = before.lastIndexOf('@');
  if (at < 0) return null;
  let offset = 0;
  for (const segment of parseLinkSegments(value)) {
    const length = segment.type === 'link' ? segment.text.length : segment.value.length;
    if (segment.type === 'link' && at >= offset && at < offset + length) return null;
    offset += length;
  }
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
