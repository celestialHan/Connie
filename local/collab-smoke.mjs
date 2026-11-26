#!/usr/bin/env node
import { realpath } from 'node:fs/promises';
import { homedir } from 'node:os';
import { isAbsolute, join, relative, sep } from 'node:path';
import { parseArgs } from 'node:util';

const help = `Connie Router L2 real-Codex smoke entry
  node local/collab-smoke.mjs --help
  CONNIE_L2_SMOKE=1 node local/collab-smoke.mjs --goal "isolated smoke task"

Run only with an authorized real Codex session and an already configured Daemon.
Provide CONNIE_HOME, CONNIE_SERVER, CONNIE_CONNECTION_FILE, an explicit
CONNIE_SESSION_PROVIDER, and CONNIE_L2_ROUTER_HOME for the separately authorized
Router home. Configure the Daemon to use that same Router home.
This invokes collab start (create, attach, wake). Wake acceptance is the first
checkpoint. Verify a real Router turn, Worker result, and recovery separately.`;

function contains(parent, path) {
  const rel = relative(parent, path);
  return rel === '' || (!isAbsolute(rel) && rel !== '..' && !rel.startsWith('..' + sep));
}

export async function main(argv, env = process.env) {
  if (argv.length === 1 && argv[0] === '--help') {
    console.log(help);
    return 0;
  }
  if (env.CONNIE_L2_SMOKE !== '1') {
    console.error('BLOCKED: real Codex L2 requires explicit authorization (CONNIE_L2_SMOKE=1).');
    return 1;
  }
  try {
    const { values: { goal } } = parseArgs({ args: argv, options: { goal: { type: 'string' } } });
    if (!goal || !env.CONNIE_SERVER ||
        ['CONNIE_HOME', 'CONNIE_CONNECTION_FILE', 'CONNIE_SESSION_PROVIDER', 'CONNIE_L2_ROUTER_HOME']
          .some(name => !isAbsolute(env[name] ?? ''))) throw new Error('incomplete smoke configuration');
    const router = await realpath(env.CONNIE_L2_ROUTER_HOME);
    const defaultHome = join(await realpath(homedir()), '.codex');
    const defaultHomes = [defaultHome, env.CODEX_HOME].filter(Boolean);
    for (const path of defaultHomes) {
      const canonical = await realpath(path).catch(error => {
        if (error.code === 'ENOENT') return path;
        throw error;
      });
      if (contains(canonical, router) || contains(router, canonical)) throw new Error('shared Codex home');
    }
    const { runCLI } = await import('./cli.mjs');
    return runCLI(['collab', 'start', '--goal', goal, '--json'], env);
  } catch {
    console.error('BLOCKED: configure the authorized session, local Daemon and isolated Router home. See --help.');
    return 1;
  }
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
