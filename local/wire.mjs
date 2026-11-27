import { readFileSync } from 'node:fs';
import { randomUUID } from 'node:crypto';

export const CONTROL_LIMIT = 1024 * 1024;
const schema = JSON.parse(readFileSync(new URL('../contracts/v1.schema.json', import.meta.url)));
const utf8 = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

export function decodeJSON(bytes, poll = false) {
  const source = utf8.decode(bytes);
  // biome-ignore lint/suspicious/noControlCharactersInRegex: JSON strings cannot contain unescaped control characters.
  const tokens = /[ \t\n\r]+|"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"|[0-9]+|true|false|null|[{}\[\],:]/y;
  const colon = /[ \t\n\r]*:/y;
  const scopes = [];
  let entryStart;
  while (tokens.lastIndex < source.length) {
    const match = tokens.exec(source);
    if (!match) throw new Error('invalid_request: invalid JSON token');
    const token = match[0];
    if (token === '{') {
      if (poll && scopes.length === 2 && scopes[1] === null) entryStart = match.index;
      scopes.push(new Set());
    } else if (token === '[') scopes.push(null);
    else if (token === '}' || token === ']') {
      scopes.pop();
      if (entryStart !== undefined && scopes.length === 2) {
        if (Buffer.byteLength(source.slice(entryStart, tokens.lastIndex)) > CONTROL_LIMIT) {
          throw new Error('too_large: poll envelope');
        }
        entryStart = undefined;
      }
    } else if (token.startsWith('"')) {
      const value = JSON.parse(token);
      if (!value.isWellFormed()) throw new Error('invalid_request: unpaired surrogate');
      const keys = scopes.at(-1);
      colon.lastIndex = tokens.lastIndex;
      if (keys && colon.test(source)) {
        if (keys.has(value)) throw new Error('invalid_request: duplicate key');
        keys.add(value);
      }
    } else if (/^[0-9]/.test(token) &&
      (!/^(0|[1-9][0-9]*)$/.test(token) || !Number.isSafeInteger(Number(token)))) {
      throw new Error('invalid_request: invalid integer');
    }
  }
  const value = JSON.parse(source);
  if (poll && bytes.length > CONTROL_LIMIT && value?.messages?.length !== 1) {
    throw new Error('too_large: poll response');
  }
  return value;
}

// Implements the keywords used by the frozen schema.
function matches(value, rule) {
  if (rule.$ref) return matches(value, schema.$defs[rule.$ref.split('/').at(-1)]);
  if ('const' in rule && value !== rule.const) return false;
  if (rule.enum && !rule.enum.includes(value)) return false;
  if (rule.type === 'object' && (!value || typeof value !== 'object' || Array.isArray(value))) return false;
  if (rule.type === 'array' && !Array.isArray(value)) return false;
  if (rule.type === 'integer' && (!Number.isSafeInteger(value) || Object.is(value, -0))) return false;
  if (rule.type === 'string') {
    if (typeof value !== 'string' || !value.isWellFormed()) return false;
    const length = [...value].length;
    if (length < rule.minLength || length > rule.maxLength) return false;
    if (rule.pattern && !new RegExp(rule.pattern).test(value)) return false;
  }
  if (value < rule.minimum || value > rule.maximum) return false;
  if (rule.required && !rule.required.every(key => Object.hasOwn(value, key))) return false;
  if (rule.items && !value.every(item => matches(item, rule.items))) return false;
  if (rule.properties) {
    for (const [key, child] of Object.entries(value)) {
      if (Object.hasOwn(rule.properties, key)) {
        if (!matches(child, rule.properties[key])) return false;
      } else if (rule.additionalProperties === false) return false;
    }
  }
  for (const [key, required] of Object.entries(rule.dependentRequired ?? {})) {
    if (Object.hasOwn(value, key) && !required.every(name => Object.hasOwn(value, name))) return false;
  }
  if (rule.allOf && !rule.allOf.every(child => matches(value, child))) return false;
  if (rule.anyOf && !rule.anyOf.some(child => matches(value, child))) return false;
  if (rule.oneOf && rule.oneOf.filter(child => matches(value, child)).length !== 1) return false;
  if (rule.not && matches(value, rule.not)) return false;
  if (rule.if) {
    const branch = matches(value, rule.if) ? rule.then : rule.else;
    if (branch && !matches(value, branch)) return false;
  }
  return true;
}

const refFields = new Set([
  'message_id', 'task_id', 'idempotency_key', 'message_ref', 'initiator', 'authorization_ref',
  'executor_id', 'agent_id', 'threadId', 'turnId', 'artifact_id', 'artifact_ids',
  'result_ref', 'local_ref', 'workdir',
]);

function checkRefs(object) {
  const pending = [object];
  while (pending.length) {
    for (const [key, value] of Object.entries(pending.pop())) {
      if (refFields.has(key)) {
        for (const ref of Array.isArray(value) ? value : [value]) checkRef(ref);
      } else if (value && typeof value === 'object') pending.push(value);
    }
  }
}

export function checkRef(value) {
  if (typeof value !== 'string' || !value || !value.isWellFormed()) {
    throw new Error('invalid_request: invalid ID or reference');
  }
  if (Buffer.byteLength(value) > 1024) throw new Error('too_large: ID or reference');
}

export function checkEnvelope(envelope) {
  if (Number.isSafeInteger(envelope?.version) && envelope.version !== 1) {
    throw new Error('unsupported_version: expected version 1');
  }
  if (envelope && typeof envelope === 'object') checkRefs(envelope);
  if (!matches(envelope, schema)) throw new Error('invalid_request: invalid envelope');
  if (Buffer.byteLength(JSON.stringify(envelope)) > CONTROL_LIMIT) throw new Error('too_large: envelope');
  return envelope;
}

export function envelope(type, dispatch, fields) {
  const message_id = randomUUID();
  const { task_id, content_hash } = dispatch.payload;
  return checkEnvelope({
    version: 1, type, message_id,
    payload: { task_id, content_hash, idempotency_key: message_id, ...fields },
  });
}
