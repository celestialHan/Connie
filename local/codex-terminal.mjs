import { spawn } from 'node:child_process';
import { lstat } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import { resolveExecutable, codexCommand } from './codex-capabilities.mjs';

const launcher = fileURLToPath(new URL('./codex-worker-terminal.mjs', import.meta.url));
const quote = value => "'" + value.replaceAll("'", "'\\''") + "'";
const terminalEnv = env => Object.fromEntries(['PATH', 'HOME', 'LANG', 'LC_ALL', 'DISPLAY',
  'WAYLAND_DISPLAY', 'XDG_RUNTIME_DIR', 'DBUS_SESSION_BUS_ADDRESS', 'TERM']
  .filter(key => env[key] !== undefined).map(key => [key, env[key]]));

export async function terminalLauncher(env) {
  const spawnEnv = terminalEnv(env);
  if (process.platform === 'darwin') {
    const iterm = await lstat('/Applications/iTerm.app').catch(() => null);
    return (socket, id) => {
      const line = [process.execPath, launcher, socket, id].map(quote).join(' ');
      const script = iterm ? [
        'on run argv', 'tell application "iTerm2"', 'create window with default profile command (item 1 of argv)',
        'activate', 'end tell', 'end run',
      ] : [
        'on run argv', 'tell application "Terminal"', 'do script (item 1 of argv)', 'activate',
        'end tell', 'end run',
      ];
      return launch('/usr/bin/osascript', [...script.flatMap(value => ['-e', value]), '--', line], spawnEnv);
    };
  }
  if (env.DISPLAY || env.WAYLAND_DISPLAY) {
    for (const [name, prefix] of [['gnome-terminal', ['--']], ['konsole', ['-e']], ['xterm', ['-e']]]) {
      const path = await resolveExecutable(name, env);
      if (path) return (socket, id) => launch(path, [...prefix, process.execPath, launcher, socket, id], spawnEnv);
    }
  }
  const tmux = await resolveExecutable('tmux', env);
  if (!tmux) return;
  const active = await codexCommand(tmux, ['list-clients', '-F', '#{client_session}'], { env: spawnEnv });
  const session = active.output.trim().split('\n')[0];
  if (active.ok && /^[a-zA-Z0-9_.-]+$/.test(session)) {
    return (socket, id) => launch(tmux, ['new-window', '-t', session + ':', '-n', 'Connie Codex',
      process.execPath, launcher, socket, id], spawnEnv);
  }
}

function launch(path, args, env) {
  const child = spawn(path, args, { env, stdio: 'ignore' });
  child.on('error', () => {});
  child.unref();
  return child;
}
