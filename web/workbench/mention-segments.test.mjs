import assert from 'node:assert/strict';
import test from 'node:test';
import { mentionSegments, parseLinkSegments, routeHash } from '../workbench.js';
import { messageMentions } from './composer.js';
import { initializeDeliveryKeys, prunePmoDeliveries } from './deliveries.js';
import { base, composerInputs, deferred, flush, hasClass, response, workbench } from './test-helpers.mjs';

test('unknown sends require matching mention positions even when text and worker agree', () => {
  const body = { text: '@A @A', mentions: [{ worker_id: 'a', start: 0, end: 2, label: '@A' }] };
  const record = { kind: 'pmo-message', spaceId: 's', state: 'unknown', body };
  const wb = { deliveries: new Map([['key', record]]), messageOwners: new Map() };
  initializeDeliveryKeys(wb);
  const reconcile = mention => prunePmoDeliveries(wb, 's', [{ kind: 'message',
    data: { text: body.text, message_id: 'm', mentions: [mention] } }]).reconciledUnknown;
  assert.equal(reconcile({ worker_id: 'a', start: 3, end: 5 }), false);
  assert.equal(reconcile({ worker_id: 'a' }), false);
  assert.equal(wb.deliveries.get('key'), record);
  assert.equal(reconcile({ worker_id: 'a', start: 0, end: 2 }), true);
  assert.equal(wb.deliveries.size, 0);
});

test('same-name Codex chips expose distinct identities in readable text', async t => {
  const workers = ['a', 'b', 'c'].map(worker_id => ({
    worker_id, tool: 'codex', session_name: '小明', display_name: worker_id === 'c' ? 'Carol' : 'Bob',
  }));
  const mentions = workers.map(({ worker_id }, i) => ({ worker_id, start: i * 4, end: i * 4 + 3 }));
  const data = { message_id: 'm', text: '@小明 @小明 @小明', mentions };
  const wb = await workbench(t, { fetch: path => {
    if (path.endsWith('/workers')) return response({ workers });
    if (path.startsWith('/spaces/space-a/log')) return response({ items: [{ cursor: 1, kind: 'message', data }] });
  } });
  const chips = [...wb.ids.main.walk()].filter(node => hasClass(node, 'message-mention'));
  assert.deepEqual(chips.map(node => node.textContent), ['@小明（#a）', '@小明（#b）', '@小明（Carol）']);
});

test('51 mentions keep the draft and block submission until reduced to 50', async t => {
  const sent = [];
  const wb = await workbench(t, { fetch: (path, options) => {
    if (path.endsWith('/workers')) return response({ workers: [{ worker_id: 'w', session_name: 'A', tool: 'codex' }] });
    if (path.endsWith('/messages') && options.method === 'POST') {
      sent.push(JSON.parse(options.body));
      return response({ space_id: 'space-a', message_id: 'm' }, 202);
    }
  } });
  const field = composerInputs(wb.ids.main).find(node => node.attributes.get('aria-label') === '消息内容');
  field.focus();
  const press = key => field.dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key }));
  for (let i = 0; i < 51; i++) {
    field.textContent += '@';
    field.setSelectionRange(field.textContent.length, field.textContent.length);
    field.dispatchEvent(new Event('input'));
    press('Enter');
  }
  const send = [...wb.ids.main.walk()].find(node => hasClass(node, 'composer-send'));
  assert.equal(send.disabled, true);
  assert.match(wb.ids.main.textContent, /最多提及 50 次/);
  [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer')).dispatchEvent(new Event('submit', { cancelable: true }));
  await flush();
  assert.equal(sent.length, 0);
  assert.equal(field.textContent, '@A '.repeat(51));
  press('Backspace');
  assert.equal(send.disabled, false);
  assert.doesNotMatch(wb.ids.main.textContent, /最多提及 50 次/);
  press('Enter');
  await flush();
  assert.equal(sent[0].mentions.length, 50);
});

