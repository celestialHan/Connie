import { realpath, stat } from 'node:fs/promises';
import { isAbsolute } from 'node:path';
import { denied, hash, route, scopedPath } from './daemon-control.mjs';
import { HttpError } from './http.mjs';

export const sessionIdPattern = /^cs_[A-Za-z0-9_-]{1,80}$(?![\s\S])/;
export const loopbackOrigin = value => typeof value === 'string' &&
  /^https?:\/\/(?:127\.0\.0\.1|\[::1\])(?::[0-9]{1,5})?$(?![\s\S])/.test(value);
export const safeName = value => {
  const name = typeof value === 'string' ? value.normalize('NFC').replace(/^ +| +$/g, '') : '';
  if (!/^[\p{L}\p{N}\p{M} _\.·()-]{1,64}$/u.test(name) || Buffer.byteLength(name) > 256 || /[\r\n]/.test(name)) {
    throw new HttpError(400, 'invalid_display_name');
  }
  return name;
};

export async function canonicalDirectory(path) {
  if (!path || !isAbsolute(path)) throw denied();
  const resolved = await realpath(path).catch(() => { throw denied(); });
  if (!(await stat(resolved)).isDirectory()) throw denied();
  return resolved;
}

export async function cooperativeControl(control, store, command) {
  const { session_id, space_id, registration_secret, op } = command;
  if (!loopbackOrigin(control.server) || !sessionIdPattern.test(session_id ?? '') ||
      !space_id || !/^[a-f0-9]{64}$/.test(registration_secret ?? '')) throw denied();
  const base = route('spaces', space_id);
  const registration_hash = hash(registration_secret);
  const record = store.get('CollabRegistration', session_id);
  if (op === 'attach_cooperative') {
    if (!command.request_id || !command.display_name) throw denied();
    const cwd = await canonicalDirectory(command.cwd);
    const display_name = safeName(command.display_name);
    // Once the Server acknowledges registration, keep the verifier before issuing a token.
    const member = await control.post(base + '/cooperative-registrations', {
      session_id, cwd, display_name, registration_hash,
    }, command.request_id);
    if (member.state !== 'attached' || member.session_id !== session_id || member.space_id !== space_id ||
        !Number.isSafeInteger(member.membership_epoch)) throw denied();
    const candidate = { session_id, space_id, registration_hash, membership_epoch: member.membership_epoch };
    const current = await control.post(base + '/cooperative-membership', {
      session_id, registration_hash, membership_epoch: candidate.membership_epoch,
    });
    if (current.state !== 'attached') throw denied();
    store.save('CollabRegistration', session_id, candidate);
    return { ...current, credential: await control.role('worker', { ...candidate, attach_mode: 'cooperative' }, { refresh: true }) };
  }
  if (!record || record.registration_hash !== registration_hash || record.space_id !== space_id ||
      String(record.membership_epoch) !== command.membership_epoch) throw denied();
  const fields = { session_id, registration_hash, membership_epoch: record.membership_epoch };
  if (op === 'prepare_cooperative') {
    if (!command.task_id) throw denied();
    const path = base + '/tasks/' + encodeURIComponent(command.task_id) + '/cooperative-prepare';
    const { scope, grant, cwd } = await control.post(path, fields);
    return control.post(path, { ...fields, cwd: await scopedPath(await canonicalDirectory(cwd), scope, grant) });
  }
  const member = await control.post(base + '/cooperative-membership', fields);
  if (member.state === 'detached' && !record.revoked) {
    store.save('CollabRegistration', session_id, { ...record, revoked: true });
  }
  if (op === 'cooperative_status') return member;
  if (op !== 'renew_cooperative' || Boolean(command.task_id) !== Boolean(command.claim_id)) throw denied();
  return { credential: await control.role('worker', { ...fields, space_id, attach_mode: 'cooperative',
    task_id: command.task_id, claim_id: command.claim_id }, { refresh: true }) };
}
