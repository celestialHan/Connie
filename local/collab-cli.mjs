import { randomUUID } from 'node:crypto';
import { chmod, mkdir, readFile, rename, rm, stat, writeFile } from 'node:fs/promises';
import { homedir } from 'node:os';
import { isAbsolute, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { parseArgs } from 'node:util';
import { setTimeout as delay } from 'node:timers/promises';
import { callUserControl, hash, route } from './daemon-control.mjs';
import { HttpError, serverOrigin, Transport } from './http.mjs';

const defs = {
  'session open': ['user', 'cwd', 'tool'], login: ['user'], status: ['user', 'worker', 'watch?', 'intervene?'],
  'daemon start': ['user'], 'daemon stop': ['user'], 'daemon status': ['user'], 'skill install': ['user'],
  'approvals list': ['user'], 'approvals approve': ['user', 'binding-hash', '@spawn'],
  'approvals reject': ['user', 'binding-hash', '@spawn'],
  'collab start': ['worker', 'goal'], attach: ['worker', 'space', 'name', 'cwd', 'session', 'mode'], detach: ['worker', 'session'],
  inbox: ['worker', 'session', 'ack'], claim: ['worker', 'session', '@task'],
  report: ['worker', 'seq', 'summary', 'evidence', 'session', 'task', 'outcome', '@kind'], 'artifact add': ['worker', '@file'],
  'ask-router': ['worker', 'session', '@text'], context: ['worker', 'session', 'watch?'],
  'space view': ['router'], 'workers list': ['router'], 'collab log': ['router'], 'artifacts list': ['router'],
  dispatch: ['router', 'worker', 'instruction'], steer: ['router', 'task', 'instruction'],
  cancel: ['router', 'task', 'reason'], 'decision request': ['router', 'question'],
  reply: ['router', 'message', 'text'],
  'collab finish': ['router', 'summary'], 'worker spawn': ['router', 'role', 'cwd', 'tool', 'reason'],
};
const cooperativeHelp = {
  attach: 'connie attach --space ID [--name NAME] [--cwd DIRECTORY] [--session CS_ID] [--json]',
  inbox: 'connie inbox --session CS_ID [--ack ITEM_ID] [--json]',
  claim: 'connie claim TASK_ID --session CS_ID [--json]',
  report: 'connie report progress|blocked|result --task TASK_ID --session CS_ID [--summary TEXT] [--outcome succeeded|failed|cancelled] [--json]',
  'ask-router': 'connie ask-router TEXT --session CS_ID [--json]',
  context: 'connie context --session CS_ID [--watch] [--json]',
  detach: 'connie detach --session CS_ID [--json]',
};
const fail = (status = 400, code = 'invalid_request') => new HttpError(status, code);
const denied = () => fail(403, 'unauthorized');
const unavailable = () => fail(409, 'not_ready');
const requireValue = value => { if (!value) throw fail(); return value; };
const key = value => {
  if (typeof value !== 'string' || !value || value.length > 1024) throw fail();
  return value;
};

function parse(argv, transition = false) {
  const args = argv.filter(value => value !== '--json');
  const name = Object.hasOwn(defs, args[0] + ' ' + args[1]) ? args.splice(0, 2).join(' ') : args.shift();
  if (!Object.hasOwn(defs, name)) throw fail();
  const [role, ...fields] = defs[name];
  const options = Object.fromEntries(fields.filter(field => !field.startsWith('@')).map(field =>
    [field.replace(/\?$/, ''), { type: field.endsWith('?') ? 'boolean' : 'string' }]));
  const { tokens, values, positionals } = parseArgs({ args, options, tokens: true, allowPositionals: true });
  const names = tokens.filter(token => token.kind === 'option').map(token => token.name);
  if (new Set(names).size !== names.length || positionals.length !== fields.filter(field => field.startsWith('@')).length) throw fail();
  return { name, role, values, arg: positionals[0] };
}

function sanitized(value, secrets) {
  if (typeof value === 'string') {
    for (const secret of secrets) if (secret) value = value.replaceAll(secret, '[redacted]');
    return value;
  }
  if (Array.isArray(value)) return value.map(item => sanitized(item, secrets));
  if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value)
    .filter(([name]) => name === 'ticket_state' || !/token|bearer|authorization|proof|ticket|registration_hash|registration_secret/i.test(name))
    .map(([name, item]) => [name, sanitized(item, secrets)]));
  return value;
}