test('code point spans distinguish namesakes and leave a typed copy alone', () => {
  const a = { worker_id: 'a', session_name: '小明' };
  const b = { worker_id: 'b', session_name: '小明' };
  const value = '  😀请@小明 和@小明 / @小明 ';
  const body = value.trim();
  const mentions = messageMentions(value, [
    { worker_id: 'a', start: 10, end: 13 },
    { worker_id: 'b', start: 5, end: 8 },
  ]);
  assert.deepEqual(mentions, [
    { worker_id: 'b', start: 2, end: 5, label: '@小明' },
    { worker_id: 'a', start: 7, end: 10, label: '@小明' },
  ]);
  const ids = mentions.map(({ worker_id }) => ({ worker_id }));
  assert.deepEqual(mentionSegments(body, ids, [a, b]), [{ text: body }]);
  assert.deepEqual(mentionSegments(body, mentions, [a, b]), [
    { text: '😀请' }, { text: '@小明', worker: b }, { text: ' 和' },
    { text: '@小明', worker: a }, { text: ' / @小明' },
  ]);
  const renamed = { ...a, session_name: '新名' };
  assert.deepEqual(mentionSegments(body, mentions, [renamed]), [
    { text: '😀请@小明 和' }, { text: '@小明', worker: renamed }, { text: ' / @小明' },
  ]);
  assert.deepEqual(mentionSegments(body, mentions.reverse(), [a, b]), [{ text: body }]);
});

test('mention segments preserve text and use the longest matching structured mention', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const long = { worker_id: 'long', session_name: 'Code Review' };
  const duplicate = { ...short, worker_id: 'duplicate' };
  const mentions = [short, long, duplicate].map(({ worker_id }) => ({ worker_id }));
  const body = '@Code Review，@someone\n@Code @Codex https://example.test/@Code';
  assert.deepEqual(mentionSegments(body, mentions, [short, long, duplicate]), [
    { text: '@Code Review', worker: long },
    { text: '，@someone\n@Code @Codex https://example.test/@Code' },
  ]);
  assert.deepEqual(mentionSegments('@Code @Codex', mentions, [short]), [
    { text: '@Code', worker: short }, { text: ' @Codex' },
  ]);
  assert.deepEqual(mentionSegments('@Code', undefined, [short]), [{ text: '@Code' }]);
});

test('mention segments preserve a URL that overlaps a multiword member name', () => {
  const long = { worker_id: 'long', session_name: 'Code https' };
  const short = { worker_id: 'short', session_name: 'Code' };
  const mentions = [{ worker_id: 'long' }];
  const url = 'https://example.test/docs';
  const body = '@Code ' + url;
  const link = { type: 'link', text: url, href: url };
  const parts = mentionSegments(body, mentions, [long]);
  assert.deepEqual(parts, [{ text: body }]);
  assert.deepEqual(parseLinkSegments(parts[0].text).filter(part => part.type === 'link'), [link]);

  const fallback = mentionSegments(body, [...mentions, { worker_id: 'short' }], [short, long]);
  assert.deepEqual(fallback, [{ text: '@Code', worker: short }, { text: ' ' + url }]);
  assert.deepEqual(parseLinkSegments(fallback[1].text).filter(part => part.type === 'link'), [link]);

  assert.deepEqual(mentionSegments('@Code https', mentions, [long]), [
    { text: '@Code https', worker: long },
  ]);
});

test('mention segments coexist with links and preserve mentions inside URLs as link text', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const mentions = [{ worker_id: 'short' }];
  for (const [text, url] of [
    [' see https://example.test/docs and done', 'https://example.test/docs'],
    [' https://example.test/@Code', 'https://example.test/@Code'],
  ]) {
    const parts = mentionSegments('@Code' + text, mentions, [short]);
    assert.deepEqual(parts, [{ text: '@Code', worker: short }, { text }]);
    assert.deepEqual(parseLinkSegments(parts[1].text).filter(part => part.type === 'link'), [
      { type: 'link', text: url, href: url },
    ]);
  }
});

