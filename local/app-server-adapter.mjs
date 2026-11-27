import { parseCodexVersion } from './codex-capabilities.mjs';
import { isAbsolute } from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { contentHash } from '../contracts/hash.mjs';
import { AppServerTransport, NativeRpcError, jsonObject } from './app-server-transport.mjs';

// Candidate mapping only. Saved official docs 01M845P3X5TGDBX6APNYWF8F8F.txt
// (https://developers.openai.com/codex/app-server): 693–727, 983–1025,
// 1124–1144, 1410–1441, 1480–1500, 1576–1583, 1793–1796 and 511–519.
// Saved tag README 01M845NE9CF2SRQDZWET1T6NNW.txt:9–18 describes additional
// server requests (https://raw.githubusercontent.com/openai/codex/rust-v0.171.0/codex-rs/app-server/README.md).
// Field cross-reference: ../../next/app-server-adapter/README.md:13–23.
// No snapshot, version label or handshake response qualifies a live runtime.
export const methods = Object.freeze(['initialize', 'initialized', 'thread/start', 'thread/resume', 'turn/start',
  'turn/interrupt', 'thread/turns/list', 'turn/completed']);
const registrationFields = ['server', 'executorId', 'agentId', 'nativeEnvironmentId', 'endpoint', 'version'];
const terminalStates = { completed: 'succeeded', failed: 'failed', interrupted: 'cancelled' };
const operations = ['resume', 'create', 'start', 'interrupt', 'reconcile'];
const slotLimit = 16;
const permitLimit = 32;
const usedStreams = new WeakSet();

const ref = value => typeof value === 'string' && value.length > 0 && value.length <= 1024 &&
  value.isWellFormed() && Buffer.byteLength(value) <= 1024;
const statusOf = turn => typeof turn?.status === 'string' && Object.hasOwn(terminalStates, turn.status)
  ? terminalStates[turn.status] : undefined;
const denied = () => new NativeRpcError('native_evidence_unavailable', true);
const invalid = () => new NativeRpcError('native_mapping_unverified');

export const validVerifiedText = value => typeof value === 'string' && value.length <= 4096 &&
  value.isWellFormed() && value.trim().length > 0 && Buffer.byteLength(value) <= 4096;

function sameRegistration(supplied, expected) {
  return jsonObject(supplied) && registrationFields.every(key => supplied[key] === expected[key]);
}

// Trusted programmatic assembly supplies FOUR independent, synchronous bounded
// issuer/verifier pairs. issue(scope) returns an opaque object credential and
// verify(credential, scope) authenticates it against live external records,
// returning { issuer, scope, id, expiresAt, ...claims }. This exact frozen
// scope is a fresh challenge; id identifies the stable underlying grant/lease.
// Verification must reject revoked credentials and cannot be a shape check.
// Issuers are trusted code, not a caller-selectable list of credentials. No
// production issuers are implemented here; code cannot prove issuer truth.
//
// capability: { runtimeId, methods, readOnlyMethods, isolationProfile } for
// the exact streams/runtime/config, including effective tool/network policy,
// fresh native IDs, and the candidate message/field and response semantics.
// producerExit: { producerScope } certifies prior producer exit (or verified
// first ownership) AND current producer fencing for this registration.
// exclusion: { coverage, leaseId } attests enforced continuous exclusion of ALL
// other clients from before claim through release, including pending/unknown.
// For create, this covers the controlled endpoint (controlledEndpoint) and
// the fresh returned thread.
// authority: { dispatch, rights, mapping?, preparedInputs? }. dispatch is a
// trusted immutable dispatch PAYLOAD resolved by taskId, independent of wire.
// Rights for the mode and exact operation must cover cwd's real path, action
// scope, inputs and lifecycle. bindCreated additionally attests freshThreadId and
// authorizes binding it. A recovered mapping must come from a trusted durable
// task/turn association after producer fencing. For nonempty input artifacts,
// preparedInputs must attest the exact immutable staged inputs and approved
// visibility to the given runtime/workdir. The adapter sends only trusted text.
export class AppServerAdapter {
  settlesOnClose = true;
  #source;
  #registration;
  #connection;
  #readable;
  #writable;
  #providers;
  #controlled;
  #controlledCreateClaimed = false;
  #failure;
  #rpc;
  #runtimeId;
  #producerId;
  #ready = false;
  #closed = false;
  #subscriber;
  #permits = new Map();
  #slots = new Map();

