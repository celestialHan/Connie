import { join } from 'node:path';
import { CollabDaemon } from './collab-daemon.mjs';
import { digest, readPrivate, writeJSON, writeLog } from './manage-files.mjs';

process.umask(0o077);
const [home, origin] = process.argv.slice(2);
const shutdown = new AbortController();
for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => shutdown.abort());
let daemon;
function log(event) {
  try { writeLog(join(home, 'logs', 'daemon.log'), { component: 'daemon', ...event }); }
  catch { /* A diagnostic cannot interrupt collaboration. */ }
}
try {
  const gate = (await process.stdin[Symbol.asyncIterator]().next()).value ?? Buffer.alloc(0);
  if (gate.length !== 1 || gate[0] !== 1) throw Error('gate');
  const identity = readPrivate(join(home, 'config', 'identity.json'));
  // A production host must supply verified session, Router and visible-spawn
  // bridges. Cold start exposes basic collaboration without claiming these.
  const unavailable = { capabilities: () => ({}) };
  daemon = new CollabDaemon({
    db: join(home, 'data', 'daemon.db'), server: origin, daemonId: identity.daemon_id,
    controlToken: identity.control, managedIdentity: identity.daemon_id,
    bridge: unavailable, router: { host: unavailable }, log,
  });
  const channel = await daemon.startUserControl({
    runDir: join(home, 'run'), userBearerHash: digest(identity.user),
  });
  await daemon.cycle();
  writeJSON(join(home, 'daemon.json'), { server: origin, connectionFile: channel.connectionFile });
  log({ event: 'daemon.ready' });
  await daemon.run(shutdown.signal);
} catch {
  if (!shutdown.signal.aborted) {
    log({ event: 'daemon.failed' });
    process.exitCode = 1;
  }
} finally {
  await daemon?.close();
  log({ event: 'daemon.stopped' });
}
