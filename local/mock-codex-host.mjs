import { randomUUID } from 'node:crypto';
import { join } from 'node:path';
import { directory } from './manage-files.mjs';

// Explicit demo mode. No Codex command or terminal is started.
export function createMockCodexHost(home) {
  const routerHome = join(home, 'router-home');
  const cwd = join(home, 'router-work');
  directory(cwd, true);
  const claims = new Map();
  const receipts = new Map();
  return {
    status: { state: 'ready', backend: 'mock', model_verified: false },
    bridge: { capabilities: () => ({ orphan_reconcile: true }), reconcile: () => undefined },
    router: { home: routerHome, cwd, host: {
      capabilities: () => ({ resume: true, orphan_reconcile: true }),
      start: spec => {
        const proof = { claim_id: spec.claim_id, session_id: spec.session_id ?? randomUUID(),
          verified: true, owned: true, state: 'running' };
        claims.set(proof.claim_id, proof);
        return proof;
      },
      inspect: claim => claims.get(claim),
      deliver: (session_id, item) => {
        const receipt = { state: 'delivered', verified: true, work_id: item.work_id, session_id,
          receipt_id: 'mock:' + item.work_id };
        receipts.set(item.work_id, receipt);
        return receipt;
      },
      reconcileInput: (session, work) => {
        const receipt = receipts.get(work);
        return receipt?.session_id === session ? receipt : undefined;
      },
    } },
  };
}
