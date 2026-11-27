import { spawn } from 'node:child_process';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { join } from 'node:path';
import { AppServerTransport } from './app-server-transport.mjs';
import { assertCodexIdentity, codexCommand, isolatedCodexEnv, parseCodexVersion, safeCodexHome } from './codex-capabilities.mjs';

const config = [
  '-c', 'approval_policy="never"', '-c', 'sandbox_mode="read-only"',
  '-c', 'features.shell_tool=false', '-c', 'features.unified_exec=false',
  '-c', 'features.hooks=false', '-c', 'features.skills=false', '-c', 'web_search="disabled"',
  '-c', 'mcp_servers={}', '-c', 'features.apps=false',
  '-c', 'features.remote_plugin=false', '-c', 'features.tool_suggest=false',
];
const terminal = { completed: 'succeeded', failed: 'failed', interrupted: 'cancelled' };
const textInput = text => [{ type: 'text', text, text_elements: [] }];

export function startChild(path, args, options) {
  const child = spawn(path, args, { ...options, stdio: ['pipe', 'pipe', 'ignore'] });
  child.on('error', () => {});
  child.stdin.on('error', () => {});
  child.stdout.on('error', () => {});
  let ended = false, closing;
  const closed = new Promise(resolve => child.once('close', (code, signal) => {
    ended = true;
    resolve({ code, signal });
  }));
  const stop = () => closing ??= (async () => {
    if (!ended && child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
    const force = setTimeout(() => {
      if (!ended && child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
    }, 800);
    try { await closed; } finally { clearTimeout(force); }
  })();
  return { child, closed, stop };
}

export async function steerNative(rpc, threadId, turnId, text) {
  let reply;
  try { reply = await rpc.request('turn/steer', { threadId, expectedTurnId: turnId, input: textInput(text) }); }
  catch (error) {
    if (error.code === 'rpc_rejected') error.code = 'HOST_REJECTED';
    throw error;
  }
  if (reply?.turnId !== turnId) throw Error('steer_unconfirmed');
}

export async function openNative({ probe, home, cwd, env, frame, request, disconnected }) {
  if (!await safeCodexHome(home, env.HOME)) throw Error('unsafe_codex_home');
  assertCodexIdentity(probe);
  const proc = startChild(probe.path, ['app-server', '--listen', 'stdio://', ...config], {
    cwd, env: isolatedCodexEnv(env, home),
  });
  const rpc = new AppServerTransport({ readable: proc.child.stdout, writable: proc.child.stdin },
    frame, () => { disconnected?.(); void proc.stop(); }, { timeoutMs: 3500, onRequest: request });
  const close = async () => { rpc.close(); await proc.stop(); };
  try {
    const reply = await rpc.request('initialize', {
      clientInfo: { name: 'connie', title: 'Connie', version: '1.0.0' },
      capabilities: { experimentalApi: true },
    });
    const product = reply?.userAgent?.split(/\s/, 1)[0];
    const version = product?.startsWith('connie/') && parseCodexVersion(product.slice(7))?.version;
    if (version !== probe.version || reply.codexHome !== home) throw Error('runtime_identity_unverified');
    await rpc.initialized();
    const applied = (await rpc.request('config/read', { includeLayers: false, cwd }))?.config;
    if (applied?.features?.shell_tool !== false || applied.features.unified_exec !== false ||
        applied.features.hooks !== false || applied.features.apps !== false ||
        applied.approval_policy !== 'never' || applied.sandbox_mode !== 'read-only' ||
        applied.web_search !== 'disabled' || Object.keys(applied.mcp_servers ?? {}).length) {
      throw Error('native_config_unverified');
    }
    return {
      pid: proc.child.pid,
      async thread({ nativeId, instruction, tools, ephemeral = false }) {
        const params = { cwd, sandbox: 'read-only', approvalPolicy: 'never', developerInstructions: instruction,
          // Empty environments disable native tools on runtimes that support it.
          environments: [] };
        const response = await rpc.request(nativeId ? 'thread/resume' : 'thread/start',
          nativeId ? { ...params, threadId: nativeId } : { ...params, dynamicTools: tools, ephemeral });
        if (!response?.thread?.id || (nativeId && response.thread.id !== nativeId) ||
            response.cwd !== cwd || response.approvalPolicy !== 'never' || response.sandbox?.type !== 'readOnly' ||
            response.sandbox.networkAccess === true) throw Error('native_policy_unverified');
        return response.thread.id;
      },
      async turn(threadId, text) {
        const reply = await rpc.request('turn/start', { threadId, input: textInput(text) });
        if (!reply?.turn?.id) throw Error('turn_unconfirmed');
        return reply.turn;
      },
      steer: (threadId, turnId, text) => steerNative(rpc, threadId, turnId, text),
      interrupt: (threadId, turnId) => rpc.request('turn/interrupt', { threadId, turnId }),
      get closed() { return rpc.closed; },
      close,
    };
  } catch (error) {
    await close();
    throw error;
  }
}

export async function nativeMethods(probe, home, env) {
  const work = await mkdtemp(join(home, 'connie-probe-')).catch(() => undefined);
  if (!work) return false;
  try {
    const result = await codexCommand(probe.path, ['app-server', 'generate-json-schema', '--experimental', '--out', work],
      { env: isolatedCodexEnv(env, home), cwd: work });
    if (!result.ok) return false;
    const [schema, start, requests] = await Promise.all(['ClientRequest.json', 'v2/ThreadStartParams.json', 'ServerRequest.json']
      .map(file => readFile(join(work, file), 'utf8')));
    return ['config/read', 'thread/start', 'thread/resume', 'turn/start', 'turn/steer', 'turn/interrupt'].every(name => schema.includes(JSON.stringify(name))) &&
      start.includes('"dynamicTools"') && requests.includes('"item/tool/call"');
  } catch { return false; }
  finally { await rm(work, { recursive: true, force: true }); }
}

export async function execPolicy(probe, home, cwd, env) {
  const features = await codexCommand(probe.path, ['features', 'list', ...config], {
    cwd, env: isolatedCodexEnv(env, home),
  });
  return features.ok && ['shell_tool', 'hooks', 'apps'].every(name =>
    features.output.split('\n').some(line => line.trim().split(/\s+/)[0] === name && /\bfalse\s*$/.test(line)));
}

export function nativeTerminal(turn) { return terminal[turn?.status]; }

export function executeTurn({ probe, home, cwd, env, thread, text, frame }) {
  assertCodexIdentity(probe);
  const args = ['exec', '--skip-git-repo-check', '--ignore-user-config', '--ignore-rules', ...config,
    ...(thread ? ['resume', '--json', thread] : ['--json']), '-'];
  const proc = startChild(probe.path, args, { cwd, env: isolatedCodexEnv(env, home) });
  let pending = '';
  const decoder = new TextDecoder();
  proc.child.stdout.on('data', chunk => {
    pending += decoder.decode(chunk, { stream: true });
    if (pending.length > 1024 * 1024) { void proc.stop(); return; }
    const lines = pending.split('\n');
    pending = lines.pop();
    for (const line of lines) {
      try { frame(JSON.parse(line)); }
      catch { void proc.stop(); }
    }
  });
  proc.child.stdin.end(text);
  return proc;
}
