import { randomBytes } from 'node:crypto';
import { homedir } from 'node:os';
import { basename, dirname, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { directory, inspect, readPrivate } from './manage-files.mjs';
import { callUserControl, route } from './daemon-control.mjs';
import { canonicalDirectory, loopbackOrigin, safeName, sessionIdPattern } from './cooperative-control.mjs';
import { withSession } from './session-state.mjs';
import { HttpError } from './http.mjs';

const fail = (status, code) => { throw new HttpError(status, code); };
const value = input => input || fail(400, 'invalid_request');
const inboxItemLimit = 50;
const inboxByteLimit = 256 * 1024;

function discover(env, inspectSocket = inspect) {
  const home = resolve(env.CONNIE_HOME ?? join(env.HOME ?? homedir(), '.connie'));
  if (!inspect(home)) fail(409, 'instance_unavailable');
  directory(home);
  const user = readPrivate(join(home, 'user.json'));
  const daemon = readPrivate(join(home, 'daemon.json'));
  if (!user || !daemon) fail(409, 'instance_unavailable');
  if (!loopbackOrigin(daemon.server) || user.server !== daemon.server ||
      (env.CONNIE_SERVER !== undefined && env.CONNIE_SERVER !== daemon.server) ||
      typeof user.token !== 'string' || !user.token) fail(403, 'unauthorized');
  if (daemon.cooperative_attach_v1 !== true || !/^local-[a-f0-9]{24}$/.test(daemon.daemon_id ?? '')) {
    fail(409, 'cooperative_unavailable');
  }
  const run = join(home, 'run');
  directory(run);
  const folder = dirname(value(daemon.connectionFile));
  if (dirname(folder) !== run || !/^cc-[A-Za-z0-9]+$/.test(basename(folder)) ||
      daemon.connectionFile !== join(folder, 'connection.json')) fail(403, 'unauthorized');
  directory(folder);
  const conn = readPrivate(daemon.connectionFile);
  const socket = conn?.socketPath === join(folder, 'control.sock') && inspectSocket(conn.socketPath);
  if (!socket || !socket.isSocket() || socket.uid !== process.getuid() || (socket.mode & 0o077)) fail(403, 'unauthorized');
  return { home, user, daemon, conn };
}

const publicAttach = b => ({
  state: 'attached', attach_mode: 'cooperative', space_id: b.space_id, worker_id: b.worker_id,
  session_id: b.session_id, display_name: b.display_name, router_state: b.router_state,
  execution_eligible: b.execution_eligible,
  ...(!b.execution_eligible && { execution_reason: 'cwd_outside_authorized_scope' }),
  next: 'connie inbox --session ' + b.session_id + ' --json',
});

export async function cooperativeCommand(cli) {
  const { name, values, arg } = cli.command;
  const env = cli.env;
  let session = values.session ?? env.CONNIE_COLLAB_SESSION;
  if (session !== undefined && !sessionIdPattern.test(session)) fail(400, 'invalid_session');
  if (!session && name !== 'attach' && env.CONNIE_COLLAB_BINDING === undefined) fail(400, 'session_required');
  const { home, user, daemon, conn } = discover(env, cli.options.inspectSocket);
  if (env.CONNIE_COLLAB_BINDING !== undefined && !values.session) {
    const target = env.CONNIE_COLLAB_BINDING;
    const bindingSession = basename(dirname(target));
    if (!sessionIdPattern.test(bindingSession) || target !== join(home, 'sessions', daemon.daemon_id, bindingSession, 'binding.json') ||
        (session && session !== bindingSession)) fail(403, 'unauthorized');
    session = bindingSession;
  }
  if (!session && name !== 'attach') fail(400, 'session_required');
  session ??= 'cs_' + randomBytes(16).toString('hex');
  cli.meta.session_id = session;
  cli.server = daemon.server;
  cli.userToken = user.token;
  const ipc = operation => (cli.options.control ?? callUserControl)(conn, user.token, operation);
  const status = await ipc({ op: 'cooperative_discover' });
  if (status.daemon_id !== daemon.daemon_id || status.server !== daemon.server || status.cooperative_attach_v1 !== true ||
      status.state !== 'running') fail(409, 'cooperative_unavailable');

  const run = () => withSession(home, daemon.daemon_id, session, async (binding, save, remove) => {
    let b = binding;
    if (b && (b.schema_version !== 1 || b.instance_id !== daemon.daemon_id || b.daemon_id !== daemon.daemon_id ||
        !loopbackOrigin(b.server) || b.session_id !== session || b.attach_mode !== 'cooperative')) fail(403, 'unauthorized');
    const remember = (...secrets) => { for (const secret of secrets) if (secret) cli.cooperativeSecrets.add(secret); };
    remember(b?.registration_secret, b?.credential?.token, b?.active_claim?.credential?.token);
    if (b && b.server !== daemon.server) {
      b.server = daemon.server;
      if (b.credential) b.credential.expires_at = 0;
      if (b.active_claim?.credential) b.active_claim.credential.expires_at = 0;
      save(b);
    }
    const command = (op, extra) => ipc({
      op, session_id: session, space_id: b.space_id, registration_secret: b.registration_secret,
      ...(b.membership_epoch && { membership_epoch: String(b.membership_epoch) }), ...extra,
    });
    const detached = member => {
      b = {
        schema_version: 1, instance_id: daemon.daemon_id, daemon_id: daemon.daemon_id, server: daemon.server,
        session_id: session, attach_mode: 'cooperative', worker_id: member.worker_id, space_id: b.space_id,
        membership_epoch: b.membership_epoch, state: 'detached', detached_at: Date.now(),
      };
      save(b);
      return { state: 'detached', worker_id: b.worker_id, membership_epoch: b.membership_epoch };
    };
    if (name === 'attach') {
      const space = value(values.space);
      if ((b?.state === 'detaching' || b?.pending?.operation === 'detach') &&
          (await command('cooperative_status')).state === 'detached') detached(b);
      const existing = b && b.state !== 'detached';
      const cwd = existing && !values.cwd ? b.cwd : await canonicalDirectory(resolve(values.cwd ?? '.'));
      const directoryName = [...basename(cwd).replace(/[^\p{L}\p{N}\p{M} _\.·()-]/gu, '')].slice(0, 54).join('').trim();
      const display_name = values.name !== undefined ? safeName(values.name) :
        existing ? b.display_name : safeName((directoryName || 'Codex') + ' · ' + session.slice(-6));
      if (existing && (b.space_id !== space || b.cwd !== cwd || b.display_name !== display_name)) fail(409, 'binding_conflict');
      if (existing && b.state === 'detaching') fail(409, 'not_ready');
      if (!existing) {
        b = {
          schema_version: 1, instance_id: daemon.daemon_id, daemon_id: daemon.daemon_id, server: daemon.server,
          session_id: session, space_id: space, cwd, display_name, attach_mode: 'cooperative', state: 'pending_attach',
          registration_secret: randomBytes(32).toString('hex'), attach_request_id: cli.id(), active_claim: null, inbox_cursor: 0,
        };
        remember(b.registration_secret);
        save(b);
      }
      const member = b.state === 'attached'
        ? await command('cooperative_status')
        : await command('attach_cooperative', { request_id: b.attach_request_id, cwd, display_name });
      if (member.state !== 'attached' || member.space_id !== space || member.session_id !== session) fail(409, 'not_ready');
      remember(member.credential?.token);
      Object.assign(b, {
        state: member.state, worker_id: member.worker_id, membership_epoch: member.membership_epoch,
        credential: member.credential ?? b.credential, execution_eligible: member.execution_eligible,
        router_state: member.router_state,
      });
      save(b);
      return publicAttach(b);
    }
    if (!b || b.state === 'pending_attach') fail(409, 'not_ready');
    if (b.state === 'detached') {
      if (Date.now() - b.detached_at > 7 * 86400_000) {
        remove();
        fail(409, 'not_ready');
      }
      if (name !== 'detach') fail(409, 'not_ready');
      return { state: b.state, worker_id: b.worker_id, membership_epoch: b.membership_epoch };
    }
    cli.meta.space_id = b.space_id;
    const base = route('spaces', b.space_id);
    const worker = base + '/workers/' + encodeURIComponent(b.worker_id);
    const taskPath = task => base + '/tasks/' + encodeURIComponent(task);

    async function request(method, path, preparePayload, httpStatus, claim, rejected) {
      const holder = claim ?? b;
      async function refresh() {
        const response = await command('renew_cooperative', claim && { task_id: claim.task_id, claim_id: claim.claim_id });
        holder.credential = response.credential;
        remember(holder.credential.token);
        save(b);
      }
      if (!(holder.credential?.expires_at > Date.now() + 60_000)) await refresh();
      const payload = preparePayload?.();
      const send = () => cli.transport(holder.credential.token).json(method, path, payload, { status: httpStatus });
      try {
        return await send();
      } catch (error) {
        if (error?.status !== 403 || !error.server_epoch || error.server_epoch === holder.credential.server_epoch) {
          rejected?.(error);
          throw error;
        }
        try {
          await refresh();
        } catch (refreshError) {
          // The server rejected the request, and no retry was sent.
          rejected?.(error);
          throw refreshError;
        }
      }
      try {
        return await send();
      } catch (error) {
        rejected?.(error);
        throw error;
      }
    }

    async function write(operation, path, body, statusCode, claim) {
      const previous = b.pending;
      if (previous && (previous.operation !== operation || previous.path !== path ||
          JSON.stringify(previous.body) !== JSON.stringify(body))) fail(409, 'pending_operation');
      return request('POST', path, () => {
        if (!previous) {
          b.pending = { operation, path, body, request_id: cli.id() };
          save(b);
        }
        return { ...body, request_id: b.pending.request_id };
      }, statusCode, claim, error => {
        // Authentication can fail before the server checks whether a replay already committed.
        if (error instanceof HttpError && error.status >= 400 && error.status < 500 &&
            ![408, 429].includes(error.status) && error.code !== 'request_conflict' &&
            !(previous && [401, 403].includes(error.status))) {
          delete b.pending;
          save(b);
        }
      });
    }
    function committed(result) {
      delete b.pending;
      save(b);
      return result;
    }
    async function inbox() {
      if (values.ack) {
        const path = worker + '/inbox/' + encodeURIComponent(values.ack) + '/ack';
        const ack = await write('ack', path, {}, 200);
        if (b.inbox_page) {
          const items = b.inbox_page.items.filter(item => item.data.work_id !== values.ack);
          if (items.length < b.inbox_page.items.length) delete b.inbox_page.blocked;
          b.inbox_page.items = items;
          if (!b.inbox_page.items.length) {
            b.inbox_cursor = b.inbox_page.cursor;
            delete b.inbox_page;
          }
        }
        return committed(ack);
      }
      const { blocked, ...storedPage } = b.inbox_page ?? {};
      const cached = b.inbox_page && storedPage;
      const items = [...(cached?.items ?? [])];
      let bytes = Buffer.byteLength(JSON.stringify(items));
      if (cached && (blocked || items.length >= inboxItemLimit || bytes >= inboxByteLimit)) {
        return { ...cached, replayed: true };
      }
      const after = Math.max(b.inbox_cursor, cached?.cursor ?? 0);
      const page = await request('GET', worker + '/inbox?after=' + after, undefined, 200);
      if (!page.items?.length) return cached ? { ...cached, has_more: page.has_more, replayed: true } : page;
      let accepted = 0;
      for (const item of page.items) {
        const itemBytes = Buffer.byteLength(JSON.stringify(item)) + Number(items.length > 0);
        if (items.length >= inboxItemLimit || bytes + itemBytes > inboxByteLimit) break;
        items.push(item);
        bytes += itemBytes;
        accepted++;
      }
      const truncated = accepted < page.items.length;
      // Advance only through deliveries that fit so the next pull can recover the rest.
      const result = { items, cursor: page.items[accepted - 1]?.cursor ?? after,
        has_more: truncated || page.has_more };
      b.inbox_page = { ...result, ...(truncated && { blocked: true }) };
      // Keep the recovery cursor until all cached deliveries have been acknowledged.
      save(b);
      return !accepted && cached ? { ...result, replayed: true } : result;
    }
    if (name === 'inbox') return inbox();
    if (name === 'context') return { ...await request('GET', base, undefined, 200), inbox: await inbox() };
    if (name === 'ask-router') {
      const question = await write(name, base + '/questions', { text: value(arg) }, 202);
      return committed({ ...question, question_id: question.work_id, state: 'accepted' });
    }
    if (name === 'detach') {
      const member = await command('cooperative_status');
      if (member.state === 'detached') return detached(member);
      const result = await write(name, worker + '/detach', {}, 202);
      if (result.state === 'detached') return detached(result);
      b.state = result.state;
      return committed({ ...result, active_task: b.active_claim?.task_id });
    }
    if (name === 'claim') {
      const task_id = value(arg);
      if (b.active_claim && b.active_claim.task_id !== task_id) fail(409, 'binding_conflict');
      if (!b.active_claim) {
        await command('prepare_cooperative', { task_id });
        const claim = await write(name, worker + '/claims', { task_id }, 200);
        b.active_claim = { ...claim, next_seq: 1 };
        committed(claim);
      }
      const claim = b.active_claim;
      if (!(claim.credential?.expires_at > Date.now() + 60_000)) {
        const { credential } = await command('renew_cooperative', { task_id, claim_id: claim.claim_id });
        claim.credential = credential;
        remember(credential.token);
        save(b);
      }
      const { credential, next_seq, ...view } = claim;
      return view;
    }
    const task_id = value(values.task);
    const claim = b.active_claim;
    if (!['progress', 'blocked', 'result'].includes(arg) || values.evidence !== undefined ||
        (arg === 'result' ? !['succeeded', 'failed', 'cancelled'].includes(values.outcome) : values.outcome !== undefined)) {
      fail(400, 'invalid_request');
    }
    if (!claim || claim.task_id !== task_id) {
      const previous = b.completed_report;
      if (arg === 'result' && previous?.task_id === task_id && previous.outcome === values.outcome &&
          previous.summary === values.summary && (values.seq === undefined || Number(values.seq) === previous.seq)) return previous.ack;
      fail(409, 'not_ready');
    }
    const seq = Number(values.seq ?? claim.next_seq);
    if (!Number.isSafeInteger(seq) || seq < 1) fail(400, 'invalid_request');
    const body = { kind: arg, seq, ...(values.summary !== undefined && { summary: value(values.summary) }) };
    if (arg === 'result') body.evidence = { source: 'self_report', work_finished: true, state: values.outcome,
      task_id, claim_id: claim.claim_id, session_id: session, membership_epoch: b.membership_epoch };
    const ack = await write(name, taskPath(task_id) + '/reports', body, 200, claim);
    if (arg === 'result') {
      b.active_claim = null;
      b.completed_report = { task_id, outcome: values.outcome, summary: values.summary, seq, ack };
    } else claim.next_seq = Math.max(claim.next_seq, ack.last_seq + 1);
    committed(ack);
    if (arg === 'result' && b.state === 'detaching') {
      try {
        const member = await command('cooperative_status');
        if (member.state === 'detached') detached(member);
      } catch {
        return { ...ack, next: 'connie detach --session ' + session };
      }
    }
    return ack;
  });
  if (name !== 'context' || !values.watch) return run();
  const deadline = Date.now() + 30_000;
  while (!cli.options.signal?.aborted && Date.now() < deadline) {
    const result = await run();
    cli.emit(result);
    if (await cli.options.stopWatch?.(result)) break;
    try { await delay(1000, undefined, { signal: cli.options.signal }); }
    catch (error) { if (!cli.options.signal?.aborted) throw error; }
  }
}
