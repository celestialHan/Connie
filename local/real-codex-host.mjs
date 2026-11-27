import { randomUUID } from 'node:crypto';
import { createServer } from 'node:net';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { opendir, rm } from 'node:fs/promises';
import { codexCommand, isolatedCodexEnv, probeCodex, safeCodexHome } from './codex-capabilities.mjs';
import { execPolicy, executeTurn, nativeMethods, nativeTerminal, openNative } from './codex-native.mjs';
import { terminalLauncher } from './codex-terminal.mjs';
import { callConnieTool, reportConnieResult, toolSpecs } from './codex-host-tools.mjs';
import { directory } from './manage-files.mjs';
import { notReady, scopedPath } from './daemon-control.mjs';

const unsupported = { state: 'unsupported' };
const publicId = value => typeof value === 'string' && /^[\w-]{1,100}$/.test(value);
const label = (session, text) => session.send?.(text);
const routerInstructions = 'You are the Connie Router. Use only Connie coordination tools. Read the collaboration log and workers, request user approval for new workers, dispatch within the space, and respond to messages by ID.';
const execInstructions = routerInstructions +
  ' Reply with a single JSON object { "operation": TOOL_NAME, "arguments": {...} } or {"operation":"none"}. Tools: ' +
  JSON.stringify(toolSpecs('router'));
const workerInstructions = 'You are a Connie Worker. Work only within the supplied task scope. Use the workspace list tool to inspect the approved directory. Call report with a short result summary before ending a delegated turn.';

function evidence(turn) {
  return { session_id: turn.session.id, turn_id: turn.id, task_id: turn.task.task_id, claim_id: turn.task.claim_id };
}

function verifyReceipt(session_id, work_id, turn_id) {
  return { session_id, work_id, input_id: work_id, turn_id, verified: true, state: 'delivered', receipt_id: randomUUID() };
}

export class RealHost {
  sessions = new Map();
  claims = new Map();
  launches = new Map();
  offers = new Map();
  pendingLaunches = new Set();
  pendingResults = new Map();
  closing = false;

  constructor(options) { Object.assign(this, options); }
  restorePendingResults(store, refresh) {
    this.store = store;
    for (const record of store.pendingHostResults()) {
      const { task_id, claim_id, session_id, turn_id, state, verified, summary } = record;
      const queue = store.get('CollabQueue', task_id);
      if (!verified || queue?.claim_id !== claim_id || queue.session_id !== session_id ||
          (queue.turn_id && queue.turn_id !== turn_id)) continue;
      const session = { origin: this.origin, roleHome: this.workerHome, space: queue.space_id };
      const turn = { session, summary, task: { refresh: () => refresh(queue) } };
      const result = { task_id, claim_id, session_id, turn_id, state, verified };
      this.pendingResults.set(claim_id, { turn, result, record, attempts: 0 });
    }
  }

  read(key) { return this.store.get('CollabHost', key); }
  save(key, data) { this.store.save('CollabHost', key, data); }

  get(id, role) {
    const session = this.sessions.get(id);
    if (this.closing || session?.closed || !session || role && session.role !== role) throw notReady();
    return session;
  }

  async native(session, nativeId) {
    session.native = await openNative({ probe: session.probe, home: session.home, cwd: session.nativeCwd ?? session.cwd, env: this.env,
      frame: (method, value) => this.notification(session, method, value),
      request: (method, value) => this.request(session, method, value),
      disconnected: () => {
        session.closed = true;
        clearTimeout(session.active?.deadline);
        session.socket?.destroy();
      },
    });
    session.thread = await session.native.thread({
      nativeId, tools: toolSpecs(session.role),
      instruction: session.role === 'router' ? routerInstructions : workerInstructions,
    });
  }

  async request(session, method, value) {
    if (method !== 'item/tool/call' || session.closed || value?.threadId !== session.thread || !publicId(value.turnId) ||
        !publicId(value.callId) || !session.active || session.active.interrupt ||
        session.active.id && session.active.id !== value.turnId) throw notReady();
    const turn = session.active;
    turn.id ??= value.turnId;
    if (session.role === 'worker' && value.tool === 'workspace_list') {
      const cwd = await scopedPath(session.cwd, turn.task?.scope ?? session.scope, this.workspaceScope);
      const sample = [];
      let file_count = 0;
      for await (const entry of await opendir(cwd)) {
        if (!entry.isFile()) continue;
        file_count++;
        if (sample.length < 100) sample.push(entry.name);
      }
      return { success: true, contentItems: [{ type: 'inputText', text: JSON.stringify({ file_count, sample }) }] };
    }
    return callConnieTool(session, turn, value.tool, value.arguments, value.callId);
  }

