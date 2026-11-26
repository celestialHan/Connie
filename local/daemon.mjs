import { isDeepStrictEqual } from 'node:util';
import { contentHash } from '../contracts/hash.mjs';
import { validVerifiedText } from './app-server-adapter.mjs';
import { Artifacts } from './artifacts.mjs';
import { FakeAdapter } from './fake.mjs';
import { Transport } from './http.mjs';
import { createLogger, fatal, linkage } from './logging.mjs';
import { Store } from './store.mjs';
import { checkEnvelope, checkRef, envelope } from './wire.mjs';

const terminalStates = { succeeded: 'completed', failed: 'failed', cancelled: 'interrupted' };
const terminal = row => Object.hasOwn(terminalStates, row.state);
const taskId = row => row.dispatch.payload.task_id;
const canReconcile = row => row.threadId && row.turnId && (row.state === 'running' || row.state === 'unknown');
// Queued operations and host I/O share these per-kind limits (eight total).
const nativeCapacity = { interrupt: 4, read: 2, start: 2 };
const mapping = row => ({
  ...(row.threadId && { threadId: row.threadId }),
  ...(row.turnId && { turnId: row.turnId }),
});

function event(row, state, fields = {}, type = 'status') {
  const message = envelope(type, row.dispatch, {
    event_seq: row.seq + 1, execution_state: state, ...mapping(row), ...fields,
  });
  row.state = state;
  row.seq++;
  row.outbox.push(message);
  if (type === 'result') row.resultRef = message.payload.idempotency_key;
}

function result(row, state, fields) {
  event(row, state, { summary: `fake ${state}`, artifact_ids: [], ...fields }, 'result');
}

function revoke(row) {
  row.eligibility = 'revoked';
  result(row, 'cancelled', { evidence: 'start_revoked' });
}

function projectNative(row, fact) {
  row.artifactStatus = 'not_connected';
  if (fact.revoked && !terminal(row)) {
    row.eligibility = 'revoked';
    event(row, 'cancelled', {
      evidence: 'start_revoked', summary: 'Start revoked before native claim', artifact_ids: [],
    }, 'result');
    return;
  }
  if (fact.claimed) row.eligibility = 'claimed';
  if (terminal(row)) return;
  if (fact.started) {
    row.threadId = fact.threadId;
    row.turnId = fact.turnId;
    if (row.state === 'accepted' || (row.state === 'unknown' && !fact.unknown)) {
      event(row, 'running', { evidence: 'turn_started' });
    }
  }
  if (fact.terminal) {
    event(row, fact.terminal, {
      evidence: terminalStates[fact.terminal],
      summary: fact.terminal === 'succeeded' ? fact.verifiedText : 'Native turn reached a verified terminal state',
      artifact_ids: [],
      ...(fact.terminal === 'failed' && { error: { code: 'turn_failed', message: 'Native turn failed' } }),
    }, 'result');
  } else if (fact.unknown && row.state !== 'unknown') {
    event(row, 'unknown', { error: { code: 'unknown_execution', message: 'Native execution is unresolved' } });
  }
}

export class Daemon {
  constructor(config, adapter = new FakeAdapter(config.outcome), log, nativeHost) {
    this.config = config;
    this.ownedLogger = log === undefined ? createLogger() : undefined;
    const logger = log ?? this.ownedLogger;
    this.log = (...args) => {
      try { logger(...args); } catch { /* Diagnostics must not affect execution. */ }
    };
    this.logScope = { executor_id: config.executorId, agent_id: config.agentId };
    this.adapter = adapter;
    this.scope = [config.server, config.executorId, config.agentId];
    this.operations = new Map();
    this.nativeCounts = { interrupt: 0, read: 0, start: 0 };
    this.nativeRotors = {};
    this.channels = new Map();
    this.early = new Map();
    try {
      this.transport = new Transport(config.server, config.token);
      this.artifacts = new Artifacts(config.artifacts, this.transport, this.log, this.logScope);
      this.store = new Store(config.db, this.log, this.logScope, projectNative);
      for (const row of this.store.rows()) {
        if (!isDeepStrictEqual(row.scope, this.scope)) throw new Error('database belongs to another server or agent');
      }
      if (nativeHost !== undefined) this.registerNative(nativeHost);
      for (const row of this.store.rows()) {
        if (row.producer === 'native') this.markUnknown(taskId(row));
      }
      if (this.nativeHost) this.nativeHost.subscribe(
        frame => this.nativeNotification(frame), connection => this.nativeDisconnected(connection),
      );
    } catch (error) {
      try { this.store?.close(); } catch { /* Preserve the initialization error. */ }
      void this.ownedLogger?.shutdown();
      throw error;
    }
    this.reconnecting = true;
  }

