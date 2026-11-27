import { createHash } from 'node:crypto';
import { run } from './collab-cli.mjs';

const routerCommands = {
  space: ['space view', {}],
  workers: ['workers list', {}],
  log: ['collab log', {}],
  spawn: ['worker spawn', { role: 'string', cwd: 'string', tool: 'string', reason: 'string' }],
  dispatch: ['dispatch', { worker: 'string', instruction: 'string' }],
  steer: ['steer', { task: 'string', instruction: 'string' }],
  cancel: ['cancel', { task: 'string', reason: 'string' }],
  reply: ['reply', { message: 'string', text: 'string' }],
  finish: ['collab finish', { summary: 'string' }],
};
const workerCommands = {
  context: ['context', {}],
  ask: ['ask-router', { text: 'string' }, 'text'],
  report: ['report', { summary: 'string' }],
  workspace_list: ['list files in the authorized workspace', {}],
};
const commands = role => role === 'router' ? routerCommands : workerCommands;
export function toolSpecs(role) {
  return Object.entries(commands(role)).map(([name, [description, fields]]) => ({
    name, description: 'Connie ' + description,
    inputSchema: { type: 'object', required: Object.keys(fields), additionalProperties: false,
      properties: Object.fromEntries(Object.entries(fields).map(([key, type]) => [key, { type }])) },
    deferLoading: false,
  }));
}

export async function callConnieTool(session, turn, name, args, callId) {
  const api = commands(session.role);
  if (!Object.hasOwn(api, name) || !args || typeof args !== 'object' || Array.isArray(args)) throw Error('tool_denied');
  const [command, fields, positional] = api[name];
  if (Object.keys(args).length !== Object.keys(fields).length || Object.entries(fields).some(([key, type]) =>
    type === 'integer' ? !Number.isSafeInteger(args[key]) : typeof args[key] !== 'string' ||
      !args[key] || args[key].length > 16000)) throw Error('tool_denied');
  if (session.role === 'worker' && name === 'report') {
    if (!turn.task || turn.summary) throw Error('report_unavailable');
    turn.summary = args.summary;
    return { success: true, contentItems: [{ type: 'inputText', text: 'Summary queued for native turn completion.' }] };
  }
  const auth = session.role === 'router' ? session.auth : session.attachment;
  if (!auth?.refresh) throw Error('credential_unavailable');
  const { token } = await auth.refresh();
  if (turn.closed || session.closed || session.active !== turn || turn.interrupt) throw Error('credential_revoked');
  const argv = [...command.split(' '), '--json',
    ...Object.keys(fields).filter(key => key !== positional).map(key => '--' + key + '=' + args[key])];
  if (positional) argv.push('--', args[positional]);
  const requestId = createHash('sha256').update(JSON.stringify([session.id, turn.id, callId, name, args])).digest('hex');
  let output;
  const code = await run(argv, {
    env: { CONNIE_SERVER: session.origin, CONNIE_SPACE_ID: session.space, CONNIE_ROLE_HOME: session.roleHome,
      ['CONNIE_' + session.role.toUpperCase() + '_TOKEN']: token },
    session: () => ({ task_id: turn.task?.task_id, scope: session.scope, evidence: { source: 'codex' } }),
    id: () => requestId,
    print: result => { output = result; },
  });
  if (code === 0 && name === 'finish') session.finishRequested = true;
  return { success: code === 0, contentItems: [{ type: 'inputText', text: output.slice(0, 24000) }] };
}

export async function reportConnieResult(session, turn, result) {
  const { token } = await turn.task.refresh();
  const code = await run(['report', '--json', '--seq=1', '--summary=' + turn.summary, 'result'], {
    env: { CONNIE_SERVER: session.origin, CONNIE_SPACE_ID: session.space, CONNIE_ROLE_HOME: session.roleHome,
      CONNIE_WORKER_TOKEN: token },
    session: () => ({ task_id: result.task_id, evidence: result }),
    id: () => createHash('sha256').update('codex-result:' + result.claim_id).digest('hex'),
    print: () => {},
  });
  return code === 0;
}
