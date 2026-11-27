import { hash, notReady, route, scopedPath } from './daemon-control.mjs';

export const attachmentCapabilities = Object.freeze({ bind_existing: true, input_busy: true, exclusive_turn: true });

export async function currentSession(bridge, expected, scope) {
  if (expected.tool !== 'codex' || expected.attach_mode === 'cooperative') throw notReady();
  const proof = await bridge.inspect(expected.session_id);
  if (!proof || proof.identity_verified !== true || proof.authorized !== true ||
      proof.session_id !== expected.session_id || !proof.session_id ||
      proof.visible !== true || proof.intervenable !== true || proof.exclusive !== true ||
      typeof proof.input_busy !== 'boolean' || typeof proof.user_turn !== 'boolean' ||
      typeof proof.lease !== 'string' || !proof.lease ||
      typeof proof.attach_proof !== 'string' || !proof.attach_proof) throw notReady();
  const cwd = await scopedPath(proof.cwd, scope);
  if (cwd !== await scopedPath(expected.cwd, scope)) throw notReady();
  return { ...proof, cwd };
}

export function workerFields(worker, proof, extra = {}) {
  return { space_id: worker.space_id, session_id: worker.session_id, cwd: proof.cwd,
    attach_proof_hash: hash(proof.attach_proof),
    ...(worker.membership_epoch && { membership_epoch: worker.membership_epoch }), ...extra };
}

export async function attachWorker(control, bridge, expected, scope, requestId) {
  const proof = await currentSession(bridge, expected, scope);
  const { space_id, session_id } = expected;
  const fields = workerFields({ space_id, session_id }, proof);
  const credential = await control.role('worker', fields, { refresh: true });
  const worker = await control.asRole(credential, route('spaces', expected.space_id, 'attachments'), {
    tool: 'codex', session_id: expected.session_id, cwd: proof.cwd,
    capabilities: attachmentCapabilities, ...(expected.display_name && { display_name: expected.display_name }),
    attach_proof: proof.attach_proof,
  }, 201, requestId);
  if (worker?.space_id !== expected.space_id || worker?.session_id !== expected.session_id ||
      worker?.daemon_id !== control.daemonId || worker?.cwd !== proof.cwd || !worker?.worker_id) throw notReady();
  await bridge.installCredential(expected.session_id, proof.lease, {
    space_id: expected.space_id, scope, env: { CONNIE_WORKER_TOKEN: credential.token }, refresh: () => control.role('worker', workerFields(worker, proof)),
  });
  return worker;
}
