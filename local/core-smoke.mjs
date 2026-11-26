import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { constants, fstatSync, mkdirSync, openSync, closeSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { isDeepStrictEqual } from 'node:util';
import { contentHash } from '../contracts/hash.mjs';
import { parseCodexVersion } from './codex-capabilities.mjs';
import { fileDigest, openControlledHost, privateDirectory } from './controlled-host.mjs';
import { Daemon } from './daemon.mjs';
import { serverOrigin, Transport } from './http.mjs';
import { checkEnvelope, decodeJSON } from './wire.mjs';

const instruction = 'Reply with the single word CONNIE. Do not use tools or read files.';
const delegation = '2026-11-23 user-authorized Connie MVP synthetic smoke';
const target = Object.freeze({ executor_id: 'core-local', agent_id: 'core-codex', mode: 'create_managed' });
const terminals = Object.freeze({ succeeded: 'completed', failed: 'failed', cancelled: 'interrupted' });
const bearer = () => randomBytes(32).toString('hex');
const writeNew = (path, value) => writeFileSync(path, JSON.stringify(value) + '\n', { flag: 'wx', mode: 0o600, flush: true });

function readPrivate(path, limit = 8192) {
  const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const info = fstatSync(fd);
    if (!info.isFile() || info.uid !== process.getuid() || (info.mode & 0o077) || info.size > limit) {
      throw new Error('invalid_private_input');
    }
    const bytes = readFileSync(fd);
    if (bytes.length > limit) throw new Error('invalid_private_input');
    return { value: decodeJSON(bytes), digest: createHash('sha256').update(bytes).digest('hex') };
  } finally {
    closeSync(fd);
  }
}

function prepare(dir) {
  mkdirSync(dir, { mode: 0o700 });
  privateDirectory(dir);
  const workdir = join(dir, 'work');
  mkdirSync(workdir, { mode: 0o700 });
  const task = randomUUID();
  const payload = {
    task_id: task, idempotency_key: randomUUID(), source: { message_ref: task },
    initiator: 'local-operator', authorization_ref: delegation, target, instruction,
    input_artifacts: [], constraints: { workdir, action_scope: [] },
  };
  payload.content_hash = contentHash(payload);
  const dispatch = checkEnvelope({ version: 1, type: 'dispatch', message_id: randomUUID(), payload });
  writeNew(join(dir, 'dispatch.json'), dispatch);
  writeNew(join(dir, 'server.json'), {
    mock: true, fixture_bearer: bearer(),
    executors: [{ executor_id: target.executor_id, agent_ids: [target.agent_id], bearer: bearer() }],
    mock_sources: [{ ...payload.source, initiator: payload.initiator, authorization_ref: payload.authorization_ref,
      target, content_hash: payload.content_hash, reply_ref: task, confirmation_required: false,
      allow_cancel: false, reply_outcome: 'sent' }],
    artifact_media_types: [],
  });
}

function verifyApproval(approval, dir, digest, dispatch) {
  if (!approval.version || parseCodexVersion(approval.version)?.version !== approval.version || approval.dispatch_sha256 !== digest ||
      approval.delegation_ref !== delegation || approval.instruction !== instruction ||
      !Number.isSafeInteger(approval.expires_at) || approval.expires_at <= Date.now() ||
      approval.expires_at > Date.now() + 180000 ||
      typeof approval.binary !== 'string' || !approval.binary.startsWith('/') ||
      approval.model_use !== 'synthetic-smoke-one-new-turn') {
    throw new Error('approval_mismatch');
  }
  const server = serverOrigin(approval.server);
  if (!/^http:\/\/127\.0\.0\.1:[0-9]+$/.test(server)) throw new Error('loopback_server_required');
  if (dispatch.type !== 'dispatch' || !isDeepStrictEqual(dispatch.payload.target, target) ||
      dispatch.payload.authorization_ref !== delegation || dispatch.payload.instruction !== instruction ||
      dispatch.payload.input_artifacts.length ||
      !isDeepStrictEqual(dispatch.payload.constraints, { workdir: join(dir, 'work'), action_scope: [] }) ||
      contentHash(dispatch.payload) !== dispatch.payload.content_hash ||
      readdirSync(privateDirectory(join(dir, 'work'))).length) throw new Error('task_outside_smoke_scope');
  return server;
}