  close() {
    if (this.shutdown) return this.shutdown;
    this.closing = true;
    if (this.nativeHost || this.cycling || this.channels.size) {
      this.shutdown = this.drain();
      return this.shutdown;
    }
    let shutdown;
    try {
      this.store?.close();
    } finally {
      shutdown = this.ownedLogger?.shutdown();
    }
    return shutdown;
  }

  async drain() {
    // The trusted host must stop delivery and settle outstanding I/O even when
    // the remote response never arrives. Keep SQLite open if draining fails.
    await this.nativeHost?.closeAndDrain();
    await Promise.allSettled([this.cycling, ...this.operations.values(), ...this.channels.values()]);
    this.nativeClosed = true;
    this.store.close();
    await this.ownedLogger?.shutdown();
  }

  registerNative(host) {
    // Injection is the trust boundary. No wire field, flag or environment
    // variable provides these proofs. The host must enforce the registered
    // connection, version, explicit user authorization and exclusive use of
    // the owned connection. Thread creation must be fresh.
    // RPCs return bounded operation replies, never a wait for turn completion.
    // subscribe is synchronous and must leave no callback on failure.
    // closeAndDrain must settle all outstanding I/O and suppress later frames.
    const registration = host?.registration;
    if (!registration || !host.connection || host.settlesOnClose !== true ||
        !['authorize', 'openThread', 'startTurn', 'interrupt', 'reconcile', 'subscribe', 'closeAndDrain']
          .every(name => typeof host[name] === 'function') ||
        !isDeepStrictEqual([registration.server, registration.executorId, registration.agentId], this.scope)) {
      throw new Error('native host registration unavailable');
    }
    const { nativeEnvironmentId, endpoint, version } = registration;
    for (const field of [nativeEnvironmentId, endpoint, version]) checkRef(field);
    this.nativeRegistration = { server: this.scope[0], executorId: this.scope[1], agentId: this.scope[2],
      nativeEnvironmentId, endpoint, version };
    this.store.bindNative(this.nativeRegistration);
    this.nativeConnection = host.connection;
    this.nativeHost = host;
  }

  nativeCurrent() {
    const host = this.nativeHost;
    return !this.nativeClosed && host && host.connection === this.nativeConnection &&
      Object.entries(this.nativeRegistration).every(([key, value]) => host.registration?.[key] === value);
  }

  nativePermit(operation, id, fact) {
    if (this.closing || this.store.quarantined || !this.nativeCurrent()) return;
    const host = this.nativeHost;
    const connection = this.nativeConnection;
    const registration = this.nativeRegistration;
    const context = {
      operation, taskId: id, connection, registration: { ...registration },
      threadId: fact.threadId ?? fact.dispatch.payload.target.threadId,
      turnId: fact.turnId,
    };
    // authorize is a synchronous trusted-host decision. The host binds proof
    // and RPC use to this exact context, including turnId for interrupt/read.
    const proof = host.authorize(Object.freeze(context));
    if (this.closing || this.store.quarantined || this.nativeHost !== host ||
        this.nativeConnection !== connection || this.nativeRegistration !== registration || !this.nativeCurrent() ||
        proof?.userAuthorized !== true || proof?.exclusive !== true ||
        proof.connection !== connection || proof.endpoint !== this.nativeRegistration.endpoint ||
        proof.version !== this.nativeRegistration.version ||
        (operation === 'interrupt' && proof.interruptTurnId !== fact.turnId)) return;
    return { ...context, proof };
  }