  notification(session, method, value) {
    const turn = session.active;
    if (!turn || value?.threadId !== session.thread) return;
    const id = value.turn?.id ?? value.turnId;
    if (!publicId(id) || turn.id && id !== turn.id) return;
    turn.id ??= id;
    if (method === 'item/agentMessage/delta') label(session, String(value.delta ?? '').slice(0, 4000));
    if (method === 'turn/completed' && nativeTerminal(value.turn)) {
      turn.terminal = nativeTerminal(value.turn);
      if (turn.confirmed) this.finish(session, turn);
    }
  }

  finish(session, turn) {
    if (turn.closed || session.active !== turn) return;
    turn.closed = true;
    clearTimeout(turn.deadline);
    if (turn.task) {
      const result = { ...evidence(turn), verified: true, state: turn.terminal };
      const record = { ...result, native_thread_id: session.thread,
        host_instance_id: session.instance, host_pid: session.native.pid,
        ...(turn.summary && { summary: turn.summary, report_state: 'pending' }) };
      this.save('task:' + turn.task.claim_id, record);
      if (turn.summary) this.pendingResults.set(turn.task.claim_id, { turn, result, record, attempts: 0 });
    }
    session.active = undefined;
    if (session.mode === 'taking_over') session.mode = 'human';
    label(session, 'Codex turn ' + turn.terminal + ' · ' + session.mode);
  }

  async startRouter(spec) {
    if (!this.routerReady || this.sessions.has(spec.session_id) || this.read('router-claim:' + spec.claim_id)) throw notReady();
    const session = { id: spec.session_id ?? randomUUID(), claim: spec.claim_id, space: spec.space_id, cwd: spec.cwd,
      home: spec.env.CODEX_HOME, origin: spec.env.CONNIE_SERVER, scope: JSON.parse(spec.env.CONNIE_SESSION).scope,
      roleHome: spec.env.CONNIE_ROLE_HOME, role: 'router', mode: 'delegate', probe: this.routerProbe,
      auth: { refresh: spec.refresh }, queue: [], instance: randomUUID() };
    const prior = this.read('router-session:' + session.id);
    if (prior && (prior.space !== session.space || prior.backend !== this.backend || prior.state !== 'stopped')) throw notReady();
    this.save('router-claim:' + session.claim, { session_id: session.id, state: 'starting' });
    this.sessions.set(session.id, session);
    this.claims.set(session.claim, session);
    try {
      if (this.backend === 'app-server') await this.native(session, prior?.thread);
      else {
        session.thread = prior?.thread;
        const turn = await this.execTurn(session, execInstructions + '. Read the space goal and coordinate the requested work.');
        const started = await Promise.race([turn.started, delay(9500, false)]);
        if (!started) {
          await session.exec.stop();
          throw notReady();
        }
      }
      this.saveRouter(session, 'running');
      return { claim_id: session.claim, session_id: session.id };
    } catch (error) {
      session.closed = true;
      await session.native?.close();
      throw error;
    }
  }

  saveRouter(session, state) {
    const proof = { claim_id: session.claim, session_id: session.id, owned: true, verified: true, state };
    this.store.transaction(() => {
      this.save('router-claim:' + session.claim, proof);
      this.save('router-session:' + session.id, { state, thread: session.thread, space: session.space,
        backend: this.backend, host_instance_id: session.instance, host_pid: session.native?.pid ?? session.exec?.child.pid });
    });
    return proof;
  }

  routerProof(claim) {
    const session = this.claims.get(claim);
    if (session && !session.closed && (session.native || this.backend === 'exec')) return { claim_id: claim, session_id: session.id, owned: true, verified: true, state: 'running' };
    const prior = this.read('router-claim:' + claim);
    if (prior?.state === 'stopped') return prior;
  }

