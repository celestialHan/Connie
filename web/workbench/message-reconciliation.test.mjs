import assert from 'node:assert/strict';
import test from 'node:test';
import { routeHash } from '../workbench.js';
import {
  base, parse, response, hasClass, composerInputs, flush, deferred, workbench,
} from './test-helpers.mjs';

test('PMO optimistic reconciliation never merges two independent sends with identical text', async t => {
  const events = [{
    cursor: 1,
    kind: 'message',
    data: {
      message_id: 'msg-existing',
      space_id: 'space-a',
      kind: 'message',
      text: '继续',
      created_at: 1700000001000,
      delivery_id: 'del-existing',
      delivery_state: 'delivered',
    },
  }];
  const pendingPosts = [];
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        const next = deferred();
        pendingPosts.push({ deferred: next, body: JSON.parse(options.body) });
        return next.promise;
      }
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // 1. A new unknown send with the same text as an already-logged message must NOT merge into the older message.
  submitMessage('继续');
  assert.equal(userBubbles('继续').length, 2);
  pendingPosts.shift().deferred.reject(new Error('not persisted'));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('继续').length, 2);
  assert.equal(retries().length, 1);

  // Once the second send actually appears at a newer cursor, only the second send reconciles (still 2 bubbles).
  events.push({
    cursor: 2,
    kind: 'message',
    data: {
      message_id: 'msg-second',
      space_id: 'space-a',
      kind: 'message',
      text: '继续',
      created_at: 1700000002000,
      delivery_id: 'del-second',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(userBubbles('继续').length, 2);
  assert.equal(retries().length, 0);

  // 2. Two rapid sends with identical text: #1 succeeds and is pruned, #2 fails with unknown (not persisted).
  // Even on subsequent polls after #1 is pruned, #2 must NOT merge into #1's logged message.
  submitMessage('再次确认');
  submitMessage('再次确认');
  assert.equal(userBubbles('再次确认').length, 2);
  const rapid1 = pendingPosts.shift();
  const rapid2 = pendingPosts.shift();
  const savedRapid1 = {
    message_id: 'msg-rapid-1',
    space_id: 'space-a',
    kind: 'message',
    text: '再次确认',
    created_at: 1700000003000,
    delivery_id: 'del-rapid-1',
    delivery_state: 'delivered',
  };
  events.push({ cursor: 3, kind: 'message', data: savedRapid1 });
  rapid1.deferred.resolve(response(savedRapid1, 202));
  rapid2.deferred.reject(new Error('dropped before server'));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 1);
  // Second poll after #1 has already been pruned from deliveries: #2 must still stay separate.
  await wb.tick();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 1);

  // Retrying #2 reuses rapid2.body.request_id and converges cleanly once persisted as msg-rapid-2.
  retries()[0].dispatchEvent(new Event('click'));
  const rapid2Retry = pendingPosts.shift();
  assert.deepEqual(rapid2Retry.body, rapid2.body);
  const savedRapid2 = {
    message_id: 'msg-rapid-2',
    space_id: 'space-a',
    kind: 'message',
    text: '再次确认',
    created_at: 1700000004000,
    delivery_id: 'del-rapid-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 4, kind: 'message', data: savedRapid2 });
  rapid2Retry.deferred.resolve(response(savedRapid2, 202));
  await flush();
  assert.equal(userBubbles('再次确认').length, 2);
  assert.equal(retries().length, 0);

  // 3. Two concurrent unknown sends with identical text when ONLY ONE message appears in /log:
  // avoid guessing which request_id succeeded; clicking retry resolves via idempotent message_id without dropping the other.
  submitMessage('双超时');
  submitMessage('双超时');
  const ambig1 = pendingPosts.shift();
  const ambig2 = pendingPosts.shift();
  ambig1.deferred.reject(new Error('timeout 1'));
  ambig2.deferred.reject(new Error('timeout 2'));
  await flush();
  const savedAmbig1 = {
    message_id: 'msg-ambig-1',
    space_id: 'space-a',
    kind: 'message',
    text: '双超时',
    created_at: 1700000005000,
    delivery_id: 'del-ambig-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 5, kind: 'message', data: savedAmbig1 });
  await wb.tick();
  assert.equal(retries().length, 2);

  // Retrying the first hits idempotency and claims msg-ambig-1; the second stays as an independent retryable message.
  retries()[0].dispatchEvent(new Event('click'));
  const ambig1Retry = pendingPosts.shift();
  assert.deepEqual(ambig1Retry.body, ambig1.body);
  ambig1Retry.deferred.resolve(response(savedAmbig1, 202));
  await flush();
  assert.equal(userBubbles('双超时').length, 2);
  assert.equal(retries().length, 1);

  retries()[0].dispatchEvent(new Event('click'));
  const ambig2Retry = pendingPosts.shift();
  assert.deepEqual(ambig2Retry.body, ambig2.body);
  const savedAmbig2 = {
    message_id: 'msg-ambig-2',
    space_id: 'space-a',
    kind: 'message',
    text: '双超时',
    created_at: 1700000006000,
    delivery_id: 'del-ambig-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 6, kind: 'message', data: savedAmbig2 });
  ambig2Retry.deferred.resolve(response(savedAmbig2, 202));
  await flush();
  assert.equal(userBubbles('双超时').length, 2);
  assert.equal(retries().length, 0);

  // 4. Two concurrent unknown sends with identical text when BOTH appear in /log reconcile 1-to-1 cleanly.
  submitMessage('双双落库');
  submitMessage('双双落库');
  pendingPosts.shift().deferred.reject(new Error('drop 1'));
  pendingPosts.shift().deferred.reject(new Error('drop 2'));
  await flush();
  assert.equal(retries().length, 2);
  events.push(
    {
      cursor: 7,
      kind: 'message',
      data: {
        message_id: 'msg-both-1',
        space_id: 'space-a',
        kind: 'message',
        text: '双双落库',
        created_at: 1700000007000,
        delivery_id: 'del-both-1',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 8,
      kind: 'message',
      data: {
        message_id: 'msg-both-2',
        space_id: 'space-a',
        kind: 'message',
        text: '双双落库',
        created_at: 1700000008000,
        delivery_id: 'del-both-2',
        delivery_state: 'queued',
      },
    },
  );
  await wb.tick();
  assert.equal(userBubbles('双双落库').length, 2);
  assert.equal(retries().length, 0);

  // 5. An earlier unknown send must not steal a /log entry produced by a newer still-submitting send with the same text.
  submitMessage('竞态相同文本');
  const race1 = pendingPosts.shift();
  race1.deferred.reject(new Error('dropped before server'));
  await flush();
  assert.equal(retries().length, 1);

  submitMessage('竞态相同文本');
  const race2 = pendingPosts.shift();
  const savedRace2 = {
    message_id: 'msg-race-2',
    space_id: 'space-a',
    kind: 'message',
    text: '竞态相同文本',
    created_at: 1700000009000,
    delivery_id: 'del-race-2',
    delivery_state: 'queued',
  };
  events.push({ cursor: 9, kind: 'message', data: savedRace2 });
  // Trigger a non-poll view reload while race2 is still submitting (e.g. tab switch round-trip).
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  // race1 must still retain its retry button rather than stealing race2's message.
  assert.equal(retries().length, 1);
  race2.deferred.resolve(response(savedRace2, 202));
  await flush();
  await wb.tick();
  assert.equal(userBubbles('竞态相同文本').length, 2);
  assert.equal(retries().length, 1);
});

test('PMO reconciliation and waiting dots ignore Worker messages (#41) and their summaries omit delivery failures', async t => {
  const events = [
    {
      cursor: 1,
      kind: 'reply',
      data: {
        work_id: 'intro-1',
        space_id: 'space-a',
        text: '我是这个项目的 Router。',
        created_at: 1700000001000,
      },
    },
    {
      cursor: 2,
      kind: 'message',
      data: {
        work_id: 'wmsg-coop-1',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000002000,
        delivery_state: 'queued',
      },
    },
  ];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && (!text || node.textContent.includes(text)));
  const agentBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-agent') && (!text || node.textContent.includes(text)));
  const badgesOf = node => [...node.walk()].filter(child => hasClass(child, 'badge'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // Unsolicited router-intro reply (no item_id) must not reclassify a Worker message; informational queued badge stays hidden.
  const initialWorkerCards = agentBubbles('Router 给 Worker 的消息');
  assert.equal(initialWorkerCards.length, 1);
  assert.match(initialWorkerCards[0].textContent, /查看 主会话 A 的会话/);
  assert.doesNotMatch(initialWorkerCards[0].textContent, /请检查日志/);
  assert.deepEqual(badgesOf(initialWorkerCards[0]), []);
  assert.doesNotMatch(initialWorkerCards[0].textContent, /等待成员确认|已提醒成员|成员已确认接收/);
  assert.equal(userBubbles('请检查日志').length, 0);
  assert.equal(waiting(), undefined);

  // An unknown user PMO send must NEVER be claimed by a Worker message with identical text,
  // whether the Worker message uses the real work_id-only projection or defensively carries a message_id.
  pendingPost = deferred();
  submitMessage('请检查日志');
  pendingPost.reject(new Error('network timeout'));
  await flush();
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 1);
  assert.equal(waiting(), undefined);

  events.push(
    {
      cursor: 3,
      kind: 'message',
      data: {
        work_id: 'wmsg-ctrl-2',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000003000,
        delivery_id: 'wdel-ctrl-2',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 4,
      kind: 'delivery_receipt',
      data: {
        delivery_id: 'wdel-ctrl-2',
        delivery_state: 'delivered',
      },
    },
    {
      cursor: 5,
      kind: 'message',
      data: {
        work_id: 'wmsg-synth-3',
        message_id: 'msg-worker-synth-3',
        space_id: 'space-a',
        worker_id: 'worker-a',
        text: '请检查日志',
        created_at: 1700000004000,
        delivery_id: 'wdel-synth-3',
        delivery_state: 'delivered',
      },
    },
  );
  await wb.tick();

  // All three Worker summaries remain left-side cards without informational badges; waiting dots stay hidden;
  // the user's unknown PMO send keeps its retry button and is not falsely reconciled.
  const workerCards = agentBubbles('Router 给 Worker 的消息');
  assert.equal(workerCards.length, 3);
  for (const card of workerCards) {
    assert.deepEqual(badgesOf(card), []);
    assert.doesNotMatch(card.textContent, /等待成员确认|已提醒成员|成员已确认接收/);
  }
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 1);
  assert.equal(waiting(), undefined);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  // A failed Worker delivery still renders as a summary without a badge or reason.
  events[3] = {
    ...events[3],
    data: { ...events[3].data, delivery_state: 'failed', delivery_reason: 'host_rejected' },
  };
  await wb.tick();
  const failedWorkerCard = agentBubbles('Router 给 Worker 的消息')[1];
  assert.deepEqual(badgesOf(failedWorkerCard), []);
  assert.match(failedWorkerCard.textContent, /查看 主会话 A 的会话/);
  assert.doesNotMatch(failedWorkerCard.textContent, /投递失败|宿主拒绝投递/);
  assert.equal(retries().length, 1);

  // Once the Worker ACKs (read), delivery_state stays 'read' despite the earlier failed receipt without showing an informational badge.
  events[2] = {
    ...events[2],
    data: { ...events[2].data, delivery_state: 'read' },
  };
  await wb.tick();
  const readWorkerCard = agentBubbles('Router 给 Worker 的消息')[1];
  assert.deepEqual(badgesOf(readWorkerCard), []);
  assert.doesNotMatch(readWorkerCard.textContent, /投递失败|成员已确认接收/);
  assert.equal(retries().length, 1);

  // Only a genuine user PMO message (no worker_id) reconciles the unknown send cleanly.
  events.push({
    cursor: 6,
    kind: 'message',
    data: {
      message_id: 'msg-user-real-1',
      space_id: 'space-a',
      text: '请检查日志',
      created_at: 1700000005000,
      delivery_id: 'del-user-real-1',
      delivery_state: 'delivered',
    },
  });
  await wb.tick();
  assert.equal(agentBubbles('Router 给 Worker 的消息').length, 3);
  assert.equal(userBubbles('请检查日志').length, 1);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');
  assert.ok(waiting());
});

test('conversation bubbles omit informational delivery and reply badges while keeping failure, unverified, unsupported, and retry states', async t => {
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'msg-queued', text: '用户排队消息', delivery_state: 'queued' } },
    { cursor: 2, kind: 'message', data: { message_id: 'msg-delivered', delivery_id: 'del-delivered', text: '用户已投递消息' } },
    { cursor: 3, kind: 'delivery_receipt', data: { delivery_id: 'del-delivered', delivery_state: 'delivered' } },
    { cursor: 4, kind: 'message', data: { message_id: 'msg-read', text: '用户已读消息', delivery_state: 'read' } },
    { cursor: 5, kind: 'reply', data: { reply_id: 'reply-queued', text: '用户排队回复', delivery_state: 'queued' } },
    { cursor: 6, kind: 'reply', data: { reply_id: 'reply-reminded', text: '用户提醒回复', worker_id: 'worker-a', delivery_state: 'delivered' } },
    { cursor: 7, kind: 'reply', data: { reply_id: 'reply-read', text: '用户已确认回复', delivery_state: 'read' } },
    { cursor: 8, kind: 'reply', data: { work_id: 'router-reply-1', item_id: 'msg-read', text: 'Router 普通回复', worker_id: 'worker-a', delivery_state: 'delivered' } },
    { cursor: 9, kind: 'reply', data: { work_id: 'router-reply-2', item_id: 'q-answered', text: 'Router 已读回复', worker_id: 'worker-a', delivery_state: 'read' } },
    { cursor: 10, kind: 'message', data: { message_id: 'w-msg-queued', worker_id: 'worker-a', text: 'Worker 排队消息', delivery_state: 'queued' } },
    { cursor: 11, kind: 'message', data: { message_id: 'w-msg-delivered', worker_id: 'worker-a', text: 'Worker 提醒消息', delivery_state: 'delivered' } },
    { cursor: 12, kind: 'message', data: { message_id: 'w-msg-read', worker_id: 'worker-a', text: 'Worker 已读消息', delivery_state: 'read' } },
    { cursor: 13, kind: 'question', data: { work_id: 'q-answered', question: '旧问题已答复？', worker_id: 'worker-a', delivery_state: 'read' } },
    { cursor: 14, kind: 'decision', data: { work_id: 'dec-open', question: '是否执行发布？', delivery_state: 'delivered' } },
    { cursor: 15, kind: 'message', data: { message_id: 'msg-failed', delivery_id: 'del-failed', text: '投递失败消息' } },
    { cursor: 16, kind: 'delivery_receipt', data: { delivery_id: 'del-failed', delivery_state: 'failed', delivery_reason: 'host_rejected' } },
    { cursor: 17, kind: 'message', data: { message_id: 'msg-unknown', delivery_id: 'del-unknown', text: '结果待核实消息' } },
    { cursor: 18, kind: 'delivery_receipt', data: { delivery_id: 'del-unknown', delivery_state: 'unknown', delivery_reason: 'host_unconfirmed' } },
    { cursor: 19, kind: 'reply', data: { reply_id: 'reply-unsupported', delivery_id: 'del-unsupported', text: '不支持操作回复' } },
    { cursor: 20, kind: 'delivery_receipt', data: { delivery_id: 'del-unsupported', delivery_state: 'unsupported', delivery_reason: 'host_unavailable' } },
    { cursor: 21, kind: 'wake', data: { instruction: '唤醒失败提示', delivery_state: 'failed', delivery_reason: 'target_stopped' } },
  ];
  let replyAttempts = 0;
  let messageAttempts = 0;
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/inbox/dec-open/replies' && options?.method === 'POST') {
        replyAttempts++;
        if (replyAttempts === 1) return Promise.reject(new TypeError('network down'));
        const body = JSON.parse(options.body);
        return response({
          reply_id: 'reply-dec-open', item_id: 'dec-open', space_id: 'space-a',
          kind: 'reply', text: body.text, delivery_state: 'queued',
        });
      }
      if (path === '/spaces/space-a/messages' && options?.method === 'POST') {
        messageAttempts++;
        if (messageAttempts === 1) return Promise.reject(new TypeError('network down'));
        const body = JSON.parse(options.body);
        return response({
          message_id: 'msg-retried', space_id: 'space-a', kind: 'message', text: body.text, delivery_state: 'queued',
        });
      }
    },
  });

  const entryOf = text => [...wb.ids.main.walk()].find(node => hasClass(node, 'entry') && node.textContent.includes(text));
  const badgesOf = node => [...node.walk()].filter(child => hasClass(child, 'badge'));

  // None of the informational status badges appear anywhere in the conversation stream.
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);
  for (const text of [
    '用户排队消息', '用户已投递消息', '用户已读消息',
    '用户排队回复', '用户提醒回复', '用户已确认回复',
    'Router 普通回复', 'Router 已读回复',
    '旧问题已答复？',
  ]) {
    const bubble = entryOf(text);
    assert.ok(bubble, text);
    assert.deepEqual(badgesOf(bubble), [], text);
  }

  // Worker messages keep #41 left-side agent classification and heading; delivered user message still waits for reply.
  const workerBubble = entryOf('Router 给 Worker 的消息');
  assert.deepEqual(badgesOf(workerBubble), []);
  assert.doesNotMatch(wb.ids.main.textContent, /Worker (排队|提醒|已读)消息/);
  assert.ok(hasClass(workerBubble, 'chat-agent'));
  assert.ok(workerBubble.textContent.includes('Router 给 Worker 的消息'));
  assert.ok([...wb.ids.main.walk()].some(node => hasClass(node, 'reply-wait')));

  // Already-replied question hides its reply composer without rendering an informational badge.
  const answeredBubble = entryOf('旧问题已答复？');
  assert.equal(answeredBubble.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(answeredBubble).length, 0);

  // Failure, unknown, and unsupported badges plus delivery reason captions remain visible.
  const failedBubble = entryOf('投递失败消息');
  assert.deepEqual(badgesOf(failedBubble).map(node => node.textContent), ['投递失败']);
  assert.match(failedBubble.textContent, /宿主拒绝投递/);

  const unknownBubble = entryOf('投递结果待核实');
  assert.deepEqual(badgesOf(unknownBubble).map(node => node.textContent), ['投递结果待核实']);
  assert.ok(hasClass(badgesOf(unknownBubble)[0], 'unknown'));
  assert.match(unknownBubble.textContent, /宿主未返回可验证回执/);

  const unsupportedBubble = entryOf('不支持操作回复');
  assert.deepEqual(badgesOf(unsupportedBubble).map(node => node.textContent), ['宿主不支持此操作']);
  assert.match(unsupportedBubble.textContent, /宿主缺少投递能力/);

  const stoppedWake = entryOf('唤醒失败提示');
  assert.deepEqual(badgesOf(stoppedWake).map(node => node.textContent), ['投递失败']);
  assert.match(stoppedWake.textContent, /目标任务已停止/);

  // Unreplied decision retains its reply composer and retry button on unknown submission, then hides the composer once replied.
  const openDecision = entryOf('是否执行发布？');
  assert.deepEqual(badgesOf(openDecision), []);
  const [replyForm] = openDecision.querySelectorAll('form');
  const [replyArea] = composerInputs(replyForm);
  const [replyBtn] = replyForm.querySelectorAll('button');
  assert.equal(replyBtn.textContent, '发送回复');
  replyArea.textContent = '同意发布';
  replyArea.dispatchEvent(new Event('input'));
  replyForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();

  const retryDecision = entryOf('是否执行发布？');
  const [retryForm] = retryDecision.querySelectorAll('form');
  const [retryArea] = composerInputs(retryForm);
  const [retryBtn] = retryForm.querySelectorAll('button');
  assert.equal(retryArea.attributes.get('contenteditable'), 'false');
  assert.equal(retryArea.attributes.get('aria-readonly'), 'true');
  assert.equal(retryBtn.textContent, '重试相同提交');
  assert.match(retryDecision.textContent, /提交结果未知/);
  const firstReplyCall = wb.calls.findLast(call => call.path === '/spaces/space-a/inbox/dec-open/replies');
  const replyRequestID = JSON.parse(firstReplyCall.options.body).request_id;

  retryForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  const secondReplyCall = wb.calls.findLast(call => call.path === '/spaces/space-a/inbox/dec-open/replies');
  assert.equal(JSON.parse(secondReplyCall.options.body).request_id, replyRequestID);

  // Even before the log refresh adds the reply event, the replied decision hides its composer without showing "已回复".
  const repliedDecisionBeforeLog = entryOf('是否执行发布？');
  assert.equal(repliedDecisionBeforeLog.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(repliedDecisionBeforeLog).length, 0);
  assert.deepEqual(badgesOf(repliedDecisionBeforeLog), []);
  assert.doesNotMatch(repliedDecisionBeforeLog.textContent, /已回复/);

  events.push({ cursor: 22, kind: 'reply', data: { reply_id: 'reply-dec-open', item_id: 'dec-open', text: '同意发布', delivery_state: 'read' } });
  await wb.tick();
  const repliedDecisionAfterLog = entryOf('是否执行发布？');
  assert.equal(repliedDecisionAfterLog.querySelectorAll('form').length, 0);
  assert.equal(composerInputs(repliedDecisionAfterLog).length, 0);
  assert.deepEqual(badgesOf(repliedDecisionAfterLog), []);
  assert.deepEqual(badgesOf(entryOf('同意发布')), []);
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);

  // Bottom PMO composer renders an optimistic bubble with a left-side retry button and unverified badge on unknown submission.
  const pmoForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [pmoArea] = composerInputs(pmoForm);
  pmoArea.textContent = '重试底栏消息';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  const unknownOptimistic = entryOf('重试底栏消息');
  assert.ok(unknownOptimistic);
  assert.deepEqual(badgesOf(unknownOptimistic).map(node => node.textContent), ['投递结果待核实']);
  const retryButtons = [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  assert.equal(retryButtons.length, 1);
  assert.equal(retryButtons[0].attributes.get('aria-label'), '投递失败，结果待核实，点击重新发送');
  retryButtons[0].dispatchEvent(new Event('click'));
  await flush();
  const msgCalls = wb.calls.filter(call => call.path === '/spaces/space-a/messages');
  assert.equal(msgCalls.length, 2);
  assert.equal(JSON.parse(msgCalls[0].options.body).request_id, JSON.parse(msgCalls[1].options.body).request_id);
  const retriedOptimistic = entryOf('重试底栏消息');
  assert.ok(retriedOptimistic);
  assert.deepEqual(badgesOf(retriedOptimistic), []);
  assert.equal([...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry')).length, 0);
  assert.doesNotMatch(wb.ids.main.textContent, /等待成员确认|已提醒成员|成员已确认接收|已回复/);
});