  nativeUpdate(id, update, options) {
    return this.store.journal.transaction(tx => {
      const fact = tx.get(id);
      if (!fact || fact.revoked || fact.terminal || !update(fact, this.store.get(id), tx)) return false;
      tx.save(id, fact);
      return true;
    }, options);
  }

  markUnknown(id) {
    this.nativeUpdate(id, fact => {
      if (!fact.claimed || fact.unknown) return false;
      fact.unknown = true;
      return true;
    });
  }

  matchedFrame(frame, fact) {
    return this.nativeCurrent() && frame?.connection === this.nativeConnection &&
      frame.threadId === fact.threadId && frame.turnId === fact.turnId;
  }

  applyTerminal(fact, row, frame) {
    if (!this.matchedFrame(frame, fact) || !fact.turnClaimed || !fact.turnId ||
        !Object.hasOwn(terminalStates, frame.terminal) || (frame.terminal === 'cancelled' && !row.cancel)) return false;
    if (frame.terminal === 'succeeded') {
      if (!validVerifiedText(frame.verifiedText)) return false;
      fact.verifiedText = frame.verifiedText;
    }
    fact.started = true;
    fact.unknown = false;
    fact.terminal = frame.terminal;
    return true;
  }

  nativeNotification(frame) {
    if (this.store.quarantined || !this.nativeCurrent() || frame?.connection !== this.nativeConnection ||
        !Object.hasOwn(terminalStates, frame.terminal) ||
        (frame.terminal === 'succeeded' && !validVerifiedText(frame.verifiedText))) return false;
    try {
      checkRef(frame.threadId);
      checkRef(frame.turnId);
      for (const row of this.store.rows()) {
        const id = taskId(row);
        const fact = this.store.nativeGet(id);
        if (fact?.threadId !== frame.threadId || !fact.turnClaimed || fact.terminal) continue;
        if (fact.turnId === frame.turnId && !fact.unknown) {
          return this.nativeUpdate(id, (current, latest) => this.applyTerminal(current, latest, frame));
        }
        const pending = this.early.get(id);
        if (!fact.turnId && pending) {
          const copy = { connection: frame.connection, threadId: frame.threadId,
            turnId: frame.turnId, terminal: frame.terminal,
            ...(frame.terminal === 'succeeded' && { verifiedText: frame.verifiedText }) };
          if (pending.has(frame.turnId)) {
            if (isDeepStrictEqual(pending.get(frame.turnId), copy)) return true;
            pending.set(frame.turnId, null);
            return false;
          }
          if (pending.size >= 16) return false;
          pending.set(frame.turnId, copy);
          return true;
        }
      }
    } catch (error) {
      this.report('warn', 'observe_failed', undefined, undefined, error);
    }
    return false;
  }

  nativeDisconnected(connection) {
    if (connection !== this.nativeConnection || this.nativeClosed) return;
    this.nativeClosed = true;
    if (this.store.quarantined) return;
    try {
      for (const row of this.store.rows()) {
        if (row.producer === 'native' && row.eligibility === 'claimed' && !terminal(row)) this.markUnknown(taskId(row));
      }
    } catch (error) {
      this.report('warn', 'observe_failed', undefined, undefined, error);
    }
  }