class DeviceState {
  constructor(home) { this.home = resolve(home); }
  async read(file) {
    try { return JSON.parse(await readFile(join(this.home, file), 'utf8')); }
    catch (error) { if (error.code !== 'ENOENT') throw error; }
  }
  async write(file, value) {
    await mkdir(this.home, { recursive: true, mode: 0o700 });
    const path = join(this.home, file);
    const pending = path + '.' + randomUUID();
    try {
      await writeFile(pending, JSON.stringify(value), { mode: 0o600, flag: 'wx' });
      await rename(pending, path);
    } finally { await rm(pending, { force: true }); }
  }
  remove(file) { return rm(join(this.home, file), { force: true }); }
}

class CLI {
  constructor(options, command) {
    this.options = options;
    this.env = options.env ?? process.env;
    this.command = command;
    this.stage = command.name;
    this.meta = {};
    this.cooperativeSecrets = new Set();
    this.id = options.id ?? randomUUID;
    this.state = new DeviceState(command.role === 'user'
      ? this.env.CONNIE_HOME ?? join(homedir(), '.connie')
      : this.env.CONNIE_ROLE_HOME ?? join(homedir(), '.connie-roles', command.role));
    this.session = options.session ?? (() => JSON.parse(this.env.CONNIE_SESSION ?? '{}'));
  }

  async setup() {
    const { role, name } = this.command;
    const user = role === 'user' ? await this.state.read('user.json') : undefined;
    this.userToken = role === 'user' ? (name === 'login' ? this.env.CONNIE_USER_TOKEN : user?.token) ?? this.env.CONNIE_USER_TOKEN : undefined;
    this.roleEnv = 'CONNIE_' + role.toUpperCase() + '_TOKEN';
    this.token = role === 'user' ? this.userToken : this.env[this.roleEnv];
    if (!this.token && role !== 'worker') throw denied();
    this.server = serverOrigin(requireValue(this.env.CONNIE_SERVER ?? user?.server));
    if (user?.server && this.server !== user.server && this.userToken && name !== 'login') throw denied();
    if (role === 'router') this.meta.space_id = key(this.env.CONNIE_SPACE_ID);
  }

  transport(token = this.token) {
    if (!token) throw denied();
    return (this.options.transport ?? ((server, credential) => new Transport(server, credential)))(this.server, token);
  }
  get(path) { return this.transport().json('GET', path); }
  post(path, fields, status, requestId = this.id()) {
    return this.transport().json('POST', path, { ...fields, request_id: requestId }, { status });
  }

  async control(command) {
    if (!this.userToken) throw denied();
    const pointer = await this.state.read('daemon.json');
    const file = this.env.CONNIE_CONNECTION_FILE ?? pointer?.connectionFile;
    if (!file || !isAbsolute(file)) throw unavailable();
    if (!this.env.CONNIE_CONNECTION_FILE && pointer.server !== this.server) throw denied();
    const info = await stat(file);
    if (!info.isFile() || (info.mode & 0o077) || (process.getuid && info.uid !== process.getuid())) throw denied();
    const connection = JSON.parse(await readFile(file, 'utf8'));
    if (!isAbsolute(connection.socketPath ?? '')) throw unavailable();
    return (this.options.control ?? callUserControl)(connection, this.userToken, command);
  }

  // A trusted session provider owns the authenticated user-control connection.
  // Role processes receive the scoped credential only through host injection.
  workerControl(session, operation) {
    if (typeof session.control !== 'function' || typeof session.proof !== 'string' || !session.proof) throw denied();
    this.privateProof = session.proof;
    return session.control({ ...operation, proof: session.proof });
  }

  async workerToken(session, { requestId, workerId, spaceId } = {}) {
    if (this.token) return;
    const reply = await this.workerControl(session, { op: 'prepare_worker', request_id: requestId, worker_id: workerId });
    if (reply?.state !== 'prepared' || (workerId && reply.worker_id !== workerId) ||
        (spaceId && reply.space_id !== spaceId) || (requestId && reply.request_id !== requestId)) throw denied();
    this.token = this.env.CONNIE_WORKER_TOKEN;
    if (!this.token) throw unavailable();
  }

  async attach(space, request, session) {
    this.stage = 'attach';
    const attached = await this.workerControl(session, {
      op: 'attach_worker', space_id: space, request_id: request + ':attach',
    });
    if (attached?.space_id !== space || attached.state !== 'attached') throw denied();
    this.token = this.env.CONNIE_WORKER_TOKEN;
    return key(attached.worker_id);
  }

