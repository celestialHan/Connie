let esc, validID, spaceFields, taskFields, workerFields;

export function configureAPI(dependencies) {
  ({ esc, validID, spaceFields, taskFields, workerFields } = dependencies);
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

const messageImageTypes = ['image/png', 'image/jpeg', 'image/gif', 'image/webp'];
export const messageImageAccept = messageImageTypes.join(',');
const MiB = 1024 * 1024;
export const emptyImageSelection = Object.freeze([]);
export const messageImagePath = (space, message, image) =>
  '/spaces/' + esc(space) + '/messages/' + esc(message) + '/images/' + esc(image);
export const clipboardImages = data => {
  const files = Array.from(data?.files ?? []);
  return files.length ? files : Array.from(data?.items ?? [])
    .filter(item => item.kind === 'file').map(item => item.getAsFile()).filter(Boolean);
};
export function imageSelectionError(files) {
  if (files.some(file => !messageImageTypes.includes(file.type) || file.size === 0)) return '请选择 PNG、JPEG、GIF 或 WebP 图片。';
  if (files.length > 4) return '每条消息最多发送 4 张图片。';
  if (files.some(file => file.size > 4 * MiB)) return '单张图片不能超过 4 MiB。';
  if (files.reduce((total, file) => total + file.size, 0) > 8 * MiB) return '图片合计不能超过 8 MiB。';
  return '';
}

const artifactFields = ['artifact_id', 'task_id', 'hash', 'size', 'type', 'published'];
const spawnFields = ['spawn_id', 'space_id', 'daemon_id', 'role', 'cwd', 'tool', 'reason', 'state', 'expires_at', 'binding_hash', 'launch_state', 'worker_id', 'ticket_state'];
const eventFields = ['work_id', 'item_id', 'reply_id', 'message_id', 'space_id', 'created_at', 'text', 'images', 'question', 'worker_id', 'summary', 'instruction', 'reason', 'task_id', 'artifact_ids', 'spawn_id', 'session_name', 'delivery_id', 'delivery_state', 'delivery_reason', 'router_intro', 'auto_approved', 'sender_role', 'from', 'outcome', 'origin_channel', 'mentions'];
export const isRouterWelcome = event => event.kind === 'reply' && event.data.router_intro === true;
const writes = ['images', 'work_id', 'worker_id', 'sender_role', 'message_id', 'reply_id', 'item_id', 'space_id', 'kind', 'text', 'created_at', 'delivery_id', 'delivery_state', 'mentions'];

export const isMessageCursor = cursor => Number.isSafeInteger(cursor) && cursor > 0;
export const messageSignature = (body, cursor) => JSON.stringify([body, cursor ?? null]);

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

// biome-ignore lint/complexity/noExcessiveLinesPerFunction: pure move baseline
// Only explicit approval actions may trigger an authenticator prompt. Never
// save the assertion on the retry record, and never repeat a failed ceremony.
async function approveWithPasskey(options, retry) {
  if (globalThis.location?.hostname !== 'localhost') return { state: 'passkey_origin' };
  if (!globalThis.PublicKeyCredential?.parseRequestOptionsFromJSON || !navigator.credentials?.get ||
    !PublicKeyCredential.prototype.toJSON) return { state: 'passkey_unsupported' };
  if (options?.rpId !== 'localhost' || options.userVerification !== 'required' || !options.challenge) {
    return { state: 'passkey_invalid' };
  }
  try {
    const publicKey = PublicKeyCredential.parseRequestOptionsFromJSON(options);
    const result = await navigator.credentials.get({ publicKey });
    return retry({ challenge: options.challenge, credential: result.toJSON() });
  } catch {
    return { state: 'passkey_cancelled' };
  }
}

function createRequest(fetcher, timeout) {
  return async function request(path, projectValue, { signal, body, detail = false, readError = false, approval = false, uncertainOnServerError = false } = {}) {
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
        if (!readError && !approval) return safeFailure(baseState);
        let errorBody;
        try { errorBody = await response.json(); }
        catch { errorBody = null; }
        const isObject = Boolean(errorBody && typeof errorBody === 'object' && !Array.isArray(errorBody));
        const code = isObject && typeof errorBody.code === 'string' && errorBody.code.trim() ? errorBody.code.trim() : undefined;
        if (approval && response.status === 428 && code === 'passkey_required') {
          return approveWithPasskey(errorBody.options, proof => request(path, projectValue, {
            body: { ...body, proof }, detail, readError: true,
          }));
        }
        if (code === 'passkey_setup_required' || code === 'passkey_invalid') return { state: code };
        if (!readError) return safeFailure(baseState);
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
  };
}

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
      out[key] = field.filter(item => validID(item?.worker_id)).map(item => pick(item, ['worker_id', 'start', 'end', 'label']));
    }
  }
  return out;
}
const list = (value, field, project) => value[field].map(project);
const project = fields => value => pick(value, fields);
const listOf = (field, fields) => value => list(value, field, project(fields));

