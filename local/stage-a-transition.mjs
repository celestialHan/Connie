import { runCLI } from './cli.mjs';

const [binary, ...args] = process.argv.slice(2);
try {
  process.exitCode = await runCLI(args, process.env, undefined, undefined, { transitionBinary: binary }) ?? 0;
} catch {
  process.exitCode = 1;
}
