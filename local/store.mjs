import { mkdirSync } from 'node:fs';
import { dirname } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { isDeepStrictEqual, types } from 'node:util';

export class Store {
  constructor(path, log, scope, projectNative) {
    this.log = log;
    this.scope = scope;
    this.projectNative = projectNative;
    this.journal = Object.freeze({ transaction: (fn, options) => this.journalTransaction(fn, options) });
    try {
      if (path !== ':memory:') mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
      this.db = new DatabaseSync(path);
      this.db.exec(`
        PRAGMA busy_timeout = 5000;
        PRAGMA journal_mode = WAL;
        PRAGMA synchronous = FULL;
        CREATE TABLE IF NOT EXISTS LocalExecution (
          task_id TEXT NOT NULL PRIMARY KEY,
          record TEXT NOT NULL
        ) STRICT;
        CREATE TABLE IF NOT EXISTS NativeBinding (
          singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
          record TEXT NOT NULL
        ) STRICT;
        CREATE TABLE IF NOT EXISTS NativeFact (
          task_id TEXT PRIMARY KEY NOT NULL REFERENCES LocalExecution(task_id),
          owner_thread TEXT,
          thread_id TEXT,
          turn_id TEXT,
          record TEXT NOT NULL,
          UNIQUE(thread_id, turn_id)
        ) STRICT;
        CREATE UNIQUE INDEX IF NOT EXISTS NativeUnresolvedThread ON NativeFact(owner_thread);
      `);
      this.lookup = this.db.prepare('SELECT record FROM LocalExecution WHERE task_id = ?');
      this.list = this.db.prepare('SELECT record FROM LocalExecution ORDER BY rowid');
      this.upsert = this.db.prepare(`
        INSERT INTO LocalExecution(task_id, record) VALUES (?, ?)
        ON CONFLICT(task_id) DO UPDATE SET record = excluded.record
      `);
    } catch (error) {
      this.report('open', false);
      if (this.db?.isOpen) {
        try { this.close(); } catch { /* Preserve the initialization error. */ }
      }
      throw error;
    }
    this.report('open', true);
  }

  report(phase, ok) {
    try {
      this.log?.(ok ? 'info' : 'error', ok ? 'sqlite_stage_ok' : 'sqlite_stage_failed',
        { ...this.scope, phase });
    } catch {
      // Diagnostics must not affect SQLite operations.
    }
  }

  execPhase(sql, phase, deferSuccessReport = false) {
    try {
      this.db.exec(sql);
    } catch (error) {
      this.report(phase, false);
      throw error;
    }
    // Let the interrupt caller invoke the host before the logger can reenter.
    if (deferSuccessReport) queueMicrotask(() => this.report(phase, true));
    else this.report(phase, true);
  }

  transaction(fn, { deferCommitReport = false } = {}) {
    if (this.quarantined) throw new Error('SQLite handle quarantined');
    if (this.active || types.isAsyncFunction(fn)) throw new Error('expected a non-nested synchronous transaction');
    const token = {};
    this.active = token;
    let began = false;
    try {
      this.storage(() => this.execPhase('BEGIN IMMEDIATE', 'begin'));
      began = true;
      const result = fn();
      if (result && typeof result.then === 'function') {
        if (types.isPromise(result)) void result.catch(() => {});
        throw new Error('transaction returned a thenable');
      }
      if (this.quarantined) throw new Error('SQLite handle quarantined');
      this.storage(() => this.execPhase('COMMIT', 'commit', deferCommitReport));
      return result;
    } catch (error) {
      if (began) {
        try {
          this.storage(() => this.execPhase('ROLLBACK', 'rollback'));
        } catch {
          // Preserve the original operation or commit error.
        }
      }
      throw error;
    } finally {
      this.active = undefined;
    }
  }

  storage(fn) {
    try { return fn(); } catch (error) {
      this.quarantined = true;
      throw error;
    }
  }

  bindNative(binding) {
    this.transaction(() => {
      const row = this.db.prepare('SELECT record FROM NativeBinding WHERE singleton = 1').get();
      if (row) {
        if (!isDeepStrictEqual(JSON.parse(row.record), binding)) throw new Error('native registration drift');
      } else {
        this.storage(() => this.db.prepare('INSERT INTO NativeBinding VALUES (1, ?)').run(JSON.stringify(binding)));
      }
    });
  }

  nativeGet(id) {
    return this.storage(() => {
      const row = this.db.prepare('SELECT record FROM NativeFact WHERE task_id = ?').get(id);
      return row && JSON.parse(row.record);
    });
  }

  journalTransaction(fn, options) {
    if (types.isAsyncFunction(fn)) throw new Error('expected a synchronous journal transaction');
    return this.transaction(() => fn(this.nativeTransaction()), options);
  }

