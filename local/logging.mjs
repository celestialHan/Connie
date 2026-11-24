import { createHash } from 'node:crypto';
import pino from 'pino';

const refs = ['task_id', 'message_id', 'executor_id', 'agent_id', 'threadId', 'turnId'];
const events = new Set([
  'cli_startup', 'cli_error', 'cli_exit', 'cli_retry', 'ingest_rejected',
  'dispatch_replayed', 'dispatch_persisted', 'status_accepted', 'cancel_replayed',
  'cancel_persisted', 'result_start_revoked', 'cancel_terminal',
  'restart_unknown_no_auto_start', 'status_running', 'interrupt_requested',
  'interrupt_returned', 'interrupt_terminal_race', 'result_persisted', 'start_claim_race',
  'start_claimed', 'start_returned', 'event_acknowledged', 'sync_queued', 'sync_conflict',
  'sync_failed', 'outbox_send', 'outbox_failed', 'outbox_retry', 'poll_started',
  'poll_failed', 'poll_received', 'observe_failed', 'start_failed', 'cycle_failed',
  'artifact_root_rejected', 'artifact_inputs_staged', 'artifact_output_staged',
  'artifact_output_published', 'artifact_input_rejected', 'artifact_output_rejected',
  'artifact_publish_rejected', 'sqlite_stage_ok', 'sqlite_stage_failed',
]);
const phases = new Set(['open', 'begin', 'commit', 'rollback', 'close']);
const levels = new Set(['info', 'warn', 'error']);
const maxLength = 32 * 1024;
const shutdownDeadlineMs = 250;
const reasons = new Map([
  ['invalid_request: invalid ID or reference', 'invalid_reference'],
  ['too_large: ID or reference', 'oversized_id'],
  ['invalid_hash: dispatch', 'hash_mismatch'],
  ['hash_conflict: dispatch', 'hash_conflict'],
  ['hash_conflict: cancel', 'hash_conflict'],
  ['hash_conflict: input artifact', 'hash_conflict'],
  ['invalid_hash: artifact digest', 'hash_mismatch'],
  ['invalid_hash: artifact size', 'size_mismatch'],
  ['too_large: HTTP response', 'size_limit'],
  ['too_large: artifact', 'size_limit'],
  ['too_large: task artifacts', 'quota_exceeded'],
  ['invalid artifact path', 'unsafe_path'],
  ['artifact directory is a symlink', 'unsafe_path'],
  ['artifact file is a symlink', 'unsafe_path'],
  ['artifact must be a regular file', 'unsafe_path'],
  ['invalid artifact spool reference', 'unsafe_path'],
  ['artifact changed during read', 'size_mismatch'],
  ['unsupported_media_type: artifact', 'media_type'],
  ['unsupported_media_type: output artifact', 'media_type'],
  ['conflict: artifact ID already used', 'duplicate_id'],
  ['invalid event ack', 'invalid_ack'],
]);

export function fatal(error) {
  return error?.status === 401 || error?.status === 403 || error?.code === 'EACCES' ||
    error?.code === 'EPERM' || /(?:^|[^a-z0-9])(?:region|login|sandbox)(?=$|[^a-z0-9])/i.test(error?.message);
}

export function linkage(message, row, scope = {}) {
  const payload = message?.payload;
  const target = payload?.target ?? row?.dispatch.payload.target;
  return {
    ...scope,
    task_id: payload?.task_id,
    message_id: message?.message_id,
    executor_id: target?.executor_id ?? scope.executor_id,
    agent_id: target?.agent_id ?? scope.agent_id,
    threadId: payload?.threadId ?? row?.threadId ?? target?.threadId ?? row?.thread,
    turnId: payload?.turnId ?? row?.turnId,
    event_seq: payload?.event_seq ?? row?.seq,
  };
}

