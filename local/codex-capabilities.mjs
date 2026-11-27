import { execFile } from 'node:child_process';
import { constants, statSync } from 'node:fs';
import { access, lstat, mkdtemp, realpath, rm, stat } from 'node:fs/promises';
import { homedir, tmpdir } from 'node:os';
import { delimiter, isAbsolute, join, relative, sep } from 'node:path';
import { promisify } from 'node:util';

const exec = promisify(execFile);

export function parseCodexVersion(raw) {
  const match = /^(?:codex(?:-cli)?(?:\s+|\/))?v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-([\da-z-]+(?:\.[\da-z-]+)*))?(?:\+([\da-z-]+(?:\.[\da-z-]+)*))?$/i.exec(String(raw).trim());
  if (!match || match.slice(1, 4).some(part => !Number.isSafeInteger(Number(part))) ||
      match[4]?.split('.').some(part => /^0\d+$/.test(part))) return null;
  const [, a, b, c, prerelease, build] = match;
  return { raw: match[0], version: [a, b, c].join('.') + (prerelease ? '-' + prerelease : '') +
    (build ? '+' + build : ''), major: Number(a), minor: Number(b), patch: Number(c),
    prerelease: prerelease ?? null, build: build ?? null };
}

export async function resolveExecutable(name, env) {
  const paths = isAbsolute(name) ? [name] : (env.PATH ?? '').split(delimiter)
    .filter(isAbsolute).map(path => join(path, name));
  for (const candidate of paths) {
    try {
      const path = await realpath(candidate);
      await access(path, constants.X_OK);
      if ((await stat(path)).isFile()) return path;
    } catch { /* Try the next PATH candidate. */ }
  }
  return null;
}

function executableIdentity(path) {
  const { dev, ino, size, mtimeNs, ctimeNs } = statSync(path, { bigint: true });
  return [dev, ino, size, mtimeNs, ctimeNs].join(':');
}

export function assertCodexIdentity(probe) {
  if (!probe.identity || executableIdentity(probe.path) !== probe.identity) throw Error('codex_binary_changed');
}

export function isolatedCodexEnv(env, home) {
  return { ...Object.fromEntries(['PATH', 'LANG', 'LC_ALL', 'LC_CTYPE', 'TERM']
    .filter(key => env[key] !== undefined).map(key => [key, env[key]])),
    HOME: home, CODEX_HOME: home, XDG_CONFIG_HOME: home, XDG_DATA_HOME: home, XDG_STATE_HOME: home };
}

export async function safeCodexHome(home, userHome = homedir()) {
  try {
    const defaultHome = join(userHome, '.codex');
    const alias = await realpath(defaultHome).catch(error => {
      if (error.code !== 'ENOENT') throw error;
      return defaultHome;
    });
    if ([defaultHome, alias].some(path => {
      const rel = relative(path, home);
      return rel === '' || !isAbsolute(rel) && rel !== '..' && !rel.startsWith('..' + sep);
    })) return false;
    const info = await lstat(home);
    if (!info.isDirectory() || await realpath(home) !== home ||
        info.uid !== process.getuid() || (info.mode & 0o077)) return false;
    for (const name of ['auth.json', 'config.toml', '.codex']) {
      const entry = await lstat(join(home, name)).catch(error => {
        if (error.code !== 'ENOENT') throw error;
      });
      if (entry && (name === '.codex' || !entry.isFile() || entry.nlink !== 1 ||
          entry.uid !== process.getuid() || (entry.mode & 0o077))) return false;
    }
    return true;
  } catch { return false; }
}

export async function codexCommand(path, args, { env, cwd = '/', timeout = 1500 } = {}) {
  try {
    const { stdout, stderr } = await exec(path, args, { env, cwd, timeout,
      maxBuffer: 128 * 1024, killSignal: 'SIGKILL' });
    return { ok: true, output: stdout + stderr };
  } catch (error) {
    return { ok: false, output: (error.stdout ?? '') + (error.stderr ?? ''),
      timedOut: error.killed === true };
  }
}

export async function probeCodex({ env, home, binary = env.CONNIE_CODEX_BIN ?? 'codex' }) {
  const path = binary === 'codex' || isAbsolute(binary) ? await resolveExecutable(binary, env) : null;
  const result = { path, version: null, version_raw: null, prerelease: null, build: null,
    probe_level: 'none', capabilities: {}, login: 'unverified', state: 'missing', reason: 'codex_missing' };
  if (!path) return result;
  try { Object.defineProperty(result, 'identity', { value: executableIdentity(path) }); }
  catch { return { ...result, state: 'incompatible', reason: 'codex_binary_unavailable' }; }
  const safe = await safeCodexHome(home, env.HOME);
  const probeHome = safe ? home : await mkdtemp(join(tmpdir(), 'connie-codex-probe-')).catch(() => null);
  if (!probeHome) return { ...result, state: 'incompatible', reason: 'probe_home_unavailable' };
  try { return await probeRuntime(result, { env: isolatedCodexEnv(env, probeHome), cwd: probeHome }, safe); }
  finally { if (!safe) await rm(probeHome, { recursive: true, force: true }); }
}

async function probeRuntime(result, options, safe) {
  const { path } = result;
  const version = await codexCommand(path, ['--version'], options);
  const parsed = version.ok && parseCodexVersion(version.output.split(/\r?\n/).find(line => /^codex(?:-cli)?\s/i.test(line.trim())) ?? version.output);
  if (!parsed) return { ...result, state: 'incompatible', reason: version.timedOut ? 'version_timeout' : 'version_unknown' };
  Object.assign(result, { version: parsed.version, version_raw: parsed.raw, prerelease: parsed.prerelease,
    build: parsed.build });
  if (parsed.major === 0 && (parsed.minor < 165 ||
      parsed.minor === 165 && parsed.patch === 0 && parsed.prerelease)) {
    return { ...result, state: 'incompatible', reason: 'version_below_minimum' };
  }
  result.probe_level = 'help_only';
  const [app, run, resume, login] = await Promise.all([
    ['app-server', '--help'], ['exec', '--help'], ['exec', 'resume', '--help'], ['login', '--help'],
  ].map(args => codexCommand(path, args, options)));
  result.capabilities = {
    app_server: app.ok && /--listen\b/.test(app.output),
    exec_json: run.ok && /--json\b/.test(run.output),
    exec_resume: resume.ok && /--json\b/.test(resume.output) && /SESSION_ID/i.test(resume.output),
    login_status: login.ok && /\bstatus\b/.test(login.output),
    exec_isolation: run.ok && /--ignore-user-config\b/.test(run.output) && /--ignore-rules\b/.test(run.output),
  };
  if (safe && result.capabilities.login_status) {
    const status = await codexCommand(path, ['login', 'status'], options);
    result.login = /\bnot logged in\b/i.test(status.output) ? 'not_logged_in' :
      status.ok && /\blogged in\b/i.test(status.output) ? 'logged_in' : status.timedOut ? 'timeout' : 'unverified';
  }
  if (!result.capabilities.app_server && !(result.capabilities.exec_json && result.capabilities.exec_resume)) {
    return { ...result, state: 'incompatible', reason: 'backend_unavailable' };
  }
  result.state = result.login === 'logged_in' ? 'detected' : 'unauthenticated';
  result.reason = result.login === 'logged_in' ? null :
    !safe ? 'isolated_home_unavailable' : result.login === 'not_logged_in' ? 'isolated_home_not_logged_in' :
      result.login === 'timeout' ? 'login_timeout' : 'login_unverified';
  return result;
}
