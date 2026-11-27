import { createHash, randomUUID } from 'node:crypto';
import { chmodSync, constants, fchmodSync, fstatSync, fsyncSync, closeSync, lstatSync, mkdirSync, openSync,
  readFileSync, realpathSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

export const digest = value => createHash('sha256').update(value).digest('hex');
export const template = new URL('../skills/collab/SKILL.md', import.meta.url);

export function inspect(path) {
  try { return lstatSync(path); }
  catch (error) { if (error.code !== 'ENOENT') throw error; }
}

export function directory(path, create = false, tighten = false) {
  if (!inspect(path) && create) {
    try { mkdirSync(path, { mode: 0o700 }); }
    catch (error) { if (error.code !== 'EEXIST') throw error; }
  }
  const info = inspect(path);
  if (!info?.isDirectory() || info.uid !== process.getuid() || realpathSync(path) !== path) throw Error('unsafe_directory');
  if (tighten) chmodSync(path, 0o700);
  else if ((info.mode & 0o777) !== 0o700) throw Error('unsafe_directory_mode');
}

export function privateFile(path, flags = constants.O_RDONLY, tighten = false) {
  const fd = openSync(path, flags | constants.O_NOFOLLOW | constants.O_NONBLOCK, 0o600);
  try {
    const info = fstatSync(fd);
    if (!info.isFile() || info.uid !== process.getuid() || info.nlink !== 1) throw Error('unsafe_file');
    if (tighten) fchmodSync(fd, 0o600);
    else if ((info.mode & 0o777) !== 0o600) throw Error('unsafe_file_mode');
    return fd;
  } catch (error) {
    closeSync(fd);
    throw error;
  }
}

export function readPrivate(path, tighten = false) {
  let fd;
  try {
    fd = privateFile(path, constants.O_RDONLY, tighten);
    return JSON.parse(readFileSync(fd, 'utf8'));
  } catch (error) {
    if (error.code !== 'ENOENT') throw error;
  } finally { if (fd !== undefined) closeSync(fd); }
}

export function atomic(path, value) {
  const temporary = path + '.' + randomUUID() + '.tmp';
  try {
    const fd = openSync(temporary, 'wx', 0o600);
    try {
      fchmodSync(fd, 0o600);
      writeFileSync(fd, value);
      fsyncSync(fd);
    } finally { closeSync(fd); }
    renameSync(temporary, path);
  } finally { rmSync(temporary, { force: true }); }
}

export const writeJSON = (path, data) => atomic(path, JSON.stringify(data) + '\n');

function skillDirectory(path) {
  const info = lstatSync(path);
  if (!info.isDirectory() || info.uid !== process.getuid() || realpathSync(path) !== path ||
      (info.mode & 0o022)) throw Error('unsafe_skill_directory');
}

function skillFile(path) {
  const info = inspect(path);
  if (!info) return;
  if (!info.isFile() || info.nlink !== 1 || info.uid !== process.getuid()) throw Error('unsafe_skill_file');
  const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try { return readFileSync(fd); }
  finally { closeSync(fd); }
}

export function skills(home, version, { force = false, preview = false } = {}) {
  const content = readFileSync(template);
  const fingerprint = digest(content);
  return ['.codex', '.cursor', '.claude'].flatMap(host => {
    const root = join(home, host);
    try {
      if (!inspect(root)) return [];
      skillDirectory(home);
      skillDirectory(root);
      const parent = join(root, 'skills');
      const target = join(parent, 'connie-collab');
      if (inspect(parent)) skillDirectory(parent);
      const existing = inspect(target);
      let prior;
      let metaBytes;
      let managed = false;
      if (existing) {
        skillDirectory(target);
        prior = skillFile(join(target, 'SKILL.md'));
        metaBytes = skillFile(join(target, '.connie-skill-meta.json'));
        let meta;
        try { meta = JSON.parse(metaBytes); } catch { /* Unrecognized metadata. */ }
        managed = meta?.schema_version === 1 && !!prior && [meta.files?.['SKILL.md'], meta.previous_fingerprint].includes(digest(prior));
        if (!managed && !(meta?.schema_version === 1 && meta.previous_fingerprint === null && !prior) && !force) return [{ host, state: 'modified' }];
        if (managed && meta.version === version && meta.template_version === 2 && !Object.hasOwn(meta, 'previous_fingerprint') &&
            digest(prior) === fingerprint) return [{ host, state: 'current' }];
      }
      if (preview) return [{ host, state: 'pending' }];
      if (!inspect(parent)) mkdirSync(parent, { mode: 0o700 });
      const staged = join(parent, '.connie-staged-' + randomUUID());
      const metadata = { schema_version: 1, version, template_version: 2, files: { 'SKILL.md': fingerprint } };
      if (!existing) {
        mkdirSync(staged, { mode: 0o700 });
        try {
          atomic(join(staged, 'SKILL.md'), content);
          writeJSON(join(staged, '.connie-skill-meta.json'), metadata);
          renameSync(staged, target);
        } finally { rmSync(staged, { force: true, recursive: true }); }
      } else {
        if (force && !managed) {
          const backup = join(target, 'backup-' + randomUUID());
          mkdirSync(backup, { mode: 0o700 });
          if (prior) atomic(join(backup, 'SKILL.md'), prior);
          if (metaBytes) atomic(join(backup, '.connie-skill-meta.json'), metaBytes);
        }
        // Record the old fingerprint during the transition so interrupted upgrades can resume.
        writeJSON(join(target, '.connie-skill-meta.json'), {
          ...metadata, previous_fingerprint: prior ? digest(prior) : null,
        });
        atomic(join(target, 'SKILL.md'), content);
        writeJSON(join(target, '.connie-skill-meta.json'), metadata);
      }
      return [{ host, state: 'synced' }];
    } catch {
      return [{ host, state: 'unsafe_or_unwritable' }];
    }
  });
}

export function writeLog(path, event) {
  const data = JSON.stringify({ time: new Date().toISOString(), ...event }) + '\n';
  if ((inspect(path)?.size ?? 0) + Buffer.byteLength(data) > 1024 * 1024) renameSync(path, path + '.1');
  const fd = privateFile(path, constants.O_WRONLY | constants.O_CREAT | constants.O_APPEND);
  try { writeFileSync(fd, data); }
  finally { closeSync(fd); }
}
