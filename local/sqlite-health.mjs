import { DatabaseSync } from 'node:sqlite';

export function checkSQLite(path) {
  const db = new DatabaseSync(path, { readOnly: true });
  try {
    db.exec('PRAGMA busy_timeout=250; PRAGMA query_only=ON');
    const result = db.prepare('PRAGMA quick_check(1)').get();
    if (result?.quick_check !== 'ok') throw Error('database damaged');
  } finally {
    db.close();
  }
}

export function checkSQLiteWrite(path) {
  const db = new DatabaseSync(path);
  try {
    db.exec('BEGIN; CREATE TABLE probe (id); COMMIT');
  } finally {
    db.close();
  }
  checkSQLite(path);
}
