import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { createAPI, routeHash } from '../workbench.js';
import {
  serverId, base, parse, response, hasClass, composerInputs, flush, deferred, workbench,
} from './test-helpers.mjs';

test('non-interactive layout containers omit tabindex and avoid focus outlines while controls keep :focus-visible', async t => {
  const pendingApproval = {
    spawn_id: 'spawn-focus-check',
    space_id: 'space-a',
    worker_id: 'worker-a',
    state: 'pending',
    binding_hash: 'bind-focus-check',
    reason: '检查审批卡片焦点锚点',
  };
  const pendingDecision = deferred();
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    scrollHeight: 1400,
    clientHeight: 500,
    viewportWidth: 1440,
    fetch: path => {
      if (path === '/approvals') return response({ items: [pendingApproval] });
      if (path === '/approvals/spawn-focus-check') return pendingDecision.promise;
      return undefined;
    },
  });

  // PMO scroller and passive layout containers are not placed in the tab order.
  const pmoScroll = wb.scroll;
  assert.ok(hasClass(pmoScroll, 'project-scroll'));
  assert.equal(pmoScroll.attributes.get('tabindex'), undefined);
  for (const className of ['project-detail', 'pmo-layout', 'chat-stream', 'chat-bubble']) {
    const node = [...wb.ids.main.walk()].find(el => hasClass(el, className));
    assert.ok(node, `expected .${className} on PMO tab`);
    assert.equal(node.attributes.get('tabindex'), undefined, `.${className} should not carry tabindex`);
  }
  assert.equal(wb.ids.rail.attributes.get('tabindex'), undefined);
  assert.equal(wb.ids.members.attributes.get('tabindex'), undefined);

  // Programmatic anchors stay outside the tab order, including the conversation heading.
  const mainTabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
  for (const node of mainTabindexed) {
    assert.ok(['article', 'h1'].includes(node.localName), node.dataset.focus);
    assert.ok(!node.attributes.has('role') && !node.attributes.has('contenteditable'), node.dataset.focus);
    assert.ok(node.dataset.focus, 'expected a programmatic focus anchor');
    assert.equal(node.attributes.get('tabindex'), '-1', node.dataset.focus);
  }
  assert.ok(mainTabindexed.some(node => node.dataset.focus === 'conversation-title'));
  const approvalFocus = mainTabindexed.find(node => hasClass(node, 'approval'));
  assert.ok(approvalFocus);

  // Interactive controls inside the approval card remain native focusable buttons, and programmatic restoreFocus still anchors on the card.
  const approveBtn = [...approvalFocus.walk()].find(node => node.dataset.focus === 'approval:spawn-focus-check:approve');
  assert.ok(approveBtn);
  assert.equal(approveBtn.localName, 'button');
  assert.equal(approveBtn.attributes.get('tabindex'), undefined);
  approveBtn.focus();
  approveBtn.dispatchEvent(new Event('click'));
  const updatedApproval = [...wb.ids.main.walk()].find(node => hasClass(node, 'approval'));
  assert.equal(wb.doc.activeElement, updatedApproval);
  assert.equal(updatedApproval.attributes.get('tabindex'), '-1');
  pendingDecision.resolve(response({ ...pendingApproval, state: 'approved', launch_state: 'started' }));
  await flush();

  // Tasks, settings, and workbench fallback pages also omit tabindex from scroll and layout containers while preserving programmatic main.focus().
  for (const tab of ['tasks', 'settings']) {
    await wb.goto(routeHash({ ...base, tab }));
    assert.equal(wb.doc.activeElement, wb.ids.main);
    assert.ok(hasClass(wb.scroll, 'project-scroll'));
    assert.equal(wb.scroll.attributes.get('tabindex'), undefined);
    const tabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
    assert.deepEqual(tabindexed, [], `${tab} tab should not add tabindex to containers`);
  }
  await wb.goto('#/workbench');
  assert.equal(wb.doc.activeElement, wb.ids.main);
  const fallbackTabindexed = [...wb.ids.main.walk()].filter(node => node !== wb.ids.main && node.attributes.has('tabindex'));
  assert.deepEqual(fallbackTabindexed, []);

  // Static markup keeps tabindex="-1" only on #main and tabindex="0" only on the keyboard-operable #rail-resize separator.
  const html = readFileSync(new URL('../workbench.html', import.meta.url), 'utf8');
  const htmlTabindexes = [...html.matchAll(/<([a-z0-9-]+)\b([^>]*\btabindex="([^"]+)"[^>]*)>/gi)]
    .map(([, tag, attrs, value]) => ({ tag, id: attrs.match(/\bid="([^"]+)"/)?.[1], role: attrs.match(/\brole="([^"]+)"/)?.[1], value }));
  assert.deepEqual(htmlTabindexes, [
    { tag: 'div', id: 'rail-resize', role: 'separator', value: '0' },
    { tag: 'main', id: 'main', role: undefined, value: '-1' },
  ]);

  // CSS preserves global :focus-visible for keyboard controls, suppresses outlines on programmatic focus containers, and never disables outlines globally.
  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /^:focus-visible\s*\{\s*outline:\s*2px solid var\(--focus-ring\);\s*outline-offset:\s*2px;\s*\}/m);
  assert.match(css, /\.project-menu\s+\.list-link:focus-visible\s*\{\s*outline-offset:\s*-2px;\s*\}/);
  assert.match(css, /\.rail-resize:focus-visible\s*\{\s*outline:\s*2px solid var\(--focus-ring\);\s*outline-offset:\s*-2px;\s*\}/);
  assert.match(css, /\.composer-bar:focus-within\s*\{[^}]*border-color:\s*var\(--focus-ring\);/);

  const cssWithoutComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  // Reject additional outline declarations, including later overrides and longhands.
  const outlines = [];
  for (const [, selectors, body] of cssWithoutComments.matchAll(/([^{};]+)\{([^{}]+)\}/g)) {
    for (const [, value] of body.matchAll(/(?:^|;)\s*(outline(?:-style|-width|-color)?\s*:[^;]*)/gi)) {
      outlines.push([selectors.trim(), value.trim()]);
    }
  }
  assert.deepEqual(outlines, [
    [':focus-visible', 'outline: 2px solid var(--focus-ring)'],
    [':where(main, article, h1)[tabindex="-1"]:not([role], [contenteditable]):focus', 'outline: none'],
    ['.rail-resize:focus-visible', 'outline: 2px solid var(--focus-ring)'],
    ['.composer-bar .composer-input', 'outline: none'],
  ]);
});

