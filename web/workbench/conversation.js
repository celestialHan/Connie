import { codexIssues } from './codex-settings.js';
import { isRouterWelcome } from './api.js';
import { notices, routerReplyOutcomeLabels } from './constants.js';
import { approvalCard, eventCard, optimisticUserEntry, repliedItems } from './conversation-cards.js';
import { matchPmoDeliveries } from './deliveries.js';
import { associateConversationEvents, memberName, safeLabel } from './domain.js';
import { navigate, whileWriting } from './polling.js';
import { render } from './render.js';
import { approvalEntry, validID } from './routing.js';

export function workerConversation(workbench) {
  const worker = workbench.route.workerId && workbench.selectedWorker();
  const space = workbench.view.overview.value?.space;
  const ready = workbench.view.overview.state === 'ready' && workbench.view.log.state === 'ready' && workbench.view.workers.state === 'ready';
  const writable = ready && worker?.state === 'attached' && ['ready', 'running', 'waiting_user'].includes(space?.state);
  const events = workbench.list('log');
  const replies = repliedItems(workbench, events);
  const timeline = associateConversationEvents(events, workbench.view.overview.value?.tasks);
  const scoped = timeline.filter(entry => workbench.route.workerId && entry.workerId === workbench.route.workerId);
  const workIds = new Set(scoped.map(entry => entry.data.work_id).filter(validID));
  const entries = scoped.flatMap(entry => {
    if (['started', 'bound'].includes(entry.kind) && validID(entry.data.spawn_id)) {
      return workbench.text('Worker 已启动', 'worker-started muted');
    }
    const message = workbench.isWorkerMessage(entry);
    if (!message && !['question', 'decision', 'worker_reply', 'reply', 'result', 'blocked', 'failed'].includes(entry.kind)) return [];
    const user = message ? entry.data.sender_role === 'user' : entry.kind === 'reply' && validID(entry.data.reply_id);
    return eventCard(workbench, entry, Boolean(writable), replies, user ? 'user' : 'agent');
  });
  for (const record of workbench.deliveries.values()) {
    if (record.kind === 'worker-message' && record.spaceId === workbench.route.projectId && record.workerId === workbench.route.workerId &&
        !workIds.has(record.response.work_id)) {
      entries.push(eventCard(workbench, { kind: 'message', data: record.response }, false, replies, 'user'));
    }
  }
  const pending = workbench.route.workerId && workbench.deliveries.get(workbench.composerKey(workbench.route));
  if (pending?.state === 'submitting') entries.push(workbench.text('正在提交…', 'muted'));
  const readOnly = worker && ready && !writable && (space?.state === 'finished'
    ? '项目已结束，仍可查看协作记录。'
    : worker.state === 'attached' ? '项目当前不可发送消息。' : '该 Worker 正在退出或已退出，仍可查看协作记录。');
  return { writable: Boolean(writable), stream: workbench.make('section', { class: 'stack chat-stream', 'aria-label': '会话记录' },
    workbench.text('这里只展示 Connie 协作内容。发送消息会写入 Worker 收件箱。', 'meta'),
    workbench.workerReadFailed && workbench.notice('failed', '成员读取失败，将自动重试。'),
    readOnly && workbench.notice('invalid', readOnly),
    entries.length ? entries : workbench.failure(workbench.view.log, '暂无协作消息')) };
}