  async startNative(id) {
    try {
      const original = this.store.nativeGet(id);
      if (!original || original.claimed || original.revoked) return;
      const inputs = await this.artifacts.download(original.dispatch, this.store.get(id));
      const operation = original.dispatch.payload.target.mode === 'bind_existing' ? 'resume' : 'create';
      const requested = original.dispatch.payload.target.threadId;
      if (!this.nativePermit(operation, id, original) || !this.nativeUpdate(id, (fact, row, tx) => {
        if (row.cancel || row.eligibility !== 'eligible' || fact.claimed ||
            (requested && tx.threadOwner(requested))) return false;
        fact.claimed = operation;
        fact.inputs = inputs;
        return true;
      })) return;
      const permit = this.nativePermit(operation, id, this.store.nativeGet(id));
      if (!permit || this.store.get(id).cancel) {
        this.markUnknown(id);
        return;
      }
      const reply = await this.nativeHost.openThread({ ...permit, dispatch: original.dispatch });
      if (!this.nativeCurrent() || reply?.connection !== this.nativeConnection ||
          (permit.threadId && reply.threadId !== permit.threadId)) throw new Error('native thread mapping mismatch');
      checkRef(reply.threadId);
      if (!this.nativeUpdate(id, (fact, _, tx) => {
        const owner = tx.threadOwner(reply.threadId);
        if (owner && owner !== id) return false;
        fact.threadId = reply.threadId;
        return true;
      })) throw new Error('native thread ownership conflict');

      if (!this.nativePermit('start', id, this.store.nativeGet(id)) || !this.nativeUpdate(id, (fact, row) => {
        if (row.cancel || fact.turnClaimed || this.closing) return false;
        fact.turnClaimed = true;
        return true;
      })) {
        this.markUnknown(id);
        return;
      }
      const turnPermit = this.nativePermit('start', id, this.store.nativeGet(id));
      if (!turnPermit || this.store.get(id).cancel) {
        this.markUnknown(id);
        return;
      }
      const pending = new Map();
      this.early.set(id, pending);
      const turn = await this.nativeHost.startTurn({ ...turnPermit, dispatch: original.dispatch, inputs });
      if (!this.nativeCurrent() || turn?.connection !== this.nativeConnection ||
          turn.threadId !== turnPermit.threadId) throw new Error('native turn mapping mismatch');
      checkRef(turn.turnId);
      this.nativeUpdate(id, (fact, row) => {
        fact.turnId = turn.turnId;
        fact.started = true;
        const early = pending.get(turn.turnId);
        if (early) this.applyTerminal(fact, row, early);
        return true;
      });
      this.scheduleNative(id, 'interrupt');
    } catch (error) {
      if (!this.store.quarantined) this.markUnknown(id);
      throw error;
    } finally {
      this.early.delete(id);
    }
  }

  async interruptNative(id) {
    const fact = this.store.nativeGet(id);
    const row = this.store.get(id);
    if (!fact?.threadId || !fact.turnId || fact.terminal || fact.interruptClaimed ||
        !row?.cancel || terminal(row)) return;
    const host = this.nativeHost;
    const registration = this.nativeRegistration;
    const permit = this.nativePermit('interrupt', id, fact);
    if (!permit || !this.nativeUpdate(id, (current, latest) => {
      if (this.closing || this.nativeHost !== host || this.nativeRegistration !== registration ||
          this.nativeConnection !== permit.connection || !this.nativeCurrent() || !latest.cancel || terminal(latest) ||
          current.interruptClaimed || current.threadId !== permit.threadId ||
          current.turnId !== permit.turnId) return false;
      current.interruptClaimed = true;
      return true;
    }, { deferCommitReport: true })) return;
    // A failed claim COMMIT prevents this interrupt. Once invoked, a throw or
    // missing ACK can follow a send. Keep the immutable claim in either case.
    const ack = await host.interrupt(permit);
    this.nativeUpdate(id, current => {
      if (ack?.connection !== permit.connection || !this.matchedFrame(ack, current) ||
          ack.accepted !== true) return false;
      current.interruptAcknowledged = true;
      return true;
    });
  }

  async reconcileNative(id) {
    const fact = this.store.nativeGet(id);
    if (!fact?.threadId || !fact.turnId || fact.terminal || !(fact.unknown || fact.started)) return;
    const permit = this.nativePermit('reconcile', id, fact);
    if (!permit || this.store.nativeGet(id).terminal) return;
    const frame = await this.nativeHost.reconcile(permit);
    if (this.store.quarantined || frame?.connection !== permit.connection || !this.matchedFrame(frame, fact)) return;
    this.nativeUpdate(id, (current, row) => this.applyTerminal(current, row, frame));
  }