  constructor({ connection, registration, providers, controlled } = {}) {
    this.#controlled = controlled;
    this.#source = registration;
    this.#registration = Object.freeze(Object.fromEntries(registrationFields.map(key => [key, registration?.[key]])));
    this.#connection = connection;
    this.#readable = connection?.readable;
    this.#writable = connection?.writable;
    this.#providers = Object.freeze({
      capability: providers?.capability, producerExit: providers?.producerExit,
      authority: providers?.authority, exclusion: providers?.exclusion,
    });
    Object.defineProperty(this, 'settlesOnClose', { writable: false, configurable: false });
  }

  get failure() { return this.#failure; }
  get connection() { return this.#connection; }
  get registration() { return this.#registration; }

  #receipt(kind, scope) {
    const provider = this.#providers[kind];
    const credential = provider.issue(scope);
    if (!jsonObject(credential)) throw denied();
    const receipt = provider.verify(credential, scope);
    if (!jsonObject(receipt) || receipt.issuer !== provider || receipt.scope !== scope ||
        !ref(receipt.id) || !Number.isSafeInteger(receipt.expiresAt) || receipt.expiresAt <= Date.now()) {
      throw denied();
    }
    return receipt;
  }

  #checkRuntime(scope) {
    if (this.#closed || !sameRegistration(this.#source, this.#registration) ||
        this.connection !== this.#connection || this.registration !== this.#registration ||
        this.#connection?.readable !== this.#readable || this.#connection?.writable !== this.#writable) throw denied();
    if (this.#controlled) {
      if (!this.#controlled.active()) throw denied();
      return [this.#controlled.expiresAt];
    }
    const capability = this.#receipt('capability', scope);
    const producer = this.#receipt('producerExit', scope);
    if (!ref(capability.runtimeId) || capability.isolationProfile !== 'restricted-read-only/never' ||
        !Array.isArray(capability.methods) || !methods.every(method => capability.methods.includes(method)) ||
        !Array.isArray(capability.readOnlyMethods) || !capability.readOnlyMethods.includes('thread/turns/list') ||
        producer.producerScope !== this.#registration.nativeEnvironmentId ||
        (this.#runtimeId !== undefined && capability.runtimeId !== this.#runtimeId) ||
        (this.#producerId !== undefined && producer.id !== this.#producerId)) throw denied();
    this.#runtimeId = capability.runtimeId;
    this.#producerId = producer.id;
    return [capability.expiresAt, producer.expiresAt];
  }

  #scope(context) {
    return Object.freeze({
      operation: context.operation, taskId: context.taskId, connection: this.#connection,
      registration: this.#registration, threadId: context.threadId, turnId: context.turnId,
    });
  }

  async initialize(limits) {
    try {
      const issuers = Object.values(this.#providers);
      if (this.#closed || this.#rpc || !this.#connection ||
          !registrationFields.every(key => ref(this.#registration[key])) || parseCodexVersion(this.#registration.version)?.version !== this.#registration.version ||
          (!this.#controlled && (issuers.some(issuer => !jsonObject(issuer) || typeof issuer.issue !== 'function' ||
            typeof issuer.verify !== 'function') ||
          new Set(issuers).size !== issuers.length ||
          new Set(issuers.map(issuer => issuer.verify)).size !== issuers.length)) ||
          usedStreams.has(this.#readable) || usedStreams.has(this.#writable)) throw denied();
      this.#checkRuntime(this.#scope({ operation: 'initialize' }));
    } catch {
      throw denied();
    }
    try {
      this.#rpc = new AppServerTransport({ readable: this.#readable, writable: this.#writable },
        (method, params) => this.#notification(method, params), () => this.#disconnect(), limits);
      usedStreams.add(this.#readable);
      usedStreams.add(this.#writable);
      const reply = await this.#rpc.request('initialize', {
        clientInfo: { name: 'connie', title: 'Connie', version: '1.0.0' },
      });
      if (!jsonObject(reply)) throw invalid();
      this.#controlled?.checkInitialize(reply);
      this.#checkHandshake('initialized');
      await this.#rpc.initialized();
      this.#checkHandshake('registered');
      this.#ready = true;
      return this;
    } catch (error) {
      this.#rpc?.close();
      throw error instanceof NativeRpcError || this.#controlled ? error : invalid();
    }
  }

  #checkHandshake(operation) {
    try {
      this.#checkRuntime(this.#scope({ operation }));
    } catch {
      throw new NativeRpcError('native_evidence_lost');
    }
  }

  #decision(context, slot = this.#slots.get(context.taskId)) {
    if (!this.#ready || !ref(context.taskId)) throw denied();
    const scope = this.#scope(context);
    const expiry = this.#checkRuntime(scope);
    if (this.#controlled) return this.#controlledDecision(scope, slot);
    const authority = this.#receipt('authority', scope);
    const exclusion = this.#receipt('exclusion', scope);
    const dispatch = authority.dispatch;
    const target = dispatch?.target;
    const workdir = dispatch?.constraints?.workdir;
    if (!target || dispatch.task_id !== scope.taskId || target.executor_id !== this.#registration.executorId ||
        target.agent_id !== this.#registration.agentId || !['bind_existing', 'create_managed'].includes(target.mode) ||
        !ref(workdir) || !isAbsolute(workdir) || workdir.includes('\0') ||
        typeof dispatch.instruction !== 'string' || !dispatch.instruction.isWellFormed() ||
        dispatch.instruction.length > 1024 * 1024 || !Array.isArray(dispatch.input_artifacts) ||
        !Array.isArray(dispatch.constraints.action_scope) || contentHash(dispatch) !== dispatch.content_hash ||
        exclusion.coverage !== 'all-external-clients' || !ref(exclusion.leaseId) ||
        !Array.isArray(authority.rights)) throw denied();

    const { operation, threadId, turnId } = scope;
    const binding = target.mode === 'bind_existing';
    const rights = binding ? ['readThread', 'resumeThread', 'writeTurn', 'cancelTurn']
      : ['createThread', 'manageLifecycle', 'readThread', 'writeTurn', 'cancelTurn'];
    if (![...rights, operation].every(right => authority.rights.includes(right)) ||
        (binding && (!ref(target.threadId) || threadId !== target.threadId)) ||
        (!binding && (target.threadId !== undefined || exclusion.controlledEndpoint !== this.#registration.endpoint)) ||
        (slot && (slot.grantId !== authority.id || slot.leaseId !== exclusion.leaseId ||
          !isDeepStrictEqual(slot.dispatch, dispatch)))) throw denied();

    if (operation === 'resume' || operation === 'create') {
      if (binding !== (operation === 'resume') || (!binding && threadId !== undefined) ||
          turnId !== undefined) throw denied();
    } else {
      if (!ref(threadId)) throw denied();
      if (operation === 'bindCreated') {
        if (binding || turnId !== undefined || !slot || slot.threadId !== undefined ||
            authority.freshThreadId !== threadId) throw denied();
      } else if (operation === 'start') {
        if (!slot || slot.threadId !== threadId || turnId !== undefined) throw denied();
      } else {
        const mapping = slot ?? authority.mapping;
        if (!ref(turnId) || mapping?.threadId !== threadId || mapping.turnId !== turnId) throw denied();
      }
    }
    const expiresAt = Math.min(authority.expiresAt, exclusion.expiresAt, ...expiry);
    if (expiresAt <= Date.now()) throw denied();
    return {
      dispatch, preparedInputs: authority.preparedInputs, grantId: authority.id, leaseId: exclusion.leaseId,
      expiresAt,
    };
  }

  #controlledDecision({ operation, taskId, threadId, turnId }, slot) {
    const { payload: dispatch } = this.#controlled.dispatch;
    if (taskId !== dispatch.task_id) throw denied();
    if (operation === 'create') {
      if (slot || threadId !== undefined || turnId !== undefined) throw denied();
    } else {
      if (!slot || slot.threadId !== threadId || !ref(threadId)) throw denied();
      if (operation === 'start') {
        if (turnId !== undefined || slot.turnId !== undefined) throw denied();
      } else if (!['interrupt', 'reconcile', 'observe'].includes(operation) ||
          !ref(turnId) || slot.turnId !== turnId) throw denied();
    }
    return { dispatch, expiresAt: this.#controlled.expiresAt };
  }

  authorize(context) {
    try {
      if (!operations.includes(context?.operation) || context.connection !== this.#connection ||
          !sameRegistration(context.registration, this.#registration)) return;
      const decision = this.#decision(context);
      const key = JSON.stringify([context.taskId, context.operation]);
      for (const [id, entry] of this.#permits) {
        if (entry.permitUntil <= Date.now()) this.#permits.delete(id);
      }
      if (!this.#permits.has(key) && this.#permits.size >= permitLimit) return;
      const proof = Object.freeze({
        userAuthorized: true, exclusive: true, connection: this.#connection,
        endpoint: this.#registration.endpoint, version: this.#registration.version,
        ...(context.operation === 'interrupt' && { interruptTurnId: context.turnId }),
      });
      this.#permits.set(key, { ...decision, scope: this.#scope(context), proof,
        permitUntil: Math.min(decision.expiresAt, Date.now() + 5000) });
      return proof;
    } catch { return undefined; }
  }

  #consume(operation, permit) {
    try {
      if (permit?.operation !== operation || permit.connection !== this.#connection ||
          !sameRegistration(permit.registration, this.#registration)) throw denied();
      const key = JSON.stringify([permit.taskId, operation]);
      const entry = this.#permits.get(key);
      if (!entry || entry.proof !== permit.proof || entry.permitUntil <= Date.now()) throw denied();
      this.#permits.delete(key);
      if (!isDeepStrictEqual(entry.scope, this.#scope(permit))) throw denied();
      entry.slot = this.#slots.get(permit.taskId);
      if (operation === 'interrupt' && entry.slot?.evidence?.terminal) throw denied();
      this.#refresh(entry);
      return entry;
    } catch { throw denied(); }
  }

  #refresh(entry, maybeSent = false) {
    try {
      if (entry.expiresAt <= Date.now()) throw denied();
      // Controlled create rechecks the original permit after reserving its
      // slot. The reservation itself is neither a new permit nor a mapping.
      const slot = this.#controlled && entry.scope.operation === 'create' ? null : entry.slot;
      const current = this.#decision(entry.scope, slot);
      if (current.grantId !== entry.grantId || current.leaseId !== entry.leaseId ||
          !isDeepStrictEqual(current.dispatch, entry.dispatch) ||
          !isDeepStrictEqual(current.preparedInputs, entry.preparedInputs)) throw denied();
      return current;
    } catch {
      if (maybeSent) {
        this.#rpc?.close();
        throw new NativeRpcError('native_evidence_lost');
      }
      throw denied();
    }
  }

  #checkDispatch(entry, dispatch) {
    if (dispatch?.type !== 'dispatch' || !isDeepStrictEqual(dispatch.payload, entry.dispatch) ||
        (this.#controlled && !isDeepStrictEqual(dispatch, this.#controlled.dispatch))) throw denied();
  }

  #ownsThread(threadId, taskId) {
    return [...this.#slots].some(([id, slot]) => id !== taskId && slot.threadId === threadId);
  }

  async openThread(permit) {
    if (!['resume', 'create'].includes(permit?.operation)) throw denied();
    const entry = this.#consume(permit.operation, permit);
    this.#checkDispatch(entry, permit.dispatch);
    const { operation, taskId, threadId } = entry.scope;
    if (this.#controlledCreateClaimed || this.#slots.has(taskId) || this.#slots.size >= slotLimit ||
        (threadId && this.#ownsThread(threadId, taskId))) throw denied();
    if (this.#controlled) this.#controlledCreateClaimed = true;
    const slot = { dispatch: entry.dispatch, leaseId: entry.leaseId, grantId: entry.grantId, threadId };
    this.#slots.set(taskId, slot);
    try {
      const reply = operation === 'resume'
        ? await this.#rpc.request('thread/resume', { threadId, excludeTurns: true })
        : await this.#rpc.request('thread/start', { cwd: entry.dispatch.constraints.workdir, approvalPolicy: 'never' });
      this.#refresh(entry, true);
      const actual = reply?.thread?.id;
      if (!ref(actual) || reply.thread.ephemeral === true || (threadId && actual !== threadId) ||
          this.#ownsThread(actual, taskId)) throw invalid();
      if (this.#controlled) {
        this.#controlled.checkThread(reply);
      } else if (operation === 'create') {
        try {
          this.#decision({ operation: 'bindCreated', taskId, threadId: actual }, slot);
        } catch { throw invalid(); }
      }
      slot.threadId = actual;
      return { connection: this.#connection, threadId: actual };
    } catch (error) {
      if (this.#controlled && !(error instanceof NativeRpcError && error.beforeWrite)) {
        this.#stop(error.code ?? error.message);
      }
      // A possible send retains the claim.
      if (error instanceof NativeRpcError && error.beforeWrite) this.#slots.delete(taskId);
      throw error;
    }
  }

  async startTurn(permit) {
    const entry = this.#consume('start', permit);
    this.#checkDispatch(entry, permit.dispatch);
    const { taskId, threadId } = entry.scope;
    const { constraints, instruction, input_artifacts: inputs } = entry.dispatch;
    const slot = this.#slots.get(taskId);
    if (slot.startClaimed) throw denied();
    const prepared = entry.preparedInputs ?? [];
    if (!Array.isArray(prepared) || !prepared.every(jsonObject) ||
        !isDeepStrictEqual(permit.inputs, prepared) ||
        !isDeepStrictEqual(prepared.map(({ artifact_id, hash }) => [artifact_id, hash]),
          [...new Map(inputs.map(({ artifact_id, hash }) => [artifact_id, hash]))])) throw denied();
    slot.startClaimed = true;
    slot.early = new Map();
    slot.earlyCount = 0;
    try {
      const reply = await this.#rpc.request('turn/start', {
        threadId, input: [{ type: 'text', text: instruction, ...(this.#controlled && { text_elements: [] }) }],
        ...(!this.#controlled && { cwd: constraints.workdir, approvalPolicy: 'never',
          sandboxPolicy: { type: 'readOnly', access: { type: 'restricted', readableRoots: [constraints.workdir] } } }),
      });
      this.#refresh(entry, true);
      const turn = reply?.turn;
      const early = slot.early.get(turn?.id);
      if (!ref(turn?.id) || (turn.status !== 'inProgress' &&
          (!statusOf(turn) || early?.terminal !== statusOf(turn))) ||
          (Object.hasOwn(reply, 'threadId') && reply.threadId !== threadId) ||
          (Object.hasOwn(turn, 'threadId') && turn.threadId !== threadId)) throw invalid();
      slot.turnId = turn.id;
      slot.evidence = early ?? {};
      if (this.#conflicting(slot.evidence)) {
        this.#stop('native_output_conflict');
        throw invalid();
      }
      // A frame confirmed by the RPC reply can arrive before the daemon has
      // persisted the returned mapping. Its early buffer bridges that gap.
      if (slot.evidence.terminal) {
        slot.delivery = setImmediate(() => {
          slot.delivery = undefined;
          this.#deliver(taskId, slot);
        });
      }
      return { connection: this.#connection, threadId, turnId: turn.id, status: turn.status };
    } catch (error) {
      if (error instanceof NativeRpcError && error.beforeWrite) slot.startClaimed = false;
      else if (this.#controlled) this.#stop(error.code ?? error.message);
      throw error;
    } finally {
      slot.early = undefined;
    }
  }

  async interrupt(permit) {
    const entry = this.#consume('interrupt', permit);
    const { threadId, turnId } = entry.scope;
    const reply = await this.#rpc.request('turn/interrupt', { threadId, turnId });
    this.#refresh(entry, true);
    if (!jsonObject(reply) || Object.keys(reply).length !== 0) throw invalid();
    return { connection: this.#connection, threadId, turnId, accepted: true };
  }

  async reconcile(permit) {
    const entry = this.#consume('reconcile', permit);
    const { taskId, threadId, turnId } = entry.scope;
    const cursors = new Set();
    let cursor;
    for (let page = 0; page < 4; page++) {
      const reply = await this.#rpc.request('thread/turns/list', {
        threadId, limit: 16, sortDirection: 'desc', itemsView: 'notLoaded', ...(cursor && { cursor }),
      });
      this.#refresh(entry, true);
      if (!Array.isArray(reply?.data) || reply.data.length > 16 ||
          (Object.hasOwn(reply, 'threadId') && reply.threadId !== threadId)) throw invalid();
      const exact = reply.data.filter(turn => turn?.id === turnId);
      if (exact.length > 1) throw invalid();
      if (exact.length) {
        if (Object.hasOwn(exact[0], 'threadId') && exact[0].threadId !== threadId) throw invalid();
        const terminal = statusOf(exact[0]);
        if (!terminal) return;
        const slot = this.#slots.get(taskId);
        const observed = slot?.evidence;
        if (observed?.terminal && observed.terminal !== terminal) return;
        if (observed && this.#conflicting(observed)) return;
        if (terminal === 'succeeded' && !observed?.text) return;
        const frame = this.#frame(threadId, turnId, terminal, observed?.text);
        this.#controlled?.capture?.(frame);
        if (slot) {
          clearImmediate(slot.delivery);
          this.#slots.delete(taskId);
        }
        return frame;
      }
      cursor = reply.nextCursor;
      if (!ref(cursor) || cursors.has(cursor)) return;
      cursors.add(cursor);
    }
  }

  #frame(threadId, turnId, terminal, text) {
    return Object.freeze({ connection: this.#connection, threadId, turnId, terminal,
      ...(terminal === 'succeeded' && { verifiedText: text }) });
  }

  #stop(code) {
    this.#failure ??= code;
    this.#rpc?.close();
  }

  #conflicting(observed) {
    return observed.conflict || (observed.terminal === 'succeeded' && observed.textConflict);
  }

  #notification(method, params) {
    const item = params?.item;
    if (this.#controlled && (
      ((method === 'item/started' || method === 'item/completed') &&
        !['userMessage', 'agentMessage', 'reasoning', 'plan'].includes(item?.type)) ||
      /commandExecution|fileChange|toolCall|webSearch|imageGeneration/i.test(method)
    )) {
      this.#stop('unexpected_native_tool_activity');
      return;
    }
    if (!this.#ready) return;
    const terminal = method === 'turn/completed' ? statusOf(params?.turn) : undefined;
    const message = method === 'item/completed' && item?.type === 'agentMessage' && item.phase !== 'commentary';
    if (!terminal && !message) return;
    const threadId = params?.threadId;
    const turnId = terminal ? params?.turn?.id : params?.turnId;
    if (!ref(threadId) || !ref(turnId)) return;
    for (const [taskId, slot] of this.#slots) {
      if (slot.threadId !== threadId || slot.delivered) continue;
      let observed;
      if (slot.turnId === turnId) {
        observed = slot.evidence;
      } else if (!slot.turnId && slot.early) {
        if (++slot.earlyCount > 32) {
          this.#stop('native_early_limit');
          return;
        }
        if (!slot.early.has(turnId)) {
          // The reply has yet to identify the turn. Keep existing candidates
          // and ignore excess IDs while still counting every early frame.
          if (slot.early.size >= 8) return;
          slot.early.set(turnId, {});
        }
        observed = slot.early.get(turnId);
      } else {
        continue;
      }
      if (terminal) {
        observed.conflict ||= Boolean(observed.terminal && observed.terminal !== terminal);
        observed.terminal ??= terminal;
      } else if (!ref(item.id) || !validVerifiedText(item.text) ||
          (item.phase != null && item.phase !== 'final_answer') ||
          (observed.itemId && (observed.itemId !== item.id || observed.text !== item.text ||
            observed.phase !== item.phase))) {
        observed.textConflict = true;
      } else {
        observed.itemId = item.id;
        observed.text = item.text;
        observed.phase = item.phase;
      }
      if (slot.turnId && this.#conflicting(observed)) this.#stop('native_output_conflict');
      else if (slot.turnId && !slot.delivery) {
        slot.delivery = setImmediate(() => {
          slot.delivery = undefined;
          this.#deliver(taskId, slot);
        });
      }
      return;
    }
  }

  #deliver(taskId, slot) {
    const { threadId, turnId, evidence } = slot;
    if (!this.#subscriber || slot.delivered || this.#slots.get(taskId) !== slot ||
        !evidence?.terminal || (evidence.terminal === 'succeeded' && !evidence.text)) return;
    try {
      this.#decision({ operation: 'observe', taskId, threadId, turnId }, slot);
      const frame = this.#frame(threadId, turnId, evidence.terminal, evidence.text);
      this.#controlled?.capture?.(frame);
      slot.delivered = this.#subscriber.frame(frame) === true;
      if (slot.delivered) this.#slots.delete(taskId);
    } catch { /* An unaccepted observation is left for authorized reconciliation. */ }
  }

  subscribe(frame, disconnect) {
    // The daemon's callbacks are synchronous. An accepted frame returns true.
    if (!this.#ready || this.#closed || this.#subscriber ||
        typeof frame !== 'function' || typeof disconnect !== 'function') throw denied();
    const subscriber = { frame, disconnect };
    this.#subscriber = subscriber;
    return () => {
      if (this.#subscriber === subscriber) this.#subscriber = undefined;
    };
  }

  #disconnect() {
    if (this.#closed) return;
    this.#closed = true;
    this.#ready = false;
    const subscriber = this.#subscriber;
    this.#subscriber = undefined;
    this.#permits.clear();
    for (const slot of this.#slots.values()) clearImmediate(slot.delivery);
    this.#slots.clear();
    this.#controlled?.onDisconnect();
    try { subscriber?.disconnect(this.#connection); } catch { /* Subscriber is already detached. */ }
  }

  async closeAndDrain() {
    // Explicit shutdown suppresses both callbacks. Do not wait for remote I/O
    // or an injected stream's destroy callback to settle local operations.
    this.#subscriber = undefined;
    this.#rpc?.close();
    this.#disconnect();
    await new Promise(resolve => setImmediate(resolve));
  }
}
