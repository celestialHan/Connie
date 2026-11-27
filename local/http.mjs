import http from 'node:http';
import https from 'node:https';
import { CONTROL_LIMIT, decodeJSON } from './wire.mjs';

export function serverOrigin(value) {
  const url = new URL(value);
  if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password ||
      url.pathname !== '/' || url.search || url.hash) {
    throw new Error('--server must be an HTTP(S) origin');
  }
  return url.origin;
}

const segment = id => /^\.+$/.test(id) ? id.replaceAll('.', '%2E') : encodeURIComponent(id);
export const artifactRoute = (task, artifact) => `/v1/artifacts/${segment(task)}/${segment(artifact)}`;

export class HttpError extends Error {
  constructor(status, code) {
    super(`HTTP ${status} ${code}`);
    this.status = status;
    this.code = code;
  }
}

export class Transport {
  constructor(origin, token) {
    this.server = new URL(origin);
    this.token = token;
    this.send = this.server.protocol === 'https:' ? https.request : http.request;
  }

  async request(method, path, { json, bytes, limit = CONTROL_LIMIT, status = 200 } = {}) {
    const headers = { Authorization: `Bearer ${this.token}`, 'Accept-Encoding': 'identity' };
    const body = json === undefined ? bytes : Buffer.from(JSON.stringify(json));
    if (body) {
      headers['Content-Type'] = json === undefined ? 'application/octet-stream' : 'application/json';
      headers['Content-Length'] = body.length;
    }
    return new Promise((resolve, reject) => {
      const req = this.send(this.server, { method, path, headers, agent: false }, async response => {
        try {
          const success = response.statusCode === status;
          const cap = success ? limit : CONTROL_LIMIT;
          const chunks = [];
          let size = 0;
          for await (const chunk of response) {
            size += chunk.length;
            if (size > cap) throw new Error('too_large: HTTP response');
            chunks.push(chunk);
          }
          const buffer = Buffer.concat(chunks, size);
          if (!success) {
            let code = 'unexpected_response';
            try {
              const parsed = decodeJSON(buffer);
              if (typeof parsed?.code === 'string' && /^[a-z_]{1,64}$/.test(parsed.code)) code = parsed.code;
            } catch {
              // Preserve the HTTP status even when the error response is malformed.
            }
            const error = new HttpError(response.statusCode, code);
            error.server_epoch = response.headers['x-connie-server-epoch'];
            const retry = response.headers['retry-after'];
            if (retry && /^\d+$/.test(retry) && Number.isSafeInteger(Number(retry) * 1000)) error.retry_after = Number(retry) * 1000;
            else if (retry && Number.isFinite(Date.parse(retry))) error.retry_after = Math.max(0, Date.parse(retry) - Date.now());
            throw error;
          }
          if (response.headers['content-encoding'] && response.headers['content-encoding'] !== 'identity') {
            throw new Error('invalid_request: response content encoding');
          }
          resolve({ buffer, headers: response.headers });
        } catch (error) {
          reject([401, 403].includes(response.statusCode) && !(error instanceof HttpError)
            ? new HttpError(response.statusCode, 'unauthorized') : error);
          response.destroy();
        }
      });
      const deadline = setTimeout(() => req.destroy(new Error('HTTP request timed out')), 15000);
      req.on('close', () => clearTimeout(deadline));
      req.on('error', reject);
      req.end(body);
    });
  }

  async json(method, path, json, { poll = false, status = 200 } = {}) {
    const { buffer, headers } = await this.request(method, path, {
      json, status, limit: poll ? CONTROL_LIMIT + 15 : CONTROL_LIMIT,
    });
    if (!/^application\/json(?:;\s*charset=utf-8)?$/i.test(headers['content-type'] ?? '')) {
      throw new Error('invalid_request: expected JSON response');
    }
    return decodeJSON(buffer, poll);
  }
}
