import { createHash } from 'node:crypto';
import { lstatSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const [command, path] = process.argv.slice(2);
const digest = file => createHash('sha256').update(readFileSync(file)).digest('hex');
const required = new Set([
  'bin/connie-server',
  'connie',
  'contracts/hash.mjs',
  'contracts/collab-v1/approval.schema.json',
  'contracts/collab-v1/common.schema.json',
  'contracts/collab-v1/index.schema.json',
  'contracts/collab-v1/space.schema.json',
  'contracts/collab-v1/task.schema.json',
  'contracts/collab-v1/workbench.schema.json',
  'contracts/v1.schema.json',
  'install.sh',
  'tests/integration/real-codex-l2.mjs',
  'local/cli.mjs',
  'local/codex-capabilities.mjs',
  'local/codex-host-tools.mjs',
  'local/codex-native.mjs',
  'local/codex-terminal.mjs',
  'local/codex-worker-terminal.mjs',
  'local/mock-codex-host.mjs',
  'local/real-codex-host.mjs',
  'local/sqlite-health.mjs',
  'local/managed-daemon.mjs',
  'node_modules/pino/package.json',
  'package-lock.json',
  'package.json',
  'release-manifest.mjs',
  'release.json',
  'skills/collab/SKILL.md',
]);

function files(root, prefix = '') {
  return readdirSync(root).sort().flatMap(name => {
    const file = join(root, name);
    const key = prefix + name;
    const info = lstatSync(file);
    if (info.isDirectory()) return files(file, key + '/');
    // npm bin shims are symlinks to files already in the verified tree. The
    // release never invokes them, so omit the directory from the release.
    if (!info.isFile() || /[\r\n]/.test(key)) throw Error('unsupported_release_entry');
    required.delete(key);
    return key === 'SHA256SUMS' ? [] : [digest(file) + '  ' + key];
  });
}

if (command === 'hash') console.log(digest(path) + '  ' + path);
else {
  const manifest = join(path, 'SHA256SUMS');
  const content = files(path).join('\n') + '\n';
  if (required.size) {
    console.error('Missing release files: ' + [...required].join(', '));
    process.exitCode = 3;
  } else if (command === 'create') writeFileSync(manifest, content, { mode: 0o600 });
  else if (command !== 'verify' || readFileSync(manifest, 'utf8') !== content) process.exitCode = 3;
}