export function createAPI(fetcher = globalThis.fetch, timeout = () => AbortSignal.timeout(8000)) {
  const request = createRequest(fetcher, timeout);
  const space = id => '/spaces/' + esc(id);
  const worker = (id, key) => space(id) + '/workers/' + esc(key);
  const withQuote = (value, fields) => {
    const out = pick(value, fields);
    const quote = value.reply_to;
    if (isMessageCursor(quote?.cursor) && typeof quote.text === 'string' && quote.text) {
      out.reply_to = { cursor: quote.cursor, text: quote.text };
    }
    return out;
  };
  const log = value => list(value, 'items', entry => {
    const data = withQuote(entry.data, eventFields);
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
      return pick(value, ['session_id', 'worker_id']);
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
      routerIssue: value.router_issue,
      workerIssue: value.worker_issue,
      pending: value.pending ? pick(value.pending, ['id', 'command', 'cwd', 'expires_at']) : null,
      workerPending: Array.isArray(value.worker_pending)
        ? value.worker_pending.map(request => pick(request, ['id', 'command', 'cwd', 'expires_at', 'worker_id', 'task_id'])) : [],
      sessionApprovalID: validID(value.session_approval_id) ? value.session_approval_id : null,
      workerSessionApprovals: Array.isArray(value.worker_session_approvals)
        ? value.worker_session_approvals.filter(grant => validID(grant?.id) && validID(grant.worker_id))
          .map(grant => pick(grant, ['id', 'worker_id'])) : [],
    }), { signal }),
    respondToRouterApproval: (id, body) => request(space(id) + '/router/command-approval', value => value,
      { body, detail: true, readError: true, approval: ['approve', 'approve_session'].includes(body.action) }),
    spawn: (id, spawn, signal) => request(space(id) + '/spawns/' + esc(spawn), project(spawnFields), { signal, detail: true }),
    decision: (spawn, body) => request('/approvals/' + esc(spawn), project(spawnFields),
      { body: pick(body, ['request_id', 'decision', 'binding_hash', 'auto_approve_spawn']), detail: true, approval: body.decision === 'approve' }),
    setSpawnAutoApproval: (id, enabled, request_id) => request(space(id) + '/spawn-auto-approval/' + (enabled ? 'enable' : 'disable'), value => {
      if (value?.space_id !== id || value.auto_approve_spawn !== enabled) throw new Error();
      return pick(value, ['space_id', 'auto_approve_spawn']);
    }, { body: { request_id }, approval: enabled }),
    message: (id, { request_id, text, images, mentions, reply_to_cursor }) => {
      const metadata = {
        request_id, text, ...(mentions?.length && { mentions }),
        ...(reply_to_cursor != null && { reply_to_cursor }),
      };
      const parse = value => withQuote(value, writes);
      if (!images?.length) return request(space(id) + '/messages', parse, { body: metadata });
      const body = new FormData();
      body.append('message', JSON.stringify(metadata));
      for (const image of images) body.append('images', image);
      return request(space(id) + '/messages', parse, { body, readError: true });
    },
    workerMessage: (id, worker, { request_id, text, reply_to_cursor }) => request(space(id) + '/workers/' + esc(worker) + '/messages', value => {
      const result = withQuote(value, writes);
      if (!validID(result.work_id) || result.space_id !== id || result.worker_id !== worker ||
          result.sender_role !== 'user' || result.kind !== 'message') throw new Error();
      return result;
    }, {
      body: { request_id, text, ...(reply_to_cursor != null && { reply_to_cursor }) },
      detail: true, readError: true, uncertainOnServerError: true,
    }),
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
