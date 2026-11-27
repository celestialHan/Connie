import { randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { CollabStore } from './store.mjs';
import { DaemonControl, boundedHost, denied, hash, listenUserControl, notReady, route, scopedPath } from './daemon-control.mjs';
import { RouterRuntime } from './router-runtime.mjs';
import { attachWorker, currentSession, workerFields } from './worker-session.mjs';
import { cooperativeControl, loopbackOrigin } from './cooperative-control.mjs';
import { WorkerQueue } from './worker-queue.mjs';

const terminal = ['succeeded', 'failed', 'cancelled'];
const expected = error => [403, 409, 410].includes(error?.status);

export class CollabDaemon {
  #operations = Promise.resolve();
  #ready = false;
  #closed = false;
  #cooperativeServer = false;
  #releaseBackoff = new Map();

  constructor({ db, bridge, router, visibleHost, maxActive = 3, hostTimeout = 5000, log = event => process.stderr.write(JSON.stringify({ component: 'collab_daemon', ...event }) + '\n'), checkpoint = () => {}, managedIdentity, hostMode, hostTick, ...options }) {
    this.control = new DaemonControl(options);
    if (!Number.isSafeInteger(hostTimeout) || hostTimeout < 1 || hostTimeout > 30_000) throw notReady();
    this.log = log;
    this.bridge = boundedHost(bridge, hostTimeout);
    this.router = new RouterRuntime({ ...router, host: boundedHost(router.host, hostTimeout) });
    this.visibleHost = boundedHost(visibleHost, hostTimeout);
    this.hostTimeout = hostTimeout;
    this.hostMode = hostMode;
    this.hostTick = hostTick;
    this.now = options.now ?? Date.now;
    this.checkpoint = checkpoint;
    if (!Number.isSafeInteger(maxActive) || maxActive < 1 || maxActive > 3) throw notReady();
    this.maxActive = maxActive;
    this.store = new CollabStore(db);
    this.queue = new WorkerQueue(this.store, this.bridge);
    this.daemonPath = route('daemons', this.control.daemonId);
    const identity = [managedIdentity ?? this.control.server, this.control.daemonId];
    const meta = this.store.get('CollabOutbox', 'cursor');
    if (meta && JSON.stringify(meta.identity) !== JSON.stringify(identity)) {
      this.store.close();
      throw denied();
    }
    this.cursor = meta?.cursor ?? 0;
    this.serverEpoch = meta?.server_epoch;
    this.identity = identity;
    this.daemonInstanceId = this.store.transaction(() => {
      const record = this.store.get('CollabOutbox', 'instance');
      if (record) return record.id;
      const id = randomUUID();
      this.store.save('CollabOutbox', 'instance', { id });
      return id;
    });
  }

  get cooperativeAttachAvailable() { return this.#cooperativeServer && loopbackOrigin(this.control.server); }

  #reason(error) {
    if (error?.code === 'HOST_TIMEOUT') return 'host_timeout';
    return ({ 403: 'denied', 409: 'conflict', 410: 'expired' })[error?.status] ?? 'unavailable';
  }

  #diagnostic(operation, stage, result, reason, row = {}, start = Date.now()) {
    const event = { operation, stage, result, reason, elapsed_ms: Date.now() - start };
    for (const field of ['space_id', 'claim_id', 'spawn_id', 'task_id', 'work_id']) {
      if (typeof row[field] === 'string') event[field + '_hash'] = hash(row[field]);
    }
    event.daemon_id_hash = hash(this.control.daemonId);
    try { this.log(event); } catch { /* Logging cannot alter workflow. */ }
  }

  async #observed(operation, row, fn) {
    const start = Date.now();
    try {
      const result = await fn();
      this.#diagnostic(operation, 'execute', 'ok', 'ok', row, start);
      return result;
    } catch (error) {
      this.#diagnostic(operation, 'execute', 'failed', this.#reason(error), row, start);
      throw error;
    }
  }

  #serial(operation) {
    if (this.#closed) return Promise.reject(notReady());
    const result = this.#operations.then(operation);
    this.#operations = result.catch(() => {});
    return result;
  }

  async close() {
    this.#closed = true;
    await this.#operations;
    await this.userChannel?.close();
    this.store.close();
  }

  startUserControl({ runDir, userBearerHash, listen = listenUserControl, shutdown, hostStatus, openSession }) {
    return this.#serial(async () => {
      if (!/^[a-f0-9]{64}$/.test(userBearerHash ?? '')) throw denied();
      if (this.userChannel) throw notReady();
      this.hostStatus = hostStatus;
      this.openSession = openSession;
      this.userChannel = await listen(runDir, async (token, command) => {
        // Shutdown only uses the private instance channel and its local user verifier.
        if (command?.op === 'shutdown' && shutdown) {
          if (hash(token) !== userBearerHash || Object.keys(command).length !== 1) throw denied();
          setImmediate(shutdown);
          return { state: 'stopping', daemon_id: this.control.daemonId };
        }
        if (typeof command?.op === 'string' && command.op.includes('cooperative') &&
            !loopbackOrigin(this.control.server)) throw denied();
        await this.control.authenticateUser(token, userBearerHash);
        return this.#serial(() => this.#userCommand(command));
      });
      const { socketPath, connectionFile } = this.userChannel;
      return { socketPath, connectionFile };
    });
  }

  async #userCommand(command) {
    const keys = {
      cooperative_discover: ['op'],
      attach_cooperative: ['op', 'space_id', 'session_id', 'request_id', 'registration_secret', 'cwd', 'display_name'],
      cooperative_status: ['op', 'space_id', 'session_id', 'registration_secret', 'membership_epoch'],
      renew_cooperative: ['op', 'space_id', 'session_id', 'registration_secret', 'membership_epoch', 'task_id', 'claim_id'],
      prepare_cooperative: ['op', 'space_id', 'session_id', 'registration_secret', 'membership_epoch', 'task_id'],
      open_session: ['op', 'cwd'],
      status: ['op', 'worker_id', 'space_id'],
      intervene: ['op', 'worker_id'],
      prepare_worker: ['op', 'proof', 'worker_id', 'request_id'],
      attach_worker: ['op', 'proof', 'space_id', 'request_id'],
    };
    if (!command || !Object.hasOwn(keys, command.op) ||
        Object.keys(command).some(key => !keys[command.op].includes(key)) ||
        Object.entries(command).some(([key, value]) => key !== 'op' &&
          (typeof value !== 'string' || !value || value.length > 4096))) throw denied();
    const worker = command.worker_id && this.store.get('CollabWorker', command.worker_id);
    if (command.worker_id && !worker) throw denied();
    switch (command.op) {
      case 'cooperative_discover':
        return { daemon_id: this.control.daemonId, server: this.control.server, cooperative_attach_v1: this.cooperativeAttachAvailable,
          state: this.#closed ? 'stopping' : 'running' };
      case 'attach_cooperative':
      case 'cooperative_status':
      case 'renew_cooperative':
      case 'prepare_cooperative':
        if (!this.cooperativeAttachAvailable) throw notReady();
        return cooperativeControl(this.control, this.store, command);
      case 'open_session':
        if (!this.openSession) throw notReady();
        return this.openSession(command.cwd);
      case 'status': {
        if (worker && command.space_id && worker.space_id !== command.space_id) throw denied();
        const spaceId = worker?.space_id ?? command.space_id;
        const workers = this.store.rows('CollabWorker').filter(row =>
          (!spaceId || row.space_id === spaceId) && (!worker || worker.worker_id === row.worker_id));
        const routers = this.store.rows('CollabRouter').filter(row => !spaceId || row.id === spaceId);
        const workerViews = await Promise.all(workers.map(async row => {
          let visible = row.state === 'attached';
          let state = row.state;
          if (this.hostTick && visible) {
            let proof;
            try { proof = await this.bridge.inspect(row.session_id); }
            catch { /* Keep a closed or unreachable Worker unknown. */ }
            visible = proof?.identity_verified === true && proof.visible === true && proof.session_id === row.session_id;
            if (!visible) state = 'unknown';
          }
          return { worker_id: row.worker_id, space_id: row.space_id, state,
            visible, intervenable: visible && Boolean(this.queue.active(row.worker_id)),
            tasks: this.store.rows('CollabQueue').filter(task => task.kind === 'task' && task.worker_id === row.worker_id)
              .map(task => ({ task_id: task.task_id, state: task.state })) };
        }));
        return { daemon_id: this.control.daemonId, server: this.control.server, cooperative_attach_v1: this.cooperativeAttachAvailable, state: this.#ready ? 'running' : 'starting',
          ...this.hostStatus?.(),
          spaces: routers.map(row => ({ space_id: row.id, state: row.state })), workers: workerViews,
        };
      }
      case 'intervene':
        if (worker?.state !== 'attached') throw denied();
        await this.intervene(worker.worker_id);
        return { worker_id: worker.worker_id, state: 'accepted' };
      case 'attach_worker': {
        if (!command.proof || !command.space_id || !command.request_id) throw denied();
        const grant = await this.bridge.claimCLI?.(command.proof, {
          space_id: command.space_id, request_id: command.request_id,
        });
        if (grant?.verified !== true || grant.space_id !== command.space_id ||
            grant.request_id !== command.request_id || !grant.session_id ||
            typeof grant.inject !== 'function') throw denied();
        await this.#initialize();
        const expected = { space_id: command.space_id, session_id: grant.session_id, cwd: grant.cwd, tool: 'codex' };
        const proof = await currentSession(this.bridge, expected, grant.scope);
        const attached = await this.#attach(expected, grant.scope, command.request_id);
        const credential = await this.control.role('worker', workerFields(attached, proof));
        if (await boundedHost(grant, this.hostTimeout).inject({ env: {
          CONNIE_WORKER_TOKEN: credential.token, CONNIE_SPACE_ID: attached.space_id, CONNIE_WORKER_ID: attached.worker_id,
        } }) !== true) throw notReady();
        return { space_id: attached.space_id, worker_id: attached.worker_id, state: 'attached' };
      }
      case 'prepare_worker':
        return this.#prepareWorker(command, worker);
    }
  }

  async #prepareWorker(command, worker) {
    if (typeof command.proof !== 'string' || !command.proof || (worker && worker.state !== 'attached') ||
        (!worker && (typeof command.request_id !== 'string' || !command.request_id))) throw denied();
    // The trusted bridge redeems an opaque, single-use proof and returns a
    // process-bound injector. No caller-supplied PID, directory, or scope grants authority.
    const grant = await this.bridge.claimCLI?.(command.proof, {
      worker_id: worker?.worker_id, request_id: command.request_id,
    });
    if (grant?.verified !== true || !grant.session_id || typeof grant.inject !== 'function' ||
        (worker && (grant.session_id !== worker.session_id || grant.worker_id !== worker.worker_id)) ||
        (!worker && grant.request_id !== command.request_id)) throw denied();
    const scope = worker?.scope ?? grant.scope;
    const current = await currentSession(this.bridge, worker ?? { ...grant, tool: 'codex' }, scope);
    const fields = worker ? workerFields(worker, current) : {
      create_request: command.request_id, session_id: current.session_id, cwd: current.cwd, scope,
    };
    const credential = await this.control.role('worker', fields);
    if (await boundedHost(grant, this.hostTimeout).inject({ env: { CONNIE_WORKER_TOKEN: credential.token } }) !== true) throw notReady();
    return { state: 'prepared', worker_id: worker?.worker_id, space_id: worker?.space_id, request_id: command.request_id };
  }

  async #initialize(processWork = false) {
    if (this.#ready) return;
    const bridge = await this.bridge.capabilities();
    const router = await this.router.host.capabilities();
    const visible = await this.visibleHost?.capabilities();
    const caps = {
      ws_wakeup: false, http_fallback: true,
      steer_supported: bridge?.steer_supported !== false && typeof this.bridge.steer === 'function',
      bind_existing: bridge?.bind_existing === true && typeof this.bridge.inspect === 'function' &&
        typeof this.bridge.installCredential === 'function',
      input_busy: bridge?.input_busy === true && typeof this.bridge.input === 'function',
      exclusive_turn: bridge?.exclusive_turn === true && ['reserve', 'start', 'interrupt', 'release']
        .every(method => typeof this.bridge[method] === 'function'),
      resume: router?.resume === true && typeof this.router.host.start === 'function',
      orphan_reconcile: router?.orphan_reconcile === true && bridge?.orphan_reconcile === true &&
        typeof this.router.host.inspect === 'function' && typeof this.bridge.reconcile === 'function',
      visible_spawn: visible?.visible_spawn === true && visible?.orphan_reconcile === true &&
        ['available', 'start', 'inspect'].every(method => typeof this.visibleHost[method] === 'function'),
      tools: ['codex'],
      ...(this.hostMode && { host_mode: this.hostMode }),
    };
    const declared = await this.control.post(this.daemonPath + '/capabilities', { capabilities: caps });
    if (declared?.ws_wakeup !== false || declared?.http_fallback !== true) throw notReady();
    this.#cooperativeServer = declared.cooperative_attach_v1 === true;
    this.caps = caps;
    for (const worker of this.store.rows('CollabWorker')) await this.queue.reconcileInput(worker);
    await this.#scan(true, processWork);
    this.#ready = true;
  }

  async run(signal) {
    let wait = 1000;
    while (!signal?.aborted && !this.#closed) {
      try { await this.hostTick?.(); await this.cycle(); wait = 1000; }
      catch (error) {
        this.#diagnostic('poll', 'backoff', 'retry', this.#reason(error));
        if (error?.status === 403) throw error;
        wait = Math.min(wait * 2, 30_000);
      }
      await delay(wait, undefined, { signal }).catch(error => {
        if (!signal?.aborted) throw error;
      });
    }
  }

  bootstrapWorker(session, goal) {
    return this.#serial(async () => {
      await this.#initialize();
      const { cwd, id: session_id } = session;
      const scope = { directories: [cwd], actions: ['edit'] };
      if (session.bootstrap && session.bootstrap.goal !== goal) throw denied();
      session.bootstrap ??= { goal, request: randomUUID() };
      const prior = session.bootstrap;
      const credential = await this.control.role('worker', { cwd, session_id, scope, create_request: prior.request });
      const created = await this.control.asRole(credential, route('spaces'), { goal, scope }, 201, prior.request);
      const space_id = created.space_id;
      const expected = { session_id, cwd, space_id, tool: 'codex' };
      const worker = await this.#attach(expected, scope, prior.request + ':attach');
      const proof = await currentSession(this.bridge, expected, scope);
      const attached = await this.control.role('worker', workerFields(worker, proof));
      await this.control.asRole(attached, route('spaces', space_id, 'wake'), {}, 202, prior.request + ':wake');
      return { space_id, worker_id: worker.worker_id };
    });
  }

  attach(expectedWorker, scope, requestId = randomUUID()) {
    return this.#serial(async () => {
      await this.#initialize();
      return this.#attach(expectedWorker, scope, requestId);
    });
  }

  async #attach(expectedWorker, scope, requestId) {
    if (!this.caps.bind_existing || !this.caps.input_busy || !this.caps.exclusive_turn) throw notReady();
    const worker = await attachWorker(this.control, this.bridge, expectedWorker, scope, requestId);
    const record = { ...worker, scope, id: worker.worker_id };
    this.store.save('CollabWorker', record.id, record);
    return worker;
  }

  userInput(workerId, text, id = randomUUID()) {
    // The bridge owns the input gate even while the coordinator awaits a
    // native turn receipt; callers never write directly into the terminal.
    const worker = this.store.get('CollabWorker', workerId);
    if (!worker || worker.state !== 'attached') return Promise.reject(notReady());
    return this.#serial(() => this.queue.userInput(worker, text, id));
  }

  async intervene(workerId) {
    const record = this.queue.active(workerId);
    if (!record) throw notReady();
    await this.bridge.takeover?.(record.session_id);
    return this.#cancel(record);
  }

  routerStopped(claimId, evidence) {
    return this.#serial(async () => {
      const row = this.store.routerByClaim(claimId);
      const proof = await this.router.host.inspect?.(claimId);
      if (proof?.owned !== true || proof?.verified !== true || proof.state !== 'stopped' ||
          proof.claim_id !== claimId || proof.session_id !== row?.session_id || !row || !row.session_id || row.state === 'completed' || evidence?.session_id !== row.session_id ||
          evidence.claim_id !== claimId || evidence.verified !== true) throw notReady();
      this.#stage('CollabRouter', { ...row, state: 'completed' }, 'stopped', evidence);
      await this.#flush();
    });
  }

  complete(taskId, evidence) {
    return this.#serial(async () => {
      const row = this.store.get('CollabQueue', taskId);
      if (!row || !['running', 'unknown'].includes(row.state) || !this.queue.matches(row, evidence)) throw notReady();
      await this.#result(row, evidence);
      return { state: evidence.state };
    });
  }

  cycle() {
    return this.#serial(async () => {
      if (this.#ready) {
        for (const worker of this.store.rows('CollabWorker')) {
          if (worker.state === 'attached') await this.queue.reconcileInput(worker);
        }
        await this.#scan(false, true);
      } else await this.#initialize(true);
      for (const row of this.store.pendingQueueActions()) {
        if (row.release_pending) await this.#release(row.id);
        if (row.state === 'running' && row.cancel_requested && !row.interrupt_sent) await this.#cancel(row);
      }
      await this.#processInbox(this.store.pendingCollabWork());
      await this.#flush();
      const { checkpoint, epoch } = this.pendingScan;
      this.store.save('CollabOutbox', 'cursor', { identity: this.identity, cursor: checkpoint, server_epoch: epoch });
      this.cursor = checkpoint;
      for (const worker of this.store.rows('CollabWorker')) {
        if (worker.state === 'attached') {
          await this.queue.reconcileInput(worker);
          try { await this.queue.drain(worker); } catch (error) { if (!expected(error)) throw error; }
        }
      }
    });
  }

  async #processInbox(items) {
    for (const item of items) {
      if (!item) continue;
      if (['dispatching', 'unknown'].includes(item.delivery_state)) {
        await this.#reconcileDelivery(item);
        continue;
      }
      if (!item.kind || item.delivery_state && item.delivery_state !== 'queued') continue;
      try { await this.#work(item); }
      catch (error) { if (!expected(error)) throw error; }
      if (!this.store.get('CollabInbox', item.work_id)?.delivery_state) this.store.remove('CollabInbox', item.work_id);
    }
  }

  async #scan(initial, processWork) {
    const path = this.daemonPath + '/work';
    let cursor, epoch, checkpoint;
    const unmatched = new Map();
    for (const table of ['CollabQueue', 'CollabRouter', 'CollabLaunch']) {
      for (const row of this.store.recoverable(table, this.hostTick)) {
        unmatched.set(table + ':' + row.id, { table, row });
      }
    }
    await this.#flush();
    do {
      const page = await this.control.get(path + (cursor ? '?cursor=' + encodeURIComponent(cursor) : '?after=' + this.cursor));
      if (!Array.isArray(page.items) || !Array.isArray(page.claims) ||
          typeof page.server_epoch !== 'string' || !page.server_epoch ||
          !Number.isSafeInteger(page.next_cursor) || page.next_cursor < this.cursor ||
          (epoch && epoch !== page.server_epoch) ||
          page.has_more && (!page.next_page_cursor || cursor === page.next_page_cursor)) throw notReady();
      epoch = page.server_epoch;
      if (epoch !== this.serverEpoch) {
        this.control.invalidateCredentials();
        this.serverEpoch = epoch;
      }
      const items = [];
      for (const entry of page.items) items.push(await this.#workDetail(entry, epoch));
      this.store.transaction(() => {
        for (const item of items) {
          if (!item?.work_id || item.daemon_id !== this.control.daemonId) throw denied();
          if (item.cooperative_worker_id || item.task?.execution_mode === 'cooperative') continue;
          if (!this.store.get('CollabInbox', item.work_id)) {
            this.store.save('CollabInbox', item.work_id, item.notification_only && this.router.host.deliver
              ? { ...item, delivery_state: 'queued' } : item);
          }
        }
      });
      const claims = [];
      for (const entry of page.claims) {
        const claim = await this.#workDetail(entry, epoch);
        claims.push(claim);
      }
      if (claims.length || initial && !cursor) {
        // Reconcile Worker evidence before asking Server to re-enable the Router.
        claims.sort((a, b) => Number(a.kind === 'wake') - Number(b.kind === 'wake'));
        await this.#observed('recover', {}, () => this.#recover(claims, initial, unmatched));
        await this.#flush();
        await this.#refreshPendingCredentials();
      }
      if (processWork) {
        await this.#processInbox(items.map(item => this.store.get('CollabInbox', item.work_id)));
        await this.#flush();
        if (page.has_more) await this.hostTick?.();
      }
      cursor = page.has_more ? page.next_page_cursor : undefined;
      checkpoint = page.next_cursor;
    } while (cursor);

    // A claim absent from one page may still be present later in the scan.
    for (const { table, row } of unmatched.values()) {
      const current = this.store.get(table, row.id);
      if (!current || current.work_id !== row.work_id || current.state !== row.state) continue;
      if (row.state === 'claiming') {
        this.store.save(table, row.id, { ...row, state: 'unknown' });
      } else {
        const proof = await this.#inspectClaim(row, () => this.router.host.inspect?.(row.claim_id));
        if (proof?.verified === true && proof.owned === true && proof.state === 'stopped' &&
            proof.session_id === row.session_id && proof.claim_id === row.claim_id) {
          this.store.save(table, row.id, { ...row, state: 'completed' });
        }
      }
    }
    await this.#refreshPendingCredentials();
    this.pendingScan = { checkpoint, epoch };
  }

  async #workDetail(entry, epoch) {
    if (!entry.detail_cursor) return entry;
    let cursor = entry.detail_cursor;
    let length, digest, size = 0;
    const chunks = [];
    while (cursor) {
      const page = await this.control.get(this.daemonPath + '/work?cursor=' + encodeURIComponent(cursor));
      length ??= page.length;
      digest ??= page.digest;
      if (page.server_epoch !== epoch || page.length !== length || page.digest !== digest ||
          !Number.isSafeInteger(length) || length < 1 || length > 4 * 1024 * 1024 ||
          typeof page.chunk !== 'string' || cursor === page.next_page_cursor) throw notReady();
      const chunk = Buffer.from(page.chunk, 'base64');
      size += chunk.length;
      if (!chunk.length || size > length) throw notReady();
      chunks.push(chunk);
      cursor = page.next_page_cursor;
    }
    const raw = Buffer.concat(chunks);
    if (raw.length !== length || hash(raw) !== digest) throw notReady();
    const record = JSON.parse(raw);
    if (entry.work_id && record.work_id !== entry.work_id || entry.claim_id && record.claim_id !== entry.claim_id) throw notReady();
    return record;
  }

  async #work(item) {
    if (!item?.work_id || item.daemon_id !== this.control.daemonId) throw denied();
    if (item.cooperative_worker_id || item.task?.execution_mode === 'cooperative') return;
    switch (item.kind) {
      case 'wake': return this.#wake(item);
      case 'task': return this.#dispatch(item);
      case 'spawn': return this.#spawn(item);
      case 'cancel': {
        const row = this.store.get('CollabQueue', item.task_id);
        if (row) {
          if (row.space_id !== item.space_id) throw denied();
          if (['queued', 'accepted'].includes(row.state)) {
            this.store.save('CollabQueue', row.id, { ...row, server_cancel: true });
          } else if (['claiming', 'starting', 'running', 'unknown'].includes(row.state)) {
            await this.#cancel(row);
          }
        } else {
          this.store.save('CollabQueue', item.task_id, { id: item.task_id, space_id: item.space_id, kind: 'cancel', server_cancel: true });
        }
        break;
      }
      case 'question':
        if (item.question_epoch) return this.#deliver(item);
        break;
      case 'steer':
      case 'message':
      case 'reply':
      case 'result_available':
        return this.#deliver(item);
    }
  }

  #deliveryReceipt(item, state, details) {
    const id = 'delivery:' + item.work_id + ':' + state;
    this.store.transaction(() => {
      const { work_id, kind, space_id, target_role, target_session, target_turn, target_claim } = item;
      this.store.save('CollabInbox', work_id, { work_id, kind, space_id, target_role, target_session, target_turn, target_claim,
        delivery_state: state });
      this.store.save('CollabOutbox', id, { id, work_id: item.work_id, space_id: item.space_id,
        payload: { work_id: item.work_id, delivery_state: state, ...details } });
    });
  }

  async #deliver(item) {
    let host, target, deliver;
    if (item.kind === 'steer') {
      host = this.bridge;
      target = this.store.get('CollabQueue', item.task_id);
      if (!this.caps.steer_supported) return this.#deliveryReceipt(item, 'unsupported', { delivery_reason: 'host_unavailable' });
      if (target?.space_id !== item.space_id || target.credential_pending || ['unknown', 'starting', 'claiming'].includes(target.state)) return;
      if (target.state !== 'running') return this.#deliveryReceipt(item, 'failed', { delivery_reason: 'target_stopped' });
      deliver = () => host.steer(target.session_id, target.turn_id, item.instruction, item.work_id);
    } else if (item.target_role === 'worker') {
      host = this.bridge;
      target = this.store.get('CollabWorker', item.worker_id);
      if (target?.space_id !== item.space_id || target.state !== 'attached' || this.queue.active(item.worker_id)) return;
      deliver = () => host.deliver(target.session_id, item);
    } else {
      host = this.router.host;
      target = this.store.get('CollabRouter', item.space_id);
      if (target?.state !== 'running' || target.credential_pending) return;
      if (item.kind === 'wake' && !host.deliver) return;
      deliver = () => host.deliver(target.session_id, { ...item, claim_id: target.claim_id });
    }
    if (item.kind !== 'steer' && !host.deliver) {
      return this.#deliveryReceipt(item, 'unsupported', { delivery_reason: 'host_unavailable' });
    }
    if (item.kind !== 'steer' && await host.canDeliver?.(target.session_id) === false) return;
    const dispatching = { ...item, target_session: target.session_id,
      target_turn: item.kind === 'steer' ? target.turn_id : undefined,
      target_claim: host === this.router.host ? target.claim_id : undefined, delivery_state: 'dispatching' };
    this.store.save('CollabInbox', item.work_id, dispatching);
    let receipt;
    try { receipt = await deliver(); }
    catch (error) {
      if (error?.code === 'HOST_UNSUPPORTED') return this.#deliveryReceipt(dispatching, 'unsupported', { delivery_reason: 'host_unavailable' });
      if (error?.code === 'HOST_REJECTED') return this.#deliveryReceipt(dispatching, 'failed', { delivery_reason: 'host_rejected' });
    }
    this.#finishDelivery(dispatching, receipt);
  }

  #finishDelivery(item, receipt) {
    if (receipt?.state === 'unsupported') return this.#deliveryReceipt(item, 'unsupported', { delivery_reason: 'host_unavailable' });
    if (receipt === false || receipt?.state === 'failed') return this.#deliveryReceipt(item, 'failed', { delivery_reason: 'host_rejected' });
    if (receipt?.state === 'delivered' && receipt.work_id === item.work_id && receipt.session_id === item.target_session &&
        (!item.target_turn || receipt.turn_id === item.target_turn) &&
        typeof receipt.receipt_id === 'string' && receipt.receipt_id.length > 0 && Buffer.byteLength(receipt.receipt_id) <= 1024) {
      return this.#deliveryReceipt(item, 'delivered', { receipt_id: receipt.receipt_id, session_id: item.target_session,
        ...(item.target_turn ? { turn_id: item.target_turn } : {}),
        ...(item.target_claim ? { claim_id: item.target_claim } : {}) });
    }
    this.#deliveryReceipt(item, 'unknown', { delivery_reason: 'host_unconfirmed' });
  }

  async #reconcileDelivery(item) {
    const host = item.kind === 'steer' || item.target_role === 'worker' ? this.bridge : this.router.host;
    let receipt;
    try { receipt = await host.reconcileInput?.(item.target_session, item.work_id, item.target_turn); }
    catch { /* Preserve the uncertain delivery until proof is available. */ }
    if (receipt?.verified === true && receipt.work_id === item.work_id && receipt.session_id === item.target_session &&
        (!item.target_turn || item.target_turn === receipt.turn_id)) {
      this.#finishDelivery(item, receipt);
    } else if (item.delivery_state === 'dispatching') {
      this.#deliveryReceipt(item, 'unknown', { delivery_reason: 'host_unconfirmed' });
    }
  }

  async #claim(item, fields, requestId) {
    const claim = await this.#observed('claim', item, () => this.control.post(route('claims'), {
      ...fields, daemon_id: this.control.daemonId, work_id: item.work_id,
    }, requestId));
    if (!claim?.claim_id || claim.work_id !== item.work_id || claim.space_id !== item.space_id ||
        claim.daemon_id !== this.control.daemonId || claim.kind !== item.kind) throw denied();
    return claim;
  }

  async #wake(item) {
    if (item.notification_only) {
      if (this.router.host.deliver) return this.#deliver({ ...item, delivery_state: 'queued' });
      return;
    }
    if (!this.caps.resume || !this.caps.orphan_reconcile) return;
    const prior = this.store.get('CollabRouter', item.space_id);
    if (prior?.work_id === item.work_id || prior && prior.state !== 'completed') return;
    if (prior?.session_id && prior.session_id !== item.session_id) throw denied();
    if (this.store.activeRouterCount() >= this.maxActive) return;
    const claim = await this.#claim(item, {}, 'wake:' + item.work_id);
    if (claim.state !== 'claimed' || claim.session_id !== item.session_id) throw notReady();
    let row = { id: item.space_id, work_id: item.work_id, claim_id: claim.claim_id, session_id: claim.session_id, state: 'starting' };
    const reserved = this.store.transaction(() => {
      const current = this.store.get('CollabRouter', row.id);
      if (current?.work_id === row.work_id || current && current.state !== 'completed') return false;
      if (this.store.activeRouterCount() >= this.maxActive) return false;
      this.store.save('CollabRouter', row.id, row);
      return true;
    });
    if (!reserved) return;
    this.checkpoint('router-claimed');
    const fields = { space_id: item.space_id, claim_id: claim.claim_id };
    const credential = await this.control.role('router', fields);
    this.checkpoint('router-before-start');
    const refresh = async () => {
      if (this.#closed) throw denied();
      const current = this.store.get('CollabRouter', row.id);
      if (current?.claim_id !== row.claim_id || current.state !== 'running' || current.session_id !== row.session_id) throw denied();
      return this.control.role('router', fields, { refresh: true });
    };
    let handle;
    try {
      handle = await this.#observed('start', row, () => this.router.start({
        ...row, space_id: item.space_id, scope: claim.scope, server: this.control.server,
      }, credential, refresh));
    } catch (error) {
      this.#stage('CollabRouter', { ...row, state: 'unknown' }, 'unknown', {});
      await this.#flush();
      throw error;
    }
    this.checkpoint('router-after-start');
    if (!handle?.session_id || handle.claim_id !== row.claim_id || row.session_id && row.session_id !== handle.session_id) {
      this.#stage('CollabRouter', { ...row, state: 'unknown' }, 'unknown', {});
      await this.#flush();
      throw notReady();
    }
    row = { ...row, session_id: handle.session_id, state: 'running' };
    this.#stage('CollabRouter', row, 'started', { session_id: row.session_id });
    await this.#flush();
    if (this.router.host.initialDelivery) {
      // Initial wake starts the session. Give it a different receipt ID because
      // the initial wake work item is already the Router claim's backing item.
      await this.router.host.deliver(row.session_id, { kind: 'wake', work_id: 'start:' + item.work_id,
        space_id: item.space_id, claim_id: row.claim_id });
    }
  }

  async #dispatch(item) {
    const task = item.task;
    if (!task?.task_id || task.space_id !== item.space_id || typeof task.instruction !== 'string' || !task.instruction) throw denied();
    const prior = this.store.get('CollabQueue', task.task_id);
    if (prior?.release_pending || prior && !['queued', 'accepted', undefined].includes(prior.state)) return;
    const worker = this.store.get('CollabWorker', task.worker_id);
    if (prior?.server_cancel) {
      await this.#claim(item, { revoked_before_start: true }, 'revoke:' + item.work_id);
      this.store.save('CollabQueue', task.task_id, { id: task.task_id, kind: 'task', state: 'cancelled' });
      return;
    }
    if (!worker || worker.space_id !== item.space_id) throw notReady();
    let row = { id: task.task_id, kind: 'task', state: 'queued', task_id: task.task_id, space_id: item.space_id,
      worker_id: worker.worker_id, session_id: worker.session_id, work_id: item.work_id };
    this.store.save('CollabQueue', row.id, row);
    let proof;
    try { proof = await this.queue.reserve(worker, task); }
    catch (error) {
      if (error?.code === 'HOST_TIMEOUT') this.store.save('CollabQueue', row.id, { ...row, state: 'unknown' });
      throw error;
    }
    row = { ...row, state: 'claiming' };
    this.store.save('CollabQueue', row.id, row);
    let claim;
    try {
      claim = await this.#claim(item, {
        session_id: worker.session_id, input_busy: false, exclusive_turn: true,
      }, 'task:' + item.work_id);
    } catch (error) {
      if (expected(error)) {
        this.store.save('CollabQueue', row.id, { ...row, state: 'queued', release_pending: true });
        await this.#release(row.id);
      }
      throw error;
    }
    if (claim.state !== 'claimed' || claim.task_id !== task.task_id || claim.session_id !== worker.session_id) throw denied();
    await scopedPath(proof.cwd, claim.scope, worker.scope);
    row = { ...row, claim_id: claim.claim_id, state: 'starting' };
    this.store.save('CollabQueue', row.id, row);
    this.checkpoint('task-claimed');
    const fields = workerFields(worker, proof, { task_id: task.task_id, claim_id: claim.claim_id });
    const credential = await this.control.role('worker', fields);
    this.checkpoint('task-before-start');
    let turn;
    try {
      turn = await this.#observed('start', row, () => this.bridge.start(worker.session_id, proof.lease, {
        task_id: task.task_id, claim_id: claim.claim_id, instruction: task.instruction, scope: claim.scope,
        env: { CONNIE_WORKER_TOKEN: credential.token }, refresh: () => this.control.role('worker', fields),
      }));
    } catch {
      this.#stage('CollabQueue', { ...row, state: 'unknown' }, 'unknown', this.#turn(row));
      await this.#flush();
      return;
    }
    this.checkpoint('task-after-start');
    if (!turn?.turn_id || turn.task_id !== row.task_id || turn.claim_id !== row.claim_id || turn.session_id !== row.session_id) {
      this.#stage('CollabQueue', { ...row, state: 'unknown' }, 'unknown', this.#turn(row));
      await this.#flush();
      return;
    }
    row = { ...row, cancel_requested: this.store.get('CollabQueue', row.id)?.cancel_requested, turn_id: turn.turn_id, state: 'running' };
    this.#stage('CollabQueue', row, 'started', this.#turn(row));
    await this.#flush();
    if (this.store.get('CollabQueue', row.id)?.cancel_requested) await this.#cancel(row);
  }

  #turn(row) {
    return { task_id: row.task_id, session_id: row.session_id, claim_id: row.claim_id, turn_id: row.turn_id };
  }

  async #cancel(row) {
    const latest = this.store.get('CollabQueue', row.id);
    if (!latest || terminal.includes(latest.state)) return;
    this.store.save('CollabQueue', latest.id, { ...latest, cancel_requested: true });
    if (latest.turn_id && !latest.interrupt_sent) {
      try { await this.#observed('cancel', latest, () => this.bridge.interrupt(this.#turn(latest))); }
      catch (error) {
        if (error?.code !== 'HOST_TIMEOUT') throw error;
        this.#stage('CollabQueue', { ...latest, state: 'unknown', cancel_requested: true }, 'unknown', this.#turn(latest));
        await this.#flush();
        return;
      }
      const current = this.store.get('CollabQueue', latest.id);
      if (current?.turn_id === latest.turn_id && !terminal.includes(current.state)) {
        this.store.save('CollabQueue', latest.id, { ...current, interrupt_sent: true });
      }
    }
  }

  async #result(row, evidence) {
    const result = { ...this.#turn(row), state: evidence.state, verified: true };
    this.#stage('CollabQueue', { ...row, state: evidence.state, release_pending: true },
      row.state === 'unknown' ? 'reconcile' : 'stopped', result);
    this.checkpoint('task-result-saved');
    await this.#flush();
    await this.#release(row.id);
  }

  async #release(id) {
    const row = this.store.get('CollabQueue', id);
    if (!row?.release_pending) return;
    const worker = row.worker_id;
    const retry = this.#releaseBackoff.get(worker);
    if (retry && retry.at > this.now()) return;
    const start = Date.now();
    try {
      if (await this.bridge.release(row.session_id, row.task_id) === false) throw notReady();
    } catch (error) {
      if (error?.code !== 'HOST_TIMEOUT' && !expected(error)) throw error;
      const wait = Math.min((retry?.wait ?? 500) * 2, 30_000);
      this.#releaseBackoff.set(worker, { at: this.now() + wait, wait });
      this.#diagnostic('release', 'backoff', 'retry', this.#reason(error), row, start);
      return;
    }
    this.store.save('CollabQueue', id, { ...row, release_pending: false });
    this.#releaseBackoff.delete(worker);
  }

  async #spawn(item) {
    if (!this.caps.visible_spawn) throw notReady();
    if (item.tool !== 'codex') throw notReady();
    const id = item.spawn_id;
    if (!id || item.state !== 'approved' || item.launch_state !== 'not_started' ||
        !/^[a-f0-9]{64}$/.test(item.approval_ticket ?? '') || !Number.isSafeInteger(item.expires_at) ||
        item.expires_at <= this.now() || item.binding_hash !== hash(JSON.stringify([
          id, item.space_id, item.daemon_id, item.role, item.cwd, item.tool, item.reason, item.expires_at,
        ]))) throw denied();
    if (this.store.get('CollabLaunch', id)) return;
    if (!await this.visibleHost.available({ spawn_id: id, cwd: item.cwd, tool: item.tool, visible: true })) throw notReady();
    const claim = await this.#claim(item, {}, 'spawn:' + item.work_id);
    if (claim.state !== 'claimed' || claim.spawn_id !== id) throw denied();
    if (await scopedPath(item.cwd, claim.scope) !== item.cwd) throw denied();
    let row = { id, claim_id: claim.claim_id, work_id: item.work_id, space_id: item.space_id, cwd: item.cwd, state: 'consuming' };
    const reserved = this.store.transaction(() => {
      if (this.store.get('CollabLaunch', id)) return false;
      this.store.save('CollabLaunch', id, row);
      return true;
    });
    if (!reserved) return;
    let ticket;
    try {
      ticket = await this.#observed('consume', { ...row, spawn_id: id }, () => this.control.post(route('spawns', id, 'consume'), {
        daemon_instance_id: this.daemonInstanceId, claim_id: claim.claim_id,
        approval_ticket: item.approval_ticket, binding_hash: item.binding_hash,
      }, 'consume:' + item.work_id));
    } catch (error) {
      this.store.save('CollabLaunch', id, { ...row, state: expected(error) ? 'failed' : 'unknown' });
      throw error;
    }
    const matches = ticket?.spawn_id === id && ticket.claim_id === claim.claim_id && typeof ticket.launch_id === 'string' && ticket.launch_id;
    if (!matches || ticket.grant_outcome !== 'granted' || ticket.launch_state !== 'claimed') {
      const state = matches && ticket.grant_outcome === 'already_consumed' ? 'skipped' : 'unknown';
      this.#diagnostic('consume', 'grant', state, state === 'skipped' ? 'already_consumed' : 'unconfirmed_grant', { ...row, spawn_id: id });
      this.store.save('CollabLaunch', id, { ...row, launch_id: matches || undefined, state });
      return;
    }
    row = { ...row, launch_id: ticket.launch_id, state: 'starting' };
    this.store.save('CollabLaunch', id, row);
    this.checkpoint('spawn-claimed');
    let handle;
    try {
      handle = await this.#observed('start', { ...row, spawn_id: id }, () => this.visibleHost.start({ spawn_id: id, launch_id: row.launch_id, cwd: item.cwd, tool: item.tool,
        visible: true, intervenable: true }));
    } catch (error) {
      const state = error?.notStarted === true ? 'failed' : 'unknown';
      this.#stage('CollabLaunch', { ...row, state }, state, { launch_id: row.launch_id });
      await this.#flush();
      return;
    }
    this.checkpoint('spawn-after-start');
    if (!handle?.session_id || handle.launch_id !== row.launch_id || handle.visible !== true || handle.intervenable !== true) {
      this.#stage('CollabLaunch', { ...row, state: 'unknown' }, 'unknown', { launch_id: row.launch_id });
      await this.#flush();
      return;
    }
    row = { ...row, session_id: handle.session_id, state: 'running' };
    this.#stage('CollabLaunch', row, 'started', { launch_id: row.launch_id, session_id: row.session_id });
    await this.#flush();
    let worker;
    try {
      worker = await this.#attach({ ...row, tool: 'codex' }, claim.scope, 'attach-spawn:' + id);
    } catch (error) {
      if (!expected(error)) throw error;
      this.#stage('CollabLaunch', { ...row, state: 'failed' }, 'failed', { launch_id: row.launch_id });
      await this.#flush();
      return;
    }
    this.#stage('CollabLaunch', { ...row, worker_id: worker.worker_id, state: 'completed' }, 'bound', {
      launch_id: row.launch_id, session_id: row.session_id, worker_id: worker.worker_id,
    });
    await this.#flush();
  }

  #stage(table, row, kind, evidence) {
    const seq = (this.store.get(table, row.id)?.seq ?? 0) + 1;
    const id = row.claim_id + ':' + seq;
    this.store.transaction(() => {
      this.store.save(table, row.id, { ...row, seq });
      this.store.save('CollabOutbox', id, { id, claim_id: row.claim_id, payload: { seq, kind, evidence } });
    });
  }

  async #flush() {
    const blocked = new Set();
    let attemptsLeft = 24;
    for (const row of this.store.readyOutbox(this.now())) {
      const key = row.claim_id ?? row.work_id;
      if (blocked.has(key)) continue;
      if (row.next_attempt_at > this.now()) { blocked.add(key); continue; }
      if (attemptsLeft-- === 0) break;
      try {
        const path = row.claim_id ? route('claims', row.claim_id, 'events') : this.daemonPath + '/receipts';
        const ack = await this.#observed('report', row, () => this.control.post(path, row.payload, row.id));
        if (row.claim_id && (!Number.isSafeInteger(ack?.last_seq) || ack.last_seq < row.payload.seq) ||
            !row.claim_id && ack?.work_id !== row.work_id) throw notReady();
      } catch (error) {
        const permanent = [400, 403, 404, 410, 413, 422].includes(error?.status) ||
          error?.status === 409 && !['not_ready', 'sequence_gap'].includes(error.code);
        const attempts = (row.attempts ?? 0) + 1;
        const delay = 500 * 2 ** Math.min(attempts, 6);
        const wait = Math.max(error.retry_after ?? 0, Math.min(delay * (0.8 + Math.random() * 0.4), 30_000));
        this.store.save('CollabOutbox', row.id, { ...row, attempts, state: permanent ? 'quarantined' : 'retry',
          next_attempt_at: this.now() + wait, last_error_code: error.code ?? this.#reason(error) });
        this.#diagnostic('report', permanent ? 'quarantine' : 'backoff', 'failed', this.#reason(error), row);
        if (!permanent) blocked.add(key);
        continue;
      }
      this.checkpoint('before-ack');
      this.store.remove('CollabOutbox', row.id);
      this.checkpoint('after-ack');
    }
  }

  async #recover(claims, initial, unmatched) {
    for (const claim of claims) {
      const table = { wake: 'CollabRouter', task: 'CollabQueue', spawn: 'CollabLaunch' }[claim.kind];
      const id = { wake: claim.space_id, task: claim.task_id, spawn: claim.spawn_id }[claim.kind];
      if (!table || !id) continue;
      const row = this.store.get(table, id);
      if (row) {
        if (row.claim_id !== claim.claim_id && row.work_id !== claim.work_id) continue;
        unmatched.delete(table + ':' + id);
        if (row.release_pending || ['completed', 'skipped', ...terminal].includes(row.state) || row.kind === 'input' ||
            !initial && !this.hostTick && claim.state !== 'unknown') continue;
        if (this.store.hasOutboxClaim(claim.claim_id, 'reconcile')) continue;
        await this.#recoverClaim(table, { ...row, claim_id: claim.claim_id, launch_id: row.launch_id ?? claim.launch_id }, claim);
      } else if (initial) {
        // Preserve a lost claim response without starting an unverified execution.
        const orphan = { id, claim_id: claim.claim_id, work_id: claim.work_id, space_id: claim.space_id,
          session_id: claim.session_id, launch_id: claim.launch_id, cwd: claim.work?.cwd,
          kind: claim.kind, task_id: claim.task_id, worker_id: claim.work?.task?.worker_id, state: 'unknown' };
        if (claim.state === 'claimed') await this.#recoverClaim(table, orphan, claim);
        else this.store.save(table, id, orphan);
      }
    }
  }

  recoverResultCredential(row) {
    const worker = this.store.get('CollabWorker', row.worker_id);
    if (!worker || worker.session_id !== row.session_id || worker.space_id !== row.space_id) throw denied();
    return this.control.role('worker', { space_id: row.space_id, session_id: row.session_id,
      cwd: worker.cwd, task_id: row.task_id, claim_id: row.claim_id });
  }

  async #refreshPendingCredentials() {
    for (const table of ['CollabQueue', 'CollabRouter']) {
      for (const row of this.store.credentialRows(table)) {
        if (this.store.hasOutboxClaim(row.claim_id)) continue;
        const role = table === 'CollabRouter' ? 'router' : 'worker';
        let fields = { space_id: row.id, claim_id: row.claim_id };
        try {
          if (role === 'worker') {
            const worker = this.store.get('CollabWorker', row.worker_id);
            if (!worker) continue;
            const session = await currentSession(this.bridge, worker, worker.scope);
            fields = workerFields(worker, session, { task_id: row.task_id, claim_id: row.claim_id });
          }
          const refresh = () => this.control.role(role, fields);
          const credential = await refresh();
          if (role === 'router') {
            await this.router.host.refreshCredential?.(row.session_id, { claim_id: row.claim_id, token: credential.token, refresh });
          } else {
            await this.bridge.refreshCredential?.(row.session_id, row.turn_id, { token: credential.token, refresh });
          }
          this.store.save(table, row.id, { ...row, credential_pending: false });
        } catch (error) {
          this.#diagnostic('recover', 'credential', 'retry', this.#reason(error), row);
        }
      }
    }
  }

  async #inspectClaim(row, read) {
    try { return await read(); }
    catch (error) {
      this.#diagnostic('recover', 'inspect', 'retry', this.#reason(error), row);
      return undefined;
    }
  }

  async #recoverClaim(table, row, claim) {
    if (claim.daemon_id !== this.control.daemonId) throw denied();
    if (table === 'CollabRouter') {
      let proof = await this.#inspectClaim(row, () => this.router.host.inspect?.(row.claim_id));
      if (proof?.owned === true && proof.verified === true && proof.state === 'orphaned' &&
          proof.claim_id === row.claim_id && row.session_id && proof.session_id === row.session_id &&
          this.router.host.reclaim) {
        const orphan = proof;
        proof = await this.#inspectClaim(row, async () => {
          await this.router.host.reclaim(orphan);
          return this.router.host.inspect(row.claim_id);
        });
      }
      if (proof?.owned === true && proof.verified === true && proof.state === 'stopped' &&
          proof.claim_id === row.claim_id && claim.session_id && proof.session_id === claim.session_id &&
          (!row.session_id || proof.session_id === row.session_id)) {
        row = { ...row, session_id: proof.session_id };
        this.#stage(table, { ...row, state: 'completed' }, 'stopped',
          { claim_id: row.claim_id, session_id: row.session_id, verified: true });
        return;
      }
      if (proof?.owned === true && proof.verified === true && proof.claim_id === row.claim_id &&
          proof.session_id && !claim.session_id && (!row.session_id || row.session_id === proof.session_id) &&
          proof.state === 'stopped') {
        if (claim.state !== 'unknown') {
          this.#stage(table, { ...row, state: 'unknown' }, 'unknown', {});
          await this.#flush();
        }
        this.#stage(table, { ...row, session_id: proof.session_id, state: 'completed' }, 'reconcile',
          { claim_id: row.claim_id, session_id: proof.session_id, verified: true });
        return;
      }
      if (proof?.owned === true && proof.verified === true && proof.claim_id === row.claim_id &&
          proof.session_id && (!row.session_id || proof.session_id === row.session_id) &&
          (!claim.session_id || proof.session_id === claim.session_id) && proof.state === 'running') {
        if (claim.state === 'unknown' && claim.requires_rewake !== true) {
          const running = { ...row, session_id: proof.session_id, state: 'running', credential_pending: true };
          this.#stage(table, running, 'reconcile', { claim_id: row.claim_id, session_id: proof.session_id,
            state: 'running', verified: true, server_epoch: this.serverEpoch });
          await this.#flush();
          return;
        }
        if (claim.state === 'started') return;
      }
      if (claim.state !== 'unknown') this.#stage(table, { ...row, state: 'unknown' }, 'unknown', {});
      else this.store.save(table, row.id, { ...row, state: 'unknown' });
      return;
    }
    if (table === 'CollabLaunch') {
      if (claim.daemon_instance_id && claim.daemon_instance_id !== this.daemonInstanceId) return;
      const proof = row.launch_id && await this.#inspectClaim(row, () => this.visibleHost?.inspect?.(row.launch_id));
      if (proof?.owned === true && proof.verified === true && proof.launch_id === row.launch_id &&
          proof.session_id && (!row.session_id || row.session_id === proof.session_id) &&
          proof.visible === true && proof.intervenable === true && proof.state === 'running') {
        const running = { ...row, session_id: proof.session_id, state: 'running' };
        if (claim.state !== 'started') {
          this.#stage(table, running, 'started', { launch_id: row.launch_id, session_id: proof.session_id });
          await this.#flush();
        }
        try {
          const worker = await this.#attach({ ...running, tool: 'codex' }, claim.scope, 'attach-spawn:' + row.id);
          this.#stage(table, { ...running, worker_id: worker.worker_id, state: 'completed' }, 'bound', {
            launch_id: row.launch_id, session_id: proof.session_id, worker_id: worker.worker_id,
          });
          return;
        } catch (error) { if (!expected(error)) throw error; }
      }
      // Never re-consume a ticket after the request may have reached Server.
      if (row.launch_id && claim.state !== 'unknown') this.#stage(table, { ...row, state: 'unknown' }, 'unknown', { launch_id: row.launch_id });
      else this.store.save(table, row.id, { ...row, state: 'unknown' });
      return;
    }
    const proof = await this.#inspectClaim(row, () => this.bridge.reconcile?.(row.session_id, row.task_id, row.claim_id));
    const mapped = !row.turn_id && proof?.verified === true && proof.turn_id
      ? { ...row, turn_id: proof.turn_id } : row;
    if (['started', 'unknown'].includes(claim.state) && proof?.verified === true && proof.state === 'running' &&
        mapped.turn_id && ['task_id', 'session_id', 'turn_id', 'claim_id'].every(key => mapped[key] === proof[key])) {
      if (claim.state === 'started') {
        this.store.save(table, row.id, { ...mapped, state: 'running' });
        return;
      }
      this.#stage(table, { ...mapped, state: 'running', credential_pending: true }, 'reconcile',
        { ...this.#turn(mapped), state: 'running', verified: true, server_epoch: this.serverEpoch });
      await this.#flush();
      return;
    }
    if (proof?.verified === true && this.queue.matches(mapped, proof)) {
      if (!row.turn_id && claim.state !== 'unknown') {
        this.#stage(table, { ...row, state: 'unknown' }, 'unknown', this.#turn(row));
        await this.#flush();
      }
      row = mapped;
      this.#stage(table, { ...row, state: proof.state, release_pending: true }, 'reconcile',
        { ...this.#turn(row), state: proof.state, verified: true });
    } else if (claim.state !== 'unknown') {
      this.#stage(table, { ...row, state: 'unknown' }, 'unknown', this.#turn(row));
    } else {
      this.store.save(table, row.id, { ...row, state: 'unknown' });
    }
  }
}