export function commandApprovalControls(workbench, kind, approval) {
  const session = kind === 'session' || kind === 'worker-session';
  const worker = kind === 'worker' || kind === 'worker-session';
  const id = approval?.id;
  if (!validID(id) || (!session && !(approval.expires_at > workbench.now()))) return null;
  const member = worker && workbench.workerList().find(candidate => candidate.worker_id === approval.worker_id);
  const workerName = worker && (memberName(member, approval.worker_id) ?? approval.worker_id);
  let form = workbench.commandApprovalForms.get(id);
  if (form?.kind !== kind) {
    form = { kind };
    workbench.commandApprovalForms.set(id, form);
  }
  const space = workbench.route.projectId;
  if (form.done) return null;
  const submit = async (action, expectedState, message) => {
    if (form.busy || form.done || (!session && approval.expires_at <= workbench.now())) return;
    form.busy = true;
    form.error = '';
    render(workbench);
    const result = await whileWriting(workbench, () => workbench.api.respondToRouterApproval(space, {
      request_id: crypto.randomUUID(), id, action,
    }));
    form.busy = false;
    form.done = result.state === 'ready' && result.value?.state === expectedState;
    if (workbench.route?.projectId === space) {
      if (form.done) workbench.announce(message);
      else form.error = result.code === 'expired' ? '审批状态已失效。' : notices[result.state] ?? '未能确认审批结果。';
      render(workbench);
      void navigate(workbench);
    }
  };
  const error = form.error && workbench.make('p', { role: 'status', class: 'muted' }, form.error);
  if (session) return workbench.make('div', { class: 'row' },
    workbench.text(worker ? 'Worker 命令审批 · ' + workerName + ' · 本会话始终批准' : 'Router 命令审批 · 本会话始终批准'),
    workbench.button('恢复逐次审批', () => submit('revoke_session', 'session_revoked',
      worker ? '已恢复该 Worker 命令的逐次审批。' : '已恢复 Router 命令的逐次审批。'),
    { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':revoke' }), error);

  const details = worker ? [
    ['Worker', workerName],
    ['任务', approval.task_id, true],
  ] : [];
  return workbench.make('article', { class: 'card stack approval' },
    workbench.make('h3', {}, worker ? 'Worker 命令审批' : 'Router 命令审批'),
    workbench.facts([...details, ['工作目录', approval.cwd, true]]),
    workbench.make('pre', { class: 'prose mono' }, approval.command),
    !workbench.signedIn ? workbench.text(notices.approvalLogin, 'muted') : worker
      ? workbench.text('始终批准会自动放行该 Worker 本会话后续申请在沙箱外执行的命令。', 'muted')
      : workbench.text('始终批准会自动放行本会话后续申请在沙箱外执行的命令。', 'muted'),
    error,
    workbench.make('div', { class: 'row form-actions' },
      workbench.button('拒绝', () => submit('reject', 'rejected', '已拒绝这条命令。'),
        { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':reject' }),
      workbench.signedIn && workbench.button('始终批准', () => submit('approve_session', 'session_approved',
        worker ? '已为该 Worker 会话启用始终批准。' : '已为本会话启用始终批准。'),
        { disabled: form.busy, 'data-focus': 'command-approval:' + id + ':session' }),
      workbench.signedIn && workbench.button('批准本次', () => submit('approve', 'approved', '已批准本次命令。'),
        { class: 'primary', disabled: form.busy, 'data-focus': 'command-approval:' + id + ':approve' })));
}

function hostNotice(workbench, status) {
  const issue = status?.routerIssue || status?.workerIssue;
  if (!issue) return null;
  const role = status.routerIssue ? 'Router' : 'Worker';
  const effect = issue === 'resume_failed' ? role + ' · ' : status.routerIssue ? 'Router 暂时无法回复。排队中的消息无需重发。' : '暂时无法启动新的 Worker。';
  const action = issue === 'isolated_home_not_logged_in'
    ? workbench.signedIn ? '请点击顶部的「登录 Codex」。'
      : '请登录此实例的 ' + (status.routerIssue === issue && status.workerIssue === issue ? 'Router 和 Worker' : role) + ' 配置，再重启 Daemon。'
    : codexIssues[issue] ?? '请运行 connie doctor 检查此实例的 Codex 配置。';
  return workbench.make('p', { class: 'callout', role: 'status' },
    (issue === 'isolated_home_not_logged_in' ? 'Codex 未登录。' : '') + effect + action);
}