test('PMO quotes a message in the composer and persists the quote with the reply', async t => {
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'original', text: '核对日志' } },
    { cursor: 2, kind: 'reply', data: { item_id: 'original', reply_id: 'router-reply', text: '找到两条记录。' } },
  ];
  const posting = deferred();
  let sent;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        sent = JSON.parse(options.body);
        return posting.promise;
      }
    },
  });
  const form = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const area = () => composerInputs(form())[0];
  const bar = () => [...form().walk()].find(node => hasClass(node, 'composer-bar'));
  const quote = () => bar().querySelectorAll('blockquote')[0];
  const reply = cursor => wb.ids.main.querySelectorAll('button').find(button => button.dataset.focus === 'quote-message:' + cursor);
  for (const [cursor, text, isUser] of [[1, '核对日志', true], [2, '找到两条记录。', false]]) {
    const button = reply(cursor);
    const row = button.parentNode;
    const bubble = row.querySelectorAll('article')[0];
    assert.ok(hasClass(row, 'chat-reply-row'));
    assert.equal(hasClass(row, 'chat-reply-row-user'), isUser);
    assert.equal(bubble.textContent, text);
    assert.equal(bubble.contains(button), false);
    assert.equal(button.attributes.get('aria-label'), '回复');
    assert.equal(button.querySelectorAll('svg').length, 1);
  }
  area().textContent = '再解释一下第二条';
  area().dispatchEvent(new Event('input'));
  reply(2).dispatchEvent(new Event('click'));
  assert.equal(quote().textContent, '找到两条记录。');
  assert.equal(bar().childNodes[0], quote().parentNode);
  assert.equal(area().parentNode, bar());
  assert.equal(area().attributes.get('data-placeholder'), '回复…');
  assert.equal(area().textContent, '再解释一下第二条');
  assert.equal(wb.doc.activeElement, area());
  const dismiss = quote().parentNode.querySelectorAll('button')[0];
  assert.equal(dismiss.attributes.get('aria-label'), '取消引用');
  assert.equal(dismiss.querySelectorAll('svg').length, 1);
  dismiss.dispatchEvent(new Event('click'));
  assert.equal(quote(), undefined);
  assert.equal(area().attributes.get('data-placeholder'), '发送消息给 PMO');
  assert.equal(area().textContent, '再解释一下第二条');
  assert.equal(wb.doc.activeElement, area());
  reply(2).dispatchEvent(new Event('click'));
  form().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.deepEqual(sent, { request_id: sent.request_id, text: '再解释一下第二条', reply_to_cursor: 2 });
  assert.equal(quote(), undefined);
  assert.equal(wb.ids.main.querySelectorAll('blockquote').length, 1);

  const data = {
    message_id: 'quoted-message', text: sent.text, reply_to: { cursor: 2, text: '找到两条记录。' },
    space_id: 'space-a', kind: 'message', delivery_state: 'queued',
  };
  events.push({ cursor: 3, kind: 'message', data });
  posting.resolve(response(data, 202));
  await flush();
  const cards = wb.ids.main.querySelectorAll('article').filter(card => card.textContent.includes(sent.text));
  assert.equal(cards.length, 1);
  assert.equal(cards[0].querySelectorAll('blockquote')[0].textContent, '找到两条记录。');
});