  async stopRouter(claim) {
    const session = this.claims.get(claim);
    if (!session) return;
    const known = !session.closed && !session.pending;
    session.closed = true;
    session.queue.length = 0;
    clearTimeout(session.active?.deadline);
    await session.native?.close();
    await session.exec?.stop();
    if (known) this.saveRouter(session, 'stopped');
    this.claims.delete(claim);
    this.sessions.delete(session.id);
  }

  async turn(session, text, task) {
    if (session.active || session.closed || session.pending) throw notReady();
    const turn = { session, task };
    session.active = turn;
    try {
      const value = await session.native.turn(session.thread, text);
      if (!publicId(value.id) || turn.id && value.id !== turn.id) throw notReady();
      turn.id = value.id;
      turn.confirmed = true;
      if (turn.terminal) this.finish(session, turn);
      else {
        turn.deadline = setTimeout(async () => {
          try { await this.interrupt({ session_id: session.id, turn_id: turn.id }); }
          catch { await session.native.close(); }
        }, 10 * 60_000);
        turn.deadline.unref();
      }
      return turn;
    } catch (error) {
      // An ambiguous write permanently fences this session.
      session.closed = true;
      await session.native.close();
      throw error;
    }
  }

  async execTurn(session, text) {
    if (!await safeCodexHome(session.home, this.env.HOME)) throw notReady();
    if (session.active || session.closed) throw notReady();
    const turn = { session };
    const started = Promise.withResolvers();
    turn.started = started.promise;
    session.active = turn;
    let proc;
    try {
      proc = executeTurn({ probe: session.probe, home: session.home, cwd: session.nativeCwd ?? session.cwd, env: this.env,
          thread: session.thread, text, frame: frame => {
            if (frame.type === 'thread.started') {
              if (!publicId(frame.thread_id) || (session.thread && session.thread !== frame.thread_id)) {
                session.closed = true;
                void proc.stop();
                return;
              }
              session.thread = frame.thread_id;
              turn.threadMatched = true;
              this.saveRouter(session, 'running');
            } else if (frame.type === 'turn.started' && turn.threadMatched) {
              turn.id = randomUUID();
              turn.confirmed = true;
              started.resolve(true);
            } else if (frame.type === 'turn.completed' || frame.type === 'turn.failed') {
              turn.terminal = frame.type === 'turn.completed' ? 'succeeded' : 'failed';
            } else if (frame.type === 'item.completed' && frame.item?.type === 'agent_message') {
              turn.answer = frame.item.text;
            }
          },
      });
    } catch (error) {
      session.closed = true;
      session.active = undefined;
      throw error;
    }
    session.exec = proc;
    const timeout = setTimeout(() => void proc.stop(), 10 * 60_000);
    void proc.closed.then(({ code }) => {
      clearTimeout(timeout);
      started.resolve(false);
      if (session.closed) return;
      if (!turn.confirmed || !turn.terminal || code !== 0) {
        session.closed = true;
        return;
      }
      // Process tool output on a daemon tick, after the initial claim's
      // started event has had a chance to reach Server.
      turn.execCompleted = true;
    }).catch(() => { session.closed = true; });
    return turn;
  }

  async finishExec(session) {
    const turn = session.active;
    if (!turn?.execCompleted) return;
    let result;
    try {
      const action = JSON.parse(turn.answer);
      if (action?.operation && action.operation !== 'none' && (session.execSteps ?? 0) < 8) {
        result = await callConnieTool(session, turn, action.operation, action.arguments, 'exec');
      }
    } catch { /* Invalid or untrusted text is never executed. */ }
    this.finish(session, turn);
    if (result && !session.closed && !session.finishRequested) {
      session.execSteps = (session.execSteps ?? 0) + 1;
      await this.execTurn(session, 'Connie tool response: ' + JSON.stringify(result));
    }
  }

  canDeliver(id) {
    const session = this.sessions.get(id);
    return !session || session.closed || session.queue.length < 32 &&
      (session.role === 'router' || session.mode === 'delegate' && !session.reservation);
  }

