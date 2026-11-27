import { codexCommand, isolatedCodexEnv, probeCodex, resolveExecutable } from './codex-capabilities.mjs';
import { execFile, execFileSync, spawn } from 'node:child_process';
import { createHmac, randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { closeSync, constants, mkdtempSync, readFileSync, readdirSync, rmSync } from 'node:fs';
import { createServer } from 'node:net';
import { homedir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { parseArgs, promisify } from 'node:util';
import { callUserControl } from './daemon-control.mjs';
import { digest, directory, inspect, privateFile, readPrivate, skills, writeJSON } from './manage-files.mjs';

const exec = promisify(execFile);
const root = fileURLToPath(new URL('..', import.meta.url));
const daemonEntry = fileURLToPath(new URL('./managed-daemon.mjs', import.meta.url));
const defaultPort = 8787;
const hex = /^[0-9a-f]{64}$/;
const random = () => randomBytes(32).toString('hex');
const commandOptions = {
  up: { mock: 'boolean', 'router-backend': 'string', port: 'string', 'no-open': 'boolean', foreground: 'boolean', 'force-skill': 'boolean', 'no-skill-sync': 'boolean' },
  status: {}, stop: { component: 'string' }, doctor: {},
  logs: { component: 'string', tail: 'string', follow: 'boolean' },
};
const origin = port => 'http://127.0.0.1:' + port;
const validPort = port => Number.isSafeInteger(port) && port > 0 && port <= 65535;
const cleanEnvironment = env => Object.fromEntries(
  ['PATH', 'HOME', 'CONNIE_CODEX_BIN', 'TERM', 'LANG', 'LC_ALL', 'DISPLAY', 'WAYLAND_DISPLAY', 'XDG_RUNTIME_DIR', 'DBUS_SESSION_BUS_ADDRESS']
    .filter(key => env[key] !== undefined).map(key => [key, env[key]]),
);

class Failure extends Error {
  constructor(code, reason) { super(reason); this.code = code; }
}
const fail = (code, reason) => { throw new Failure(code, reason); };

function argumentsFor(command, args) {
  try {
    const options = { json: 'boolean', ...commandOptions[command] };
    const { values, tokens } = parseArgs({ args, tokens: true, options: Object.fromEntries(
      Object.entries(options).map(([name, type]) => [name, { type }]),
    ) });
    if (new Set(tokens.map(token => token.name)).size !== tokens.length) throw Error();
    for (const key of ['port', 'tail']) {
      if (values[key] === undefined) continue;
      if (!/^\d+$/.test(values[key])) throw Error();
      values[key] = Number(values[key]);
    }
    if ((values.port !== undefined && !validPort(values.port)) ||
        (values.tail !== undefined && (!Number.isSafeInteger(values.tail) || values.tail > 100000)) ||
        (values['router-backend'] !== undefined && !['app-server', 'exec'].includes(values['router-backend'])) ||
        (values.mock && values['router-backend']) || (values.component && !['server', 'daemon', 'all'].includes(values.component)) ||
        values.component === '' || (values['force-skill'] && values['no-skill-sync'])) throw Error();
    return values;
  } catch { fail(2, 'Invalid options. Check the options for this command.'); }
}

function processIdentity(pid, generation) {
  if (!Number.isSafeInteger(pid) || pid < 2) return;
  try {
    if (process.platform === 'linux') {
      const stat = readFileSync('/proc/' + pid + '/stat', 'utf8');
      const fields = stat.slice(stat.lastIndexOf(')') + 2).split(' ');
      if (fields[0] === 'Z' || fields[0] === 'X') return;
      const boot = readFileSync('/proc/sys/kernel/random/boot_id', 'utf8').trim();
      const args = readFileSync('/proc/' + pid + '/cmdline');
      if (!args.toString().split('\0').includes(generation)) return;
      return { start: boot + ':' + fields[19], command: digest(args) };
    }
    const info = execFileSync('/bin/ps', ['-ww', '-p', String(pid), '-o', 'stat=', '-o', 'lstart=', '-o', 'command='],
      { encoding: 'utf8', timeout: 500, env: { LC_ALL: 'C' } }).trim();
    const match = /^(\S+)\s+(.{24})\s+(.+)$/.exec(info);
    if (match && !match[1].startsWith('Z') && match[3].split(/\s+/).includes(generation)) {
      return { start: match[2], command: digest(match[3]) };
    }
  } catch (error) {
    if (error.code === 'ENOENT' || error.code === 'ESRCH' || error.status === 1) return;
    throw error;
  }
}

function owned(record) {
  const actual = processIdentity(record?.pid, record?.generation);
  return !!actual && actual.start === record.start && actual.command === record.command;
}

async function waitFor(test, ms, signal) {
  const until = Date.now() + ms;
  do {
    signal?.throwIfAborted();
    if (await test()) return true;
    await delay(80, undefined, { signal });
  } while (Date.now() < until);
  return false;
}

export async function stopOwnedProcess(name, { isOwned, requestShutdown, signalOwned, wait = waitFor }) {
  if (!isOwned()) return;
  let graceful;
  try { graceful = await requestShutdown(); }
  catch { fail(5, 'Managed ' + name + ' shutdown could not be confirmed. Retry shortly.'); }
  const exited = () => !isOwned();
  if (graceful) {
    if (await wait(exited, 20000)) return;
    fail(5, 'Managed ' + name + ' accepted shutdown but did not exit in time.');
  }
  if (isOwned()) signalOwned('SIGTERM');
  if (await wait(exited, name === 'server' ? 10500 : 3000)) return;
  if (isOwned()) signalOwned('SIGKILL');
  if (!await wait(exited, 1500)) fail(5, 'Managed ' + name + ' did not exit.');
}

async function portAvailable(port) {
  const socket = createServer();
  return new Promise((resolve, reject) => {
    socket.once('error', error => {
      if (error.code === 'EADDRINUSE') resolve(false);
      else reject(new Failure(3, 'Cannot bind a loopback listener. Check local network permissions.'));
    });
    socket.listen(port, '127.0.0.1', () => socket.close(error => error ? reject(error) : resolve(true)));
  });
}

function conflict(port) {
  fail(4, 'Loopback port 127.0.0.1:' + port + ' is in use. Choose another with --port, or stop the managed instance first.');
}

class Instance {
  constructor(env, result, transitionBinary) {
    this.env = env;
    this.childEnv = cleanEnvironment(env);
    this.home = resolve(env.CONNIE_HOME ?? join(env.HOME ?? homedir(), '.connie'));
    this.binary = transitionBinary ?? join(root, 'bin', 'connie-server');
    this.transition = Boolean(transitionBinary);
    this.result = result;
    for (const name of ['config', 'data', 'logs', 'run', 'router-home']) this[name] = join(this.home, name);
    this.manifestFile = join(this.run, 'instance.json');
    this.identityFile = join(this.config, 'identity.json');
    this.configFile = join(this.config, 'server.json');
    this.userFile = join(this.home, 'user.json');
    this.pointer = join(this.home, 'daemon.json');
    this.serverDB = join(this.data, 'server.db');
    this.daemonDB = join(this.data, 'daemon.db');
    this.artifacts = join(this.data, 'artifacts');
    this.work = join(this.data, 'workspace');
    this.portFile = join(this.config, 'cli.json');
    this.version = 'dev';
    try {
      const release = JSON.parse(readFileSync(join(root, 'release.json'), 'utf8'));
      if (release.schema_version !== 1 || !/^[a-zA-Z0-9_-][a-zA-Z0-9._-]{0,63}$/.test(release.version ?? '')) {
        fail(3, 'Invalid release metadata. Reinstall the complete Connie release.');
      }
      this.version = release.version;
    }
    catch (error) { if (error.code !== 'ENOENT') throw error; }
  }

  homeDirectories(create) {
    try {
      directory(this.home, create, create);
      for (const path of [this.config, this.data, this.logs, this.run, this['router-home'], this.artifacts, this.work]) {
        if (create || inspect(path)) directory(path, create, create);
      }
    } catch { fail(3, 'Cannot use CONNIE_HOME. Use an owned, writable directory with private permissions and no symlink components.'); }
  }

  read(path, tighten = false) {
    try { return readPrivate(path, tighten); }
    catch { fail(3, 'Cannot read private Connie configuration or state. Check ownership, mode 0600, and JSON syntax.'); }
  }

  load() {
    this.manifest = this.read(this.manifestFile);
    const m = this.manifest;
    if (m && (m.schema_version !== 1 || !validPort(m.port) || typeof m.version !== 'string' ||
        Object.keys(m).some(key => !['schema_version', 'port', 'version', 'server', 'daemon', 'host_mode', 'backend'].includes(key)) ||
        ['server', 'daemon'].some(name => m[name] && (
          !Number.isSafeInteger(m[name].pid) || m[name].pid < 2 ||
          typeof m[name].start !== 'string' || !hex.test(m[name].command ?? '') || !hex.test(m[name].generation ?? '') ||
          (name === 'server' && (!hex.test(m[name].key ?? '') || !hex.test(m[name].config_hash ?? ''))))))) {
      fail(3, 'Invalid instance manifest. Inspect private run/instance.json before proceeding.');
    }
    const settings = this.read(this.portFile);
    if (settings && (settings.schema_version !== 1 || !validPort(settings.port) ||
        settings.host_mode !== undefined && !['real', 'mock'].includes(settings.host_mode))) fail(3, 'Invalid port in config/cli.json.');
    this.savedPort = settings?.port ?? defaultPort;
    this.savedMode = settings?.host_mode;
  }

  runtime() {
    const [major, minor] = process.versions.node.split('.').map(Number);
    if (major < 22 || (major === 22 && minor < 5)) fail(3, 'Node ' + process.versions.node + ' is unsupported. Install Node 24.');
    if (process.execArgv.includes('--no-experimental-sqlite') ||
        /(?:^|\s)--no-experimental-sqlite(?:$|\s)/.test(process.env.NODE_OPTIONS ?? '')) {
      fail(3, 'node:sqlite is disabled. Remove --no-experimental-sqlite and retry.');
    }
    const result = execFileSyncSafe(process.execPath, ['--disable-warning=ExperimentalWarning', '--input-type=module', '-e',
      'import {DatabaseSync} from "node:sqlite"; const db=new DatabaseSync(":memory:"); db.exec("BEGIN; CREATE TABLE probe (id); COMMIT"); db.close();'],
      this.childEnv);
    if (!result) fail(3, 'Node ' + process.versions.node + ' cannot use node:sqlite. Check command -v node and install Node 24.');
    try {
      const info = inspect(this.binary);
      const args = this.transition ? ['server', '--help'] : ['--help'];
      if (!info?.isFile() || !(info.mode & 0o111) || !execFileSyncSafe(this.binary, args, this.childEnv)) throw Error();
    } catch { fail(3, 'Cannot execute bin/connie-server. Install the complete release for ' + process.platform + '/' + process.arch + ' and check executable permissions.'); }
    if (process.platform === 'linux' && !execFileSyncSafe(this.binary, ['--check-pidfd', 'self'], this.childEnv)) {
      fail(3, 'Linux pidfd is unavailable. Use a kernel and sandbox that support pidfd_open and pidfd_send_signal.');
    }
  }

  async packagedDependencies() {
    try { await import('pino'); }
    catch { fail(3, 'Missing or unusable locked dependency pino. Reinstall the complete Connie release.'); }
  }

  async sqlite() {
    if (this.transition) {
      const base = inspect(this.data) ? this.data : inspect(this.home) ? this.home : dirname(this.home);
      if (!execFileSyncSafe(this.binary, ['--probe-sqlite-write', base], this.childEnv)) {
        fail(3, 'Cannot create and write a temporary SQLite database. Check CONNIE_HOME permissions and disk space.');
      }
      for (const [name, path] of [['Server', this.serverDB], ['Daemon', this.daemonDB]]) {
        try {
          if (inspect(path)) execFileSync(this.binary, ['--check-sqlite', path], {
            env: this.childEnv, timeout: 5500, stdio: 'ignore',
          });
        } catch (error) {
          const reason = error.status === 4 ? 'locked' : error.status === 5 ? 'damaged' : 'unavailable';
          fail(3, name + ' database is ' + reason + '.');
        }
      }
      return;
    }
    const { checkSQLite, checkSQLiteWrite } = await import('./sqlite-health.mjs');
    let temporary;
    try {
      const base = inspect(this.data) ? this.data : inspect(this.home) ? this.home : dirname(this.home);
      temporary = mkdtempSync(join(base, '.connie-check-'));
      checkSQLiteWrite(join(temporary, 'probe.db'));
    } catch { fail(3, 'Cannot create and write a temporary SQLite database. Check CONNIE_HOME permissions and disk space.'); }
    finally { if (temporary) rmSync(temporary, { force: true, recursive: true }); }
    for (const [name, path] of [['Server', this.serverDB], ['Daemon', this.daemonDB]]) {
      try {
        for (const file of [path, path + '-wal', path + '-shm', path + '-journal']) {
          if (inspect(file)) closeSync(privateFile(file));
        }
        if (inspect(path)) checkSQLite(path);
      } catch (error) {
        const reason = /locked|busy/i.test(error.message) ? 'locked; release the external SQLite transaction and retry' :
          /malformed|not a database|corrupt|damaged/i.test(error.message) ? 'damaged; inspect or restore the database' :
            'unavailable; check ownership, permissions and file type';
        fail(3, name + ' database is ' + reason + '.');
      }
    }
  }

  configIdentity(initialize) {
    const prior = this.read(this.userFile, initialize);
    let identity = this.read(this.identityFile, initialize);
    const previousConfig = this.read(this.configFile, initialize);
    if (!identity && initialize) {
      if (previousConfig || prior) fail(3, 'Existing configuration has no managed identity. Use a separate CONNIE_HOME for cold start.');
      identity = { schema_version: 1, user: random(), control: random(), daemon_id: 'local-' + random().slice(0, 24) };
      writeJSON(this.identityFile, identity);
    }
    if (!identity && !previousConfig && !prior) return;
    if (identity && !previousConfig && !initialize) {
      fail(3, 'Managed Server configuration is incomplete. Run connie up to finish initialization.');
    }
    if (identity?.schema_version !== 1 || !hex.test(identity.user ?? '') || !hex.test(identity.control ?? '') ||
        identity.user === identity.control || !/^local-[a-f0-9]{24}$/.test(identity.daemon_id ?? '') ||
        (prior && prior.token !== identity.user)) fail(3, 'Managed user and daemon control identities are missing or inconsistent.');
    if (!previousConfig && initialize) {
      writeJSON(this.configFile, {
        mock: false, fixture_bearer: 'disabled', executors: [], mock_sources: [], artifact_media_types: ['text/plain'],
        collab_credentials: [
          { bearer_hash: digest(identity.user), bearer_segments: 1, role: 'user', subject: 'local-user' },
          { bearer_hash: digest(identity.control), bearer_segments: 1, role: 'daemon', subject: 'local-controller', owner_id: 'local-user',
            daemon_id: identity.daemon_id, scope: { directories: [this.work], actions: ['edit'] } },
        ],
      });
    }
    const config = previousConfig ?? this.read(this.configFile);
    if (config) {
      const user = config.collab_credentials?.find?.(entry => entry?.bearer_hash === digest(identity.user));
      const daemon = config.collab_credentials?.find?.(entry => entry?.bearer_hash === digest(identity.control));
      if (user?.role !== 'user' || daemon?.role !== 'daemon' || daemon.owner_id !== user.subject ||
          daemon.daemon_id !== identity.daemon_id ||
          !execFileSyncSafe(this.binary, ['--check-config', this.configFile], this.childEnv)) {
        fail(3, 'Invalid server.json or inconsistent user and daemon registrations. Repair the configuration and retry.');
      }
    }
    this.identity = identity;
    if (config) this.configHash = digest(JSON.stringify(config));
  }

  saveUser(port) {
    const prior = this.read(this.userFile);
    if (!prior || prior.server !== origin(port)) writeJSON(this.userFile, { ...prior, server: origin(port), token: this.identity.user });
  }

  async lock() {
    const proc = spawn(this.binary, ['--hold-lock', join(this.run, 'lifecycle.lock')],
      { env: this.childEnv, stdio: ['pipe', 'pipe', 'ignore'] });
    proc.stdin.on('error', () => {});
    const done = new Promise(resolve => {
      proc.once('error', () => resolve(3));
      proc.once('close', resolve);
    });
    const locked = await Promise.race([
      once(proc.stdout, 'data').then(([data]) => data.toString() === 'locked\n', () => false),
      done.then(() => false),
    ]);
    if (!locked) {
      const code = await done;
      fail(code === 4 ? 4 : 3, code === 4 ? 'Another Connie lifecycle operation holds the lock. Retry shortly.' : 'Cannot open the private lifecycle lock.');
    }
    return async () => { proc.stdin.end(); await done; };
  }

  async health() {
    const entry = this.manifest?.server;
    if (!owned(entry) || this.configHash !== entry.config_hash) return false;
    const challenge = random();
    const expected = createHmac('sha256', entry.key).update(challenge).digest('hex');
    try {
      const response = await fetch(origin(this.manifest.port) + '/healthz', {
        headers: { 'X-Connie-Challenge': challenge }, signal: AbortSignal.timeout(450), redirect: 'error',
      });
      if (response.headers.get('X-Connie-Instance') !== expected) {
        await response.body?.cancel();
        return false;
      }
      if (response.status !== 200) {
        await response.body?.cancel();
        return false;
      }
      return (await response.json())?.ok === true && owned(entry);
    } catch { return false; }
  }

  async daemonControl(op) {
    if (!this.identity || !this.manifest) return;
    const pointer = this.read(this.pointer);
    if (pointer?.server !== origin(this.manifest.port) || typeof pointer.connectionFile !== 'string') return;
    const folder = dirname(pointer.connectionFile);
    if (dirname(folder) !== this.run || !/^cc-[A-Za-z0-9]+$/.test(folder.slice(this.run.length + 1)) ||
        join(folder, 'connection.json') !== pointer.connectionFile) return;
    directory(folder);
    const connection = this.read(pointer.connectionFile);
    if (connection?.socketPath !== join(folder, 'control.sock') || !inspect(connection.socketPath)?.isSocket()) return;
    return callUserControl(connection, this.identity.user, { op }, { timeoutMs: 550 });
  }

  async daemonReady() {
    const entry = this.manifest?.daemon;
    if (!owned(entry)) return false;
    try {
      const reply = await this.daemonControl('status');
      if (reply?.state !== 'running' || reply.daemon_id !== this.identity.daemon_id || !owned(entry)) return false;
      this.result.host_mode = reply.host_mode ?? 'unknown';
      if (reply.cooperative_attach_v1 === true) this.result.cooperative_attach_v1 = true;
      if (reply.host) this.result.host = reply.host;
      return true;
    } catch { return false; }
  }

  async requestShutdown(name, record) {
    if (name === 'daemon') {
      try {
        const reply = await this.daemonControl('shutdown');
        if (!reply) return false;
        if (reply.state === 'stopping' && reply.daemon_id === this.identity.daemon_id) return true;
        throw Error('shutdown_unverified');
      } catch (error) {
        // An HTTP response or an ambiguous timeout does not authorize a signal.
        if (['ENOENT', 'ECONNREFUSED'].includes(error.code) ||
            !this.manifest.host_mode && error.status === 403) return false;
        throw error;
      }
    }
    const challenge = random();
    const mac = purpose => createHmac('sha256', record.key).update(purpose + challenge).digest('hex');
    try {
      const reply = await fetch(origin(this.manifest.port) + '/_connie/shutdown', {
        method: 'POST', headers: { 'X-Connie-Challenge': challenge, 'X-Connie-Shutdown': mac('stop:') },
        signal: AbortSignal.timeout(550), redirect: 'error',
      });
      await reply.body?.cancel();
      if (reply.status === 404 && !this.manifest.host_mode) return false;
      if (reply.status === 202 && reply.headers.get('X-Connie-Instance') === mac('stopping:')) return true;
      throw Error('shutdown_unverified');
    } catch (error) {
      if (error.cause?.code === 'ECONNREFUSED') return false;
      throw error;
    }
  }

  async healthChecks() {
    const server = await this.health();
    const daemon = server && await this.daemonReady();
    for (const [name, ready] of [['server', server], ['daemon', daemon]]) {
      const entry = this.manifest[name];
      this.result.checks.push({ name, state: ready ? 'ready' : 'unhealthy', ...(owned(entry) ? { pid: entry.pid } : {}) });
    }
    this.result.port = this.manifest.port;
    this.result.url = origin(this.manifest.port) + '/workbench/';
    if (this.manifest.version === this.version) this.result.version = this.version;
    return server && daemon;
  }

  async optional({ sync = false, force = false, skip = false } = {}) {
    if (this.result.command === 'doctor') {
      [this.result.codex, this.result.worker_codex] = await Promise.all(['router-home', 'worker-home']
        .map(name => probeCodex({ env: this.childEnv, home: join(this.home, name) })));
    } else if (this.result.host_mode === 'real') {
      this.result.codex = await probeCodex({ env: this.childEnv, home: this['router-home'] });
    }
    if (this.result.codex) {
      this.result.checks.push({ name: 'codex', state: this.result.codex.path ? 'available' : 'missing' },
        { name: 'router_login', state: this.result.codex.login });
      const claude = await resolveExecutable('claude', this.childEnv);
      const check = claude && await codexCommand(claude, ['--version'], {
        env: isolatedCodexEnv(this.childEnv, this['router-home']), timeout: 800,
      });
      this.result.checks.push({ name: 'claude', state: !claude ? 'missing' : check.ok ? 'available' :
        check.timedOut ? 'timeout' : 'unknown' });
    }
    if (this.result.host_mode !== 'mock' && this.result.codex?.reason) {
      this.result.warnings.push('Codex Router: ' + this.result.codex.reason +
        '. Install Codex and sign in with CODEX_HOME set to ' + this['router-home'] + '.');
    }
    if (this.result.worker_codex) {
      this.result.checks.push({ name: 'worker_login', state: this.result.worker_codex.login });
      if (this.result.host_mode !== 'mock' && this.result.worker_codex.reason) {
        this.result.warnings.push('Codex Worker: ' + this.result.worker_codex.reason +
          '. Install Codex and sign in with CODEX_HOME set to ' + join(this.home, 'worker-home') + '.');
      }
    }
    if (this.result.codex && !this.result.codex.reason && !this.result.codex.capabilities.app_server && !this.result.codex.capabilities.exec_resume) {
      this.result.warnings.push('Codex does not advertise a compatible Router backend.');
    }
    if (!skip) {
      let results;
      try { results = skills(resolve(this.env.HOME ?? homedir()), this.version, { force, preview: !sync }); }
      catch { results = [{ host: 'template', state: 'unsafe_or_unwritable' }]; }
      for (const { host, state } of results) {
        this.result.checks.push({ name: 'skill:' + host, state });
        if (['modified', 'unsafe_or_unwritable'].includes(state)) this.result.warnings.push('Skill ' + host + ': ' + state + '.');
      }
    }
  }

  async start(name) {
    const server = name === 'server';
    const key = server ? random() : undefined;
    const generation = random();
    const args = server ? [...(this.transition ? ['server'] : []), '--managed-generation', generation, '--listen', '127.0.0.1:' + this.manifest.port, '--db', this.serverDB,
      '--artifacts', this.artifacts, '--config', this.configFile] : [daemonEntry, this.home, origin(this.manifest.port), generation, this.mode, this.backend];
    const path = join(this.logs, name + '.log');
    const previous = join(this.logs, name + '.log.1');
    let child;
    try {
      if (inspect(previous)) closeSync(privateFile(previous));
      closeSync(privateFile(path, constants.O_WRONLY | constants.O_CREAT | constants.O_APPEND, true));
      child = spawn(server ? this.binary : process.execPath, args, {
        detached: true, env: { ...this.childEnv,
          ...(key ? { CONNIE_MANAGED_INSTANCE: key, CONNIE_MANAGED_LOG: path, CONNIE_HOST_MODE: this.mode } : {}),
          ...(!server && this.transition && this.env.CONNIE_SESSION_PROVIDER ?
            { CONNIE_SESSION_PROVIDER: this.env.CONNIE_SESSION_PROVIDER } : {}) },
        stdio: ['pipe', 'ignore', 'ignore'],
      });
      child.stdin.on('error', () => {});
      await once(child, 'spawn');
      const identity = processIdentity(child.pid, generation);
      if (!identity) throw Error('child_identity');
      this.manifest[name] = { pid: child.pid, generation, ...identity, ...(key ? { key, config_hash: this.configHash } : {}) };
      writeJSON(this.manifestFile, this.manifest);
      child.stdin.end(Buffer.from([1]));
      child.unref();
    } catch {
      child?.stdin.destroy();
      fail(5, 'Could not start ' + name + '. Check connie logs.');
    }
  }

  async terminate(name) {
    const record = this.manifest?.[name];
    const send = signal => {
      if (!owned(record)) return;
      if (process.platform === 'linux') {
        const result = execFileSyncSafe(this.binary, ['--signal-managed',
          [record.pid, record.start, record.command, signal, ...(this.transition ? [record.generation] : [])].join(',')], this.childEnv);
        if (!result && owned(record)) fail(5, 'Could not safely signal the managed ' + name + '.');
      } else {
        if (this.transition) fail(5, 'Authenticated shutdown is required on Darwin.');
        // Darwin POSIX signals address numeric PIDs. The ownership check narrows
        // but cannot eliminate reuse between ps and kill on the fallback path.
        try { process.kill(record.pid, signal); }
        catch (error) { if (error.code !== 'ESRCH') throw error; }
      }
    };
    await stopOwnedProcess(name, { isOwned: () => owned(record), signalOwned: send,
      requestShutdown: () => this.requestShutdown(name, record) });
  }

  clearChannel() {
    rmSync(this.pointer, { force: true });
    for (const name of readdirSync(this.run)) {
      if (/^cc-[A-Za-z0-9]+$/.test(name)) rmSync(join(this.run, name), { recursive: true, force: true });
    }
  }

  async stop(component = 'all') {
    this.identity = this.read(this.identityFile);
    if (component !== 'server') {
      await this.terminate('daemon');
      this.clearChannel();
      rmSync(join(this.run, 'worker.sock'), { force: true });
      if (this.manifest) delete this.manifest.daemon;
    }
    if (component !== 'daemon') {
      await this.terminate('server');
      if (this.manifest) delete this.manifest.server;
    }
    saveManifest(this);
    this.result.state = 'stopped';
  }
}

function execFileSyncSafe(file, args, env) {
  try { execFileSync(file, args, { env, timeout: 1800, killSignal: 'SIGKILL', stdio: 'ignore' }); return true; }
  catch { return false; }
}

function saveManifest({ manifest, manifestFile }) {
  if (manifest?.server || manifest?.daemon) writeJSON(manifestFile, manifest);
  else rmSync(manifestFile, { force: true });
}

export async function runUp(instance, values, result, signal, foreground) {
  let release = await instance.lock();
  try {
    instance.load();
    const old = instance.manifest;
    instance.mode = values.mock ? 'mock' : 'real';
    instance.backend = values['router-backend'] ?? 'app-server';
    result.host_mode = instance.mode;
    if (instance.savedMode && instance.savedMode !== instance.mode) {
      fail(4, 'This CONNIE_HOME belongs to ' + instance.savedMode + ' mode. Use a separate directory for ' + instance.mode + ' mode.');
    }
    const port = values.port ?? old?.port ?? instance.savedPort;
    const active = ['server', 'daemon'].some(name => owned(old?.[name]));
    if (active && (old.port !== port || old.version !== instance.version || foreground)) {
      fail(4, 'A managed instance is already active. Stop it before changing port, version or foreground mode.');
    }
    if (!owned(old?.server) && !await portAvailable(port)) conflict(port);
    await instance.sqlite();
    result.checks.push({ name: 'sqlite', state: 'ready' });
    instance.configIdentity(true);
    result.checks.push({ name: 'config', state: 'ready' });
    let reuseServer = old?.port === port && await instance.health();
    if (reuseServer && old.host_mode && (old.host_mode !== instance.mode || old.backend !== instance.backend)) {
      fail(4, 'Stop the managed instance before changing host mode or Router backend.');
    }
    await instance.optional({ sync: true, force: values['force-skill'], skip: values['no-skill-sync'] });
    signal.throwIfAborted();
    const keepDaemon = old?.port === port && !old.server && old.host_mode === instance.mode &&
      old.backend === instance.backend && await instance.daemonReady();
    if ((!reuseServer || !old.host_mode) && !keepDaemon) {
      await instance.terminate('daemon');
      await instance.terminate('server');
      instance.clearChannel();
      reuseServer = false;
      instance.manifest = { schema_version: 1, version: instance.version, port, host_mode: instance.mode, backend: instance.backend };
      if (!await portAvailable(port)) conflict(port);
    }
    const started = [];
    try {
      if (!reuseServer) {
        started.push('server');
        await instance.start('server');
        if (!await waitFor(() => !owned(instance.manifest.server) || instance.health(), 8500, signal) ||
            !await instance.health()) {
          if (!await portAvailable(port)) conflict(port);
          fail(5, 'Managed Server did not pass authenticated health checks. Run connie logs --component server.');
        }
      }
      if (!await instance.daemonReady()) {
        await instance.terminate('daemon');
        instance.clearChannel();
        started.push('daemon');
        await instance.start('daemon');
        if (!await waitFor(() => !owned(instance.manifest.daemon) || instance.daemonReady(), 8500, signal) ||
            !await instance.daemonReady()) fail(5, 'Daemon IPC or collaboration startup failed. Run connie logs --component daemon.');
      }
      if (!await instance.healthChecks()) fail(5, 'A component exited before startup completed. Run connie logs.');
      signal.throwIfAborted();
      instance.saveUser(port);
      if (port !== instance.savedPort || !instance.savedMode) {
        writeJSON(instance.portFile, { schema_version: 1, port, host_mode: instance.mode });
      }
    } catch (error) {
      for (const name of started.reverse()) {
        await instance.terminate(name);
        delete instance.manifest[name];
      }
      if (started.includes('daemon')) instance.clearChannel();
      saveManifest(instance);
      throw error;
    }
  } finally {
    await release();
  }
  hostState(result);
  if (!values.json && !values['no-open']) await openBrowser(instance, result);
  if (!foreground) return;
  foreground();
  while (!signal.aborted && await instance.health() && await instance.daemonReady()) {
    await delay(250, undefined, { signal }).catch(() => {});
  }
  // A concurrent stop may have already released this instance.
  const former = instance.manifest;
  release = await instance.lock().catch(error => {
    if (error.code !== 4) throw error;
  });
  if (release) {
    try {
      instance.load();
      if (instance.manifest?.server?.key === former.server?.key) await instance.stop();
    } finally { await release(); }
  }
  if (!signal.aborted) fail(5, 'Foreground instance stopped or became unhealthy.');
}

async function openBrowser(instance, result) {
  try {
    const mac = process.platform === 'darwin';
    if (!mac && !instance.env.DISPLAY && !instance.env.WAYLAND_DISPLAY) throw Error('headless');
    await exec(mac ? '/usr/bin/open' : 'xdg-open', [result.url], {
      env: instance.childEnv, timeout: 1500, killSignal: 'SIGKILL', maxBuffer: 4096,
    });
  } catch { result.warnings.push('Could not open a browser. Open the displayed workbench URL manually.'); }
}

function logText(path) {
  if (!inspect(path)) return '';
  const fd = privateFile(path);
  try { return readFileSync(fd, 'utf8'); }
  finally { closeSync(fd); }
}

const allowedEvents = new Set(['http.listening', 'process.failed', 'http.runtime_error', 'daemon.ready', 'daemon.failed', 'daemon.stopped']);
const logFields = {
  operation: /^(?:poll|recover|report|release|claim|consume|start|attach|router|worker)$/,
  stage: /^(?:execute|backoff|grant)$/,
  result: /^(?:retry|failed|ok|skipped|unknown)$/,
  reason: /^(?:unavailable|denied|conflict|expired|host_timeout|ok|argument[s]?|config_read|config_invalid|server_open|listen|serve|shutdown|startup_cancelled|http_server)$/,
};

function logRecords(component, input) {
  return input.split('\n').filter(Boolean).map(line => {
    try {
      const item = JSON.parse(line);
      const safe = { component, event: allowedEvents.has(item.event) ? item.event : 'diagnostic' };
      if (typeof item.time === 'string' && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(item.time)) safe.time = item.time;
      for (const [key, pattern] of Object.entries(logFields)) {
        if (typeof item[key] === 'string' && pattern.test(item[key])) safe[key] = item[key];
      }
      if (Number.isSafeInteger(item.elapsed_ms)) safe.elapsed_ms = item.elapsed_ms;
      return safe;
    } catch { return { component, event: 'diagnostic' }; }
  });
}

async function logs(instance, values, result, emit, signal) {
  const names = values.component && values.component !== 'all' ? [values.component] : ['server', 'daemon'];
  const previous = new Map();
  const read = initial => names.flatMap(name => {
    const path = join(instance.logs, name + '.log');
    const rotated = logText(path + '.1');
    const current = logText(path);
    const before = previous.get(name);
    previous.set(name, current);
    const fresh = initial ? rotated + current :
      current.startsWith(before) ? current.slice(before.length) :
        (rotated.startsWith(before) ? rotated.slice(before.length) : '') + current;
    return logRecords(name, fresh);
  }).sort((a, b) => (a.time ?? '').localeCompare(b.time ?? ''));
  const tail = values.tail ?? 100;
  const initial = tail === 0 ? (read(true), []) : read(true).slice(-tail);
  result.state = 'logs';
  if (!values.follow) { result.entries = initial; return; }
  for (const entry of initial) emit({ ...entry, schema_version: 1, command: 'logs' });
  while (!signal.aborted) {
    await delay(250, undefined, { signal }).catch(() => {});
    for (const entry of read(false)) emit({ ...entry, schema_version: 1, command: 'logs' });
  }
}

function hostState(result) {
  if (result.host_mode === 'mock') result.warnings.push('Mock host · simulated execution.');
  else if (result.host?.state !== 'ready') result.warnings.push('Real Codex host: ' + (result.host?.reason ?? 'unverified') +
    '. Check connie doctor and the isolated router-home and worker-home sign-ins.');
  result.state = result.warnings.length ? 'degraded' : 'ready';
}

// The L2 harness provides the manifest of the instance it started.
export async function restartServerForL2(env, expected, signal) {
  if (env.CONNIE_L2_SMOKE !== '1' || !env.CONNIE_HOME) fail(2, 'L2 requires an explicit isolated home.');
  const instance = new Instance(env, {});
  instance.homeDirectories(false);
  const release = await instance.lock();
  try {
    instance.load();
    const current = instance.manifest;
    if (current?.host_mode !== 'real' || ['server', 'daemon'].some(name =>
      !owned(current[name]) || current[name].generation !== expected?.[name]?.generation)) {
      fail(4, 'The L2 instance no longer matches the processes started by the harness.');
    }
    instance.mode = current.host_mode;
    instance.configIdentity(false);
    if (!await instance.health() || !await instance.daemonReady()) fail(5, 'The L2 instance is unhealthy.');
    await instance.terminate('server');
    await instance.start('server');
    if (!await waitFor(() => instance.health(), 8500, signal) || !owned(current.daemon)) {
      fail(5, 'Server-only restart did not preserve the L2 Daemon.');
    }
    return { server: current.server.pid, daemon: current.daemon.pid };
  } finally { await release(); }
}

export async function manage(command, args, env, options = {}) {
  const result = { schema_version: 1, command, state: 'error', checks: [], warnings: [], errors: [] };
  const json = args.some(arg => arg === '--json' || arg.startsWith('--json='));
  const output = options.stdout ?? process.stdout;
  const emit = value => {
    const item = options.transitionBinary ? { ...value, runtime: 'node-transition' } : value;
    const text = () => [
      item.command + ' ' + (item.state ?? item.event), item.runtime && 'runtime=' + item.runtime,
      item.url, item.component, item.host_mode && 'host_mode ' + item.host_mode,
      item.host && JSON.stringify(item.host), item.codex && JSON.stringify(item.codex),
      item.worker_codex && JSON.stringify(item.worker_codex),
      ...(item.entries ?? []).map(entry => JSON.stringify(entry)),
      ...(item.checks ?? []).map(check => check.name + ' ' + check.state + (check.pid ? ' pid ' + check.pid : '')),
      ...(item.warnings ?? []), ...(item.errors ?? []),
    ].filter(Boolean).join('\n');
    return output.write((json ? JSON.stringify(item) : text()) + '\n');
  };
  let code = 0;
  let stream = false;
  let reported = false;
  const abort = new AbortController();
  const halt = () => abort.abort();
  process.on('SIGTERM', halt);
  process.on('SIGINT', halt);
  const signal = options.signal ? AbortSignal.any([options.signal, abort.signal]) : abort.signal;
  try {
    const values = argumentsFor(command, args);
    const instance = new Instance(env, result, options.transitionBinary);
    const exists = !!inspect(instance.home);
    if (['up', 'doctor'].includes(command)) {
      instance.runtime();
      await instance.packagedDependencies();
      result.checks.push({ name: 'runtime', state: 'ready' });
    }
    if (exists || command === 'up') instance.homeDirectories(command === 'up');
    if (command === 'logs') {
      stream = values.follow;
      await logs(instance, values, result, emit, signal);
    } else if (command === 'up') {
      await runUp(instance, values, result, signal, values.foreground && (() => { emit(result); reported = true; }));
    } else if (command === 'stop') {
      if (inspect(instance.run)) {
        const release = await instance.lock();
        try { instance.load(); await instance.stop(values.component); }
        finally { await release(); }
      } else result.state = 'stopped';
    } else {
      instance.load();
      const before = instance.manifest;
      result.host_mode = before?.host_mode ?? instance.savedMode;
      if (command === 'doctor' || before) instance.configIdentity(false);
      const active = before && ['server', 'daemon'].some(name => owned(before[name]));
      if (command === 'doctor') {
        await instance.sqlite();
        result.checks.push({ name: 'sqlite', state: 'ready' });
        if (active && !await instance.healthChecks()) fail(5, 'Managed instance is unhealthy. See connie logs and restart it.');
        result.host_mode ??= 'real';
        await instance.optional();
        if (!active && !await portAvailable(before?.port ?? instance.savedPort)) conflict(before?.port ?? instance.savedPort);
        result.checks.push({ name: 'loopback', state: 'ready' });
        if (active) hostState(result);
        else result.state = result.warnings.length ? 'degraded' : 'ready';
      } else if (!before) {
        result.state = 'stopped';
        code = 6;
      } else if (!await instance.healthChecks()) {
        result.state = active ? 'unhealthy' : 'stopped';
        result.errors.push(active ? 'A managed component is unavailable.' : 'Recorded processes have exited or no longer match their start identity.');
        code = 6;
      } else {
        hostState(result);
      }
    }
  } catch (error) {
    code = error instanceof Failure ? error.code : signal.aborted ? 5 : 1;
    if (command === 'status' && code !== 2) code = 6;
    result.state = command === 'status' && code === 6 ? 'unhealthy' : 'error';
    result.errors.push(error instanceof Failure ? error.message : signal.aborted ? 'Operation interrupted.' : 'Internal Connie error.');
  } finally {
    process.removeListener('SIGTERM', halt);
    process.removeListener('SIGINT', halt);
  }
  if ((!reported && !stream) || (stream && code)) emit(result);
  return code;
}