test('PMO send renders user bubble and waiting dots optimistically, transitions smoothly through delivered to Router reply, and deduplicates log sync', async t => {
  const events = [];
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
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  const send = form.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');

  assert.match(stream().textContent, /暂无会话记录/);
  assert.equal(waiting(), undefined);

  // Submitting immediately shows the user bubble and left-side loading bubble before POST resolves.
  pendingPost = deferred();
  area.focus();
  area.textContent = '请帮我核对进度';
  area.dispatchEvent(new Event('input'));
  assert.equal(send.disabled, false);
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  assert.equal(area.textContent, '');
  assert.equal(send.disabled, true);
  assert.equal(wb.doc.activeElement, area);
  assert.deepEqual(wb.delays(), []);
  assert.doesNotMatch(stream().textContent, /暂无会话记录/);
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.equal(waiting()?.attributes.get('role'), 'status');
  assert.equal(retries().length, 0);

  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  assert.equal(postCalls().length, 1);
  const postedBody = JSON.parse(postCalls()[0].options.body);
  assert.equal(postedBody.text, '请帮我核对进度');
  assert.ok(postedBody.request_id);

  // POST succeeds and log returns the queued message: no duplicate bubble and waiting dots stay without flicker.
  const savedMessage = {
    message_id: 'msg-opt-1',
    space_id: 'space-a',
    kind: 'message',
    text: '请帮我核对进度',
    created_at: 1700000001000,
    delivery_id: 'del-opt-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 1, kind: 'message', data: savedMessage });
  pendingPost.resolve(response(savedMessage, 202));
  await flush();

  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.ok(waiting());
  assert.equal(retries().length, 0);

  // Delivery receipt confirms delivered while awaiting Router reply: waiting dots remain and no duplicate bubble.
  events.push({ cursor: 2, kind: 'delivery_receipt', data: { delivery_id: 'del-opt-1', delivery_state: 'delivered' } });
  await wb.tick();
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.ok(waiting());

  // An unrelated Router reply keeps waiting dots visible.
  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'other-msg', text: '其他回复', work_id: 'other' } });
  await wb.tick();
  assert.ok(waiting());

  // The matching Router reply removes waiting dots and keeps a single user bubble.
  events.push({ cursor: 4, kind: 'reply', data: { item_id: 'msg-opt-1', text: '已核对完成', work_id: 'reply-opt-1' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('请帮我核对进度').length, 1);
  assert.match(stream().textContent, /已核对完成/);
});

