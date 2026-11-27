import assert from 'node:assert/strict';
import { DatabaseSync } from 'node:sqlite';
import test from 'node:test';
import { restartEvidence } from './real-codex-l2.mjs';

test('L2 restart evidence counts the reissued Worker reports credential for the same claim', () => {
  const db = new DatabaseSync(':memory:');
  try {
    db.exec('CREATE TABLE collab_event(stream, kind, data); CREATE TABLE collab_token(data);');
    const event = db.prepare('INSERT INTO collab_event VALUES (?, ?, ?)');
    event.run('claim:worker-claim', 'started', '{}');
    event.run('claim:worker-claim', 'reconcile', JSON.stringify({ evidence: { state: 'running', server_epoch: 'new' } }));
    const token = db.prepare('INSERT INTO collab_token VALUES (?)');
    const credential = {
      role: 'worker', claim_id: 'worker-claim', server_epoch: 'new', commands: ['spaces/:space/tasks/:task/reports'],
    };
    for (const invalid of [
      { server_epoch: 'old' }, { role: 'user' }, { claim_id: 'other' }, { commands: ['spaces/:space/tasks/:task'] },
    ]) token.run(JSON.stringify({ ...credential, ...invalid }));
    assert.equal(restartEvidence(db, 'worker-claim', 'new').credentials, 0);
    token.run(JSON.stringify(credential));
    assert.deepEqual({ ...restartEvidence(db, 'worker-claim', 'new') }, { starts: 1, reconciled: 1, credentials: 1 });
  } finally {
    db.close();
  }
});