test('mention segments preserve historical longer names after member deletion or rename', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const long = { worker_id: 'long', session_name: 'Code Review' };
  const mentions = [long, short].map(({ worker_id }) => ({ worker_id }));
  const body = '@Code Review / @Code';
  for (const workers of [[short], [short, { ...long, session_name: 'Renamed' }]]) {
    assert.deepEqual(mentionSegments(body, mentions, workers), [
      { text: '@Code Review / ' }, { text: '@Code', worker: short },
    ]);
  }
  assert.deepEqual(mentionSegments(body, [{ worker_id: 'short' }], [short, long]), [
    { text: '@Code Review / ' }, { text: '@Code', worker: short },
  ]);
});

test('mention segments respect hyphenated names and support repeated mentions of one member', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const team = { worker_id: 'team', session_name: 'Code-Team' };
  const mentions = [{ worker_id: 'short' }];
  const body = '@Code-Team / @Code';
  assert.deepEqual(mentionSegments(body, [...mentions, { worker_id: 'team' }], [short, team]), [
    { text: '@Code-Team', worker: team }, { text: ' / ' }, { text: '@Code', worker: short },
  ]);
  for (const workers of [[short, team], [short]]) {
    assert.deepEqual(mentionSegments(body, mentions, workers), [
      { text: '@Code-Team / ' }, { text: '@Code', worker: short },
    ]);
  }
  assert.deepEqual(mentionSegments('@Code and @Code', mentions, [short]), [
    { text: '@Code', worker: short }, { text: ' and ' }, { text: '@Code', worker: short },
  ]);
});

test('mention segments preserve single-word prefixes before hyphen and name punctuation', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const mentions = [{ worker_id: 'short' }];
  assert.deepEqual(mentionSegments('@Code-', mentions, [short]), [{ text: '@Code-' }]);
  assert.deepEqual(mentionSegments('@Code / @Code-', mentions, [short]), [
    { text: '@Code', worker: short }, { text: ' / @Code-' },
  ]);
  for (const suffix of ['-(Team)', '-.Team', '-·Team', '--Team', '-_Team', '-)Team', '- Team', '-', '-  Team']) {
    const prefix = '@Code' + suffix + ' / ';
    for (const mentionList of [mentions, [...mentions, { worker_id: 'long' }]]) {
      assert.deepEqual(mentionSegments(prefix + '@Code', mentionList, [short]), [
        { text: prefix }, { text: '@Code', worker: short },
      ], JSON.stringify({ suffix, mentions: mentionList }));
    }
  }
});

test('mention segments protect a historical name regardless of mention order', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const renamed = { worker_id: 'long', session_name: 'Renamed' };
  const mentions = [{ worker_id: 'long' }, { worker_id: 'short' }];
  assert.deepEqual(mentionSegments('@Code Review / @Renamed / @Code', mentions, [short, renamed]), [
    { text: '@Code Review / ' }, { text: '@Renamed', worker: renamed },
    { text: ' / ' }, { text: '@Code', worker: short },
  ]);
  for (const separator of [',', ';', '.', '!', ':', '，', '。', '？', '、', '：', '．', '｡']) {
    const prefix = '@Code Review' + separator + ' ';
    assert.deepEqual(mentionSegments(prefix + '@Renamed / @Code', mentions, [short, renamed]), [
      { text: prefix }, { text: '@Renamed', worker: renamed },
      { text: ' / ' }, { text: '@Code', worker: short },
    ], separator);
  }
  assert.deepEqual(mentionSegments('@Code Review / @Renamed / @Code hello', mentions, [short, renamed]), [
    { text: '@Code Review / ' }, { text: '@Renamed', worker: renamed },
    { text: ' / ' }, { text: '@Code', worker: short }, { text: ' hello' },
  ]);
  assert.deepEqual(mentionSegments('@Renamed / @Code / @Code hello', mentions, [short, renamed]), [
    { text: '@Renamed', worker: renamed }, { text: ' / ' },
    { text: '@Code', worker: short }, { text: ' / @Code hello' },
  ]);
  assert.deepEqual(mentionSegments('@Renamed / @Code Review / @Code', mentions, [short, renamed]), [
    { text: '@Renamed', worker: renamed }, { text: ' / @Code Review / ' }, { text: '@Code', worker: short },
  ]);
  assert.deepEqual(mentionSegments('@Code / @Code Review / @Renamed', mentions, [short, renamed]), [
    { text: '@Code', worker: short }, { text: ' / @Code Review / ' }, { text: '@Renamed', worker: renamed },
  ]);
  assert.deepEqual(mentionSegments('@Renamed / @Code and @Code', mentions, [short, renamed]), [
    { text: '@Renamed', worker: renamed }, { text: ' / ' },
    { text: '@Code', worker: short }, { text: ' and ' }, { text: '@Code', worker: short },
  ]);
});

