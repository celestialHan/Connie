export function approvalPhase(spawn) {
  if (spawn.ticket_state === 'expired' || spawn.state === 'expired') return '已过期';
  if (spawn.state !== 'approved') return undefined;
  return ({
    started: '已启动', failed: '启动失败', claimed: '已认领，等待启动证据',
    not_started: '已批准，启动结果未知',
    unknown: '已批准，启动结果未知',
  })[spawn.launch_state] ?? '已批准，启动结果未知或未接通';
}

export function approvalMachine(api, id = () => globalThis.crypto.randomUUID()) {
  const records = new Map();
  const checks = new Map();
  let sequence = 0;
  const key = spawn => JSON.stringify([spawn.space_id, spawn.spawn_id]);
  const read = spawn => records.get(key(spawn));
  async function submit(spawn, decision, remember = false) {
    if (!['approve', 'reject'].includes(decision) || spawn.state !== 'pending' || spawn.ticket_state === 'expired') return;
    const record = read(spawn);
    if (['submitting', 'expired'].includes(record?.state) || record?.spawn.ticket_state === 'expired' || record?.spawn.state && record.spawn.state !== 'pending') return;
    if (record?.body && (!['unknown', 'failed'].includes(record.state) || record.body.decision !== decision ||
      record.body.binding_hash !== spawn.binding_hash)) return;
    const body = record?.body ?? { request_id: id(), decision, binding_hash: spawn.binding_hash,
      ...(decision === 'approve' && remember ? { auto_approve_spawn: true } : {}) };
    const pending = { body, spawn, state: 'submitting' };
    records.set(key(spawn), pending);
    const result = await api.decision(spawn.spawn_id, body);
    const latest = read(spawn);
    if (latest !== pending) return latest;
    const next = { body: result.state.startsWith('passkey_') ? undefined : body,
      spawn: result.value ?? spawn, state: result.state };
    records.set(key(spawn), next);
    return next;
  }
  async function verify(spawn, signal) {
    const prior = read(spawn);
    if (prior?.state === 'submitting') return prior;
    const spawnKey = key(spawn);
    const check = { sequence: ++sequence, signal };
    checks.set(spawnKey, check);
    try {
      const result = await api.spawn(spawn.space_id, spawn.spawn_id, signal);
      if (checks.get(spawnKey)?.sequence !== check.sequence || read(spawn) !== prior || signal?.aborted) return read(spawn);
      const value = result.value;
      const next = result.state === 'ready'
        ? { body: prior?.body, spawn: value, state: value.state === 'pending' && prior ? prior.state : 'ready' }
        : { ...prior, spawn: prior?.spawn ?? spawn, state: prior?.state ?? result.state, check: result.state };
      records.set(spawnKey, next);
      return next;
    } finally {
      if (checks.get(spawnKey) === check) checks.delete(spawnKey);
    }
  }
  const needsCheck = spawn => {
    const active = checks.get(key(spawn));
    if (active && !active.signal?.aborted) return false;
    const record = read(spawn);
    if (record?.state === 'submitting') return false;
    const known = record?.spawn;
    return !known || !(['rejected', 'denied', 'expired'].includes(known.state) ||
      (known.state === 'approved' && (known.ticket_state === 'expired' ||
        ['failed', 'bound'].includes(known.launch_state) ||
        (known.launch_state === 'started' && Boolean(known.worker_id)))));
  };
  return { read, submit, verify, needsCheck, forSpace: id => [...records.values()].filter(r => r.spawn.space_id === id) };
}