  async startOrAttach(session) {
    const starting = this.command.name === 'collab start';
    const pending = await this.state.read('resume.json');
    if (pending && (pending.server !== this.server || pending.session_id !== session.session_id)) throw denied();
    let resume = pending;
    if (starting) {
      this.stage = 'create';
      if (pending?.space_id) {
        this.meta = { space_id: pending.space_id, request_id: pending.request_id, next: 'attach' };
        this.stage = pending.stage;
        throw unavailable();
      }
      const goal = requireValue(this.command.values.goal);
      if (pending && pending.goal !== goal) throw unavailable();
      const request_id = pending?.request_id ?? session.request_id ?? this.id();
      this.meta.request_id = request_id;
      await this.workerToken(session, { requestId: request_id });
      const scope = requireValue(session.scope);
      resume = { request_id, goal, server: this.server, session_id: key(session.session_id), stage: 'create' };
      await this.state.write('resume.json', resume);
      const created = await this.post(route('spaces'), { goal, scope }, 201, request_id);
      resume = { ...resume, space_id: key(created.space_id), stage: 'attach' };
      await this.state.write('resume.json', resume);
    } else {
      const space = key(this.command.values.space);
      if (pending && pending.space_id !== space) throw denied();
      resume ??= { space_id: space, request_id: this.id(), stage: 'attach' };
    }
    const { space_id, request_id } = resume;
    this.meta = { space_id, request_id, next: 'attach' };
    // S1's one-use create token is deliberately scoped to POST /spaces.
    // The trusted bridge supplies the separately scoped attachment context.
    const previous = this.token;
    this.previousToken = previous;
    this.stage = 'attach';
    const attachedSession = await this.session({ stage: 'attach', space_id, request_id });
    this.token = this.env.CONNIE_WORKER_TOKEN;
    if (starting && this.token === previous) this.token = undefined;
    const workerId = resume.worker_id ?? attachedSession.worker_id ?? this.env.CONNIE_WORKER_ID;
    this.stage = 'attach';
    if (resume.worker_id) await this.workerToken(attachedSession, { workerId, spaceId: space_id });
    const worker_id = resume.worker_id ?? await this.attach(space_id, request_id, attachedSession);
    if (starting || pending) {
      const wake = { ...resume, worker_id, stage: 'wake' };
      await this.state.write('resume.json', wake);
      this.stage = 'wake';
      await this.post(route('spaces', space_id, 'wake'), {}, 202, request_id + ':wake');
      await this.state.remove('resume.json');
    }
    return { space_id, worker_id, request_id, state: starting || pending ? 'wake_accepted' : 'attached', next: 'context' };
  }

  async userCommand() {
    const { name, values, arg } = this.command;
    const status = () => this.control({ op: 'status', worker_id: values.worker });
    if (name === 'status' || name === 'daemon status') {
      if (values.intervene) {
        if (values.watch) throw fail();
        return this.control({ op: 'intervene', worker_id: key(values.worker) });
      }
      return this.watch(status);
    }
    const approvals = () => this.get(route('approvals'));
    if (name === 'login') {
      await approvals();
      await mkdir(this.state.home, { recursive: true, mode: 0o700 });
      await chmod(this.state.home, 0o700);
      await this.state.write('user.json', { server: this.server, token: this.token });
      return { state: 'authenticated', next: 'status' };
    }
    if (name === 'session open') {
      if (values.tool !== 'codex' || !isAbsolute(values.cwd ?? '')) throw fail();
      return this.control({ op: 'open_session', cwd: values.cwd });
    }
    if (name === 'approvals list') return { state: 'listed', ...await approvals() };
    if (name.startsWith('approvals ')) {
      const binding = values['binding-hash'];
      if (!/^[a-f0-9]{64}$/.test(binding ?? '')) throw fail();
      const { items } = await approvals();
      const approval = items.find(row => row.spawn_id === arg);
      if (!approval || approval.binding_hash !== binding) throw denied();
      const { spawn_id, space_id, role, cwd, tool, reason, expires_at, binding_hash } = approval;
      this.emit({ state: 'reviewed', spawn_id, space_id, role, cwd, tool, reason, expires_at, binding_hash });
      this.meta.spawn_id = spawn_id;
      const reply = await this.post(route('approvals', spawn_id), {
        decision: name.endsWith('approve') ? 'approve' : 'reject', binding_hash,
      }, 200);
      return { spawn_id, state: reply.state, next: 'status' };
    }
    await approvals();
    if (name === 'skill install') {
      const destination = join(this.state.home, 'skills', 'collab');
      await mkdir(destination, { recursive: true, mode: 0o700 });
      await writeFile(join(destination, 'SKILL.md'), await readFile(new URL('../skills/collab/SKILL.md', import.meta.url)), { mode: 0o600 });
      return { state: 'installed', skill: 'collab', next: 'status' };
    }
    const host = this.options.daemonHost ?? await this.hostModule(this.env.CONNIE_DAEMON_HOST);
    if (name === 'daemon start') {
      await mkdir(this.state.home, { recursive: true, mode: 0o700 });
      const reply = await host.start({ runDir: this.state.home, userBearerHash: hash(this.token), server: this.server });
      if (!isAbsolute(reply?.connectionFile ?? '')) throw unavailable();
      await this.state.write('daemon.json', { connectionFile: reply.connectionFile, server: this.server });
      return { state: 'started', next: 'daemon status' };
    }
    await this.control({ op: 'status' });
    await host.stop({ connectionFile: this.env.CONNIE_CONNECTION_FILE ?? (await this.state.read('daemon.json'))?.connectionFile });
    await this.state.remove('daemon.json');
    return { state: 'stopped', next: 'daemon start' };
  }

