#!/usr/bin/env node
import { existsSync, realpathSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { parseArgs } from 'node:util';
import { setTimeout as delay } from 'node:timers/promises';
import { serverOrigin } from './http.mjs';
import { checkRef } from './wire.mjs';

export async function runCLI(argv, env = process.env, createDaemon, logger, options) {
  const [command, subcommand] = argv.filter(value => value !== '--json');
  const home = env.CONNIE_HOME ?? join(env.HOME ?? homedir(), '.connie');
  const legacyStatus = options?.control || options?.transport || env.CONNIE_CONNECTION_FILE ||
    (!existsSync(join(home, 'config', 'identity.json')) && (env.CONNIE_SERVER || existsSync(join(home, 'user.json'))));
  if (['up', 'stop', 'doctor', 'logs'].includes(command) ||
      (command === 'status' && !legacyStatus && !argv.some(arg => /^--(?:worker|watch|intervene)(?:=|$)/.test(arg)))) {
    const { manage } = await import('./manage.mjs');
    return manage(command, argv.slice(argv.indexOf(command) + 1).concat(argv.slice(0, argv.indexOf(command))), env, options);
  }
  if (command !== 'daemon' || !subcommand?.startsWith('--')) {
    const { run } = await import('./collab-cli.mjs');
    if (options?.signal || !argv.includes('--watch')) return run(argv, { ...options, env });
    const shutdown = new AbortController();
    const stop = () => shutdown.abort();
    process.once('SIGINT', stop);
    process.once('SIGTERM', stop);
    try { return await run(argv, { ...options, env, signal: shutdown.signal }); }
    finally {
      process.removeListener('SIGINT', stop);
      process.removeListener('SIGTERM', stop);
    }
  }
  const logging = logger === undefined || createDaemon === undefined ? await import('./logging.mjs') : undefined;
  const create = createDaemon ?? (({ Daemon }) => (config, log) => new Daemon(config, undefined, log))(await import('./daemon.mjs'));
  const ownedLogger = logger === undefined ? logging.createLogger() : undefined;
  const log = (...args) => {
    try { (logger ?? ownedLogger)(...args); } catch { /* Diagnostics must not affect execution. */ }
  };
  const context = {};
  let failed = false;
  log('info', 'cli_startup');
  try {
    await runDaemon(argv, env, config => create(config, log), log, context, logging?.fatal);
  } catch (error) {
    failed = true;
    log('error', 'cli_error', context, error);
    throw error;
  } finally {
    log(failed ? 'error' : 'info', 'cli_exit', context);
    await ownedLogger?.shutdown();
  }
}

async function runDaemon(argv, env, createDaemon, log, context, fatal = error => [401, 403].includes(error?.status)) {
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

if (process.argv[1] && (import.meta.main ?? (import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href))) {
  runCLI(process.argv.slice(2)).then(code => { process.exitCode = code ?? 0; }).catch(() => {
    process.exitCode = 1;
  });
}
