import { createHash } from 'node:crypto';

const taskDigest = id => createHash('sha256').update(id).digest('hex');

export class FakeAdapter {
  constructor(outcome = 'succeeded') {
    if (!['succeeded', 'failed', 'unknown', 'hold'].includes(outcome)) {
      throw new Error('invalid CONNIE_FAKE_OUTCOME');
    }
    this.outcome = outcome;
  }

  thread({ task_id, target }) {
    return target.mode === 'bind_existing' ? target.threadId : `fake-thread:${taskDigest(task_id)}`;
  }

  turn({ task_id }) {
    return `fake-turn:${taskDigest(task_id)}`;
  }

  start(row) {
    if (this.outcome === 'unknown') return null;
    return {
      threadId: row.thread,
      turnId: this.turn(row.dispatch.payload),
      terminal: this.outcome === 'hold' ? null : this.outcome,
      outputs: [],
    };
  }

  interrupt(native, { threadId, turnId }) {
    if (native.threadId !== threadId || native.turnId !== turnId) throw new Error('fake turn mismatch');
    return native.terminal ? native : { ...native, terminal: 'cancelled' };
  }
}
