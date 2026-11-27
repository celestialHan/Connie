import { createHash, randomUUID } from 'node:crypto';
import { mkdtemp, realpath, rm, writeFile } from 'node:fs/promises';
import { createServer, request } from 'node:http';
import { join } from 'node:path';
import { isAbsolute, relative, sep } from 'node:path';
import { HttpError, serverOrigin, Transport } from './http.mjs';

export const hash = value => createHash('sha256').update(value).digest('hex');
export const route = (...parts) => '/v1/collab/' + parts.map(part => encodeURIComponent(part)).join('/');
export const denied = () => new HttpError(403, 'unauthorized');
export const notReady = () => new HttpError(409, 'not_ready');

export async function scopedPath(cwd, scope, grant = scope) {
  if (typeof cwd !== 'string' || !isAbsolute(cwd) ||
      !Array.isArray(scope?.directories) || !scope.directories.length ||
      !Array.isArray(grant?.directories) || !grant.directories.length ||
      !Array.isArray(scope?.actions) || !scope.actions.length ||
      !scope.actions.every(action => grant.actions?.includes(action))) throw denied();
  const [path, ...roots] = await Promise.all([cwd, ...scope.directories, ...grant.directories].map(async dir => {
    if (typeof dir !== 'string' || !isAbsolute(dir)) throw denied();
    return realpath(dir).catch(() => { throw denied(); });
  }));
  const contains = (root, candidate) => {
    const rel = relative(root, candidate);
    return rel !== '..' && !rel.startsWith('..' + sep) && !isAbsolute(rel);
  };
  const allowed = roots.slice(scope.directories.length);
  if (!roots.slice(0, scope.directories.length).some(root => contains(root, path)) ||
      !allowed.some(root => contains(root, path)) ||
      !roots.slice(0, scope.directories.length).every(root => allowed.some(parent => contains(parent, root)))) throw denied();
  return path;
}

export class DaemonControl {
  #send;
  #token;
  #now;
  #credentials = new Map();

  constructor({ server, daemonId, controlToken, send, now = Date.now }) {
    this.server = serverOrigin(server);
    this.daemonId = daemonId;
    if (typeof controlToken !== 'string' || !controlToken) throw denied();
    this.#token = controlToken;
    this.#now = now;
    this.#send = send ?? ((token, method, path, body, status) =>
      new Transport(this.server, token).json(method, path, body, { status }));
  }

  invalidateCredentials() { this.#credentials.clear(); }

  get(path) { return this.#send(this.#token, 'GET', path, undefined, 200); }
  post(path, payload, requestId = randomUUID()) {
    return this.#send(this.#token, 'POST', path, { ...payload, request_id: requestId }, 200);
  }

  async authenticateUser(token, userBearerHash) {
    if (typeof token !== 'string' || hash(token) !== userBearerHash || token === this.#token) throw denied();
    await this.#send(token, 'GET', route('approvals'), undefined, 200);
  }

  async role(role, fields, { refresh = false } = {}) {
    if (!['router', 'worker'].includes(role)) throw denied();
    const key = JSON.stringify([role, fields]);
    let credential = this.#credentials.get(key);
    if (refresh || !credential || credential.expires_at - this.#now() <= 60_000) {
      credential = await this.post(route('tokens'), { ...fields, role });
      if (!credential?.token || credential.token === this.#token ||
          !Number.isSafeInteger(credential.expires_at) || credential.expires_at <= this.#now()) throw denied();
      for (const [other, entry] of this.#credentials) {
        if (other !== key && entry.token === credential.token) throw denied();
      }
      if (fields.attach_mode !== 'cooperative') this.#credentials.set(key, credential);
    }
    return credential;
  }

  asRole(credential, path, payload, status, requestId) {
    return this.#send(credential.token, 'POST', path, { ...payload, request_id: requestId }, status);
  }
}

const controlLimit = 16 * 1024;

async function readControl(stream) {
  const chunks = [];
  let length = 0;
  for await (const chunk of stream) {
    length += chunk.length;
    if (length > controlLimit) throw new HttpError(400, 'invalid_request');
    chunks.push(chunk);
  }
  try { return JSON.parse(Buffer.concat(chunks)); }
  catch { throw new HttpError(400, 'invalid_request'); }
}

export function userControlHandler(handle) {
  return async (req, res) => {
    let status = 200, result;
    try {
      if (req.method !== 'POST' || req.url !== '/control') throw denied();
      const authorization = /^Bearer ([A-Za-z0-9._~+\/-]+=*)$/.exec(req.headers.authorization ?? '');
      if (!authorization) throw denied();
      result = await handle(authorization[1], await readControl(req));
    } catch (error) {
      status = [400, 403, 409].includes(error?.status) ? error.status : 503;
      const publicCodes = ['invalid_display_name', 'binding_conflict', 'capability_unavailable', 'request_conflict'];
    result = { code: publicCodes.includes(error?.code) ? error.code : { 400: 'invalid_request', 403: 'unauthorized', 409: 'not_ready', 503: 'unavailable' }[status] };
    }
    res.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
    res.end(JSON.stringify(result));
  };
}

export async function listenUserControl(runDir, handle) {
  const directory = await mkdtemp(join(await realpath(runDir), 'cc-'));
  const socketPath = join(directory, 'control.sock');
  const connectionFile = join(directory, 'connection.json');
  const server = createServer({ requestTimeout: 10_000, headersTimeout: 5_000 }, userControlHandler(handle));
  server.setTimeout(15_000, socket => socket.destroy());
  const close = async () => {
    if (server.listening) {
      const closed = new Promise(resolve => server.close(resolve));
      server.closeAllConnections();
      await closed;
    }
    await rm(directory, { recursive: true, force: true });
  };
  try {
    await new Promise((resolve, reject) => {
      server.once('error', reject);
      server.listen(socketPath, resolve);
    });
    await writeFile(connectionFile, JSON.stringify({ socketPath }), { flag: 'wx', mode: 0o600 });
    return { socketPath, connectionFile, close };
  } catch (error) {
    await close();
    throw error;
  }
}

export function callUserControl({ socketPath }, userToken, operation, { timeoutMs = 15_000 } = {}) {
  if (typeof userToken !== 'string' || !/^[A-Za-z0-9._~+\/-]+=*$/.test(userToken)) return Promise.reject(denied());
  const body = JSON.stringify(operation);
  return new Promise((resolve, reject) => {
    const req = request({ socketPath, method: 'POST', path: '/control', headers: {
      Authorization: 'Bearer ' + userToken, 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body),
    } }, async res => {
      try {
        const reply = await readControl(res);
        if (res.statusCode !== 200) throw new HttpError(res.statusCode, reply.code);
        resolve(reply);
      } catch (error) { reject(error); }
    });
    req.on('error', reject);
    const timer = setTimeout(() => req.destroy(notReady()), timeoutMs);
    req.on('close', () => clearTimeout(timer));
    req.end(body);
  });
}

export function boundedHost(host, milliseconds) {
  if (!host) return host;
  return new Proxy(host, {
    get(target, key) {
      const method = Reflect.get(target, key, target);
      if (typeof method !== 'function') return method;
      return async (...args) => {
        let timer;
        try {
          return await Promise.race([
            Promise.resolve().then(() => Reflect.apply(method, target, args)),
            new Promise((_, reject) => {
              timer = setTimeout(() => reject(Object.assign(new Error('host deadline'), { code: 'HOST_TIMEOUT' })), milliseconds);
            }),
          ]);
        } finally { clearTimeout(timer); }
      };
    },
  });
}
