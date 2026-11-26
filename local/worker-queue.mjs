import { currentSession } from './worker-session.mjs';
import { denied, notReady, scopedPath } from './daemon-control.mjs';

const terminal = ['succeeded', 'failed', 'cancelled'];

export class WorkerQueue {
  constructor(store, bridge) {
    this.store = store;
    this.bridge = bridge;
  }

  active(workerId) {
    return this.store.rows('CollabQueue').find(row =>
      row.kind === 'task' && row.worker_id === workerId &&
      (row.release_pending || ['claiming', 'starting', 'running', 'unknown'].includes(row.state)));
  }

  async reserve(worker, task) {
    if (worker.state !== 'attached' || this.active(worker.worker_id) || this.uncertainInput(worker.worker_id)) throw notReady();
    const proof = await currentSession(this.bridge, worker, worker.scope);
    if (proof.input_busy || proof.user_turn) throw notReady();
    await scopedPath(proof.cwd, task.scope, worker.scope);
    // The bridge must atomically validate the lease and occupancy again.
    if (!await this.bridge.reserve(proof.session_id, proof.lease, task.task_id, task.scope)) throw notReady();
    return proof;
  }

  uncertainInput(workerId) {
    return this.store.rows('CollabQueue').some(row => row.kind === 'input' && row.worker_id === workerId &&
      ['dispatching', 'unknown'].includes(row.state));
  }

  async userInput(worker, text, id) {
    if (typeof text !== 'string' || !text) throw denied();
    const existing = this.store.get('CollabQueue', id);
    if (existing) {
      if (existing.kind !== 'input' || existing.worker_id !== worker.worker_id || existing.text !== text) throw denied();
      return;
    }
    this.store.save('CollabQueue', id, { id, kind: 'input', worker_id: worker.worker_id, text, state: 'pending' });
    await this.drain(worker);
  }

  async reconcileInput(worker) {
    for (const row of this.store.rows('CollabQueue')) {
      if (row.kind !== 'input' || row.worker_id !== worker.worker_id ||
          !['dispatching', 'unknown', undefined].includes(row.state)) continue;
      this.store.save('CollabQueue', row.id, { ...row, state: 'unknown' });
      let receipt;
      try { receipt = await this.bridge.reconcileInput?.(worker.session_id, row.id); }
      catch { continue; }
      if (receipt?.verified === true && receipt.input_id === row.id && receipt.session_id === worker.session_id) {
        if (receipt.state === 'delivered') this.store.save('CollabQueue', row.id, { ...row, state: 'delivered' });
        if (receipt.state === 'not_delivered') this.store.save('CollabQueue', row.id, { ...row, state: 'pending' });
      }
    }
  }

  matches(record, evidence) {
    return Boolean(record.turn_id) &&
      ['task_id', 'session_id', 'turn_id', 'claim_id'].every(key => record[key] === evidence?.[key]) &&
      terminal.includes(evidence?.state);
  }

  async drain(worker) {
    if (this.active(worker.worker_id) || this.uncertainInput(worker.worker_id)) return;
    for (const row of this.store.rows('CollabQueue')) {
      if (row.kind !== 'input' || row.worker_id !== worker.worker_id || row.state !== 'pending') continue;
      if (this.active(worker.worker_id)) return;
      const proof = await currentSession(this.bridge, worker, worker.scope);
      if (proof.input_busy || proof.user_turn) return;
      this.store.save('CollabQueue', row.id, { ...row, state: 'dispatching' });
      try { await this.bridge.input(worker.session_id, proof.lease, row.text, row.id); }
      catch {
        this.store.save('CollabQueue', row.id, { ...row, state: 'unknown' });
        return;
      }
      this.store.save('CollabQueue', row.id, { ...row, state: 'delivered' });
    }
  }
}