function frameEvidence() {
  const matches = new Set();
  let captured;
  const salt = randomBytes(32);
  const tag = id => typeof id === 'string' && id.length && id.length <= 1024
    ? createHash('sha256').update(salt).update(id).digest('hex') : null;
  let recorded = 0;
  const observe = (method, frame, response) => {
    if (!['initialize', 'thread/start', 'turn/start', 'turn/completed'].includes(method) || recorded++ >= 24) return;
    const params = response ? frame.result : frame.params;
    const thread = tag(params?.threadId ?? params?.thread?.id);
    const turn = tag(params?.turn?.id);
    const status = ['inProgress', ...Object.values(terminals)].includes(params?.turn?.status)
      ? params.turn.status : null;
    const topLevelThread = Object.hasOwn(params ?? {}, 'threadId');
    console.log(JSON.stringify({ event: 'codex_frame', method, response, rpc_error: Object.hasOwn(frame, 'error'),
      thread, turn, status, top_level_thread_id: topLevelThread }));
    if (!response && method === 'turn/completed') {
      if (!topLevelThread || !thread || !turn || !status || status === 'inProgress') {
        throw new Error('terminal_frame_shape');
      }
      matches.add(JSON.stringify([thread, turn, status]));
    }
  };
  return {
    observe,
    capture: frame => { captured = frame; },
    captured: () => captured,
    confirms: row => matches.has(JSON.stringify([tag(row.threadId), tag(row.turnId), terminals[row.state]])),
  };
}

class SmokeDaemon extends Daemon {
  async send(id, message) {
    if (message.type === 'result') {
      const queued = this.store.get(id).outbox.find(item => item.message_id === message.message_id);
      if (!isDeepStrictEqual(queued, message)) throw new Error('local_result_not_queued');
      this.localResult = queued;
    }
    return super.send(id, message);
  }
}

async function run(dir, approvalPath, signal) {
  privateDirectory(dir);
  const { value: approval } = readPrivate(approvalPath);
  Object.freeze(approval);
  const { value: dispatch, digest } = readPrivate(join(dir, 'dispatch.json'));
  checkEnvelope(dispatch);
  const server = verifyApproval(approval, dir, digest, dispatch);
  // Snapshot all approved fields before any asynchronous work.
  function freeze(value) {
    for (const child of Object.values(value)) if (child && typeof child === 'object') freeze(child);
    return Object.freeze(value);
  }
  freeze(dispatch);
  const { value: config } = readPrivate(join(dir, 'server.json'));
  const fixture = new Transport(server, config.fixture_bearer);
  const db = join(dir, 'local.sqlite');
  const id = dispatch.payload.task_id;
  const endpoint = `/fixture/tasks/${encodeURIComponent(id)}`;
  const evidence = frameEvidence();

  writeNew(join(dir, 'run-claimed.json'), { dispatch_sha256: digest });
  signal.throwIfAborted();
  const host = await openControlledHost({ approval, server, dispatch, observe: evidence.observe,
    capture: evidence.capture, signal });
  let daemon;
  try {
    const accepted = await fixture.json('POST', '/fixture/feishu', dispatch);
    if (!isDeepStrictEqual(accepted.dispatch, dispatch) || accepted.last_event_seq !== 0 ||
        accepted.result !== null || accepted.confirmation?.state !== 'none') throw new Error('unexpected_ingress_state');
    signal.throwIfAborted();
    daemon = new SmokeDaemon({
      server, db, artifacts: join(dir, 'local-artifacts'),
      executorId: target.executor_id, agentId: target.agent_id, token: config.executors[0].bearer,
    }, null, undefined, host);
    while (Date.now() < approval.expires_at && !signal.aborted) {
      await daemon.cycle();
      if (host.failure) throw new Error(host.failure);
      let row = daemon.store.get(id);
      // A disconnect can race the cycle's outbox flush. Give already
      // committed local facts one writeback attempt without native I/O.
      if (daemon.nativeClosed && row?.outbox.length) {
        await daemon.flush(id);
        row = daemon.store.get(id);
      }
      if (row && Object.hasOwn(terminals, row.state) && row.ack === row.seq) {
        const fact = daemon.store.nativeGet(id);
        const view = await fixture.json('GET', endpoint);
        const result = checkEnvelope(view.result);
        if (row.producer !== 'native' || fact?.terminal !== row.state || row.artifactStatus !== 'not_connected' ||
            !evidence.confirms(row) || !isDeepStrictEqual(view.dispatch, dispatch) ||
            view.execution_state !== row.state || view.last_event_seq !== row.seq ||
            result.type !== 'result' || result.payload.task_id !== id ||
            result.payload.idempotency_key !== row.resultRef || result.payload.content_hash !== dispatch.payload.content_hash ||
            result.payload.threadId !== row.threadId || result.payload.turnId !== row.turnId ||
            result.payload.execution_state !== row.state || result.payload.event_seq !== row.seq ||
            result.payload.evidence !== terminals[row.state] || result.payload.artifact_ids.length) {
          throw new Error('terminal_evidence_mismatch');
        }
        if (host.failure) throw new Error(host.failure);
        const captured = evidence.captured();
        if (row.state !== 'succeeded' || captured?.connection !== host.connection ||
            captured.threadId !== row.threadId || captured.turnId !== row.turnId || captured.terminal !== row.state ||
            fact.threadId !== row.threadId || fact.turnId !== row.turnId || captured.verifiedText !== 'CONNIE' ||
            fact.verifiedText !== captured.verifiedText) {
          throw new Error('native_text_evidence_mismatch');
        }
        const local = daemon.localResult;
        if (local?.payload.event_seq !== row.seq || local.payload.idempotency_key !== row.resultRef ||
            local.payload.summary !== captured.verifiedText) throw new Error('local_text_writeback_missing');
        if (result.payload.summary !== captured.verifiedText) throw new Error('go_text_writeback_missing');
        console.log(JSON.stringify({ event: 'go_terminal_persisted', status: row.state, seq: row.seq,
          model_text_exact: true, observed_tool_events: 0, artifact_status: row.artifactStatus }));
        return;
      }
      if (row?.state === 'unknown' || daemon.nativeClosed) {
        throw new Error('native_execution_unresolved');
      }
      await delay(250, undefined, { signal });
    }
    throw new Error('smoke_deadline_or_stop');
  } finally {
    if (daemon) await daemon.close();
    else await host.closeAndDrain();
  }
}