  launchNative(kind, id, run, fromPoll) {
    const key = JSON.stringify([kind, id]);
    if (this.closing || this.store.quarantined || !this.nativeCurrent() || this.operations.has(key)) return;
    // Completion-triggered interrupts share the lane, leaving its last slot
    // available to the poll rotor as soon as enough existing work drains.
    const limit = kind === 'interrupt' && !fromPoll ? nativeCapacity.interrupt - 1 : nativeCapacity[kind];
    if (this.nativeCounts[kind] >= limit) return;
    const operation = Promise.resolve().then(() => {
      if (this.closing || this.store.quarantined || !this.nativeCurrent()) return;
      return run();
    }).catch(error => {
      this.report('warn', kind === 'start' ? 'start_failed' : 'observe_failed', undefined, undefined, error);
    }).finally(() => {
      this.operations.delete(key);
      this.nativeCounts[kind]--;
    });
    this.operations.set(key, operation);
    this.nativeCounts[kind]++;
    return operation;
  }

  scheduleNative(id, kind, polledRow) {
    if (this.closing || this.store.quarantined || !this.nativeCurrent()) return;
    const row = polledRow ?? this.store.get(id);
    if (kind === 'interrupt' && row.cancel && !terminal(row)) {
      const fact = this.store.nativeGet(id);
      if (fact?.turnId && !fact.interruptClaimed) {
        this.launchNative(kind, id, () => this.interruptNative(id), polledRow !== undefined);
      }
    } else if (kind === 'read' && canReconcile(row)) {
      this.launchNative(kind, id, () => this.reconcileNative(id));
    } else if (kind === 'start' && !row.cancel && row.eligibility === 'eligible') {
      this.launchNative(kind, id, () => this.startNative(id));
    }
  }

  scheduleNativePoll(rows) {
    if (!rows.length || this.closing || this.store.quarantined || !this.nativeCurrent()) return;
    // Store.rows is in insertion order. LocalExecution rows persist even when
    // eligibility changes, so task IDs anchor the scan over all native rows.
    // Each sweep fixes its tail: appends join the next sweep. With continuing
    // polls and finite host replies/drain, a sweep of N rows finishes within
    // N polls with a free slot in its lane. A stable candidate behind the cursor
    // or beyond the tail is reached in the next sweep. Skips use no slots.
    for (const kind of ['interrupt', 'read', 'start']) {
      if (this.nativeCounts[kind] >= nativeCapacity[kind]) continue;
      const rotor = this.nativeRotors[kind];
      let index = rotor ? rows.findIndex(row => taskId(row) === rotor.next) : 0;
      let end = rotor ? rows.findIndex(row => taskId(row) === rotor.tail) : rows.length - 1;
      if (index < 0 || index > end) {
        index = 0;
        end = rows.length - 1;
      }
      for (; index <= end && this.nativeCounts[kind] < nativeCapacity[kind]; index++) {
        this.scheduleNative(taskId(rows[index]), kind, rows[index]);
      }
      this.nativeRotors[kind] = index <= end
        ? { next: taskId(rows[index]), tail: taskId(rows[end]) }
        : undefined;
    }
  }

  report(level, name, message, row, error) {
    this.log(level, name, linkage(message, row, this.logScope), error);
  }

  transaction(fn) {
    const pending = [];
    const emit = (name, row, message = row.outbox.at(-1) ?? row.dispatch, level = 'info') => {
      pending.push([level, name, linkage(message, row, this.logScope)]);
    };
    const value = this.store.transaction(() => fn(emit));
    for (const entry of pending) this.log(...entry);
    return value;
  }

  ingest(messages) {
    let active;
    try {
      this.ingestBatch(messages, message => { active = message; });
    } catch (error) {
      this.report('warn', 'ingest_rejected', active, undefined, error);
      throw error;
    }
  }

