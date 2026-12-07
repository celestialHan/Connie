import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  domPositionToTextOffset, mentionQuery, parseLinkSegments, readEditorText, routeHash, safeHttpHref,
  textOffsetToDomPosition,
} from '../workbench.js';
import {
  base, parse, response, TestNode, hasClass, composerInputs, flush, deferred, workbench,
} from './test-helpers.mjs';

test('linkify helpers detect http/https URLs safely, exclude dangerous schemes and trailing punctuation, and preserve @ mentions and newlines', () => {
  assert.equal(safeHttpHref('https://example.com/docs'), 'https://example.com/docs');
  assert.equal(safeHttpHref('http://127.0.0.1:8080/workbench/#/p/space-a'), 'http://127.0.0.1:8080/workbench/#/p/space-a');
  assert.equal(safeHttpHref('http://[::1]:8080/health'), 'http://[::1]:8080/health');
  assert.equal(safeHttpHref('HTTPS://Example.COM/Path?a=1#sec'), 'https://Example.COM/Path?a=1#sec');
  for (const unsafe of [
    'javascript:alert(1)',
    'JAVASCRIPT:void(0)',
    'data:text/html,<script>alert(1)</script>',
    'vbscript:msgbox(1)',
    'file:///etc/passwd',
    'ftp://files.example.com/a.tar.gz',
    'mailto:ops@example.com',
    '//example.com/path',
    'example.com/path',
    'https://',
    'http://-bad.example.com',
    'http://example.com:99999',
    'https://example.com:123456/a',
  ]) {
    assert.equal(safeHttpHref(unsafe), null, unsafe);
  }

  // Trailing English/Chinese punctuation, unbalanced closing brackets, and newlines stay outside links while balanced parentheses stay inside.
  const punctuated = '请看（https://example.com/zh），以及 (https://en.wikipedia.org/wiki/Foo_(bar)).\n还有 https://example.com/a, https://example.com/b?';
  const segments = parseLinkSegments(punctuated);
  assert.deepEqual(segments, [
    { type: 'text', value: '请看（' },
    { type: 'link', text: 'https://example.com/zh', href: 'https://example.com/zh' },
    { type: 'text', value: '），以及 (' },
    { type: 'link', text: 'https://en.wikipedia.org/wiki/Foo_(bar)', href: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
    { type: 'text', value: ').\n还有 ' },
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ', ' },
    { type: 'link', text: 'https://example.com/b', href: 'https://example.com/b' },
    { type: 'text', value: '?' },
  ]);
  assert.equal(segments.map(seg => seg.type === 'link' ? seg.text : seg.value).join(''), punctuated);

  // Overlong/invalid ports and IDN/non-ASCII hosts must not be truncated into shorter valid links.
  for (const untruncatable of [
    'https://example.com:123456/a',
    'https://example.com:99999/a',
    'https://example.com.测试/a',
    'https://www.中国',
    'https://www.bücher.de',
    'https://例子.测试/path',
  ]) {
    assert.deepEqual(parseLinkSegments(untruncatable), [{ type: 'text', value: untruncatable }], untruncatable);
  }
  assert.deepEqual(parseLinkSegments('bad https://example.com:123456/a ok https://example.com/ok'), [
    { type: 'text', value: 'bad https://example.com:123456/a ok ' },
    { type: 'link', text: 'https://example.com/ok', href: 'https://example.com/ok' },
  ]);
  const asciiHostLink = { type: 'link', text: 'https://example.com', href: 'https://example.com' };
  for (const separator of ['．', '。', '｡']) {
    for (const suffix of ['/a', '?q=1', '#section']) {
      const literal = `https://example.com${separator}测试${suffix}`;
      assert.equal(new URL(literal).host, 'example.com.xn--0zwm56d');
      assert.notEqual(new URL(literal).host, new URL(asciiHostLink.href).host);
      assert.deepEqual(parseLinkSegments(literal), [{ type: 'text', value: literal }]);
    }
    const userinfoLiteral = `${asciiHostLink.text}${separator}测试@other.example/a`;
    assert.equal(new URL(userinfoLiteral).host, 'other.example');
    assert.deepEqual(parseLinkSegments(userinfoLiteral), [{ type: 'text', value: userinfoLiteral }]);
    for (const delimiter of [',', ';', ' ']) {
      for (const scheme of ['http', 'https']) {
        const nextUrl = `${scheme}://third.example/x`;
        assert.deepEqual(parseLinkSegments(`${userinfoLiteral}${delimiter}${nextUrl}`), [
          { type: 'text', value: userinfoLiteral + delimiter },
          { type: 'link', text: nextUrl, href: nextUrl },
        ]);
      }
    }
    for (const scheme of ['http', 'https']) {
      const nextUrl = `${scheme}://other.example/a`;
      assert.deepEqual(parseLinkSegments(`${asciiHostLink.text}${separator}${nextUrl}`), [
        asciiHostLink,
        { type: 'text', value: separator },
        { type: 'link', text: nextUrl, href: nextUrl },
      ]);
    }
    assert.deepEqual(parseLinkSegments(`见 https://example.com${separator}`), [
      { type: 'text', value: '见 ' },
      asciiHostLink,
      { type: 'text', value: separator },
    ]);
  }
  assert.deepEqual(parseLinkSegments('请看https://example.com。还有'), [
    { type: 'text', value: '请看' },
    asciiHostLink,
    { type: 'text', value: '。还有' },
  ]);
  assert.deepEqual(parseLinkSegments('bad https://example.com。测试/a ok https://example.com/ok'), [
    { type: 'text', value: 'bad https://example.com。测试/a ok ' },
    { type: 'link', text: 'https://example.com/ok', href: 'https://example.com/ok' },
  ]);

  // Bracket trimming checks opener/closer pairing rather than raw character totals across (), [], and {}.
  assert.deepEqual(parseLinkSegments('https://example.com/a)(b)'), [
    { type: 'link', text: 'https://example.com/a)(b)', href: 'https://example.com/a)(b)' },
  ]);
  assert.deepEqual(parseLinkSegments('(https://example.com/a)(b))'), [
    { type: 'text', value: '(' },
    { type: 'link', text: 'https://example.com/a)(b)', href: 'https://example.com/a)(b)' },
    { type: 'text', value: ')' },
  ]);
  assert.deepEqual(parseLinkSegments('https://en.wikipedia.org/wiki/Foo_(bar)'), [
    { type: 'link', text: 'https://en.wikipedia.org/wiki/Foo_(bar)', href: 'https://en.wikipedia.org/wiki/Foo_(bar)' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a)'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ')' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a][b]'), [
    { type: 'link', text: 'https://example.com/a][b]', href: 'https://example.com/a][b]' },
  ]);
  assert.deepEqual(parseLinkSegments('[https://example.com/a][b]]'), [
    { type: 'text', value: '[' },
    { type: 'link', text: 'https://example.com/a][b]', href: 'https://example.com/a][b]' },
    { type: 'text', value: ']' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a]'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: ']' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a}{b}'), [
    { type: 'link', text: 'https://example.com/a}{b}', href: 'https://example.com/a}{b}' },
  ]);
  assert.deepEqual(parseLinkSegments('{https://example.com/a}{b}}'), [
    { type: 'text', value: '{' },
    { type: 'link', text: 'https://example.com/a}{b}', href: 'https://example.com/a}{b}' },
    { type: 'text', value: '}' },
  ]);
  assert.deepEqual(parseLinkSegments('https://example.com/a}'), [
    { type: 'link', text: 'https://example.com/a', href: 'https://example.com/a' },
    { type: 'text', value: '}' },
  ]);
  assert.deepEqual(parseLinkSegments('[http://[::1]]'), [
    { type: 'text', value: '[' },
    { type: 'link', text: 'http://[::1]', href: 'http://[::1]' },
    { type: 'text', value: ']' },
  ]);

  // Dangerous schemes (including ones wrapping http/https) and protocol-less text remain plain text.
  const unsafeText = '别点 javascript:alert(1) javascript:https://evil.example/ data:text/html,https://evil.example/ file:///tmp/a example.com/raw foohttps://example.com';
  assert.deepEqual(parseLinkSegments(unsafeText), [{ type: 'text', value: unsafeText }]);

  // @ mentions and URLs containing @ do not break each other.
  assert.deepEqual(parseLinkSegments('@前端会话 请看 https://example.com/@alice/pr/44'), [
    { type: 'text', value: '@前端会话 请看 ' },
    { type: 'link', text: 'https://example.com/@alice/pr/44', href: 'https://example.com/@alice/pr/44' },
  ]);
  assert.deepEqual(parseLinkSegments('@https://example.com'), [{ type: 'text', value: '@https://example.com' }]);
  assert.equal(mentionQuery('请看 https://example.com/@alice', 29), null);
  assert.deepEqual(mentionQuery('请看 https://example.com/docs @前', 30), { start: 28, end: 30, query: '前' });

  // Editor DOM plain-text extraction and caret offset mapping handle <a>, <br>, sentinel <br>, <div>, and NBSP consistently.
  const doc = new EventTarget();
  const root = new TestNode('div', doc);
  const link = new TestNode('a', doc);
  link.setAttribute('href', 'https://example.com');
  link.append('https://example.com');
  const sentinel = new TestNode('br', doc);
  sentinel.setAttribute('data-composer-sentinel', 'true');
  root.append('看\u00a0', link, '\n', sentinel);
  assert.equal(readEditorText(root), '看 https://example.com\n');
  assert.equal(domPositionToTextOffset(root, link.childNodes[0], 5), 7);
  assert.equal(domPositionToTextOffset(root, root, 3), 22);
  assert.deepEqual(textOffsetToDomPosition(root, 7), { node: link.childNodes[0], offset: 5 });
  assert.deepEqual(textOffsetToDomPosition(root, 22), { node: root.childNodes[2], offset: 1 });

  const blockRoot = new TestNode('div', doc);
  const line1 = new TestNode('div', doc);
  line1.append('第一行');
  const line2 = new TestNode('div', doc);
  line2.append(new TestNode('br', doc));
  const line3 = new TestNode('div', doc);
  line3.append('第三行');
  blockRoot.append(line1, line2, line3);
  assert.equal(readEditorText(blockRoot), '第一行\n\n第三行');

  const emptyBrRoot = new TestNode('div', doc);
  emptyBrRoot.append(new TestNode('br', doc));
  assert.equal(readEditorText(emptyBrRoot), '');
});