const [command, directory, approvalPath, ...extra] = process.argv.slice(2);
const stop = new AbortController();
process.once('SIGTERM', () => stop.abort());
process.once('SIGINT', () => stop.abort());
try {
  if (!directory || extra.length) throw new Error('invalid_arguments');
  const dir = resolve(directory);
  if (command === 'prepare' && !approvalPath) {
    prepare(dir);
    console.log(JSON.stringify({ event: 'prepared', dispatch_sha256: await fileDigest(join(dir, 'dispatch.json')) }));
  } else if (command === 'run' && approvalPath) {
    await run(dir, approvalPath, stop.signal);
  } else {
    throw new Error('invalid_arguments');
  }
} catch (error) {
  // Do not forward server, process or model error text.
  const safe = new Set(['invalid_arguments', 'invalid_private_input', 'approval_mismatch', 'approval_expired',
    'loopback_server_required', 'task_outside_smoke_scope', 'unexpected_ingress_state', 'terminal_evidence_mismatch',
    'native_execution_unresolved', 'smoke_deadline_or_stop', 'private_directory_required', 'runtime_path_unverified',
    'runtime_initialize_schema', 'runtime_version_unverified', 'runtime_thread_approval_unverified',
    'runtime_thread_cwd_unverified', 'runtime_thread_sandbox_unverified', 'runtime_thread_response_schema',
    'unexpected_native_tool_activity', 'native_output_conflict', 'native_early_limit',
    'local_result_not_queued', 'local_text_writeback_missing',
    'native_text_evidence_mismatch', 'go_text_writeback_missing',
    'rpc_rejected', 'native_mapping_unverified', 'native_evidence_unavailable', 'native_evidence_lost',
    'rpc_timeout', 'disconnected', 'stream_error', 'EPERM', 'EACCES', 'EEXIST', 'ENOENT', 'ECONNREFUSED']);
  const code = [error?.code, error?.message].find(value => safe.has(value)) ??
    ([401, 403].includes(error?.status) ? `http_${error.status}` : 'stopped_or_failed');
  console.error(JSON.stringify({ event: 'core_smoke_stopped', code }));
  process.exitCode = 1;
}
