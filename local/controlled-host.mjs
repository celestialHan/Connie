import { codexCommand, isolatedCodexEnv, parseCodexVersion } from './codex-capabilities.mjs';
import { spawn } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import { createReadStream, realpathSync, statSync } from 'node:fs';
import { isAbsolute } from 'node:path';
import { AppServerAdapter } from './app-server-adapter.mjs';
import { jsonObject } from './app-server-transport.mjs';

export async function fileDigest(path) {
  const hash = createHash('sha256');
  for await (const chunk of createReadStream(path)) hash.update(chunk);
  return hash.digest('hex');
}

export function privateDirectory(path) {
  const actual = realpathSync(path);
  const info = statSync(actual);
  if (path !== actual || !info.isDirectory() || info.uid !== process.getuid() || (info.mode & 0o077)) {
    throw new Error('private_directory_required');
  }
  return actual;
}

function checkInitialize(reply, version) {
  if (!jsonObject(reply) || typeof reply.codexHome !== 'string' || !isAbsolute(reply.codexHome) ||
      typeof reply.platformFamily !== 'string' || reply.platformFamily.length === 0 ||
      typeof reply.platformOs !== 'string' || reply.platformOs.length === 0 ||
      typeof reply.userAgent !== 'string') throw new Error('runtime_initialize_schema');
  const product = reply.userAgent.split(/\s+/, 1)[0];
  if (parseCodexVersion(product.slice(product.lastIndexOf('/') + 1))?.version !== version || !product.includes('/')) {
    throw new Error('runtime_version_unverified');
  }
}

function checkThread(reply, workdir) {
  if (reply?.approvalPolicy !== 'never') throw new Error('runtime_thread_approval_unverified');
  if (reply.cwd !== workdir) throw new Error('runtime_thread_cwd_unverified');
  if (!jsonObject(reply.sandbox) || reply.sandbox.type !== 'readOnly' ||
      (Object.hasOwn(reply.sandbox, 'networkAccess') && reply.sandbox.networkAccess !== false)) {
    throw new Error('runtime_thread_sandbox_unverified');
  }
  if (typeof reply.approvalsReviewer !== 'string' || !reply.approvalsReviewer ||
      typeof reply.model !== 'string' || !reply.model ||
      typeof reply.modelProvider !== 'string' || !reply.modelProvider) {
    throw new Error('runtime_thread_response_schema');
  }
  console.log(JSON.stringify({ event: 'native_thread_policy', approval_policy: 'never',
    sandbox: 'readOnly', network_access: false, network_access_defaulted: !Object.hasOwn(reply.sandbox, 'networkAccess') }));
}

export async function openControlledHost({ approval, server, dispatch, observe, capture, signal }) {
  const { binary, expires_at: expiresAt } = approval;
  const { target, constraints } = dispatch.payload;
  const workdir = privateDirectory(constraints.workdir);
  const info = statSync(binary);
  if (binary !== realpathSync(binary) || !info.isFile() || (info.mode & 0o6022) ||
      ![0, process.getuid()].includes(info.uid)) throw new Error('runtime_path_unverified');
  const probe = await codexCommand(binary, ['--version'], { cwd: workdir, env: isolatedCodexEnv(process.env, workdir) });
  const reported = probe.output.split(/\r?\n/).find(line => /^codex(?:-cli)?\s/i.test(line.trim())) ?? probe.output;
  if (!probe.ok || parseCodexVersion(reported)?.version !== approval.version) throw new Error('runtime_version_unverified');
  signal.throwIfAborted();
  if (Date.now() >= expiresAt) throw new Error('approval_expired');

  // The caller verified the exact approved dispatch and holds the permanent
  // run claim. Authentication stays in the installed CLI's ordinary environment.
  const child = spawn(binary, ['app-server', '--listen', 'stdio://',
    '-c', 'sandbox_mode="read-only"', '-c', 'approval_policy="never"'], {
    cwd: workdir, stdio: ['pipe', 'pipe', 'ignore'], shell: false,
  });
  child.stdin.on('error', () => {});
  child.stdout.on('error', () => {});
  let alive = false;
  const closed = new Promise(resolve => child.once('close', () => {
    alive = false;
    resolve();
  }));
  const terminate = () => { if (alive) child.kill('SIGTERM'); };
  const connection = Object.freeze({ readable: child.stdout, writable: child.stdin });
  const registration = Object.freeze({ server, executorId: target.executor_id, agentId: target.agent_id,
    nativeEnvironmentId: dispatch.payload.task_id, endpoint: `stdio:${randomUUID()}`, version: approval.version });
  const adapter = new AppServerAdapter({ connection, registration, controlled: Object.freeze({
    dispatch, expiresAt, checkInitialize: reply => checkInitialize(reply, approval.version), checkThread: reply => checkThread(reply, workdir),
    active: () => alive && child.exitCode === null && child.signalCode === null &&
      !signal.aborted && Date.now() < expiresAt,
    onDisconnect: terminate, capture,
  }) });
  let expired;
  let shutdown;
  const drainAdapter = adapter.closeAndDrain.bind(adapter);
  const stop = () => shutdown ??= (async () => {
    clearTimeout(expired);
    signal.removeEventListener('abort', stop);
    terminate();
    const kill = setTimeout(() => { if (alive) child.kill('SIGKILL'); }, 1000);
    try { await Promise.all([drainAdapter(), closed]); } finally { clearTimeout(kill); }
  })();
  adapter.closeAndDrain = stop;
  signal.addEventListener('abort', stop, { once: true });
  try {
    await new Promise((resolve, reject) => {
      child.once('spawn', () => {
        alive = true;
        if (shutdown) terminate();
        resolve();
      });
      child.on('error', reject);
    });
    signal.throwIfAborted();
    const remaining = expiresAt - Date.now();
    if (remaining <= 0) throw new Error('approval_expired');
    expired = setTimeout(stop, remaining);
    return await adapter.initialize({ maxPending: 1, timeoutMs: Math.min(remaining, 15000), observe });
  } catch (error) {
    await stop();
    throw error;
  }
}