  deliver(id, item) {
    if (!item?.work_id) return unsupported;
    const session = this.sessions.get(id);
    if (!session || session.closed || this.closing) return { state: 'failed' };
    if (item.claim_id && session.claim !== item.claim_id || session.space !== item.space_id ||
        session.role === 'worker' && (session.mode !== 'delegate' || session.reservation)) return unsupported;
    const receipt = this.read('delivery:' + item.work_id);
    if (receipt) return receipt.session_id === id && receipt.verified ? receipt : undefined;
    if (session.queue.length >= 32) return unsupported;
    const itemText = JSON.stringify({ kind: item.kind, message_id: item.message_id, delivery_id: item.work_id,
      task_id: item.task_id, item_id: item.item_id ?? (item.kind === 'question' ? item.work_id : undefined), reply_to: item.reply_to, text: item.text ?? item.instruction ??
        (item.kind === 'wake' ? 'Read the collaboration log and current space goal. Coordinate the requested work.' : undefined) });
    this.save('delivery:' + item.work_id, { session_id: id, work_id: item.work_id, state: 'dispatching' });
    session.queue.push({ id: item.work_id, text: itemText });
    return undefined;
  }

  async pump() {
    let attempts = 0;
    for (const [claim, pending] of this.pendingResults) {
      if (pending.nextAttempt > Date.now()) continue;
      if (attempts++ === 4) break;
      let reported = false;
      try { reported = await reportConnieResult(pending.turn.session, pending.turn, pending.result); }
      catch { /* The stable request can be retried after transport or epoch failure. */ }
      if (reported) {
        this.save('task:' + claim, { ...pending.record, report_state: 'accepted' });
        this.pendingResults.delete(claim);
      } else {
        pending.nextAttempt = Date.now() + 500 * 2 ** Math.min(++pending.attempts, 6);
      }
    }
    for (const session of this.sessions.values()) {
      if (session.role === 'router' && this.backend === 'exec' && !session.closed) await this.finishExec(session);
      if (session.finishRequested && !session.active) {
        await this.stopRouter(session.claim);
        continue;
      }
    }
    for (const session of this.sessions.values()) {
      if (session.closed || session.active || session.pending || session.reservation || session.mode !== 'delegate') continue;
      const item = session.queue.shift();
      if (!item) continue;
      try {
        if (session.role === 'router' && this.backend === 'exec') {
          session.execSteps = 0;
          const turn = await this.execTurn(session, execInstructions + '. Input: ' + item.text);
          turn.started.then(started => {
            if (started) this.save('delivery:' + item.id, verifyReceipt(session.id, item.id, turn.id));
          }).catch(() => {});
        } else {
          const turn = await this.turn(session, item.text);
          this.save('delivery:' + item.id, verifyReceipt(session.id, item.id, turn.id));
        }
      } catch { /* The dispatch intent remains unknown after an uncertain write. */ }
    }
  }

  reconcileInput(session, work, turn) {
    const record = this.read('delivery:' + work);
    if (record?.verified && record.session_id === session && (!turn || record.turn_id === turn)) return record;
  }

  async steer(id, turn, text, work) {
    const session = this.get(id);
    const active = session.active;
    if (session.role === 'router' && this.backend === 'exec') return unsupported;
    if (active?.id !== turn || active.interrupt) return false;
    const record = this.read('delivery:' + work);
    if (record) return this.reconcileInput(id, work, turn);
    this.save('delivery:' + work, { session_id: id, work_id: work, state: 'dispatching' });
    try { await session.native.steer(session.thread, turn, text); }
    catch (error) {
      if (error.code === 'HOST_REJECTED') {
        this.save('delivery:' + work, { session_id: id, work_id: work, turn_id: turn, verified: true, state: 'failed' });
      }
      throw error;
    }
    const receipt = verifyReceipt(id, work, turn);
    this.save('delivery:' + work, receipt);
    return receipt;
  }

  inspectWorker(id) {
    const s = this.sessions.get(id);
    if (s?.role !== 'worker' || s.closed || !s.socket || s.socket.destroyed || !s.thread) return;
    return { session_id: id, attach_mode: 'controlled', cwd: s.cwd, lease: s.lease, attach_proof: s.proof, identity_verified: true,
      authorized: true, visible: true, intervenable: true, exclusive: true,
      input_busy: s.mode !== 'delegate' || Boolean(s.reservation || s.pending),
      user_turn: Boolean(s.active) };
  }