export function conversation(workbench) {
  const waitingForWelcome = workbench.welcomePending() && workbench.welcomeTimer !== undefined;
  const log = workbench.list('log');
  const messageWorkers = new Map(associateConversationEvents(log, workbench.view.overview.value?.tasks)
    .filter(entry => entry.kind === 'message' && entry.workerId)
    .map(entry => [entry.cursor, entry.workerId]));
  const events = (waitingForWelcome ? log.filter(event => !isRouterWelcome(event)) : log).map(entry =>
    messageWorkers.has(entry.cursor) ? { ...entry, workerId: messageWorkers.get(entry.cursor) } : entry);
  const project = workbench.activeProject();
  const pmoDeliveries = workbench.pmoDeliveriesForSpace(workbench.route.projectId);
  const messageIDs = new Set(events.filter(workbench.isUserMessage).map(e => e.data.message_id).filter(validID));
  for (const [, record] of pmoDeliveries) {
    if (record.state === 'ready' && validID(record.response?.message_id)) messageIDs.add(record.response.message_id);
  }
  const replied = repliedItems(workbench, events);
  const spawns = new Map(workbench.approvals.forSpace(workbench.route.projectId).map(r => [r.spawn.spawn_id, r.spawn]));
  for (const spawn of workbench.list('approvals')) spawns.set(spawn.spawn_id, spawn);
  const receipts = new Map(events
    .filter(e => e.kind === 'delivery_receipt' && validID(e.data.delivery_id))
    .map(e => [e.data.delivery_id, e.data]));
  const replyOutcomes = new Map(events.filter(e => e.kind === 'router_reply_closed' &&
    validID(e.data.item_id) && routerReplyOutcomeLabels.has(e.data.outcome)).map(e => [e.data.item_id, e.data.outcome]));
  const requests = new Set(events.filter(entry => entry.kind === 'spawn_requested').map(entry => entry.data.spawn_id));
  const timeline = events.filter(entry => entry.kind !== 'worker_removed' &&
    (entry.kind !== 'spawn' || !requests.has(entry.data.spawn_id))).map(entry => {
    const receipt = entry.kind !== 'delivery_receipt' && validID(entry.data.delivery_id) && receipts.get(entry.data.delivery_id);
    const answered = workbench.isUserMessage(entry) && validID(entry.data.message_id) && replied.has(entry.data.message_id);
    const replyOutcome = workbench.isUserMessage(entry) && !answered ? replyOutcomes.get(entry.data.message_id) : undefined;
    if ((!receipt && !answered && !replyOutcome) || entry.data.delivery_state === 'read') return entry;
    return { ...entry, data: { ...entry.data, reply_outcome: replyOutcome,
      delivery_state: answered ? 'answered' : (receipt?.delivery_state ?? entry.data.delivery_state),
      delivery_reason: answered ? undefined : (receipt ? receipt.delivery_reason : entry.data.delivery_reason) } };
  });
  const spaceState = workbench.view.overview.value?.space.state ?? project?.state;
  const writable = workbench.view.overview.state === 'ready' && workbench.view.log.state === 'ready' && spaceState !== 'finished';
  // A completed Workbench turn bounds the shared waiting indicator. Older
  // messages stay in history, and IM replies still match their own messages.
  const lastClosedWorkbenchTurn = timeline.findLastIndex(entry => workbench.isUserMessage(entry) && !validID(entry.data.origin_channel) &&
    (entry.data.delivery_state === 'answered' || entry.data.reply_outcome));
  const currentMessages = new Set(timeline.filter((entry, index) => workbench.isUserMessage(entry) &&
    (index > lastClosedWorkbenchTurn || validID(entry.data.origin_channel))));
  let optimisticAwaitingReply = false;
  const optimisticEntries = [];
  const matchedDeliveries = matchPmoDeliveries(workbench, workbench.route.projectId, timeline, pmoDeliveries);
  for (const [deliveryKey, record] of pmoDeliveries) {
    const matched = matchedDeliveries.get(deliveryKey);
    if (matched) {
      if ((record.state === 'submitting' || record.state === 'ready') && currentMessages.has(matched) &&
          !matched.data.reply_outcome && !workbench.terminalDeliveryStates.has(matched.data.delivery_state)) {
        optimisticAwaitingReply = true;
      }
      continue;
    }
    if (record.state === 'submitting') {
      optimisticAwaitingReply = true;
    } else if (record.state === 'ready') {
      const receipt = record.response?.delivery_id && receipts.get(record.response.delivery_id);
      const answered = validID(record.response?.message_id) && replied.has(record.response.message_id);
      const effectiveState = answered ? 'answered' : (receipt?.delivery_state ?? record.response?.delivery_state);
      if (!replyOutcomes.has(record.response?.message_id) && !workbench.terminalDeliveryStates.has(effectiveState)) {
        optimisticAwaitingReply = true;
      }
    }
    optimisticEntries.push(optimisticUserEntry(workbench, deliveryKey, record, { writable, replied, receipts }));
  }
  const awaitingReply = spaceState !== 'finished' && (optimisticAwaitingReply ||
    [...currentMessages].some(entry => entry.data.delivery_state === 'delivered' && validID(entry.data.message_id) && !entry.data.reply_outcome));
  const entries = timeline.flatMap(e => {
    if (approvalEntry(e)) {
      const { spawn_id, reason } = e.data;
      const spawn = spawns.get(spawn_id) ?? { spawn_id, space_id: workbench.route.projectId, reason };
      spawns.delete(spawn_id);
      return approvalCard(workbench, spawn);
    }
    if (['started', 'bound'].includes(e.kind) && validID(e.data.spawn_id)) {
      const sessionName = safeLabel(e.data.session_name);
      return workbench.text(sessionName ? 'Worker 已启动 · ' + sessionName : 'Worker 已启动', 'worker-started muted');
    }
    // Router replies reference a user message or use a work item without a user reply ID.
    const routerReply = e.kind === 'reply' && (messageIDs.has(e.data.item_id) || (e.data.work_id && !e.data.reply_id));
    const workerMessage = workbench.isWorkerMessage(e);
    if (workerMessage && e.data.sender_role === 'user') return [];
    const userEvent = workbench.isUserMessage(e) || (e.kind === 'reply' && !routerReply);
    const agentEvent = e.kind === 'router_message' || workerMessage || routerReply || ['question', 'decision', 'result', 'blocked', 'failed'].includes(e.kind) ||
      (e.kind === 'wake' && e.data.delivery_state === 'failed');
    return userEvent || agentEvent ? eventCard(workbench, e, writable, replied, userEvent ? 'user' : 'agent', { summary: workerMessage }) : [];
  });
  // Older pending applications may predate the request event.
  const approval = workbench.view.routerApproval?.value;
  const commandApprovals = [
    commandApprovalControls(workbench, 'router', approval?.pending),
    ...(approval?.workerPending ?? []).map(request => commandApprovalControls(workbench, 'worker', request)),
  ].filter(Boolean);
  entries.push(...[...spawns.values()].map(spawn => approvalCard(workbench, spawn)), ...optimisticEntries, ...commandApprovals);
  return { writable, stream: workbench.make('section', { class: 'stack chat-stream', 'aria-label': '会话记录' },
    entries.length ? entries : !waitingForWelcome && workbench.failure(workbench.view.log, '暂无会话记录。'),
    spaceState !== 'finished' && hostNotice(workbench, approval),
    awaitingReply && !approval?.routerIssue && workbench.make('div', { class: 'chat-bubble chat-agent reply-wait', role: 'status' },
      workbench.make('span', { class: 'sr-only' }, '正在等待 Router 回复'),
      workbench.make('span', { 'aria-hidden': 'true' }), workbench.make('span', { 'aria-hidden': 'true' }), workbench.make('span', { 'aria-hidden': 'true' })),
    workbench.view.approvals.state !== 'ready' && workbench.failure(workbench.view.approvals, '启动审批暂不可用。')) };
}