test('all conversation bubbles render http/https URLs as safe links while leaving dangerous protocols as plain text', async t => {
  const events = [
    {
      cursor: 1,
      kind: 'message',
      data: {
        message_id: 'msg-link-1',
        text: '请看 https://example.com/user-doc，以及 javascript:alert(1) 和 data:text/html,<script>x</script>',
      },
    },
    {
      cursor: 2,
      kind: 'reply',
      data: {
        item_id: 'msg-link-1',
        work_id: 'reply-link-1',
        text: '已核对（http://127.0.0.1:8080/workbench/#/p/space-a）。\n详情见 https://example.com/router?ok=1!',
      },
    },
    {
      cursor: 3,
      kind: 'message',
      data: {
        work_id: 'wmsg-link-1',
        worker_id: 'worker-a',
        text: 'Worker 请查收 https://example.com/worker-task.',
        delivery_state: 'queued',
      },
    },
    {
      cursor: 4,
      kind: 'question',
      data: {
        work_id: 'q-link-1',
        question: '是否采用 (https://example.com/spec_(v2))？不要访问 file:///etc/passwd 或 example.com',
      },
    },
    {
      cursor: 5,
      kind: 'decision',
      data: {
        work_id: 'd-link-1',
        question: '请确认发布单 https://example.com/release/44，谢谢',
      },
    },
    {
      cursor: 6,
      kind: 'result',
      data: {
        task_id: 'task-a',
        summary: '任务摘要见 https://example.com/report/1；产物已就绪。',
      },
    },
    {
      cursor: 7,
      kind: 'blocked',
      data: {
        task_id: 'task-a',
        reason: '缺少权限，详见 https://example.com/perm-guide',
      },
    },
    {
      cursor: 8,
      kind: 'spawn_requested',
      data: {
        spawn_id: 'spawn-link-1',
        reason: '执行脚本见 https://example.com/runbook',
      },
    },
  ];
  let pendingPost;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/approvals') {
        return response({
          items: [{
            spawn_id: 'spawn-link-1',
            space_id: 'space-a',
            state: 'pending',
            binding_hash: 'binding-link',
            role: '脚本会话',
            reason: '执行脚本见 https://example.com/runbook',
          }],
        });
      }
      if (path === '/spaces/space-a/messages' && options.method === 'POST') return pendingPost.promise;
    },
  });

  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const inlineLinks = root => [...root.walk()].filter(node => node.localName === 'a' && hasClass(node, 'inline-link'));
  const assertSafeLinks = (node, expected) => {
    const links = inlineLinks(node);
    assert.deepEqual(
      links.map(link => [
        link.textContent,
        link.attributes.get('href'),
        link.attributes.get('target'),
        link.attributes.get('rel'),
      ]),
      expected.map(([text, href = text]) => [text, href, '_blank', 'noopener noreferrer']),
    );
    assert.equal([...node.walk()].some(el => el.localName === 'script'), false);
  };

  const bubbleWith = snippet => [...stream().walk()].find(node =>
    node.localName === 'article' && (hasClass(node, 'chat-bubble') || hasClass(node, 'approval')) && node.textContent.includes(snippet));

  assertSafeLinks(bubbleWith('user-doc'), [['https://example.com/user-doc']]);
  assert.ok(bubbleWith('user-doc').textContent.includes('javascript:alert(1)'));
  assert.ok(bubbleWith('user-doc').textContent.includes('data:text/html,<script>x</script>'));

  assertSafeLinks(bubbleWith('已核对'), [
    ['http://127.0.0.1:8080/workbench/#/p/space-a'],
    ['https://example.com/router?ok=1'],
  ]);
  const workerSummary = bubbleWith('查看 主会话 A 的会话');
  assert.ok(workerSummary);
  assert.equal(
    workerSummary.querySelectorAll('a').some(link => link.attributes.get('href') === '#/p/space-a/w/worker-a'),
    true,
  );
  assertSafeLinks(bubbleWith('是否采用'), [['https://example.com/spec_(v2)']]);
  assertSafeLinks(bubbleWith('请确认发布单'), [['https://example.com/release/44']]);
  assertSafeLinks(bubbleWith('任务摘要见'), [['https://example.com/report/1']]);
  assertSafeLinks(bubbleWith('缺少权限'), [['https://example.com/perm-guide']]);
  assertSafeLinks(bubbleWith('执行脚本见'), [['https://example.com/runbook']]);

  // Task result card still keeps its separate route link "查看任务" alongside inline links.
  const resultLinks = bubbleWith('任务摘要见').querySelectorAll('a');
  assert.equal(resultLinks.some(link => link.textContent === '查看任务' && link.attributes.get('href') === '#/p/space-a/tasks/task-a'), true);

  // Optimistic submitting bubble and failed/unknown retry bubble also linkify http/https URLs safely.
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  pendingPost = deferred();
  area.textContent = '乐观发送 https://example.com/optimistic，别点 javascript:alert(2)';
  area.dispatchEvent(new Event('input'));
  form.dispatchEvent(new Event('submit', { cancelable: true }));

  const submittingBubble = bubbleWith('乐观发送');
  assert.equal(submittingBubble.attributes.get('data-delivery-state'), 'submitting');
  assertSafeLinks(submittingBubble, [['https://example.com/optimistic']]);

  pendingPost.reject(new Error('network drop'));
  await flush();
  const retryBubble = bubbleWith('乐观发送');
  assert.equal(retryBubble.attributes.get('data-delivery-state'), 'unknown');
  assertSafeLinks(retryBubble, [['https://example.com/optimistic']]);

  // Worker conversation view renders the full Worker message body with safe http/https links.
  await wb.goto(routeHash({ ...base, workerId: 'worker-a' }));
  assertSafeLinks(bubbleWith('Worker 请查收'), [['https://example.com/worker-task']]);

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.inline-link\s*\{[^}]*color:\s*var\(--accent\);/);
  assert.match(css, /\.inline-link:hover\s*\{\s*color:\s*var\(--accent-hover\);\s*\}/);
});

