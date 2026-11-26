import { Duplex, Readable, Writable } from 'node:stream';

// Saved developers.openai.com/codex/app-server snapshot 01M845P3X5TGDBX6APNYWF8F8F.txt:47–55,451,460–493.
export const jsonObject = value => value !== null && typeof value === 'object' && !Array.isArray(value);

export class NativeRpcError extends Error {
  constructor(code, beforeWrite = false) {
    super(code);
    this.code = code;
    this.beforeWrite = beforeWrite;
  }
}

// Owns an already connected, dedicated byte-stream pair (which may be one Duplex).
// Its owner must not replace streams, add writers or consume bytes concurrently.
export class AppServerTransport {
  #readable;
  #writable;
  #streams;
  #buffer;
  #used = 0;
  #decoder = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });
  #pending = new Map();
  #next = 0;
  #maxPending;
  #timeout;
  #onFrame;
  #onClose;
  #onRequest;
  #serverPending = new Set();
  #observe;
  #closed = false;

  constructor(connection, onFrame, onClose, { frameBytes = 1024 * 1024,
    maxPending = 16, timeoutMs = 15000, observe, onRequest } = {}) {
    const { readable, writable } = connection ?? {};
    if (!(readable instanceof Readable) || !(writable instanceof Writable || writable instanceof Duplex) ||
        !readable.readable || !writable.writable || readable.readableEncoding ||
        readable.readableObjectMode || writable.writableObjectMode ||
        readable.listenerCount('data') || readable.listenerCount('readable') || writable.writableLength) {
      throw new NativeRpcError('invalid_connected_streams', true);
    }
    for (const [value, max] of [[frameBytes, 1024 * 1024], [maxPending, 16], [timeoutMs, 60000]]) {
      if (!Number.isSafeInteger(value) || value < 1 || value > max) {
        throw new NativeRpcError('invalid_transport_limit', true);
      }
    }
    this.#readable = readable;
    this.#writable = writable;
    this.#streams = [...new Set([readable, writable])];
    this.#buffer = Buffer.alloc(frameBytes);
    this.#maxPending = maxPending;
    this.#timeout = timeoutMs;
    this.#onFrame = onFrame;
    this.#onClose = onClose;
    this.#observe = observe;
    this.#onRequest = onRequest;
    for (const stream of this.#streams) {
      stream.on('error', this.#streamError);
      stream.on('close', this.#end);
    }
    writable.on('finish', this.#end);
    readable.on('end', this.#end);
    readable.on('data', this.#receive);
  }

  get closed() { return this.#closed; }

  #end = () => this.#stop(this.#used ? 'partial_frame' : 'disconnected');
  #streamError = () => this.#stop('stream_error');

  #receive = chunk => {
    if (!Buffer.isBuffer(chunk)) return this.#stop('invalid_frame');
    for (let offset = 0; offset < chunk.length && !this.#closed;) {
      const newline = chunk.indexOf(10, offset);
      const end = newline < 0 ? chunk.length : newline;
      const length = end - offset;
      if (length + this.#used > this.#buffer.length) return this.#stop('frame_limit');
      chunk.copy(this.#buffer, this.#used, offset, end);
      this.#used += length;
      if (newline < 0) return;
      try {
        const frame = JSON.parse(this.#decoder.decode(this.#buffer.subarray(0, this.#used)));
        this.#used = 0;
        this.#route(frame);
      } catch {
        return this.#stop('invalid_frame');
      }
      offset = end + 1;
    }
  };

  #route(frame) {
    if (!jsonObject(frame)) return this.#stop('invalid_frame');
    const hasId = Object.hasOwn(frame, 'id');
    const result = Object.hasOwn(frame, 'result');
    const error = Object.hasOwn(frame, 'error');
    if (Object.hasOwn(frame, 'method')) {
      if (hasId && !this.#onRequest) return this.#stop('server_request');
      if (result || error || typeof frame.method !== 'string' || !frame.method) {
        return this.#stop('invalid_frame');
      }
      if (hasId) {
        if ((!Number.isSafeInteger(frame.id) && typeof frame.id !== 'string') ||
            this.#serverPending.has(frame.id) || this.#serverPending.size >= this.#maxPending) {
          return this.#stop('invalid_server_request');
        }
        this.#serverPending.add(frame.id);
        this.#handleRequest(frame);
        return;
      }
      this.#observe?.(frame.method, frame, false);
      this.#onFrame?.(frame.method, frame.params);
      return;
    }
    if (!hasId || !Number.isSafeInteger(frame.id) || result === error || (error && !jsonObject(frame.error))) {
      return this.#stop('invalid_response');
    }
    const pending = frame.id > 0 && this.#pending.get(frame.id);
    if (!pending) return;
    this.#pending.delete(frame.id);
    clearTimeout(pending.timer);
    if (error) pending.reject(new NativeRpcError('rpc_rejected'));
    else pending.resolve(frame.result);
    this.#observe?.(pending.method, frame, true);
  }

  async #handleRequest({ id, method, params }) {
    let response;
    try { response = { id, result: await this.#onRequest(method, params) }; }
    catch { response = { id, error: { code: -32601, message: 'Request denied' } }; }
    this.#serverPending.delete(id);
    if (this.#closed) return;
    try { this.#write(this.#encode(response)); }
    catch { this.#stop('server_response_failed'); }
  }

  #encode(message) {
    if (this.#closed || !this.#writable.writable) throw new NativeRpcError('disconnected', true);
    let line;
    try {
      line = JSON.stringify(message) + '\n';
    } catch {
      throw new NativeRpcError('invalid_outbound_frame', true);
    }
    const bytes = Buffer.byteLength(line);
    if (bytes > this.#buffer.length + 1) throw new NativeRpcError('frame_limit', true);
    if (this.#writable.writableNeedDrain || this.#writable.writableLength + bytes > this.#buffer.length + 1) {
      throw new NativeRpcError('backpressure', true);
    }
    return line;
  }

  #write(line, done) {
    try {
      this.#writable.write(line, 'utf8', error => {
        if (error) this.#stop('write_failed');
        else done?.();
      });
    } catch {
      this.#stop('write_failed');
    }
  }

  async request(method, params) {
    if (this.#pending.size >= this.#maxPending || this.#next >= Number.MAX_SAFE_INTEGER) {
      throw new NativeRpcError('pending_limit', true);
    }
    const id = ++this.#next;
    const line = this.#encode({ id, method, params });
    return this.#send(id, line, false, method);
  }

  async initialized() {
    // Reserve ID 0 internally for notification write completion, without putting
    // it on the wire or allowing an incoming reply to resolve it.
    if (this.#pending.has(0) || this.#pending.size >= this.#maxPending) {
      throw new NativeRpcError('pending_limit', true);
    }
    const line = this.#encode({ method: 'initialized', params: {} });
    return this.#send(0, line, true);
  }

  #send(id, line, notification, method) {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => this.#stop('rpc_timeout'), this.#timeout);
      this.#pending.set(id, { timer, resolve, reject, method });
      this.#write(line, notification ? () => {
        if (!this.#pending.delete(id)) return;
        clearTimeout(timer);
        resolve();
      } : undefined);
    });
  }

  close() { this.#stop('disconnected'); }

  #stop(code) {
    if (this.#closed) return;
    this.#closed = true;
    this.#buffer = undefined;
    this.#readable.off('data', this.#receive);
    this.#readable.off('end', this.#end);
    this.#writable.off('finish', this.#end);
    for (const { timer, reject } of this.#pending.values()) {
      clearTimeout(timer);
      reject(new NativeRpcError(code));
    }
    this.#pending.clear();
    const onClose = this.#onClose;
    this.#onClose = undefined;
    this.#onFrame = undefined;
    this.#observe = undefined;
    for (const stream of this.#streams) {
      stream.off('close', this.#end);
      stream.off('error', this.#streamError);
      // A pending _write or _destroy may still emit error. This guard captures
      // no adapter state and removes itself on normal Node stream close.
      if (!stream.closed) {
        const ignore = () => {};
        stream.on('error', ignore);
        stream.once('close', () => stream.off('error', ignore));
        try { stream.destroy(); } catch { /* Local settlement already completed. */ }
      }
    }
    try { onClose?.(); } catch { /* Disconnect callbacks cannot reopen the transport. */ }
  }
}
