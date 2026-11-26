import { randomUUID } from 'node:crypto';
import { setTimeout as delay } from 'node:timers/promises';
import { CollabStore } from './store.mjs';
import { DaemonControl, boundedHost, denied, hash, listenUserControl, notReady, route, scopedPath } from './daemon-control.mjs';
import { RouterRuntime } from './router-runtime.mjs';
import { attachWorker, currentSession, workerFields } from './worker-session.mjs';
import { WorkerQueue } from './worker-queue.mjs';

const terminal = ['succeeded', 'failed', 'cancelled'];
const expected = error => [403, 409, 410].includes(error?.status);

export class CollabDaemon {
  #operations = Promise.resolve();
  #ready = false;
  #closed = false;
  #releaseBackoff = new Map();

  constructor({ db, bridge, router, visibleHost, maxActive = 3, hostTimeout = 5000, log = event => process.stderr.write(JSON.stringify({ component: 'collab_daemon', ...event }) + '\n'), checkpoint = () => {}, managedIdentity, ...options }) {
    this.control = new DaemonControl(options);
    if (!Number.isSafeInteger(hostTimeout) || hostTimeout < 1 || hostTimeout > 30_000) throw notReady();
    this.log = log;
    this.bridge = boundedHost(bridge, hostTimeout);
    this.router = new RouterRuntime({ ...router, host: boundedHost(router.host, hostTimeout) });
    this.visibleHost = boundedHost(visibleHost, hostTimeout);
    this.hostTimeout = hostTimeout;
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
    this.identity = identity;
    this.daemonInstanceId = this.store.transaction(() => {
      const record = this.store.get('CollabOutbox', 'instance');
      if (record) return record.id;
      const id = randomUUID();
      this.store.save('CollabOutbox', 'instance', { id });
      return id;
    });
  }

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

