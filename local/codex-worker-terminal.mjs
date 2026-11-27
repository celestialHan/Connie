import { createConnection } from 'node:net';
import { createInterface } from 'node:readline';

const [socketPath, launchId] = process.argv.slice(2);
if (!process.stdin.isTTY || !process.stdout.isTTY || !socketPath || !launchId) process.exit(2);
const connection = createConnection(socketPath);
// biome-ignore lint/suspicious/noControlCharactersInRegex: Strip terminal control characters.
const safe = value => String(value).replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f\u202a-\u202e\u2066-\u2069]/g, '');
const input = createInterface({ input: process.stdin, output: process.stdout, terminal: true, prompt: 'connie> ' });
const output = createInterface({ input: connection, crlfDelay: Infinity });
const send = command => connection.write(JSON.stringify(command) + '\n');
const heartbeat = setInterval(() => send({ op: 'heartbeat' }), 5000);
heartbeat.unref();
connection.once('connect', () => send({ launch_id: launchId }));
connection.once('error', () => { process.exitCode = 1; input.close(); });
connection.once('close', () => { clearInterval(heartbeat); input.close(); });
input.once('close', () => connection.destroy());
input.on('SIGINT', () => send({ op: 'takeover' }));
input.on('line', line => {
  const [op, ...words] = line.split(' ');
  if (['delegate', 'takeover', 'say', 'start'].includes(op)) send({ op, text: words.join(' ') });
  else if (op === 'quit') input.close();
  else console.log('Commands: delegate, takeover, say TEXT, start GOAL, quit');
  input.prompt();
});
output.on('line', line => {
  try { process.stdout.write(safe(JSON.parse(line).text) + '\n'); input.prompt(true); }
  catch { connection.destroy(); }
});
