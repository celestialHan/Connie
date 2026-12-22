import { isMessageCursor, messageImagePath } from './api.js';
import { approvalPhase } from './approval.js';
import { composer } from './composer.js';
import { eventNames, notices, routerReplyOutcomeLabels, stateLabels } from './constants.js';
import { submitPmoMessage } from './deliveries.js';
import { memberName, memberUser, mentionSegments, safeLabel } from './domain.js';
import { agentAvatar } from './members.js';
import { hasMarkdown, markdown } from './markdown.js';
import { whileWriting } from './polling.js';
import { render } from './render.js';
import { directWorker, validID } from './routing.js';

export function initializeConversationCards(workbench) {
  workbench.quoteExcerpt = quote => quote && workbench.make('blockquote', { class: 'message-quote' }, workbench.linkifyNodes(quote.text));
}

export function approvalCard(workbench, spawn) {
  const record = workbench.approvals.read(spawn);
  const recorded = record?.spawn;
  const current = spawn.ticket_state === 'expired' || (!record?.body && recorded?.state === 'pending')
    ? spawn : recorded ?? spawn;
  const phase = approvalPhase(current);
  const worker = current.worker_id && workbench.workerList().find(item => item.worker_id === current.worker_id);
  const sessionName = (worker && memberName(worker)) || safeLabel(current.role) || 'Worker';
  const focusKey = 'approval:' + spawn.spawn_id;
  const update = async (decision, remember) => {
    const machine = workbench.approvals, context = workbench.viewKey(workbench.route);
    const pending = whileWriting(workbench, () => machine.submit(current, decision, remember));
    render(workbench);
    const outcome = await pending;
    if (workbench.route?.state !== 'ready' || workbench.viewKey(workbench.route) !== context) return;
    if (outcome?.check) workbench.announce(notices[outcome.check] ?? notices.failed);
    if (outcome?.state === 'ready') workbench.announce(stateLabels[outcome.spawn.ticket_state === 'expired' ? 'expired' : outcome.spawn.state] ?? '');
    render(workbench);
  };
  const retry = record?.body && ['unknown', 'failed'].includes(record.state);
  const retryApprove = retry && record.body.decision === 'approve';
  const retryAutoApprove = retryApprove && record.body.auto_approve_spawn === true;
  const canDecide = record?.state !== 'expired' && current.ticket_state !== 'expired' && current.state === 'pending' && current.binding_hash && (!record?.body || retry);
  return workbench.make('article', { class: 'card stack approval', tabindex: '-1', 'data-focus': focusKey },
    workbench.make('div', { class: 'row spread' },
      workbench.make('h3', {}, 'Router 请求创建新的 Worker'),
      current.state && workbench.badge(record?.state === 'expired' || current.ticket_state === 'expired' ? 'expired' : current.state)),
    workbench.facts([['Worker 名', sessionName], ['工作目录', current.cwd], ['原因', current.reason ? workbench.linkifyNodes(current.reason) : undefined]]),
    phase && phase !== '已启动' && phase !== '已过期' && workbench.text(phase, 'muted'),
    record && !['ready', 'submitting'].includes(record.state) && workbench.text(notices[record.state] ?? notices.failed, 'muted'),
    record?.state === 'submitting' && workbench.text('正在提交…', 'muted'),
    record?.check && record.check !== record.state && workbench.text(notices[record.check] ?? notices.failed, 'muted'),
    canDecide && !workbench.signedIn && workbench.text(notices.approvalLogin, 'muted'),
    canDecide && workbench.make('div', { class: 'row form-actions' },
      workbench.signedIn && (!retry || retryAutoApprove) && workbench.button(retry ? '重试始终确认' : '始终确认', () => update('approve', true), { 'data-focus': focusKey + ':auto-approve' }),
      workbench.signedIn && (!retry || (retryApprove && !retryAutoApprove)) && workbench.button(retry ? '重试批准' : '批准', () => update('approve', false), { class: 'primary', 'data-focus': focusKey + ':approve' }),
      (!retry || record.body.decision === 'reject') && workbench.button(retry ? '重试拒绝' : '拒绝', () => update('reject', false), { 'data-focus': focusKey + ':reject' })));
}