test('mention segments preserve a historical hyphenated name after a multiword match', () => {
  const short = { worker_id: 'short', session_name: 'Code Review' };
  const renamed = { worker_id: 'long', session_name: 'Renamed' };
  const mentions = [{ worker_id: 'long' }, { worker_id: 'short' }];
  assert.deepEqual(mentionSegments('@Code Review-Team / @Renamed / @Code Review', mentions, [short, renamed]), [
    { text: '@Code Review-Team / ' }, { text: '@Renamed', worker: renamed },
    { text: ' / ' }, { text: '@Code Review', worker: short },
  ]);
});

test('mention segments preserve a historical hyphenated name with a shorter mention before a URL', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const mid = { worker_id: 'mid', session_name: 'Code Review' };
  const renamed = { worker_id: 'long', session_name: 'Renamed' };
  const workers = [short, mid, renamed];
  const mentions = workers.map(({ worker_id }) => ({ worker_id }));
  const url = 'https://example.test/docs';
  for (const prefix of ['@Code Review-Team, ', '@Code Review-Team / ']) {
    const parts = mentionSegments(prefix + '@Renamed / @Code Review / @Code ' + url, mentions, workers);
    assert.deepEqual(parts, [
      { text: prefix }, { text: '@Renamed', worker: renamed },
      { text: ' / ' }, { text: '@Code Review', worker: mid },
      { text: ' / ' }, { text: '@Code', worker: short }, { text: ' ' + url },
    ], JSON.stringify(prefix));
    assert.deepEqual(parseLinkSegments(parts.at(-1).text).filter(part => part.type === 'link'), [
      { type: 'link', text: url, href: url },
    ]);
  }
});

test('mention segments keep unresolved historical name continuations as text', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const mentions = [{ worker_id: 'long' }, { worker_id: 'short' }];
  assert.deepEqual(mentionSegments('@Code hello @Missing', mentions, [short]), [
    { text: '@Code hello @Missing' },
  ]);
  for (const suffix of [' (Review)', '.Review', '·Review', '(Review)', ')Review', '_Review', '-Review',
    '\u00A0Review', '\u3000Review', '\nReview', ' -Review', ' .Review', ' ·Review', ' )Review']) {
    const prefix = '@Code' + suffix + ' / ';
    assert.deepEqual(mentionSegments(prefix + '@Code', mentions, [short]), [
      { text: prefix }, { text: '@Code', worker: short },
    ], JSON.stringify(suffix));
  }
  assert.deepEqual(mentionSegments('@Code / @Code， @Code @Missing', mentions, [short]), [
    { text: '@Code', worker: short }, { text: ' / ' },
    { text: '@Code', worker: short }, { text: '， ' },
    { text: '@Code', worker: short }, { text: ' @Missing' },
  ]);
});

test('mention segments keep the longest current name before a hyphen suffix', () => {
  const short = { worker_id: 'short', session_name: 'Code' };
  const long = { worker_id: 'long', session_name: 'Code Review' };
  const team = { worker_id: 'team', session_name: 'Code Review-Team' };
  const mentions = [{ worker_id: 'long' }, { worker_id: 'short' }];
  const body = '@Code Review-Team / @Code Review / @Code';
  const tail = [{ text: '@Code Review', worker: long }, { text: ' / ' }, { text: '@Code', worker: short }];
  assert.deepEqual(mentionSegments(body, mentions, [short, long]), [
    { text: '@Code Review', worker: long }, { text: '-Team / ' }, ...tail,
  ]);
  assert.deepEqual(mentionSegments(body, mentions, [short, long, team]), [
    { text: '@Code Review-Team / ' }, ...tail,
  ]);
  assert.deepEqual(mentionSegments(body, [...mentions, { worker_id: 'team' }], [short, long]), [
    { text: '@Code Review-Team / ' }, ...tail,
  ]);
});

