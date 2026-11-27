import { createHash, randomUUID } from 'node:crypto';
import { constants, closeSync, fsyncSync, fstatSync, lstatSync, mkdirSync, openSync,
  readSync, realpathSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { artifactRoute } from './http.mjs';
import { createLogger, fatal, linkage } from './logging.mjs';
import { checkRef, envelope } from './wire.mjs';

export const FILE_LIMIT = 32 * 1024 * 1024;
export const TASK_LIMIT = 2 * FILE_LIMIT;
const mediaTypes = new Set(['text/plain', 'text/markdown', 'application/json']);
export const sha256 = bytes => createHash('sha256').update(bytes).digest('hex');

function verify(bytes, { hash, size, type }) {
  if (!mediaTypes.has(type)) throw new Error('unsupported_media_type: artifact');
  if (bytes.length > FILE_LIMIT) throw new Error('too_large: artifact');
  if (bytes.length !== size) throw new Error('invalid_hash: artifact size');
  if (sha256(bytes) !== hash) throw new Error('invalid_hash: artifact digest');
}

export class Artifacts {
  constructor(root, transport, log = createLogger(), scope = {}) {
    this.log = log;
    this.scope = scope;
    try {
      mkdirSync(root, { recursive: true, mode: 0o700 });
      if (lstatSync(root).isSymbolicLink()) throw new Error('artifact directory is a symlink');
      this.root = realpathSync(root);
    } catch (error) {
      this.log('error', 'artifact_root_rejected', scope, error);
      throw error;
    }
    this.transport = transport;
  }

  reject(event, message, row, error) {
    this.log(fatal(error) ? 'error' : 'warn', event, linkage(message, row, this.scope), error);
    throw error;
  }

  path(name) {
    // biome-ignore lint/suspicious/noControlCharactersInRegex: Reject literal NUL in artifact paths.
    if (!name || name === '.' || name === '..' || /[\/\\\x00]/.test(name) ||
        (process.platform === 'win32' && /[:. ]$|:/.test(name)) ||
        realpathSync(this.root) !== this.root) throw new Error('invalid artifact path');
    return join(this.root, name);
  }

  read(name) {
    const path = this.path(name);
    if (lstatSync(path).isSymbolicLink()) throw new Error('artifact file is a symlink');
    const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const stat = fstatSync(fd);
      if (!stat.isFile()) throw new Error('artifact must be a regular file');
      if (stat.size > FILE_LIMIT) throw new Error('too_large: artifact');
      const bytes = Buffer.alloc(stat.size + 1);
      let total = 0;
      while (total < bytes.length) {
        const n = readSync(fd, bytes, total, bytes.length - total, null);
        if (n === 0) break;
        total += n;
      }
      if (total !== stat.size) throw new Error('artifact changed during read');
      return bytes.subarray(0, total);
    } finally {
      closeSync(fd);
    }
  }

  write(name, bytes) {
    const destination = this.path(name);
    const temporary = this.path(`tmp-${randomUUID()}`);
    try {
      writeFileSync(temporary, bytes, { flag: 'wx', mode: 0o600, flush: true });
      renameSync(temporary, destination);
      if (process.platform === 'win32') return;
      const dir = openSync(this.root, constants.O_RDONLY | constants.O_DIRECTORY | constants.O_NOFOLLOW);
      try {
        fsyncSync(dir);
      } finally {
        closeSync(dir);
      }
    } finally {
      try {
        unlinkSync(temporary);
      } catch (error) {
        // biome-ignore lint/correctness/noUnsafeFinally: Surface unexpected cleanup failures.
        if (error.code !== 'ENOENT') throw error;
      }
    }
  }

  async download(dispatch, row) {
    try {
      const inputs = await this.downloadInputs(dispatch);
      if (inputs.length) this.log('info', 'artifact_inputs_staged', linkage(dispatch, row, this.scope));
      return inputs;
    } catch (error) {
      this.reject('artifact_input_rejected', dispatch, row, error);
    }
  }

  async downloadInputs(dispatch) {
    const { task_id, input_artifacts } = dispatch.payload;
    const inputs = new Map();
    for (const { artifact_id, hash } of input_artifacts) {
      if (inputs.has(artifact_id)) {
        if (inputs.get(artifact_id).hash !== hash) throw new Error('hash_conflict: input artifact');
        continue;
      }
      inputs.set(artifact_id, { hash });
    }
    let sizeTotal = 0;
    for (const [id, { hash }] of inputs) {
      const { buffer, headers } = await this.transport.request('GET', artifactRoute(task_id, id), { limit: FILE_LIMIT });
      const length = headers['content-length'];
      const size = /^(0|[1-9][0-9]*)$/.test(length) ? Number(length) : -1;
      const type = headers['content-type'];
      verify(buffer, { hash, size, type });
      sizeTotal += size;
      if (sizeTotal > TASK_LIMIT) throw new Error('too_large: task artifacts');
      const file = `in-${sha256(JSON.stringify([task_id, id, hash]))}`;
      this.write(file, buffer);
      inputs.set(id, { artifact_id: id, hash, size, type, file });
    }
    return [...inputs.values()];
  }

  // Trusted adapters can supply named files directly under the artifact root.
  // Copy each into the spool before storing the corresponding result envelope.
  stage(dispatch, inputs, outputs, row) {
    try {
      const manifests = this.stageOutputs(dispatch, inputs, outputs);
      for (const manifest of manifests) {
        this.log('info', 'artifact_output_staged', linkage(manifest, row, this.scope));
      }
      return manifests;
    } catch (error) {
      this.reject('artifact_output_rejected', dispatch, row, error);
    }
  }

  stageOutputs(dispatch, inputs, outputs) {
    const ids = new Set(inputs.map(input => input.artifact_id));
    let sizeTotal = inputs.reduce((sum, input) => sum + input.size, 0);
    return outputs.map(({ artifact_id, type, file }) => {
      checkRef(artifact_id);
      if (ids.has(artifact_id)) throw new Error('conflict: artifact ID already used');
      ids.add(artifact_id);
      if (!mediaTypes.has(type)) throw new Error('unsupported_media_type: output artifact');
      const bytes = this.read(file);
      sizeTotal += bytes.length;
      if (sizeTotal > TASK_LIMIT) throw new Error('too_large: task artifacts');
      const hash = sha256(bytes);
      const spool = `out-${sha256(JSON.stringify([dispatch.payload.task_id, artifact_id, hash]))}`;
      const manifest = envelope('artifact_manifest', dispatch, {
        artifact_id, hash, size: bytes.length, type, local_ref: spool,
      });
      this.write(spool, bytes);
      return manifest;
    });
  }

  async publish(manifest, row) {
    try {
      await this.publishOutput(manifest);
      this.log('info', 'artifact_output_published', linkage(manifest, row, this.scope));
    } catch (error) {
      this.reject('artifact_publish_rejected', manifest, row, error);
    }
  }

  async publishOutput(manifest) {
    const { task_id, artifact_id, local_ref } = manifest.payload;
    if (!/^out-[0-9a-f]{64}$/.test(local_ref)) throw new Error('invalid artifact spool reference');
    const bytes = this.read(local_ref);
    verify(bytes, manifest.payload);
    await this.transport.request('POST', '/v1/artifacts/manifest', { json: manifest, status: 204, limit: 0 });
    await this.transport.request('PUT', artifactRoute(task_id, artifact_id), { bytes, status: 204, limit: 0 });
  }
}