  ingestBatch(messages, track) {
    for (const message of messages) {
      track(message);
      checkEnvelope(message);
      if (message.type !== 'dispatch' && message.type !== 'cancel_request') {
        throw new Error('invalid_request: unexpected poll message');
      }
      const payload = message.payload;
      if (payload.target.executor_id !== this.config.executorId || payload.target.agent_id !== this.config.agentId) {
        throw new Error('unauthorized: dispatch or cancel target');
      }
      if (message.type === 'dispatch' && contentHash(payload) !== payload.content_hash) {
        throw new Error('invalid_hash: dispatch');
      }
    }
    this.transaction(emit => {
      // A cancel in this batch can revoke a newly delivered dispatch.
      for (const message of messages.filter(message => message.type === 'dispatch')) {
        track(message);
        const payload = message.payload;
        const current = this.store.get(payload.task_id);
        if (current) {
          const original = current.dispatch.payload;
          if (original.content_hash !== payload.content_hash) throw new Error('hash_conflict: dispatch');
          if (original.idempotency_key === payload.idempotency_key && !isDeepStrictEqual(original, payload)) {
            throw new Error('conflict: dispatch replay');
          }
          emit('dispatch_replayed', current, message);
          continue;
        }
        const native = Boolean(this.nativeHost);
        const thread = native ? undefined : this.adapter.thread(payload);
        const row = {
          scope: this.scope, dispatch: message, thread, threadId: native ? undefined : payload.target.threadId,
          ...(native && { producer: 'native' }),
          eligibility: 'eligible', seq: 0, ack: 0, outbox: [], manifests: [], inputs: [],
        };
        event(row, 'accepted');
        this.store.save(row);
        if (native) this.store.nativeTransaction().save(payload.task_id, { dispatch: message });
        emit('dispatch_persisted', row, message);
        emit('status_accepted', row);
      }
      for (const message of messages.filter(message => message.type === 'cancel_request')) {
        track(message);
        const payload = message.payload;
        const row = this.store.get(payload.task_id);
        if (!row) throw new Error('conflict: cancel for unknown task');
        if (row.dispatch.payload.content_hash !== payload.content_hash) throw new Error('hash_conflict: cancel');
        if (!isDeepStrictEqual(row.dispatch.payload.target, payload.target)) throw new Error('conflict: cancel target');
        if (row.cancel?.payload.idempotency_key === payload.idempotency_key &&
            !isDeepStrictEqual(row.cancel.payload, payload)) throw new Error('conflict: cancel replay');
        emit(row.cancel ? 'cancel_replayed' : 'cancel_persisted', row, message);
        row.cancel ??= message;
        if (row.eligibility === 'eligible') {
          if (row.producer === 'native') {
            const tx = this.store.nativeTransaction();
            const fact = tx.get(payload.task_id);
            if (!fact || fact.claimed) throw new Error('native eligibility mismatch');
            this.store.save(row);
            tx.save(payload.task_id, { ...fact, revoked: true });
            emit('result_start_revoked', this.store.get(payload.task_id));
            continue;
          }
          revoke(row);
          emit('result_start_revoked', row);
        } else if (terminal(row) || row.native?.terminal) {
          emit('cancel_terminal', row, message);
        }
        this.store.save(row);
      }
    });
  }