  startUserControl({ runDir, userBearerHash, listen = listenUserControl }) {
    return this.#serial(async () => {
      if (!/^[a-f0-9]{64}$/.test(userBearerHash ?? '')) throw denied();
      if (this.userChannel) throw notReady();
      this.userChannel = await listen(runDir, async (token, command) => {
        await this.control.authenticateUser(token, userBearerHash);
        return this.#serial(() => this.#userCommand(command));
      });
      const { socketPath, connectionFile } = this.userChannel;
      return { socketPath, connectionFile };
    });
  }

  async #userCommand(command) {
    const keys = {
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
      case 'status': {
        if (worker && command.space_id && worker.space_id !== command.space_id) throw denied();
        const spaceId = worker?.space_id ?? command.space_id;
        const workers = this.store.rows('CollabWorker').filter(row =>
          (!spaceId || row.space_id === spaceId) && (!worker || worker.worker_id === row.worker_id));
        const routers = this.store.rows('CollabRouter').filter(row => !spaceId || row.id === spaceId);
        return { daemon_id: this.control.daemonId, state: this.#ready ? 'running' : 'starting',
          spaces: routers.map(row => ({ space_id: row.id, state: row.state })),
          workers: workers.map(row => ({ worker_id: row.worker_id, space_id: row.space_id, state: row.state,
            visible: row.state === 'attached', intervenable: Boolean(this.queue.active(row.worker_id)),
            tasks: this.store.rows('CollabQueue').filter(task => task.kind === 'task' && task.worker_id === row.worker_id)
              .map(task => ({ task_id: task.task_id, state: task.state })) })),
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

  async #initialize() {
    if (this.#ready) return;
    const bridge = await this.bridge.capabilities();
    const router = await this.router.host.capabilities();
    const visible = await this.visibleHost?.capabilities();
    const caps = {
      ws_wakeup: false, http_fallback: true,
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
    };
    const declared = await this.control.post(this.daemonPath + '/capabilities', { capabilities: caps });
    if (declared?.ws_wakeup !== false || declared?.http_fallback !== true) throw notReady();
    this.caps = caps;
    await this.#flush();
    const replay = await this.control.get(this.daemonPath + '/work?after=' + this.cursor);
    await this.#observed('recover', {}, () => this.#recover(replay.claims ?? []));
    await this.#flush();
    for (const row of this.store.rows('CollabQueue')) {
      if (row.release_pending) await this.#release(row.id);
    }
    for (const worker of this.store.rows('CollabWorker')) await this.queue.reconcileInput(worker);
    this.#ready = true;
  }

  async run(signal) {
    let wait = 1000;
    while (!signal?.aborted && !this.#closed) {
      try { await this.cycle(); wait = 1000; }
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

  intervene(workerId) {
    const record = this.queue.active(workerId);
    if (!record) return Promise.reject(notReady());
    return this.#cancel(record);
  }

  routerStopped(claimId, evidence) {
    return this.#serial(async () => {
      const row = this.store.rows('CollabRouter').find(record => record.claim_id === claimId);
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
      await this.#initialize();
      await this.#flush();
      for (const row of this.store.rows('CollabQueue')) {
        if (row.release_pending) await this.#release(row.id);
        if (row.state === 'running' && row.cancel_requested && !row.interrupt_sent) await this.#cancel(row);
      }
      const work = await this.control.get(this.daemonPath + '/work?after=' + this.cursor);
      if (!Array.isArray(work.items) || !Number.isSafeInteger(work.next_cursor) || work.next_cursor < this.cursor) throw notReady();
      for (const item of work.items) {
        try { await this.#work(item); }
        catch (error) { if (!expected(error)) throw error; }
      }
      this.store.save('CollabOutbox', 'cursor', { identity: this.identity, cursor: work.next_cursor });
      this.cursor = work.next_cursor;
      for (const worker of this.store.rows('CollabWorker')) {
        if (worker.state === 'attached') {
          await this.queue.reconcileInput(worker);
          try { await this.queue.drain(worker); } catch (error) { if (!expected(error)) throw error; }
        }
      }
    });
  }

  async #work(item) {
    if (!item?.work_id || item.daemon_id !== this.control.daemonId) throw denied();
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
      case 'steer': {
        const row = this.store.get('CollabQueue', item.task_id);
        if (row?.space_id !== item.space_id || row.state !== 'running') throw notReady();
        await this.bridge.steer?.(row.session_id, row.turn_id, item.instruction, item.work_id);
        break;
      }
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
    if (item.notification_only || !this.caps.resume || !this.caps.orphan_reconcile) return;
    const prior = this.store.get('CollabRouter', item.space_id);
    if (prior?.work_id === item.work_id || prior && prior.state !== 'completed') return;
    if (prior?.session_id && prior.session_id !== item.session_id) throw denied();
    if (this.store.rows('CollabRouter').filter(row => row.state !== 'completed').length >= this.maxActive) return;
    const claim = await this.#claim(item, {}, 'wake:' + item.work_id);
    if (claim.state !== 'claimed' || claim.session_id !== item.session_id) throw notReady();
    let row = { id: item.space_id, work_id: item.work_id, claim_id: claim.claim_id, session_id: claim.session_id, state: 'starting' };
    const reserved = this.store.transaction(() => {
      const current = this.store.get('CollabRouter', row.id);
      if (current?.work_id === row.work_id || current && current.state !== 'completed') return false;
      if (this.store.rows('CollabRouter').filter(record => record.state !== 'completed').length >= this.maxActive) return false;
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
    for (const row of this.store.rows('CollabOutbox')) {
      if (!row.claim_id) continue;
      const ack = await this.#observed('report', row, () => this.control.post(route('claims', row.claim_id, 'events'), row.payload, row.id));
      if (!Number.isSafeInteger(ack?.last_seq) || ack.last_seq < row.payload.seq) throw notReady();
      this.checkpoint('before-ack');
      this.store.remove('CollabOutbox', row.id);
      this.checkpoint('after-ack');
    }
  }

  async #recover(claims) {
    if (!Array.isArray(claims)) throw notReady();
    const remote = new Map(claims.map(claim => [claim.claim_id, claim]));
    for (const table of ['CollabRouter', 'CollabQueue', 'CollabLaunch']) {
      for (const row of this.store.rows(table)) {
        if (row.release_pending) continue;
        if (['completed', 'skipped', ...terminal].includes(row.state) || row.kind === 'input') continue;
        const claim = remote.get(row.claim_id) ?? claims.find(entry => entry.work_id === row.work_id);
        if (!claim) {
          if (row.state === 'claiming') {
            this.store.save(table, row.id, { ...row, state: 'unknown' });
          }
          continue;
        }
        remote.delete(claim.claim_id);
        await this.#recoverClaim(table, { ...row, claim_id: claim.claim_id, launch_id: row.launch_id ?? claim.launch_id }, claim);
      }
    }
    for (const claim of remote.values()) {
      // A lost claim response can leave a remote assertion without a local
      // execution record. Preserve the ambiguity and never launch it.
      const table = { wake: 'CollabRouter', task: 'CollabQueue', spawn: 'CollabLaunch' }[claim.kind];
      const id = { wake: claim.space_id, task: claim.task_id, spawn: claim.spawn_id }[claim.kind];
      if (!table || !id || this.store.get(table, id)) continue;
      const row = { id, claim_id: claim.claim_id, work_id: claim.work_id, space_id: claim.space_id,
        session_id: claim.session_id, launch_id: claim.launch_id, cwd: claim.work?.cwd,
        kind: claim.kind, task_id: claim.task_id, worker_id: claim.work?.task?.worker_id, state: 'unknown' };
      if (claim.state === 'claimed') await this.#recoverClaim(table, row, claim);
      else this.store.save(table, id, row);
    }
  }

  async #recoverClaim(table, row, claim) {
    if (claim.daemon_id !== this.control.daemonId) throw denied();
    if (table === 'CollabRouter') {
      let proof = await this.router.host.inspect?.(row.claim_id);
      if (proof?.owned === true && proof.verified === true && proof.state === 'orphaned' &&
          proof.claim_id === row.claim_id && row.session_id && proof.session_id === row.session_id &&
          this.router.host.reclaim) {
        await this.router.host.reclaim(proof);
        proof = await this.router.host.inspect(row.claim_id);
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
          proof.session_id === row.session_id && proof.state === 'running' && claim.state === 'started') return;
      if (claim.state !== 'unknown') this.#stage(table, { ...row, state: 'unknown' }, 'unknown', {});
      else this.store.save(table, row.id, { ...row, state: 'unknown' });
      return;
    }
    if (table === 'CollabLaunch') {
      if (claim.daemon_instance_id && claim.daemon_instance_id !== this.daemonInstanceId) return;
      const proof = row.launch_id && await this.visibleHost?.inspect?.(row.launch_id);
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
    const proof = await this.bridge.reconcile?.(row.session_id, row.task_id, row.claim_id);
    const mapped = !row.turn_id && proof?.verified === true && proof.turn_id
      ? { ...row, turn_id: proof.turn_id } : row;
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