  nativeTransaction() {
    const token = this.active;
    const assertActive = () => {
      if (!token || this.active !== token || this.quarantined) throw new Error('inactive native transaction');
    };
    return Object.freeze({
      get: id => {
        assertActive();
        return this.nativeGet(id);
      },
      threadOwner: thread => {
        assertActive();
        return this.storage(() => this.db.prepare('SELECT task_id FROM NativeFact WHERE owner_thread = ?').get(thread)?.task_id);
      },
      save: (id, fact) => {
        assertActive();
        const row = this.get(id);
        const prior = this.nativeGet(id);
        if (!row || row.producer !== 'native' || !isDeepStrictEqual(row.dispatch, fact.dispatch) ||
            (prior && ['claimed', 'threadId', 'turnId', 'terminal', 'revoked', 'turnClaimed', 'started',
              'interruptClaimed', 'interruptAcknowledged'].some(key => prior[key] && prior[key] !== fact[key]))) {
          throw new Error('immutable native dispatch or mapping changed');
        }
        const requested = fact.dispatch.payload.target.threadId;
        if (!this.projectNative || (fact.claimed && fact.revoked) ||
            (fact.threadId && (!fact.claimed || (requested && requested !== fact.threadId))) ||
            (fact.turnClaimed && !fact.threadId) || (fact.turnId && !fact.turnClaimed) ||
            (fact.started && !fact.turnId) || (fact.terminal && !fact.started) ||
            (fact.unknown && (!fact.claimed || fact.terminal)) ||
            (fact.interruptClaimed && (!fact.turnId || !row.cancel)) ||
            (fact.interruptAcknowledged && !fact.interruptClaimed)) throw new Error('invalid native facts');
        const owner = fact.claimed && !fact.terminal
          ? fact.threadId ?? fact.dispatch.payload.target.threadId ?? null : null;
        this.projectNative(row, fact);
        this.storage(() => this.db.prepare(`
          INSERT INTO NativeFact VALUES (?, ?, ?, ?, ?)
          ON CONFLICT(task_id) DO UPDATE SET owner_thread = excluded.owner_thread,
            thread_id = excluded.thread_id, turn_id = excluded.turn_id, record = excluded.record
        `).run(id, owner, fact.threadId ?? null, fact.turnId ?? null, JSON.stringify(fact)));
        this.save(row);
      },
    });
  }

  get(id) {
    const data = this.lookup.get(id);
    return data && JSON.parse(data.record);
  }

  rows() {
    return this.list.all().map(({ record }) => JSON.parse(record));
  }

  save(row) {
    this.storage(() => this.upsert.run(row.dispatch.payload.task_id, JSON.stringify(row)));
  }

  close() {
    if (!this.db.isOpen) return;
    try {
      this.db.close();
    } catch (error) {
      this.report('close', false);
      throw error;
    }
    this.report('close', true);
  }
}

// The collaboration journal is independent from the F1 NativeBinding.
const collabTables = ['CollabRouter', 'CollabWorker', 'CollabQueue', 'CollabLaunch', 'CollabOutbox', 'CollabInbox', 'CollabHost'];

export class CollabStore {
  constructor(path) {
    if (path !== ':memory:') mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
    this.db = new DatabaseSync(path);
    try {
      this.db.exec('PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;');
      for (const table of collabTables) {
        this.db.exec(`CREATE TABLE IF NOT EXISTS ${table} (id TEXT PRIMARY KEY, record TEXT NOT NULL) STRICT`);
      }
      this.db.exec(`CREATE UNIQUE INDEX IF NOT EXISTS CollabExclusiveSession ON CollabWorker(
        json_extract(record,'$.session_id')) WHERE json_extract(record,'$.state') != 'detached'`);
      this.hostResults = this.db.prepare(`SELECT record FROM CollabHost
        WHERE json_extract(record,'$.report_state') = 'pending'`);
      this.pendingWork = this.db.prepare(`SELECT rowid AS position, record FROM CollabInbox WHERE rowid>?
        AND COALESCE(json_extract(record,'$.delivery_state'),'queued') IN ('queued','dispatching','unknown')
        ORDER BY rowid LIMIT 32`);
      this.tables = new Map(collabTables.map(table => [table, {
        get: this.db.prepare(`SELECT record FROM ${table} WHERE id=?`),
        rows: this.db.prepare(`SELECT record FROM ${table} ORDER BY rowid`),
        save: this.db.prepare(`INSERT INTO ${table} VALUES (?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record`),
        remove: this.db.prepare(`DELETE FROM ${table} WHERE id=?`),
      }]));
    } catch (error) {
      this.db.close();
      throw error;
    }
  }

  get(table, id) {
    const row = this.tables.get(table).get.get(id);
    return row && JSON.parse(row.record);
  }

  rows(table) {
    return this.tables.get(table).rows.all().map(row => JSON.parse(row.record));
  }

  save(table, id, record) {
    this.tables.get(table).save.run(id, JSON.stringify(record));
  }

  remove(table, id) {
    this.tables.get(table).remove.run(id);
  }

  transaction(write) {
    this.db.exec('BEGIN IMMEDIATE');
    try {
      const result = write();
      this.db.exec('COMMIT');
      return result;
    } catch (error) {
      try { this.db.exec('ROLLBACK'); } catch { /* Preserve the write failure. */ }
      throw error;
    }
  }

  *pendingHostResults() {
    for (const row of this.hostResults.iterate()) yield JSON.parse(row.record);
  }

  *pendingCollabWork() {
    let position = 0;
    while (true) {
      const page = this.pendingWork.all(position);
      if (!page.length) return;
      for (const row of page) {
        position = row.position;
        yield JSON.parse(row.record);
      }
    }
  }

  close() { this.db.close(); }
}