test('PMO send failure hides waiting dots, shows an accessible left-side red retry exclamation button, and retries with the same request_id', async t => {
  const events = [];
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
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);

  pendingPost = deferred();
  area.textContent = '重试这条消息';
  area.dispatchEvent(new Event('input'));
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());
  assert.equal(postCalls().length, 1);
  const firstBody = JSON.parse(postCalls()[0].options.body);
  assert.ok(firstBody.request_id);

  // POST failure collapses waiting dots and places a clickable red exclamation button to the left of the user bubble.
  pendingPost.resolve(response(null, 503));
  await flush();

  assert.equal(waiting(), undefined);
  assert.equal(form.querySelectorAll('p').filter(node => !node.hidden).length, 0);
  assert.equal(area.attributes.get('contenteditable'), 'true');
  assert.equal(area.attributes.get('aria-readonly'), undefined);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.equal(retries().length, 1);
  const retryBtn = retries()[0];
  const row = retryBtn.parentNode;
  assert.ok(hasClass(row, 'chat-user-row'));
  assert.equal(row.childNodes[0], retryBtn);
  assert.equal(row.childNodes[1], userBubbles('重试这条消息')[0]);
  assert.equal(retryBtn.localName, 'button');
  assert.equal(retryBtn.attributes.get('type'), 'button');
  assert.equal(retryBtn.attributes.get('tabindex'), undefined);
  assert.equal(retryBtn.disabled, false);
  assert.equal(retryBtn.querySelectorAll('svg').length, 1);
  assert.equal(retryBtn.querySelectorAll('svg')[0].attributes.get('aria-hidden'), 'true');
  const retryLabel = retryBtn.attributes.get('aria-label');
  assert.match(retryLabel, /投递失败/);
  assert.match(retryLabel, /重新发送/);

  // Clicking the exclamation button retries with the exact same request_id and immediately restores waiting dots.
  pendingPost = deferred();
  retryBtn.dispatchEvent(new Event('click'));

  assert.equal(retries().length, 0);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());
  assert.equal(postCalls().length, 2);
  const retryBody = JSON.parse(postCalls()[1].options.body);
  assert.deepEqual(retryBody, firstBody);

  // Once the retried POST succeeds and the log catches up, deduplication keeps a single bubble.
  const saved = {
    message_id: 'msg-retry-1',
    space_id: 'space-a',
    kind: 'message',
    text: '重试这条消息',
    delivery_id: 'del-retry-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 1, kind: 'message', data: saved });
  pendingPost.resolve(response(saved, 202));
  await flush();

  assert.equal(retries().length, 0);
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 2, kind: 'delivery_receipt', data: { delivery_id: 'del-retry-1', delivery_state: 'delivered' } });
  await wb.tick();
  assert.equal(userBubbles('重试这条消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 3, kind: 'reply', data: { item_id: 'msg-retry-1', text: '重发后收到', work_id: 'reply-retry-1' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('重试这条消息').length, 1);

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.chat-user-row\s*\{[^}]*display:\s*flex;[^}]*justify-content:\s*flex-end;/);
  assert.match(css, /\.chat-retry\s*\{[^}]*color:\s*var\(--status-danger\);/);
});

