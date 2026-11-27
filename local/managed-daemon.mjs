import { randomUUID } from 'node:crypto';
import { join } from 'node:path';
import { createRealCodexHost } from './real-codex-host.mjs';
import { createMockCodexHost } from './mock-codex-host.mjs';
import { CollabDaemon } from './collab-daemon.mjs';
import { digest, readPrivate, writeJSON, writeLog } from './manage-files.mjs';

process.umask(0o077);
const [home, origin, , hostMode, backend] = process.argv.slice(2);
const shutdown = new AbortController();
for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => shutdown.abort());
let daemon, assembly;
function log(event) {
  try { writeLog(join(home, 'logs', 'daemon.log'), { component: 'daemon', ...event }); }
  catch { /* A diagnostic cannot interrupt collaboration. */ }
}
try {
  const gate = (await process.stdin[Symbol.asyncIterator]().next()).value ?? Buffer.alloc(0);
  if (gate.length !== 1 || gate[0] !== 1) throw Error('gate');
  const identity = readPrivate(join(home, 'config', 'identity.json'));
  if (!['real', 'mock'].includes(hostMode) || !['app-server', 'exec'].includes(backend)) throw Error('host_mode');
  assembly = hostMode === 'mock' ? createMockCodexHost(home) :
    await createRealCodexHost({ home, origin, backend, env: process.env, signal: shutdown.signal });
  daemon = new CollabDaemon({
    db: join(home, 'data', 'daemon.db'), server: origin, daemonId: identity.daemon_id,
    controlToken: identity.control, managedIdentity: identity.daemon_id,
    bridge: assembly.bridge, router: assembly.router, visibleHost: assembly.visibleHost, log, hostMode,
    hostTick: assembly.host && (() => assembly.host.pump()),
    hostTimeout: 17000,
  });
  const host = assembly.host;
  if (host) {
    host.restorePendingResults(daemon.store, row => daemon.recoverResultCredential(row));
    host.bootstrap = async (session, goal) => {
      const binding = await daemon.bootstrapWorker(session, goal);
      session.send('Space ' + binding.space_id + ' · Worker ' + binding.worker_id + '. Use delegate to accept tasks.');
    };
  }
  const channel = await daemon.startUserControl({
    runDir: join(home, 'run'), userBearerHash: digest(identity.user), shutdown: () => shutdown.abort(),
    hostStatus: () => ({ host_mode: hostMode, host: assembly.status }),
    openSession: host && (async cwd => {
      const launch_id = randomUUID();
      const opened = await host.launch({ cwd, launch_id });
      return { ...opened, host_mode: hostMode, state: 'open' };
    }),
  });
  await daemon.cycle();
  writeJSON(join(home, 'daemon.json'), { server: origin, daemon_id: identity.daemon_id, cooperative_attach_v1: daemon.cooperativeAttachAvailable, connectionFile: channel.connectionFile });
  log({ event: 'daemon.ready' });
  await daemon.run(shutdown.signal);
} catch {
  if (!shutdown.signal.aborted) {
    log({ event: 'daemon.failed' });
    process.exitCode = 1;
  }
} finally {
  await assembly?.host?.close();
  await daemon?.close();
  log({ event: 'daemon.stopped' });
}
