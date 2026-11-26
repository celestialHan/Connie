import { homedir } from 'node:os';
import { join, relative, isAbsolute, sep } from 'node:path';
import { realpath } from 'node:fs/promises';
import { notReady } from './daemon-control.mjs';

function contains(parent, path) {
  const rel = relative(parent, path);
  return rel === '' || (!isAbsolute(rel) && rel !== '..' && !rel.startsWith('..' + sep));
}

export class RouterRuntime {
  constructor({ host, home, cwd, defaultHome = homedir() }) {
    this.host = host;
    this.home = home;
    this.cwd = cwd;
    this.defaultHome = defaultHome;
  }

  async start({ space_id, claim_id, session_id, scope, server }, credential, refresh) {
    if (!isAbsolute(this.home ?? '') || !isAbsolute(this.cwd ?? '')) throw notReady();
    const [home, cwd, user] = await Promise.all([this.home, this.cwd, this.defaultHome].map(dir => realpath(dir)));
    const workRoots = await Promise.all((scope?.directories ?? []).map(dir => realpath(dir)));
    if (workRoots.some(root => contains(root, cwd) || contains(cwd, root) || contains(root, home))) throw notReady();
    const defaultCodex = `${user}/.codex`;
    const targets = [defaultCodex];
    try { targets.push(await realpath(defaultCodex)); }
    catch (error) { if (error.code !== 'ENOENT') throw error; }
    if (targets.some(path => contains(path, home) || contains(home, path) || contains(path, cwd)) ||
        contains(home, cwd) || contains(cwd, home)) throw notReady();
    return this.host.start({
      space_id, claim_id, session_id, cwd, visible: false,
      args: ['app-server'], replaceEnv: true,
      env: { CODEX_HOME: home, CONNIE_ROLE_HOME: join(home, 'connie-router'), CONNIE_SERVER: server,
        CONNIE_SPACE_ID: space_id, CONNIE_SESSION: JSON.stringify({ scope }), CONNIE_ROUTER_TOKEN: credential.token },
      refresh,
    });
  }
}