test('PMO and Worker message bubbles render member chips inline with regular text and a URL', async t => {
  const workers = [
    { worker_id: 'target', session_name: '目标', display_name: '备用名', tool: 'codex', state: 'attached' },
    { worker_id: 'terminal', display_name: '终端', tool: 'unknown-tool', state: 'attached' },
  ];
  const url = 'https://example.test/@目标?q=1&x=2';
  const suffix = ' 看看 ' + url + '\n原样保留 @未提及';
  const text = '请 @目标 和 @终端' + suffix;
  const mentions = [
    { worker_id: 'target', start: 2, end: 5, label: '@目标' },
    { worker_id: 'terminal', start: 8, end: 11 },
  ];
  workers[0].session_name = '改名后';
  const events = [
    { cursor: 1, kind: 'message', data: { message_id: 'pmo-message', text, mentions } },
    { cursor: 2, kind: 'message', data: { worker_id: 'target', work_id: 'router-work', sender_role: 'router', text, mentions } },
    { cursor: 3, kind: 'message', data: { worker_id: 'target', work_id: 'user-work', sender_role: 'user', text, mentions } },
  ];
  const wb = await workbench(t, {
    fetch: path => {
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
    },
  });
  const bodies = () => [...wb.ids.main.walk()].filter(node =>
    hasClass(node, 'prose') && hasClass(node.parentNode, 'chat-bubble'));
  const assertChips = body => {
    assert.equal(body.textContent, text);
    const [prefix, target, middle, terminal, ...rest] = body.childNodes;
    assert.equal(prefix.textContent, '请 ');
    assert.equal(middle.textContent, ' 和 ');
    assert.equal(rest.map(node => node.textContent).join(''), suffix);
    assert.equal([...body.walk()].filter(node => hasClass(node, 'message-mention')).length, 2);
    assert.ok(hasClass(target, 'message-mention'));
    assert.equal(target.textContent, '@目标');
    assert.equal(target.querySelectorAll('img')[0].attributes.get('src'), '/workbench/agent-icons/codex.svg');
    assert.ok(hasClass(terminal, 'message-mention'));
    assert.equal(terminal.textContent, '@终端');
    assert.equal(terminal.querySelectorAll('img').length, 0);
    assert.equal(terminal.querySelectorAll('svg')[0].attributes.get('aria-hidden'), 'true');
  };
  assert.equal(bodies().length, 1);
  assertChips(bodies()[0]);
  await wb.goto(routeHash({ ...base, workerId: 'target' }));
  assert.equal(bodies().length, 2);
  bodies().forEach(assertChips);
});

test('PMO message keeps its mention chip during submission and acknowledgement', async t => {
  const save = deferred();
  const workers = [{ worker_id: 'w-new', session_name: '验收会话', tool: 'codex', state: 'attached' }];
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path.endsWith('/messages') && options.method === 'POST') return save.promise;
    },
  });
  const field = composerInputs(wb.ids.main).find(node => node.attributes.get('aria-label') === '消息内容');
  field.focus();
  field.textContent = '@验';
  field.setSelectionRange(2, 2);
  field.dispatchEvent(new Event('input'));
  const enter = () => field.dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key: 'Enter' }));
  enter();
  assert.equal(field.textContent, '@验收会话 ');
  enter();
  await flush();
  const nodes = () => [...wb.ids.main.walk()];
  const chips = () => nodes().filter(node => hasClass(node, 'message-mention')).map(node => node.textContent);
  assert.ok(nodes().some(node => hasClass(node, 'chat-bubble') && node.dataset.deliveryState === 'submitting'));
  assert.deepEqual(chips(), ['@验收会话']);
  save.resolve(response({ space_id: 'space-a', message_id: 'mention-msg' }, 202));
  await flush();
  assert.deepEqual(chips(), ['@验收会话']);
});