  async hostModule(path) {
    if (!path || !isAbsolute(path)) throw unavailable();
    return import(pathToFileURL(path).href);
  }

  async watch(read) {
    if (!this.command.values.watch) return read();
    const signal = this.options.signal;
    while (!signal?.aborted) {
      const value = await read();
      this.emit(value);
      if (await this.options.stopWatch?.(value)) return undefined;
      try { await delay(1000, undefined, { signal }); }
      catch (error) { if (!signal?.aborted) throw error; }
    }
  }

  async workerCommand() {
    if (!this.options.transitionBinary && !this.options.session && this.env.CONNIE_SESSION_PROVIDER) {
      const provider = await this.hostModule(this.env.CONNIE_SESSION_PROVIDER);
      this.session = provider.session;
    }
    const { name, values, arg } = this.command;
    const session = await this.session({ stage: name });
    if (name === 'collab start' || name === 'attach') return this.startOrAttach(session);
    const workerId = session.worker_id ?? this.env.CONNIE_WORKER_ID;
    const space = key(session.space_id ?? this.env.CONNIE_SPACE_ID);
    this.meta.space_id = space;
    await this.workerToken(session, { workerId, spaceId: space });
    const base = route('spaces', space);
    if (name === 'context') return this.watch(async () => {
      const view = await this.get(base);
      const spawns = await Promise.all((session.spawn_ids ?? []).map(id => this.get(base + '/spawns/' + encodeURIComponent(key(id)))));
      return { ...view, workers: spawns.filter(spawn => spawn.worker_id).map(spawn => ({
        worker_id: spawn.worker_id, state: spawn.launch_state, visible_entry: 'status --worker ' + spawn.worker_id,
      })) };
    });
    if (name === 'detach') return { worker_id: key(workerId), ...await this.post(
      base + '/workers/' + encodeURIComponent(workerId) + '/detach', {}, 202) };
    if (name === 'ask-router') return { state: 'accepted', ...await this.post(base + '/questions', { text: requireValue(arg) }, 202) };
    const task = key(session.task_id ?? this.env.CONNIE_TASK_ID);
    this.meta.task_id = task;
    const taskPath = base + '/tasks/' + encodeURIComponent(task);
    if (name === 'report') {
      const seq = Number(values.seq ?? session.seq);
      if (!Number.isSafeInteger(seq) || seq < 1 || !['progress', 'result', 'blocked'].includes(arg)) throw fail();
      const evidence = values.evidence ? JSON.parse(values.evidence) : session.evidence;
      return { state: 'accepted', ...await this.post(taskPath + '/reports',
        { seq, kind: arg, evidence, summary: values.summary, artifact_ids: session.artifact_ids }, 200) };
    }
    const file = requireValue(arg);
    const info = await stat(file);
    if (!info.isFile() || info.size > 32 * 1024 * 1024) throw fail();
    const bytes = await readFile(file);
    if (bytes.length > 32 * 1024 * 1024) throw fail();
    const artifact_id = hash(bytes);
    await this.post(taskPath + '/artifacts', { artifact_id, hash: artifact_id, size: bytes.length,
      type: 'application/octet-stream' }, 201);
    await this.transport().request('PUT', taskPath + '/artifacts/' + artifact_id, { status: 204, bytes });
    return { artifact_id, state: 'published', next: 'context' };
  }