  async startWorkerTurn(id, lease, task) {
    if (task.execution_mode === 'cooperative') throw notReady();
    const s = this.get(id, 'worker');
    await scopedPath(s.cwd, task.scope, this.workspaceScope);
    if (s.lease !== lease || s.mode !== 'delegate' || s.reservation !== task.task_id ||
        this.read('task:' + task.claim_id)) throw notReady();
    this.save('task:' + task.claim_id, { state: 'starting', session_id: id, task_id: task.task_id });
    const turn = await this.turn(s, JSON.stringify({ task_id: task.task_id, instruction: task.instruction, scope: task.scope }), {
      task_id: task.task_id, claim_id: task.claim_id, scope: task.scope, refresh: task.refresh,
    });
    const binding = evidence(turn);
    if (!turn.closed) {
      this.save('task:' + task.claim_id, { ...binding, state: 'running',
        native_thread_id: s.thread, host_instance_id: s.instance, host_pid: s.native.pid });
    }
    return binding;
  }

  async interrupt(binding) {
    const s = this.get(binding.session_id);
    const turn = s.active;
    if (!turn || turn.id !== binding.turn_id || binding.claim_id && turn.task?.claim_id !== binding.claim_id ||
        binding.task_id && turn.task?.task_id !== binding.task_id) throw notReady();
    if (turn.interrupt) return;
    turn.interrupt = true;
    clearTimeout(turn.deadline);
    if (s.native) {
      turn.deadline = setTimeout(() => void s.native.close(), 8000);
      turn.deadline.unref();
      await s.native.interrupt(s.thread, turn.id);
    } else await s.exec.stop();
  }

  async available(spec) {
    if (!this.workerReady || this.closing || this.pendingLaunches.size >= 3 || this.sessions.size >= 24) return false;
    try { return await scopedPath(spec.cwd, this.workspaceScope) === spec.cwd; }
    catch { return false; }
  }