  observe(id) {
    this.transaction(emit => {
      const row = this.store.get(id);
      if (row.producer === 'native' || row.eligibility !== 'claimed' || terminal(row)) return;
      const native = row.native;
      if (!native) {
        if (row.state !== 'unknown') {
          event(row, 'unknown', { error: { code: 'unknown_execution', message: 'No durable start evidence' } });
          this.store.save(row);
          emit('restart_unknown_no_auto_start', row, undefined, 'warn');
        } else if (this.reconnecting) {
          emit('restart_unknown_no_auto_start', row, row.dispatch, 'warn');
        }
        return;
      }
      if (native.threadId !== row.thread || (row.turnId && native.turnId !== row.turnId)) {
        throw new Error('native execution mapping mismatch');
      }
      if (row.state !== 'running') {
        row.threadId = native.threadId;
        row.turnId = native.turnId;
        event(row, 'running', { evidence: 'turn_started' });
        emit('status_running', row);
      }
      if (!native.terminal && row.cancel && !row.interruptRequested) {
        row.interruptRequested = true;
        emit('interrupt_requested', row, row.cancel);
      }
      this.store.save(row);
    });

    this.transaction(emit => {
      const row = this.store.get(id);
      if (row.producer === 'native') return;
      if (row.interruptRequested && row.native && !row.native.terminal && !terminal(row)) {
        row.native = this.adapter.interrupt(row.native, mapping(row));
        this.store.save(row);
        emit('interrupt_returned', row, row.cancel);
        if (row.native.terminal && row.native.terminal !== 'cancelled') {
          emit('interrupt_terminal_race', row, row.cancel);
        }
      } else if (row.interruptRequested && row.native?.terminal && !terminal(row)) {
        emit('interrupt_terminal_race', row, row.cancel);
      }
    });

    this.transaction(emit => {
      const row = this.store.get(id);
      const native = row.native;
      if (!native?.terminal || terminal(row)) return;
      if (native.threadId !== row.threadId || native.turnId !== row.turnId ||
          !Object.hasOwn(terminalStates, native.terminal)) throw new Error('invalid native terminal evidence');
      row.manifests = this.artifacts.stage(row.dispatch, row.inputs, native.outputs, row);
      result(row, native.terminal, {
        evidence: terminalStates[native.terminal],
        artifact_ids: row.manifests.map(manifest => manifest.payload.artifact_id),
        ...(native.terminal === 'failed' && { error: { code: 'turn_failed', message: 'Fake turn failed' } }),
      });
      this.store.save(row);
      emit('result_persisted', row);
    });
  }

  canClaim(row) {
    if (this.nativeHost || row.producer === 'native' || row.eligibility !== 'eligible') return false;
    const peers = this.store.rows().filter(peer => peer.producer !== 'native' && peer.thread === row.thread && !terminal(peer));
    return !peers.some(peer => peer.eligibility === 'claimed') &&
      taskId(peers.find(peer => peer.eligibility === 'eligible')) === taskId(row);
  }

  async start(row) {
    const id = taskId(row);
    if (!this.canClaim(row)) return;
    // An old eligible row can contain the original overlong generated thread.
    const legacyThread = row.dispatch.payload.target.mode !== 'bind_existing' &&
      Buffer.byteLength(row.thread) > 1024 && row.thread === `fake-thread:${id}`;
    const thread = legacyThread ? this.adapter.thread(row.dispatch.payload) : row.thread;
    checkRef(thread);
    checkRef(this.adapter.turn(row.dispatch.payload));
    const inputs = await this.artifacts.download(row.dispatch, row);
    const claimed = this.transaction(emit => {
      const current = this.store.get(id);
      if (!this.canClaim(current)) return false;
      if (legacyThread) current.thread = thread;
      current.inputs = inputs;
      current.eligibility = 'claimed';
      this.store.save(current);
      emit('start_claimed', current, current.dispatch);
      return true;
    });
    if (!claimed) {
      this.report('info', 'start_claim_race', row.dispatch, row);
      return;
    }
    this.transaction(emit => {
      const current = this.store.get(id);
      if (current.eligibility !== 'claimed' || current.state !== 'accepted' || current.native) return;
      if (!current.cancel) {
        current.native = this.adapter.start(current);
        emit('start_returned', current, current.dispatch);
      }
      this.store.save(current);
    });
    this.observe(id);
  }

  async send(id, message) {
    if (this.store.quarantined) throw new Error('SQLite handle quarantined');
    const ack = await this.transport.json('POST', '/v1/events', message);
    this.transaction(emit => {
      const row = this.store.get(id);
      const waterline = ack?.last_event_seq;
      const min = message.type === 'sync' ? message.payload.last_event_seq : message.payload.event_seq;
      if (!ack || Object.keys(ack).length !== 1 || !Number.isSafeInteger(waterline) ||
          waterline < min || waterline > row.seq) throw new Error('invalid event ack');
      row.ack = Math.max(row.ack, waterline);
      row.outbox = row.outbox.filter(event => event.payload.event_seq > row.ack);
      if (row.sync?.message_id === message.message_id) delete row.sync;
      this.store.save(row);
      emit('event_acknowledged', row, message);
    });
  }