test('bottom composer and inline reply composer render clickable http/https links, preserve @ mentions/IME/shortcuts/drafts, and submit plain text only', async t => {
  const opened = [];
  const originalOpen = Object.getOwnPropertyDescriptor(globalThis, 'open');
  Object.defineProperty(globalThis, 'open', {
    configurable: true,
    value: (url, target, features) => { opened.push({ url, target, features }); },
  });
  t.after(() => {
    if (originalOpen) Object.defineProperty(globalThis, 'open', originalOpen);
    else delete globalThis.open;
  });

  const events = [{ cursor: 1, kind: 'question', data: { work_id: 'q-reply-link', question: '请提供链接' } }];
  const workers = [
    { worker_id: 'w-frontend', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
  ];
  let pendingReply;
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    fetch: (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: events });
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path === '/spaces/space-a/messages' && options.method === 'POST') {
        return response({ space_id: 'space-a', message_id: 'msg-sent-link' }, 202);
      }
      if (path === '/spaces/space-a/inbox/q-reply-link/replies' && options.method === 'POST') {
        return pendingReply.promise;
      }
    },
  });

  const pmoForm = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const pmoInput = () => composerInputs(pmoForm())[0];
  const listbox = () => [...wb.ids.main.walk()].find(node => node.attributes.get('role') === 'listbox');
  const options = () => [...listbox().walk()].filter(node => node.attributes.get('role') === 'option');
  const postMessages = () => wb.calls.filter(call => call.path === '/spaces/space-a/messages' && call.options.method === 'POST');
  const postReplies = () => wb.calls.filter(call => call.path === '/spaces/space-a/inbox/q-reply-link/replies' && call.options.method === 'POST');
  const keydown = (node, key, init = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...init });
    node.dispatchEvent(event);
    return event;
  };

  // Bottom PMO composer linkifies http/https URLs while keeping dangerous protocols as plain text.
  const field = pmoInput();
  field.focus();
  field.textContent = '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));

  const links = field.querySelectorAll('a');
  assert.equal(links.length, 1);
  assert.equal(links[0].textContent, 'https://example.com/docs');
  assert.equal(links[0].attributes.get('href'), 'https://example.com/docs');
  assert.equal(links[0].attributes.get('target'), '_blank');
  assert.equal(links[0].attributes.get('rel'), 'noopener noreferrer');

  // Clicking the link inside the editable composer opens it safely in a new tab.
  const linkClick = new Event('click', { cancelable: true });
  links[0].dispatchEvent(linkClick);
  assert.equal(linkClick.defaultPrevented, true);
  assert.deepEqual(opened, [{ url: 'https://example.com/docs', target: '_blank', features: 'noopener,noreferrer' }]);

  // Switching tabs and returning restores the draft with its clickable link intact.
  await wb.goto(routeHash({ ...base, tab: 'tasks' }));
  await wb.goto(routeHash({ ...base, tab: 'pmo' }));
  const restoredField = pmoInput();
  assert.equal(restoredField.textContent, '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi');
  assert.equal(restoredField.querySelectorAll('a').length, 1);
  assert.equal(restoredField.querySelectorAll('a')[0].attributes.get('href'), 'https://example.com/docs');

  // Paste inserts plain text only (no HTML), linkifies pasted URLs, and beforeinput insertLineBreak appends newline cleanly.
  restoredField.focus();
  restoredField.setSelectionRange(restoredField.textContent.length, restoredField.textContent.length);
  const lineBreak = Object.assign(new Event('beforeinput', { cancelable: true }), { inputType: 'insertLineBreak' });
  restoredField.dispatchEvent(lineBreak);
  assert.equal(lineBreak.defaultPrevented, true);
  assert.equal(readEditorText(restoredField), '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi\n');

  const pasteEvent = Object.assign(new Event('paste', { cancelable: true }), {
    clipboardData: {
      getData: type => type === 'text/plain' ? '第二行 http://localhost:8080/log @' : '<b>evil</b>',
    },
  });
  restoredField.dispatchEvent(pasteEvent);
  assert.equal(pasteEvent.defaultPrevented, true);
  assert.equal(restoredField.querySelectorAll('b').length, 0);
  assert.deepEqual(
    restoredField.querySelectorAll('a').map(link => link.attributes.get('href')),
    ['https://example.com/docs', 'http://localhost:8080/log'],
  );

  // @ mention menu still opens beside links, inserts cleanly, and preserves every link.
  assert.equal(listbox().hidden, false);
  assert.equal(options().length, 1);
  assert.equal(keydown(restoredField, 'Enter').defaultPrevented, true);
  assert.equal(listbox().hidden, true);
  assert.equal(postMessages().length, 0);
  assert.deepEqual(
    restoredField.querySelectorAll('a').map(link => link.attributes.get('href')),
    ['https://example.com/docs', 'http://localhost:8080/log'],
  );
  assert.match(readEditorText(restoredField), /@前端会话 $/);

  // Shift+Enter and IME composition Enter do not submit prematurely.
  assert.equal(keydown(restoredField, 'Enter', { shiftKey: true }).defaultPrevented, false);
  restoredField.dispatchEvent(new Event('compositionstart'));
  assert.equal(keydown(restoredField, 'Enter', { isComposing: true }).defaultPrevented, false);
  restoredField.dispatchEvent(new Event('compositionend'));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(postMessages().length, 0);

  // Pressing Enter submits pure plain text (zero HTML tags) and clears the editor.
  assert.equal(keydown(restoredField, 'Enter').defaultPrevented, true);
  await flush();
  assert.equal(postMessages().length, 1);
  const postedText = JSON.parse(postMessages()[0].options.body).text;
  assert.equal(postedText, '请看 https://example.com/docs，忽略 javascript:alert(1) 和 data:text/html,hi\n第二行 http://localhost:8080/log @前端会话');
  assert.doesNotMatch(postedText, /<a\b|<br\b/i);
  assert.equal(readEditorText(pmoInput()), '');
  assert.equal(pmoInput().querySelectorAll('a').length, 0);

  // Inline reply composer under a question card also linkifies http/https URLs and submits plain text only.
  const stream = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const replyForm = () => [...stream().walk()].find(node => node.localName === 'form' && hasClass(node, 'composer'));
  const replyField = composerInputs(replyForm())[0];
  replyField.focus();
  replyField.textContent = '参考 https://example.com/reply-doc。不要用 javascript:void(0)';
  replyField.dispatchEvent(new Event('input'));

  const replyLinks = replyField.querySelectorAll('a');
  assert.equal(replyLinks.length, 1);
  assert.equal(replyLinks[0].attributes.get('href'), 'https://example.com/reply-doc');
  assert.equal(replyLinks[0].attributes.get('target'), '_blank');
  assert.equal(replyLinks[0].attributes.get('rel'), 'noopener noreferrer');

  replyLinks[0].dispatchEvent(new Event('click', { cancelable: true }));
  assert.equal(opened.at(-1).url, 'https://example.com/reply-doc');

  pendingReply = deferred();
  replyForm().dispatchEvent(new Event('submit', { cancelable: true }));
  assert.equal(postReplies().length, 1);
  const replyPayload = JSON.parse(postReplies()[0].options.body);
  assert.equal(replyPayload.text, '参考 https://example.com/reply-doc。不要用 javascript:void(0)');
  assert.doesNotMatch(replyPayload.text, /<a\b|<br\b/i);

  // While submitting, the inline reply composer is read-only yet keeps displaying its link.
  const submittingReplyField = composerInputs(replyForm())[0];
  assert.equal(submittingReplyField.attributes.get('contenteditable'), 'false');
  assert.equal(submittingReplyField.attributes.get('aria-readonly'), 'true');
  assert.equal(submittingReplyField.querySelectorAll('a')[0].attributes.get('href'), 'https://example.com/reply-doc');

  pendingReply.resolve(response({ reply_id: 'r-link-1', item_id: 'q-reply-link', space_id: 'space-a' }, 202));
  await flush();
});