test('PMO send unknown outcome never poses as delivered, reconciles realistic /log messages without request_id, and leaves inline reply composers untouched', async t => {
  const events = [{ cursor: 1, kind: 'question', data: { work_id: 'item-q1', question: '需要确认吗？' } }];
  let pendingPost;
  let pendingReply;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
      if (path === '/spaces/space-a/inbox/item-q1/replies' && options.method === 'POST') return pendingReply.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && node.textContent.includes(text));
  const waiting = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait'));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const postCalls = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const pmoForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [pmoArea] = composerInputs(pmoForm);

  // Network error yields unknown: waiting dots disappear, unknown badge is shown, and retry reuses request_id.
  pendingPost = deferred();
  pmoArea.textContent = '网络超时消息';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.ok(waiting());
  const firstRequestId = JSON.parse(postCalls()[0].options.body).request_id;

  pendingPost.reject(new Error('network timeout'));
  await flush();

  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 1);
  assert.match(retries()[0].attributes.get('aria-label'), /投递失败.*重新发送/);
  assert.match(userBubbles('网络超时消息')[0].textContent, /投递结果待核实/);

  // Retrying reuses the same request_id; if the server later reports delivery_state unknown, waiting dots stop cleanly.
  pendingPost = deferred();
  retries()[0].dispatchEvent(new Event('click'));
  assert.equal(JSON.parse(postCalls()[1].options.body).request_id, firstRequestId);
  assert.ok(waiting());

  const savedUnknown = {
    message_id: 'msg-unk-1',
    space_id: 'space-a',
    kind: 'message',
    text: '网络超时消息',
    delivery_id: 'del-unk-1',
    delivery_state: 'queued',
  };
  events.push({ cursor: 2, kind: 'message', data: savedUnknown });
  pendingPost.resolve(response(savedUnknown, 202));
  await flush();
  assert.equal(userBubbles('网络超时消息').length, 1);
  assert.ok(waiting());

  events.push({ cursor: 3, kind: 'delivery_receipt', data: { delivery_id: 'del-unk-1', delivery_state: 'unknown', delivery_reason: 'host_unconfirmed' } });
  await wb.tick();
  assert.equal(waiting(), undefined);
  assert.equal(userBubbles('网络超时消息').length, 1);
  assert.match(userBubbles('网络超时消息')[0].textContent, /投递结果待核实/);

  // A second message whose realistic /log event omits request_id still reconciles without duplicating bubbles.
  pendingPost = deferred();
  pmoArea.textContent = '按真实投影去重';
  pmoArea.dispatchEvent(new Event('input'));
  pmoForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.ok(JSON.parse(postCalls()[2].options.body).request_id);
  pendingPost.reject(new Error('dropped after persist'));
  await flush();
  assert.equal(retries().length, 1);
  assert.equal(userBubbles('按真实投影去重').length, 1);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  events.push({
    cursor: 4,
    kind: 'message',
    data: {
      message_id: 'msg-real-dedup',
      space_id: 'space-a',
      kind: 'message',
      text: '按真实投影去重',
      created_at: 1700000004000,
      delivery_id: 'del-real-dedup',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(retries().length, 0);
  assert.equal(userBubbles('按真实投影去重').length, 1);
  assert.equal(waiting(), undefined);
  assert.doesNotMatch(wb.ids.announcement.textContent, /待核实/);

  // Inline reply composer inside a question card keeps its own failure flow without optimistic bubbles or retry icons.
  const replyForm = [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  assert.ok(replyForm);
  const [replyArea] = composerInputs(replyForm);
  pendingReply = deferred();
  replyArea.textContent = '确认继续';
  replyArea.dispatchEvent(new Event('input'));
  replyForm.dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 0);

  pendingReply.resolve(response(null, 503));
  await flush();
  assert.equal(waiting(), undefined);
  assert.equal(retries().length, 0);
  const updatedReplyForm = [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  assert.match(updatedReplyForm.textContent, /读取失败/);
  assert.equal(composerInputs(updatedReplyForm)[0].textContent, '确认继续');
});

test('PMO unknown POST reconciles against realistic /log without request_id, clears retry and announcement, and survives tab/space switches', async t => {
  const api = createAPI(async () => response({
    items: [{
      cursor: 1,
      kind: 'message',
      seq: 1,
      data: {
        message_id: 'msg-strip-check',
        request_id: 'fake-non-contract-field',
        space_id: 'space-a',
        text: '过滤非契约字段',
        created_at: 1700000000000,
        delivery_id: 'del-strip-check',
        delivery_state: 'queued',
      },
    }],
  }));
  const logResult = await api.log('space-a');
  assert.equal(logResult.state, 'ready');
  assert.equal(logResult.value[0].data.request_id, undefined);

  const events = [];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path.startsWith('/spaces/space-b/log')) return response({ items: [] });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const userBubbles = text => [...stream().walk()].filter(node =>
    node.localName === 'article' && hasClass(node, 'chat-user') && (!text || node.textContent.includes(text)));
  const retries = () => [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-retry'));
  const submitMessage = text => {
    const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
    const [area] = composerInputs(form);
    area.textContent = text;
    area.dispatchEvent(new Event('input'));
    form.dispatchEvent(new Event('submit', { cancelable: true }));
  };

  // Unknown POST followed by realistic /log projection (no request_id) leaves 1 bubble, 0 retries, and clears the stale announcement.
  pendingPost = deferred();
  submitMessage('网络超时但服务端已受理');
  pendingPost.reject(new Error('network dropped after persist'));
  await flush();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 1);
  assert.equal(retries().length, 1);
  assert.match(wb.ids.announcement.textContent, /待核实/);

  events.push({
    cursor: 1,
    kind: 'message',
    data: {
      message_id: 'msg-im-1',
      space_id: 'space-a',
      text: '网络超时但服务端已受理',
      delivery_state: 'delivered',
      origin_channel: 'test_chat',
    },
  }, {
    cursor: 2,
    kind: 'router_reply_closed',
    data: { item_id: 'msg-im-1', outcome: 'cancelled' },
  });
  await wb.tick();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 2);
  assert.equal(retries().length, 1);
  assert.match(wb.ids.main.textContent, /Router 回合已取消/);
  assert.equal([...wb.ids.main.walk()].find(node => hasClass(node, 'reply-wait')), undefined);
  events.push({
    cursor: 3,
    kind: 'message',
    data: {
      message_id: 'msg-real-1',
      space_id: 'space-a',
      kind: 'message',
      text: '网络超时但服务端已受理',
      created_at: 1700000001000,
      delivery_id: 'del-real-1',
      delivery_state: 'queued',
    },
  });
  await wb.tick();
  assert.equal(userBubbles('网络超时但服务端已受理').length, 2);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');

  // Switching away to another space after an unknown POST does not leak the bubble, and returning reconciles when /log has the persisted message.
  pendingPost = deferred();
  submitMessage('切空间后收敛');
  pendingPost.reject(new Error('network dropped before switch'));
  await flush();
  assert.equal(userBubbles('切空间后收敛').length, 1);
  assert.equal(retries().length, 1);

  await wb.goto(routeHash({ serverId, projectId: 'space-b', tab: 'pmo' }));
  assert.equal(userBubbles('切空间后收敛').length, 0);
  assert.equal(retries().length, 0);

  events.push({
    cursor: 4,
    kind: 'message',
    data: {
      message_id: 'msg-real-2',
      space_id: 'space-a',
      kind: 'message',
      text: '切空间后收敛',
      created_at: 1700000002000,
      delivery_id: 'del-real-2',
      delivery_state: 'delivered',
    },
  });
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  assert.equal(userBubbles('切空间后收敛').length, 1);
  assert.equal(retries().length, 0);
  assert.equal(wb.ids.announcement.textContent, '消息已保存。');
});