export function gitHubAuthHint(workbench, body) {
  if (typeof body !== 'string') return null;
  const httpsFailure = /(?:could not read username for|authentication failed for) ['"]https:\/\/github\.com(?:[/'"]|$)/i.test(body)
    || /Git 无法读取 GitHub 用户名|Git 需要 GitHub 登录信息，但当前环境无法提供/.test(body);
  const sshFailure = /git@github\.com: permission denied \(publickey\)/i.test(body);
  if (!httpsFailure && !sshFailure) return null;
  return workbench.make('section', { class: 'stack' },
    workbench.make('strong', {}, '需要 GitHub 仓库授权'),
    workbench.text(httpsFailure
      ? '在运行 Connie 的电脑上打开终端。若已安装 GitHub CLI，运行 gh auth login，选择 GitHub.com 和 HTTPS，并同意为 Git 设置认证。也可以使用系统的 Git 凭据管理器。'
      : '在运行 Connie 的电脑上打开终端，确认 GitHub 账号已绑定 SSH 公钥，且该账号有权访问这个仓库。'),
    workbench.text('在终端用同一个仓库地址运行 git ls-remote 验证访问权限，然后回到会话请 Connie 重试。请在 GitHub 或终端的认证界面输入凭据。'),
    workbench.make('a', {
      href: 'https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/about-authentication-to-github#authenticating-with-the-command-line',
      target: '_blank', rel: 'noopener noreferrer',
    }, 'GitHub 命令行授权指南'));
}

function messageBody(workbench, body, mentions, renderMarkdown = false) {
  if (!body) return null;
  if (!mentions?.length) return renderMarkdown && hasMarkdown(body) ? markdown(workbench, body) : workbench.linkifiedText(body);
  const workers = workbench.workerList();
  const parts = mentionSegments(body, mentions, workers);
  const chipText = ({ text, worker }) => {
    const peers = new Set(workers.filter(other => '@' + memberName(other) === text));
    for (const part of parts) if (part.worker && part.text === text) peers.add(part.worker);
    if (peers.size < 2) return text;
    const user = memberUser(worker);
    const others = [...peers].filter(other => other !== worker);
    if (user !== '未知' && others.every(other => memberUser(other) !== user)) return text + '（' + user + '）';
    const suffix = worker.worker_id.slice(-6);
    const ids = [...peers].map(other => other.worker_id).sort();
    const tag = others.some(other => other.worker_id.endsWith(suffix))
      ? suffix + '-' + (ids.indexOf(worker.worker_id) + 1) : suffix;
    return text + '（#' + tag + '）';
  };
  const mentionNode = part => workbench.make('span', { class: 'message-mention' }, agentAvatar(workbench, part.worker.tool), workbench.make('span', {}, chipText(part)));
  if (renderMarkdown && hasMarkdown(body)) return markdown(workbench, body, parts, mentionNode);
  return workbench.text(parts.flatMap(part => part.worker ? [mentionNode(part)] : workbench.linkifyNodes(part.text)));
}

function messageImages(workbench, sources) {
  if (!sources?.length) return null;
  return workbench.make('div', { class: 'message-images' }, sources.map((src, index) => {
    const label = '消息图片 ' + (index + 1);
    const placeholder = workbench.make('span', { class: 'message-image-error', hidden: true,
      role: 'img', 'aria-label': label + '加载失败' }, '图片加载失败');
    const image = workbench.make('img', { alt: label, decoding: 'async', on: { error: () => {
      workbench.setHidden(image, true);
      workbench.setHidden(placeholder, false);
    } } });
    if (workbench.signedIn && src.startsWith('/v1/collab/workbench/')) {
      void workbench.fetcher(src).then(response => {
        if (!response.ok) throw new Error();
        return response.blob();
      }).then(blob => {
        if (!image.isConnected) return;
        const url = URL.createObjectURL(blob);
        const release = () => URL.revokeObjectURL(url);
        image.addEventListener('load', release, { once: true });
        image.addEventListener('error', release, { once: true });
        image.setAttribute('src', url);
      }).catch(() => image.dispatchEvent(new Event('error')));
    } else image.setAttribute('src', src);
    return [image, placeholder];
  }));
}

export function setComposerQuote(workbench, key, quote) {
  if (key !== workbench.composerKey(workbench.route) || ['submitting', 'unknown'].includes(workbench.deliveries.get(key)?.state)) return;
  if (quote) workbench.replyTargets.set(key, quote);
  else workbench.replyTargets.delete(key);
  render(workbench);
  const input = [...(workbench.renderedPmoView?.editor.querySelectorAll('[data-focus]') ?? [])].find(node => node.dataset.focus === key);
  input?.focus({ preventScroll: true });
}

const workerReplyOutcomeLabels = new Map([
  ['failed', 'Worker 回合失败'],
  ['cancelled', 'Worker 回合已取消'],
  ['no_answer', 'Worker 已结束，未生成回复'],
]);

export function eventCard(workbench, event, allowReply, replied, chatRole, { summary = false } = {}) {
  const data = event.data;
  const workerReply = event.kind === 'worker_reply';
  const body = data.text ?? data.question ?? data.summary ?? data.instruction ?? data.reason ?? data.task?.instruction ??
    (workerReply ? workerReplyOutcomeLabels.get(data.outcome) : undefined);
  const routerReply = chatRole === 'agent' && (event.kind === 'reply' || event.kind === 'router_message');
  const message = chatRole === 'user' || routerReply || workerReply;
  const workerMessage = workbench.isWorkerMessage(event);
  const userDirect = workerMessage && data.sender_role === 'user';
  const workerId = workerMessage ? event.workerId ?? directWorker(data) : undefined;
  const label = event.kind === 'router_message' ? 'Router 消息' : workerReply ? 'Worker 回复' : routerReply ? 'Router 回复' : userDirect ? '用户发给 Worker 的消息' :
    workerMessage ? (data.sender_role === 'worker' ? 'Worker 给 Router 的消息' : 'Router 给 Worker 的消息') :
      eventNames[event.kind];
  const timestamp = Number.isFinite(data.created_at) ? workbench.date(data.created_at) : undefined;
  const references = data.artifact_ids?.filter(validID).map(id => workbench.make('span', { class: 'badge mono' }, '产物 ' + id));
  const taskID = data.task_id ?? data.task?.task_id;
  const delivery = ({ unsupported: '宿主不支持此操作', failed: '投递失败', unknown: '投递结果待核实' })[data.delivery_state];
  const reason = ({ host_unavailable: '宿主缺少投递能力', host_rejected: '宿主拒绝投递',
    host_unconfirmed: '宿主未返回可验证回执', target_stopped: '目标任务已停止' })[data.delivery_reason];
  const replyOutcome = routerReplyOutcomeLabels.get(data.reply_outcome);
  const images = chatRole === 'user' && validID(data.message_id) && data.images?.map(image =>
    '/v1/collab/workbench' + messageImagePath(workbench.route.projectId, data.message_id, image.image_id));
  const workerStatus = workbench.route.workerId && userDirect &&
    ({ queued: '已入箱', delivered: '已提醒', read: '已读' })[data.delivery_state];
  const canQuote = allowReply && !summary && isMessageCursor(event.cursor) && typeof body === 'string' && body.trim() &&
    ['message', 'router_message', 'worker_reply', 'reply', 'result', 'blocked', 'failed'].includes(event.kind);
  const composerId = workbench.composerKey(workbench.route);
  const content = [
    !summary && workbench.quoteExcerpt(data.reply_to),
    summary
      ? workbench.routeLink('查看 ' + workbench.nameOf(workerId) + ' 的会话', { ...workbench.base(), workerId },
        { class: 'action', 'data-focus': 'worker-message:' + event.cursor })
      : [messageImages(workbench, images), messageBody(workbench, body, data.mentions, true)],
    !summary && (routerReply || ['result', 'blocked', 'failed'].includes(event.kind)) && gitHubAuthHint(workbench, body),
    !summary && (!workbench.route.workerId || userDirect) && [
      delivery && workbench.badge(data.delivery_state, delivery),
      workerStatus && workbench.text(workerStatus, 'meta'),
      reason && workbench.text(reason, 'muted'),
      replyOutcome && workbench.badge(data.reply_outcome, replyOutcome),
    ],
    references?.length ? workbench.make('div', { class: 'row' }, references) : null,
    taskID && workbench.routeLink('查看任务', { ...workbench.base(), tab: 'tasks', item: taskID, from: 'pmo', fromWorkerId: workbench.route.workerId },
      { class: 'action', 'data-focus': 'event-task:' + event.cursor }),
  ];
  const bubble = workbench.make('article', {
    class: 'stack entry chat-bubble chat-' + chatRole,
    'aria-label': message ? [label, timestamp].filter(Boolean).join('，') : undefined,
  }, (!message || userDirect) && workbench.make('div', { class: 'row meta' },
    workbench.make('h3', { class: 'meta' }, label), !message && timestamp && workbench.make('time', { class: 'meta' }, timestamp)),
  content,
  allowReply && ['question', 'decision'].includes(event.kind) && validID(data.work_id) &&
    !replied.has(data.work_id) && composer(workbench, data.work_id));
  if (!canQuote) return bubble;
  const reply = workbench.button(workbench.icon('reply', 18), () => {
    const excerpt = [...body.trim().replace(/\s+/gu, ' ')];
    setComposerQuote(workbench, composerId, {
      cursor: event.cursor, text: excerpt.length > 240 ? excerpt.slice(0, 239).join('') + '…' : excerpt.join(''),
    });
  }, {
    class: 'message-reply', title: '回复', 'aria-label': '回复', 'data-focus': 'quote-message:' + event.cursor,
    disabled: ['submitting', 'unknown'].includes(workbench.deliveries.get(composerId)?.state),
  });
  return workbench.make('div', { class: 'chat-reply-row' + (chatRole === 'user' ? ' chat-reply-row-user' : '') }, bubble, reply);
}

export function optimisticUserEntry(workbench, deliveryKey, record, { writable, replied, receipts }) {
  const localImages = record.selection?.map(({ url }) => url);
  const body = messageBody(workbench, record.body.text, record.body.mentions, true);
  if (record.state === 'submitting') {
    return workbench.make('article', {
      class: 'stack entry chat-bubble chat-user',
      'aria-label': '用户消息',
      'data-request-id': record.body.request_id,
      'data-delivery-state': 'submitting',
    }, workbench.quoteExcerpt(record.quote), messageImages(workbench, localImages), body);
  }
  if (record.state === 'ready') {
    const receipt = record.response?.delivery_id && receipts.get(record.response.delivery_id);
    const answered = validID(record.response?.message_id) && replied.has(record.response.message_id);
    const effectiveState = answered ? 'answered' : (receipt?.delivery_state ?? record.response?.delivery_state);
    const cardNode = eventCard(workbench, {
      cursor: 'optimistic:' + record.body.request_id,
      kind: 'message',
      data: {
        ...record.response,
        text: record.response?.text ?? record.body.text,
        mentions: record.response?.mentions ?? record.body.mentions,
        reply_to: record.response?.reply_to ?? record.quote,
        delivery_state: effectiveState,
        delivery_reason: answered ? undefined : receipt?.delivery_reason,
      },
    }, writable, replied, 'user');
    cardNode.setAttribute('data-request-id', record.body.request_id);
    return cardNode;
  }
  const unknown = record.state === 'unknown';
  const retryLabel = unknown ? '投递失败，结果待核实，点击重新发送' : '投递失败，点击重新发送';
  const retryButton = workbench.make('button', {
    type: 'button',
    class: 'chat-retry',
    'aria-label': retryLabel,
    title: retryLabel,
    'data-focus': 'pmo-retry:' + record.body.request_id,
    'data-request-id': record.body.request_id,
    disabled: !writable,
    on: {
      click: () => {
        if (!writable) return;
        void submitPmoMessage(workbench, { scope: record.scope, spaceId: record.spaceId, deliveryKey });
      },
    },
  }, workbench.icon('alert', 20));
  retryButton.disabled = !writable;
  const bubble = workbench.make('article', {
    class: 'stack entry chat-bubble chat-user',
    'aria-label': unknown ? '用户消息，投递结果待核实' : '用户消息，投递失败',
    'data-request-id': record.body.request_id,
    'data-delivery-state': record.state,
  },
    workbench.quoteExcerpt(record.quote), messageImages(workbench, localImages), body,
    record.message && workbench.text(record.message, 'muted'),
    unknown && workbench.badge('unknown', '投递结果待核实'));
  return workbench.make('div', {
    class: 'chat-user-row',
    'data-request-id': record.body.request_id,
    'data-delivery-state': record.state,
  }, retryButton, bubble);
}

export function repliedItems(workbench, events) {
  const replied = new Set(events.filter(entry => entry.kind === 'reply').map(entry => entry.data.item_id).filter(validID));
  for (const delivery of workbench.deliveries.values()) {
    if (delivery.state === 'ready' && delivery.response?.space_id === workbench.route.projectId && delivery.response.item_id) {
      replied.add(delivery.response.item_id);
    }
  }
  return replied;
}
