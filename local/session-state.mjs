import { closeSync, constants, fsyncSync, openSync, unlinkSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { setTimeout as delay } from 'node:timers/promises';
import { directory, privateFile, readPrivate, writeJSON } from './manage-files.mjs';
import { HttpError } from './http.mjs';
import { sessionIdPattern } from './cooperative-control.mjs';

export async function withSession(home, instance, session, operation) {
  if (!sessionIdPattern.test(session)) throw new HttpError(400, 'invalid_session');
  let folder = home;
  for (const part of ['sessions', instance, session]) {
    folder = join(folder, part);
    directory(folder, true);
  }
  const lock = join(folder, 'lock');
  closeSync(privateFile(lock, constants.O_CREAT | constants.O_RDWR));
  // SQLite releases the transaction lock when its owning process exits.
  const db = new DatabaseSync(lock);
  try {
    const deadline = Date.now() + 20_000;
    while (true) {
      try {
        db.exec('BEGIN EXCLUSIVE');
        break;
      } catch (error) {
        if (error.errcode !== 5 || Date.now() >= deadline) throw error;
        await delay(50);
      }
    }
    const path = join(folder, 'binding.json');
    const synchronize = () => {
      for (const dir of [folder, dirname(folder), dirname(dirname(folder)), home]) {
        // The directory path was validated before acquiring the session lock.
        syncDirectory(dir);
      }
    };
    const save = value => {
      writeJSON(path, value);
      synchronize();
    };
    const remove = () => {
      unlinkSync(path);
      synchronize();
    };
    return await operation(readPrivate(path), save, remove);
  } finally { db.close(); }
}

function syncDirectory(path) {
  const fd = openSync(path, constants.O_RDONLY | constants.O_DIRECTORY | constants.O_NOFOLLOW);
  try { fsyncSync(fd); }
  finally { closeSync(fd); }
}
