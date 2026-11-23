import { createHash } from 'node:crypto';

// Only projected arrays and Unicode scalar strings enter this encoding.
export function canonicalBytes(value) {
  if (Array.isArray(value)) {
    return Buffer.concat([Buffer.from(`a${value.length}:`), ...value.map(canonicalBytes)]);
  }
  if (typeof value !== 'string' || !value.isWellFormed()) {
    throw new TypeError('Expected a Unicode scalar string');
  }
  const bytes = Buffer.from(value, 'utf8');
  return Buffer.concat([Buffer.from(`s${bytes.length}:`), bytes]);
}

function targetFields(target) {
  return target.mode === 'bind_existing'
    ? [target.executor_id, target.agent_id, target.mode, target.threadId]
    : [target.executor_id, target.agent_id, target.mode];
}

export function taskProjection({ target, instruction, input_artifacts, constraints }) {
  return [
    'connie:f1:task', targetFields(target), instruction,
    input_artifacts.map(({ artifact_id, hash }) => [artifact_id, hash]),
    [constraints.workdir, constraints.action_scope],
  ];
}

export function confirmationProjection({ task_id, content_hash, target, expires_at }) {
  if (!Number.isSafeInteger(expires_at) || expires_at < 1) {
    throw new TypeError('Expected a positive safe integer expiry');
  }
  return ['connie:f1:confirmation', task_id, content_hash, targetFields(target), String(expires_at)];
}

export function sha256Projection(projection) {
  return createHash('sha256').update(canonicalBytes(projection)).digest('hex');
}

export const contentHash = (payload) => sha256Projection(taskProjection(payload));
export const bindingHash = (payload) => sha256Projection(confirmationProjection(payload));
