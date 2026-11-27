import { isAbsolute } from 'node:path';
import { runCLI } from './cli.mjs';

const [binary, ...args] = process.argv.slice(2);
try {
  if (!isAbsolute(binary ?? '')) throw new Error('invalid_transition_binary');
  process.exitCode = await runCLI(args, process.env, undefined, undefined, { transitionBinary: binary }) ?? 0;
} catch {
  process.exitCode = 1;
}