  channel(id, run) {
    if (this.closing) return Promise.resolve();
    const previous = this.channels.get(id);
    const next = (previous ? previous.catch(() => {}) : Promise.resolve()).then(run).finally(() => {
      if (this.channels.get(id) === next) this.channels.delete(id);
    });
    this.channels.set(id, next);
    return next;
  }

  sync(id) {
    return this.channel(id, () => this.syncNow(id));
  }

  async syncNow(id) {
    const message = this.transaction(emit => {
      const row = this.store.get(id);
      if (!row.sync) {
        row.sync = envelope('sync', row.dispatch, {
          event_seq: row.seq, last_event_seq: row.ack, execution_state: row.state, ...mapping(row),
          ...(row.resultRef && { result_ref: row.resultRef }),
        });
        this.store.save(row);
      }
      emit('sync_queued', row, row.sync);
      return row.sync;
    });
    try {
      await this.send(id, message);
    } catch (error) {
      this.report(fatal(error) ? 'error' : 'warn', error?.status === 409 ? 'sync_conflict' : 'sync_failed',
        message, this.store.get(id), error);
      throw error;
    }
  }

  flush(id) {
    return this.channel(id, () => this.flushNow(id));
  }

  async flushNow(id) {
    if (this.store.get(id).sync) await this.syncNow(id);
    for (;;) {
      const row = this.store.get(id);
      const next = row.outbox[0];
      if (!next) return;
      this.report('info', 'outbox_send', next, row);
      try {
        if (next.type === 'result') {
          for (const manifest of row.manifests) await this.artifacts.publish(manifest, row);
        }
        await this.send(id, next);
      } catch (error) {
        this.report(fatal(error) ? 'error' : 'warn', fatal(error) ? 'outbox_failed' : 'outbox_retry', next, row, error);
        throw error;
      }
    }
  }

  cycle() {
    if (this.closing) return Promise.resolve();
    this.cycling ??= this.pollCycle().finally(() => { this.cycling = undefined; });
    return this.cycling;
  }

  async pollCycle() {
    try {
      if (this.store.quarantined) throw new Error('SQLite handle quarantined');
      const previous = this.store.rows();
      const query = new URLSearchParams({ executor_id: this.config.executorId, agent_id: this.config.agentId });
      this.report('info', 'poll_started');
      let poll;
      try {
        poll = await this.transport.json('GET', `/v1/poll?${query}`, undefined, { poll: true });
        if (!poll || Object.keys(poll).length !== 1 || !Array.isArray(poll.messages)) {
          throw new Error('invalid_request: invalid poll response');
        }
      } catch (error) {
        this.report(fatal(error) ? 'error' : 'warn', 'poll_failed', undefined, undefined, error);
        throw error;
      }
      this.report('info', 'poll_received');
      if (this.closing) return;
      this.ingest(poll.messages);
      this.scheduleNativePoll(this.store.rows().filter(row => row.producer === 'native'));
      for (const row of previous) {
        if (row.sync || (this.reconnecting && (!terminal(row) || row.outbox.length))) await this.sync(taskId(row));
      }
      let localFailure;
      const attempt = async (name, row, fn) => {
        try {
          await fn();
        } catch (error) {
          this.report(fatal(error) ? 'error' : 'warn', name, row.dispatch, row, error);
          if (fatal(error)) throw error;
          localFailure ??= error;
        }
      };
      for (const row of this.store.rows()) {
        if (!this.closing && row.producer !== 'native') await attempt('observe_failed', row, () => this.observe(taskId(row)));
      }
      for (const row of this.store.rows()) {
        if (!this.closing && row.producer !== 'native') await attempt('start_failed', row, () => this.start(row));
      }
      for (const row of this.store.rows()) await this.flush(taskId(row));
      if (localFailure) throw localFailure;
      this.reconnecting = false;
    } catch (error) {
      this.reconnecting = true;
      this.report(fatal(error) ? 'error' : 'warn', 'cycle_failed', undefined, undefined, error);
      throw error;
    }
  }
}

export { CollabDaemon } from './collab-daemon.mjs';