  async routerCommand() {
    const base = route('spaces', this.meta.space_id);
    const { name, values } = this.command;
    const text = field => requireValue(values[field]);
    const task = () => base + '/tasks/' + encodeURIComponent(key(values.task));
    switch (name) {
      case 'space view': return this.get(base);
      case 'workers list': return this.get(base + '/workers');
      case 'collab log': return this.get(base + '/log');
      case 'artifacts list': return this.get(base + '/artifacts');
      case 'dispatch': return this.post(base + '/tasks', { worker_id: key(values.worker),
        instruction: text('instruction'), scope: requireValue((await this.session({ stage: name })).scope) }, 202);
      case 'steer': return this.post(task() + '/steer', { instruction: text('instruction') }, 202);
      case 'cancel': return this.post(task() + '/cancel', { reason: text('reason') }, 202);
      case 'decision request': return this.post(base + '/decisions', { question: text('question') }, 202);
      case 'reply': return this.post(base + '/messages/' + encodeURIComponent(key(values.message)) + '/replies', { text: text('text') }, 202);
      case 'collab finish': return this.post(base + '/finish', { summary: text('summary') }, 200);
      case 'worker spawn': {
        if (values.tool !== 'codex') throw unavailable();
        return { ...await this.post(base + '/spawns', { role: text('role'), cwd: text('cwd'),
          tool: values.tool, reason: text('reason') }, 202), next: 'approvals list' };
      }
    }
  }

  emit(value) {
    const secrets = [...new Set([this.token, this.userToken, this.env.CONNIE_USER_TOKEN,
      this.env.CONNIE_WORKER_TOKEN, this.env.CONNIE_ROUTER_TOKEN, this.privateProof, this.previousToken, ...this.cooperativeSecrets])];
    const output = sanitized(value, secrets);
    (this.options.print ?? console.log)(JSON.stringify(output, null, this.options.json ? 0 : 2));
  }
}

export async function run(argv, options = {}) {
  let cli;
  const runtime = options.transitionBinary ? { runtime: 'node-transition' } : {};
  try {
    const help = argv.filter(value => value !== '--json');
    if (help.length === 1 && ['--help', '-h', 'help'].includes(help[0]) ||
        help.length === 2 && Object.hasOwn(cooperativeHelp, help[0]) && ['--help', '-h'].includes(help[1])) {
      const commands = help.length === 1 ? Object.values(cooperativeHelp) : [cooperativeHelp[help[0]]];
      const instructions = 'Save the cooperative attach session_id and pass it to follow-up commands. An existing controlled provider keeps the controlled attach path.';
      (options.print ?? console.log)(argv.includes('--json') ? JSON.stringify({ commands, instructions }) : [...commands, '', instructions].join('\n'));
      return 0;
    }
    const command = parse(argv, Boolean(options.transitionBinary));
    cli = new CLI({ ...options, json: argv.includes('--json') }, command);
    const { name, values } = command;
    const bound = values.session !== undefined || cli.env.CONNIE_COLLAB_SESSION !== undefined ||
      cli.env.CONNIE_COLLAB_BINDING !== undefined;
    const controlled = Boolean(options.session || cli.env.CONNIE_SESSION_PROVIDER || cli.env.CONNIE_SESSION ||
      cli.env.CONNIE_WORKER_TOKEN);
    if (values.mode !== undefined && !['cooperative', 'controlled'].includes(values.mode)) throw fail();
    const cooperative = name === 'attach'
      ? values.mode === 'cooperative' || values.mode !== 'controlled' && (bound || !controlled)
      : ['claim', 'inbox'].includes(name) || ['detach', 'context', 'report', 'ask-router'].includes(name) && (bound || !controlled);
    if (!cooperative && (values.session || values.outcome || values.task && name === 'report' ||
        name === 'attach' && (values.name || values.cwd))) throw fail();
    let result;
    if (cooperative) {
      const { cooperativeCommand } = await import('./cooperative-session.mjs');
      result = await cooperativeCommand(cli);
    } else {
      await cli.setup();
      result = await cli[command.role + 'Command']();
    }
    if (result !== undefined) cli.emit({ state: 'accepted', next: 'status', ...cli.meta, ...result });
    return 0;
  } catch (error) {
    const status = error?.status ?? (error instanceof SyntaxError || error instanceof TypeError ? 400 : 503);
    const names = { 400: 'invalid_request', 401: 'unauthorized', 403: 'unauthorized', 404: 'not_found',
      409: 'not_ready', 410: 'expired', 413: 'too_large', 503: 'unavailable' };
    const publicErrors = ['session_required', 'invalid_session', 'invalid_display_name', 'instance_unavailable',
      'cooperative_unavailable', 'binding_conflict', 'request_conflict', 'pending_operation', 'capability_unavailable'];
    const result = { ...cli?.meta, ...runtime, error: publicErrors.includes(error?.code) ? error.code : names[status] ?? 'operation_failed', status, stage: cli?.stage ?? 'arguments' };
    if (cli) cli.emit(result);
    else (options.print ?? console.log)(JSON.stringify(result));
    return 1;
  }
}
