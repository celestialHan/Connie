import { parseArgs } from 'node:util';
import { setTimeout as delay } from 'node:timers/promises';
import { Daemon } from './daemon.mjs';
import { createLogger, fatal } from './logging.mjs';
import { serverOrigin } from './http.mjs';
import { checkRef } from './wire.mjs';

export async function runCLI(argv, env = process.env, createDaemon, logger) {
  const ownedLogger = logger === undefined ? createLogger() : undefined;
  const log = (...args) => {
    try { (logger ?? ownedLogger)(...args); } catch { /* Diagnostics must not affect execution. */ }
  };
  const context = {};
  let failed = false;
  log('info', 'cli_startup');
  try {
    await runDaemon(argv, env, createDaemon ?? (config => new Daemon(config, undefined, log)), log, context);
  } catch (error) {
    failed = true;
    log('error', 'cli_error', context, error);
    throw error;
  } finally {
    log(failed ? 'error' : 'info', 'cli_exit', context);
    await ownedLogger?.shutdown();
  }
}

async function runDaemon(argv, env, createDaemon, log, context) {
  const [command, ...args] = argv;
  if (command !== 'daemon') throw new Error('usage: cli.mjs daemon --server URL --db PATH --artifacts PATH --executor-id ID --agent-id ID --token TOKEN --adapter fake [--once]');
  const required = ['server', 'db', 'artifacts', 'executor-id', 'agent-id', 'token', 'adapter'];
  const { values, tokens } = parseArgs({
    args,
    options: { ...Object.fromEntries(required.map(flag => [flag, { type: 'string' }])), once: { type: 'boolean' } },
    tokens: true,
  });
  const seen = new Set();
  for (const { name } of tokens) {
    if (seen.has(name)) throw new Error(`duplicate option --${name}`);
    seen.add(name);
  }
  for (const flag of required) {
    if (!values[flag]) throw new Error(`missing --${flag}`);
  }
  if (values.adapter !== 'fake') throw new Error('--adapter must be fake');
  if (values.db === ':memory:') throw new Error('--db must be a persistent path');
  if (!/^[A-Za-z0-9._~+\/-]+=*$/.test(values.token)) throw new Error('invalid bearer token');
  context.executor_id = values['executor-id'];
  context.agent_id = values['agent-id'];
  checkRef(values['executor-id']);
  checkRef(values['agent-id']);
  const daemon = createDaemon({
    server: serverOrigin(values.server), db: values.db, artifacts: values.artifacts,
    executorId: values['executor-id'], agentId: values['agent-id'], token: values.token,
    outcome: env.CONNIE_FAKE_OUTCOME,
  });
  const shutdown = new AbortController();
  const stop = () => shutdown.abort();
  const signals = ['SIGINT', 'SIGTERM'];
  for (const signal of signals) process.once(signal, stop);
  try {
    while (!shutdown.signal.aborted) {
      try {
        await daemon.cycle();
      } catch (error) {
        if (values.once || fatal(error)) throw error;
        log('warn', 'cli_retry', context, error);
      }
      if (values.once) return;
      await delay(1000, undefined, { signal: shutdown.signal }).catch(error => {
        if (!shutdown.signal.aborted) throw error;
      });
    }
  } finally {
    for (const signal of signals) process.removeListener(signal, stop);
    await daemon.close();
  }
}

if (import.meta.main) {
  runCLI(process.argv.slice(2)).catch(() => {
    process.exitCode = 1;
  });
}