  async launch(spec) {
    if (!await this.available(spec) || !publicId(spec.launch_id) || this.launches.has(spec.launch_id)) {
      throw Object.assign(notReady(), { notStarted: true });
    }
    const id = randomUUID();
    const s = { id, launch: spec.launch_id, cwd: spec.cwd, role: 'worker', mode: 'human', probe: this.workerProbe,
      nativeCwd: this.nativeCwd, roleHome: this.workerHome, home: this.workerHome, origin: this.origin, scope: this.workspaceScope,
      queue: [], instance: randomUUID(), lease: randomUUID(), proof: randomUUID(), pending: true };
    this.launches.set(spec.launch_id, s);
    this.sessions.set(id, s);
    this.pendingLaunches.add(s);
    let signal;
    const arrived = new Promise(resolve => { signal = resolve; });
    this.offers.set(spec.launch_id, { session: s, signal });
    let child;
    try {
      child = this.terminal(this.socketPath, spec.launch_id);
      const connected = await Promise.race([arrived, delay(7500, false), new Promise(resolve => {
        child.once('error', () => resolve(false));
        child.once('exit', code => { if (code !== 0) resolve(false); });
      })]);
      if (!connected || this.closing) throw notReady();
      await this.native(s);
      if (s.socket.destroyed) throw notReady();
      s.pending = false;
      label(s, 'Connie Codex Worker · ' + s.cwd + ' · human control. Use delegate or takeover.');
      return { launch_id: spec.launch_id, session_id: id, visible: true, intervenable: true };
    } catch (error) {
      s.closed = true;
      s.socket?.destroy();
      await s.native?.close();
      this.sessions.delete(id);
      this.launches.delete(spec.launch_id);
      if (child && child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
      throw error;
    } finally {
      this.pendingLaunches.delete(s);
      this.offers.delete(spec.launch_id);
    }
  }

  async listen() {
    const sockets = new Set();
    const server = createServer(socket => {
      sockets.add(socket);
      let s;
      let pending = '';
      let busy = false;
      const timer = setTimeout(() => socket.destroy(), 3000);
      socket.setTimeout(16000, () => socket.destroy());
      socket.on('error', () => {});
      socket.on('close', () => {
        clearTimeout(timer);
        sockets.delete(socket);
        if (!s) return;
        s.closed = true;
        void s.native?.close();
        if (!s.reservation) this.sessions.delete(s.id);
        this.launches.delete(s.launch);
      });
      socket.setEncoding('utf8');
      socket.on('data', chunk => {
        pending += chunk;
        if (pending.length > 16384) return socket.destroy();
        const lines = pending.split('\n');
        pending = lines.pop();
        for (const line of lines) {
          let data;
          try { data = JSON.parse(line); } catch { return socket.destroy(); }
          if (!s) {
            const offer = this.offers.get(data?.launch_id);
            if (!offer) return socket.destroy();
            this.offers.delete(data.launch_id);
            s = offer.session;
            s.socket = socket;
            s.send = text => {
              if (socket.writableLength > 256 * 1024) socket.destroy();
              else socket.write(JSON.stringify({ text }) + '\n');
            };
            clearTimeout(timer);
            offer.signal(true);
          } else if (data?.op !== 'heartbeat' && !s.pending && !busy) {
            busy = true;
            this.terminalCommand(s, data).catch(() => label(s, 'Command unavailable.'))
              .finally(() => { busy = false; });
          }
        }
      });
    });
    await new Promise((resolve, reject) => {
      server.once('error', reject);
      server.listen(this.socketPath, resolve);
    });
    this.closeTerminal = async () => {
      for (const socket of sockets) socket.destroy();
      await new Promise(resolve => server.close(resolve));
      await rm(this.socketPath, { force: true });
    };
  }

  async terminalCommand(s, command) {
    if (s.closed || this.closing) throw notReady();
    switch (command?.op) {
      case 'delegate':
        if (s.active || s.mode === 'taking_over') throw notReady();
        s.mode = 'delegate';
        return label(s, 'Delegated input enabled.');
      case 'takeover':
        if (s.active) {
          s.mode = 'taking_over';
          await this.interrupt({ session_id: s.id, turn_id: s.active.id });
          return;
        }
        s.mode = 'human';
        return label(s, 'Human input enabled.');
      case 'say':
        if (s.mode !== 'human' || s.reservation || typeof command.text !== 'string' || !command.text) throw notReady();
        await this.turn(s, command.text);
        return;
      case 'start':
        if (s.bootstrapDone || typeof command.text !== 'string' || !command.text) throw notReady();
        await this.bootstrap(s, command.text);
        s.bootstrapDone = true;
        return;
      default: throw notReady();
    }
  }

  async close() {
    this.closing = true;
    for (const offer of this.offers.values()) offer.signal(false);
    const sessions = [...this.sessions.values()];
    await Promise.allSettled([...this.claims.keys()].map(claim => this.stopRouter(claim)));
    await Promise.allSettled(sessions.filter(session => session.role === 'worker').map(async session => {
      session.closed = true;
      await session.native?.close();
    }));
    await this.closeTerminal?.();
  }
}

export async function createRealCodexHost({ home, env, origin, backend, signal }) {
  // The dedicated Worker profile is also signed into explicitly by the user.
  const [routerHome, workerHome, cwd] = ['router-home', 'worker-home', 'router-work']
    .map(name => join(home, name));
  for (const path of [routerHome, workerHome, cwd]) directory(path, true);
  const [routerProbe, workerProbe, terminal] = await Promise.all([
    probeCodex({ env, home: routerHome }), probeCodex({ env, home: workerHome }), terminalLauncher(env),
  ]);
  signal?.throwIfAborted();
  const supportsApp = async (probe, profile) => {
    if (probe.state !== 'detected' || !probe.capabilities.app_server ||
        !await nativeMethods(probe, profile, env)) return false;
    try {
      const native = await openNative({ probe, home: profile, cwd, env });
      try {
        await native.thread({ instruction: 'Connie protocol self-check. No model turn.', tools: [], ephemeral: true });
        return true;
      } finally { await native.close(); }
    } catch { return false; }
  };
  const [routerReady, workerProtocol] = await Promise.all([
    backend === 'exec' ? routerProbe.state === 'detected' && routerProbe.capabilities.exec_json &&
      routerProbe.capabilities.exec_resume && routerProbe.capabilities.exec_isolation &&
      execPolicy(routerProbe, routerHome, cwd, env) : supportsApp(routerProbe, routerHome),
    supportsApp(workerProbe, workerHome),
  ]);
  const host = new RealHost({ env, origin, backend, routerProbe, workerProbe, routerReady, terminal, workerHome, nativeCwd: cwd,
    socketPath: join(home, 'run', 'worker.sock'), workspaceScope: { directories: [join(home, 'data', 'workspace')], actions: ['edit'] } });
  let workerReason = workerProbe.reason ?? (!workerProtocol ? 'worker_protocol_unverified' : !terminal ? 'terminal_unavailable' : null);
  if (!workerReason) {
    try { await rm(host.socketPath, { force: true }); await host.listen(); }
    catch { workerReason = 'terminal_bridge_unavailable'; }
  }
  host.workerReady = !workerReason;
  const routerReason = routerReady ? null : routerProbe.reason ?? 'router_backend_incompatible';
  return {
    host,
    status: { state: routerReady && host.workerReady ? 'ready' : 'degraded', backend,
      reason: routerReason ?? workerReason,
      router: { ...routerProbe, ready: routerReady, reason: routerReason,
        ...(backend === 'app-server' && routerReady && { probe_level: 'thread_verified' }) },
      worker: { ...workerProbe, ready: host.workerReady, reason: workerReason,
        ...(workerProtocol && { probe_level: 'thread_verified' }) }, model_verified: false },
    router: { home: routerHome, cwd, host: {
      capabilities: () => ({ resume: routerReady, orphan_reconcile: true }),
      initialDelivery: backend !== 'exec',
      start: spec => host.startRouter(spec), inspect: claim => host.routerProof(claim),
      stop: claim => host.stopRouter(claim),
      steer: (...args) => host.steer(...args),
      interrupt: binding => host.interrupt(binding),
      deliver: (id, item) => host.deliver(id, item),
      canDeliver: id => host.canDeliver(id),
      reconcileInput: (...args) => host.reconcileInput(...args),
      refreshCredential: (id, credential) => { host.get(id, 'router').auth = { refresh: credential.refresh }; },
    } },
    visibleHost: {
      capabilities: () => ({ visible_spawn: host.workerReady, orphan_reconcile: true }),
      available: spec => host.available(spec), start: spec => host.launch(spec),
      inspect: launch_id => {
        const s = host.launches.get(launch_id);
        const proof = s && host.inspectWorker(s.id);
        if (proof) return { ...proof, launch_id, owned: true, verified: true, state: 'running' };
      },
    },
    bridge: {
      capabilities: () => ({ bind_existing: host.workerReady, input_busy: host.workerReady,
        exclusive_turn: host.workerReady, steer_supported: host.workerReady, orphan_reconcile: true }),
      inspect: id => host.inspectWorker(id),
      installCredential: (id, lease, grant) => {
        const s = host.get(id, 'worker');
        if (s.lease !== lease) throw notReady();
        s.attachment = { refresh: grant.refresh };
        s.space = grant.space_id;
        s.scope = grant.scope;
      },
      reserve: (id, lease, task) => {
        const s = host.get(id, 'worker');
        if (s.lease !== lease || s.active || s.pending || s.reservation || s.queue.length || s.mode !== 'delegate') return false;
        s.reservation = task;
        return true;
      },
      start: (...args) => host.startWorkerTurn(...args),
      deliver: (id, item) => host.deliver(id, item),
      canDeliver: id => host.canDeliver(id),
      reconcileInput: (...args) => host.reconcileInput(...args),
      input: async (id, lease, text, work) => {
        const s = host.get(id, 'worker');
        if (s.lease !== lease || s.active || s.reservation || s.mode !== 'delegate') throw notReady();
        const turn = await host.turn(s, text);
        host.save('delivery:' + work, verifyReceipt(id, work, turn.id));
      },
      steer: (...args) => host.steer(...args),
      interrupt: binding => host.interrupt(binding),
      takeover: id => {
        const s = host.get(id, 'worker');
        s.mode = s.active ? 'taking_over' : 'human';
      },
      reconcile: (id, task, claim) => {
        const proof = host.read('task:' + claim);
        if (proof?.verified && proof.session_id === id && proof.task_id === task) return proof;
        const running = host.sessions.get(id);
        const turn = running?.active;
        if (!running?.closed && turn?.confirmed && turn.task?.claim_id === claim && turn.task.task_id === task) {
          return { ...evidence(turn), state: 'running', verified: true };
        }
      },
      release: (id, task) => {
        const s = host.sessions.get(id);
        if (!s || !s.reservation) return true;
        if (s.active || s.reservation !== task) return false;
        s.reservation = undefined;
        if (s.closed) host.sessions.delete(id);
        return true;
      },
      refreshCredential: (id, turnId, credential) => {
        const s = host.get(id, 'worker');
        if (s.active?.id !== turnId || !s.active.task) throw notReady();
        s.active.task.refresh = credential.refresh;
      },
    },
  };
}