// A stream supplied here is owned by the logger. Function writers remain synchronous.
export function createLogger(output) {
  const sonic = output === undefined;
  let tearingDown = false;
  const stream = sonic ? pino.destination({
    fd: 2, sync: false, minLength: 0, maxLength, retryEAGAIN: () => !tearingDown,
  }) : typeof output === 'function' ? undefined : output;
  const destroy = stream?.destroy.bind(stream);
  if (sonic) {
    // Pino 10.4.0 registers an exit flush which can block on a stalled fd.
    stream.flushSync = () => {};
    // SonicBoom 4.2.1 destroy clears the queue ahead of a pending write callback.
    // Ignore that completion so it cannot resume a partially written batch.
    const release = stream.release;
    stream.release = (...args) => {
      if (!tearingDown) release(...args);
    };
  }

  const health = {
    failed: false, saturated: false, closing: false, closed: false,
    streamErrors: 0, writeErrors: 0, saturations: 0, droppedBackpressure: 0,
    droppedBuffer: 0, droppedUnavailable: 0, shutdownTimeouts: 0,
  };
  let shutdown;
  let finishShutdown;
  stream?.on('error', () => {
    // Pino re-emits non-EPIPE errors. Count the transition once.
    if (health.failed) return;
    health.streamErrors++;
    fail();
  });
  stream?.on('drain', () => { health.saturated = false; });
  stream?.on('drop', () => { health.droppedBuffer++; });
  stream?.on('close', () => {
    health.closed = true;
    health.saturated = false;
    finishShutdown?.();
  });

  function teardown() {
    tearingDown = true;
    try {
      destroy?.();
    } catch {
      health.failed = true;
    }
  }

  function fail() {
    health.failed = true;
    health.saturated = false;
    teardown();
    finishShutdown?.();
  }

  const backend = pino({
    base: { component: 'local' },
    timestamp: pino.stdTimeFunctions.isoTime,
    formatters: { level: level => ({ level }) },
    redact: { paths: [...refs, 'err', 'error', 'request', 'req', 'headers', 'body',
      'card', 'instruction', 'config', 'token', 'authorization'], remove: true },
  }, {
    write(line) {
      try {
        if (!stream) {
          output(line);
        } else if (stream.write(line) === false && !health.saturated && !health.failed) {
          health.saturated = true;
          health.saturations++;
        }
      } catch {
        health.writeErrors++;
        if (stream) fail();
      }
    },
  });

  const log = (level, event, context = {}, error) => {
    if (!levels.has(level)) return;
    if (health.closing || health.closed || health.failed) {
      health.droppedUnavailable++;
      return;
    }
    if (health.saturated && (!sonic || level === 'info')) {
      health.droppedBackpressure++;
      return;
    }
    try {
      const record = { event: events.has(event) ? event : 'unknown_event' };
      for (const key of refs) {
        const value = context[key];
        if (typeof value === 'string' && value.length > 0 && value.length <= 1024 &&
            value.isWellFormed() && Buffer.byteLength(value) <= 1024) {
          record[`${key}_hash`] = 'sha256:' + createHash('sha256').update(value, 'utf8').digest('hex');
        }
      }
      const { event_seq, phase } = context;
      if (Number.isSafeInteger(event_seq) && event_seq > 0) record.event_seq = event_seq;
      if (record.event.startsWith('sqlite_stage_') && phases.has(phase)) {
        record.phase = phase;
        if (record.event === 'sqlite_stage_failed') record.reason = 'sqlite_' + phase + '_failed';
      } else if (error !== undefined) {
        const status = error?.status;
        if (Number.isInteger(status) && status >= 400 && status <= 599) record.http_status = status;
        record.reason = reasons.get(error?.message) ??
          (status === 409 ? 'conflict' : fatal(error) ? 'fatal' : 'operation_failed');
      }
      backend[level](record);
    } catch {
      // A diagnostic failure must leave the caller's operation intact.
    }
  };
  log.health = () => ({ ...health });
  log.shutdown = () => {
    if (shutdown) return shutdown;
    health.closing = true;
    if (!stream) health.closed = true;
    shutdown = new Promise(resolve => {
      if (health.closed || health.failed) {
        resolve();
        return;
      }
      const timer = setTimeout(() => {
        health.shutdownTimeouts++;
        teardown();
        finishShutdown?.();
      }, shutdownDeadlineMs);
      finishShutdown = () => {
        clearTimeout(timer);
        finishShutdown = undefined;
        resolve();
      };
      try {
        // end drains pending writes. flush(cb) returns immediately at minLength 0.
        stream.end();
      } catch {
        health.writeErrors++;
        fail();
      }
    });
    return shutdown;
  };
  return log;
}
