import assert from 'node:assert/strict';
import { getEventListeners } from 'node:events';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  applyMention, clampRailWidth, memberGroups, mentionCandidates, mentionQuery, parseRailWidth,
  railCollapsedWidth, railCompactDefaultWidth, railDefaultForViewport, railDefaultWidth, railKeyStep,
  railMaxWidth, railMaxWidthCap, railMinMainWidth, railMinWidth, railWidthStep, railWidthStorageKey,
  routeHash,
} from '../workbench.js';
import {
  serverId, base, parse, response, hasClass, composerInputs, flush, workbench,
} from './test-helpers.mjs';

test('mention helpers parse @ queries, filter existing workers without hashes, and insert mentions cleanly', () => {
  const hashId = 'ab'.repeat(29) + '123456';
  assert.deepEqual(mentionQuery('@', 1), { start: 0, end: 1, query: '' });
  assert.deepEqual(mentionQuery('请 @主会话', 6), { start: 2, end: 6, query: '主会话' });
  assert.equal(mentionQuery('请问@张工', 5), null);
  assert.deepEqual(mentionQuery('第一行\n@codex', 10), { start: 4, end: 10, query: 'codex' });
  assert.equal(mentionQuery('user@example.com', 10), null);
  assert.equal(mentionQuery('请＠张工', 4), null);
  assert.equal(mentionQuery('请 @主会话 看看', 7), null);
  assert.equal(mentionQuery('普通消息', 4), null);

  // Mid-word editing filters only by text before the caret, but replaces the full mention token.
  const midWord = mentionQuery('请 @前端会话 看一下', 4);
  assert.deepEqual(midWord, { start: 2, end: 7, query: '前' });
  assert.deepEqual(applyMention('请 @前端会话 看一下', midWord, '前台会话'), {
    value: '请 @前台会话 看一下',
    cursor: 8,
  });
  const atStartOfExisting = mentionQuery('请 @前端会话 看一下', 3);
  assert.deepEqual(atStartOfExisting, { start: 2, end: 7, query: '' });
  assert.deepEqual(applyMention('请 @前端会话 看一下', atStartOfExisting, '后端会话'), {
    value: '请 @后端会话 看一下',
    cursor: 8,
  });
  const midWordAtEnd = mentionQuery('请 @前端会话', 4);
  assert.deepEqual(midWordAtEnd, { start: 2, end: 7, query: '前' });
  assert.deepEqual(applyMention('请 @前端会话', midWordAtEnd, '前台会话'), {
    value: '请 @前台会话 ',
    cursor: 8,
  });
  const beforeSecondAt = mentionQuery('请 @前端@后端 看看', 4);
  assert.deepEqual(beforeSecondAt, { start: 2, end: 5, query: '前' });
  assert.deepEqual(applyMention('请 @前端@后端 看看', beforeSecondAt, '前台会话'), {
    value: '请 @前台会话 @后端 看看',
    cursor: 8,
  });

  const workers = [
    { worker_id: 'router-id', role: 'router', session_name: 'Router' },
    { worker_id: 'user-id', role: 'user', session_name: '我' },
    { worker_id: hashId, tool: 'codex', activity_state: 'offline' },
    { worker_id: 'w-alice', session_name: '前端会话', display_name: 'alice', tool: 'codex', activity_state: 'online' },
    { worker_id: 'w-bob', session_name: '后端会话', display_name: 'bob', tool: 'claude_code', activity_state: 'offline' },
  ];
  // Reuses memberGroups ordering (known users first, unknown last) and never exposes 64-char hashes.
  const all = mentionCandidates(workers, '');
  assert.deepEqual(all.map(item => [item.name, item.user, item.agent, item.status]), [
    ['前端会话', 'alice', 'Codex', 'online'],
    ['后端会话', 'bob', 'Claude Code', 'offline'],
    ['成员 #123456', '未知', 'Codex', 'offline'],
  ]);
  assert.ok(all.every(item => !item.name.includes(hashId)));
  assert.deepEqual(mentionCandidates(workers, 'alice').map(item => item.name), ['前端会话']);
  assert.deepEqual(mentionCandidates(workers, 'claude').map(item => item.name), ['后端会话']);
  assert.deepEqual(mentionCandidates(workers, '123456').map(item => item.name), ['成员 #123456']);
  assert.deepEqual(mentionCandidates(workers, '不存在'), []);

  assert.deepEqual(applyMention('请 @前', { start: 2, end: 4, query: '前' }, '前端会话'), {
    value: '请 @前端会话 ',
    cursor: 8,
  });
  assert.deepEqual(applyMention('请 @前 看一下', { start: 2, end: 4, query: '前' }, '前端会话'), {
    value: '请 @前端会话 看一下',
    cursor: 8,
  });
  assert.deepEqual(applyMention('@前\n第二行', { start: 0, end: 2, query: '前' }, '前端会话'), {
    value: '@前端会话 \n第二行',
    cursor: 6,
  });
});

test('PMO composer supports accessible @ member mention from existing workers without breaking IME or Enter submit', async t => {
  const hashId = 'cd'.repeat(29) + 'abcdef';
  let workers = [
    { worker_id: 'router-id', role: 'router', session_name: 'Router' },
    { worker_id: 'user-id', role: 'user', session_name: '我' },
    { worker_id: hashId, tool: 'codex', state: 'attached', activity_state: 'offline' },
    { worker_id: 'w-alice', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-bob', session_name: '后端会话', display_name: 'bob', tool: 'claude_code', state: 'attached', activity_state: 'offline' },
  ];
  const wb = await workbench(t, {
    fetch: (path, options) => {
      if (path === '/spaces/space-a/workers') return response({ workers });
      if (path.endsWith('/messages') && options.method === 'POST') {
        return response({ space_id: 'space-a', message_id: 'mention-msg' }, 202);
      }
    },
  });

  const editor = () => composerInputs(wb.ids.main).find(node => node.attributes.get('aria-label') === '消息内容');
  const listbox = () => [...wb.ids.main.walk()].find(node => node.attributes.get('role') === 'listbox');
  const options = () => [...listbox().walk()].filter(node => node.attributes.get('role') === 'option');
  const messages = () => wb.calls.filter(call => call.path.endsWith('/messages') && call.options.method === 'POST');
  const keydown = (field, key, init = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...init });
    field.dispatchEvent(event);
    return event;
  };

  // Non-PMO inline reply box does not attach an extra mention listbox.
  const allListboxes = [...wb.ids.main.walk()].filter(node => node.attributes.get('role') === 'listbox');
  assert.equal(allListboxes.length, 1);

  const field = editor();
  assert.equal(field.attributes.get('role'), 'combobox');
  assert.equal(field.attributes.get('aria-haspopup'), 'listbox');
  assert.equal(field.attributes.get('aria-expanded'), 'false');
  assert.equal(field.attributes.get('aria-controls'), listbox().attributes.get('id'));
  assert.equal(listbox().hidden, true);

  // Typing @ opens accessible listbox populated directly from existing project workers.
  field.focus();
  field.textContent = '请 @';
  field.setSelectionRange(3, 3);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  assert.equal(field.attributes.get('aria-expanded'), 'true');
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-0');
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['前端会话', '后端会话', '成员 #abcdef'],
  );
  assert.ok(!listbox().textContent.includes(hashId));
  assert.deepEqual(options().map(opt => opt.attributes.get('aria-selected')), ['true', 'false', 'false']);

  // Filtering narrows candidates by name or user; no match shows concise empty state.
  field.textContent = '请 @bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  assert.equal(options().length, 1);
  assert.match(options()[0].textContent, /后端会话/);

  field.textContent = '请 @不存在';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  assert.equal(options().length, 0);
  assert.equal(listbox().hidden, false);
  assert.match(listbox().textContent, /无匹配成员/);
  assert.equal(field.attributes.get('aria-activedescendant'), undefined);

  // Esc closes the mention menu without submitting or altering text.
  const esc = keydown(field, 'Escape');
  assert.equal(esc.defaultPrevented, true);
  assert.equal(listbox().hidden, true);
  assert.equal(field.attributes.get('aria-expanded'), 'false');
  assert.equal(field.textContent, '请 @不存在');
  assert.equal(messages().length, 0);

  // Removing @ and typing a fresh @ reopens; ArrowDown + Enter selects member without submitting.
  field.textContent = '请 ';
  field.setSelectionRange(2, 2);
  field.dispatchEvent(new Event('input'));
  field.textContent = '请 @';
  field.setSelectionRange(3, 3);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);

  assert.equal(keydown(field, 'ArrowDown').defaultPrevented, true);
  assert.deepEqual(options().map(opt => opt.attributes.get('aria-selected')), ['false', 'true', 'false']);
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-1');

  assert.equal(keydown(field, 'ArrowUp').defaultPrevented, true);
  assert.equal(field.attributes.get('aria-activedescendant'), 'pmo-mention-option-0');

  assert.equal(keydown(field, 'ArrowDown').defaultPrevented, true);
  const selectEnter = keydown(field, 'Enter');
  assert.equal(selectEnter.defaultPrevented, true);
  assert.equal(field.textContent, '请 @后端会话 ');
  assert.equal(field.selectionStart, 8);
  assert.equal(listbox().hidden, true);
  assert.equal(messages().length, 0);

  // Delete inside the token removes it as a unit, then reselect the Worker.
  field.setSelectionRange(5, 5);
  assert.equal(keydown(field, 'Delete').defaultPrevented, true);
  assert.equal(field.textContent, '请  ');
  field.textContent = '请 @bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));
  assert.equal(keydown(field, 'Backspace').defaultPrevented, true);
  assert.equal(field.textContent, '请 ');
  field.textContent += '@bob';
  field.setSelectionRange(6, 6);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));

  // Mouse click selects another member and writes readable fallback name (never 64-char hash).
  field.textContent = field.textContent + '和 @';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  options()[2].dispatchEvent(new Event('click'));
  assert.equal(field.textContent, '请 @后端会话 和 @成员 #abcdef ');
  assert.ok(!field.textContent.includes(hashId));
  assert.equal(listbox().hidden, true);

  // Mentioning the same Worker twice sends both occurrences.
  field.textContent += '@bob';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  options()[0].dispatchEvent(new Event('click'));

  // Live worker updates from polling immediately reflect in an open mention menu (same workers source).
  field.textContent = field.textContent + '@';
  field.setSelectionRange(field.textContent.length, field.textContent.length);
  field.dispatchEvent(new Event('input'));
  workers = [{ worker_id: 'w-new', session_name: '验收会话', display_name: 'carol', tool: 'codex', activity_state: 'online' }];
  await wb.tick();
  assert.equal(listbox().hidden, false);
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['验收会话'],
  );

  // IME composition does not swallow keys or prematurely insert/send.
  field.dispatchEvent(new Event('compositionstart'));
  const imeEnter = keydown(field, 'Enter', { isComposing: true });
  assert.equal(imeEnter.defaultPrevented, false);
  field.dispatchEvent(new Event('compositionend'));
  await new Promise(resolve => setTimeout(resolve, 0));
  assert.equal(messages().length, 0);

  // Select the newly polled worker, then press Enter with menu closed to send the message.
  options()[0].dispatchEvent(new Event('click'));
  assert.equal(field.textContent, '请 @后端会话 和 @成员 #abcdef @后端会话 @验收会话 ');
  assert.equal(listbox().hidden, true);
  const sendEnter = keydown(field, 'Enter');
  assert.equal(sendEnter.defaultPrevented, true);
  await flush();
  assert.deepEqual(messages().map(call => JSON.parse(call.options.body).text), ['请 @后端会话 和 @成员 #abcdef @后端会话 @验收会话']);
  assert.deepEqual(JSON.parse(messages()[0].options.body).mentions, [
    { worker_id: 'w-bob', start: 2, end: 7, label: '@后端会话' },
    { worker_id: hashId, start: 10, end: 21, label: '@成员 #abcdef' },
    { worker_id: 'w-bob', start: 22, end: 27, label: '@后端会话' },
    { worker_id: 'w-new', start: 28, end: 33, label: '@验收会话' },
  ]);

  // Editing in the middle of an existing mention filters by prefix before caret and replaces the full token.
  workers = [
    { worker_id: 'w-frontend', session_name: '前端会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
    { worker_id: 'w-frontdesk', session_name: '前台会话', display_name: 'alice', tool: 'codex', state: 'attached', activity_state: 'online' },
  ];
  await wb.tick();
  const midField = editor();
  midField.focus();
  midField.textContent = '请 @前端会话 看一下';
  midField.setSelectionRange(4, 4);
  midField.dispatchEvent(new Event('click'));
  assert.equal(listbox().hidden, false);
  assert.deepEqual(
    options().map(opt => [...opt.walk()].find(node => hasClass(node, 'mention-name')).textContent),
    ['前端会话', '前台会话'],
  );
  assert.equal(keydown(midField, 'ArrowDown').defaultPrevented, true);
  assert.equal(keydown(midField, 'Enter').defaultPrevented, true);
  assert.equal(midField.textContent, '请 @前台会话 看一下');
  assert.equal(midField.selectionStart, 8);
  assert.equal(midField.selectionEnd, 8);
  assert.equal(listbox().hidden, true);
  assert.equal(messages().length, 1);

  // Empty workers list shows a clean empty state on @.
  workers = [];
  await wb.tick();
  const nextField = editor();
  nextField.textContent = '@';
  nextField.setSelectionRange(1, 1);
  nextField.dispatchEvent(new Event('input'));
  assert.equal(listbox().hidden, false);
  assert.match(listbox().textContent, /暂无可提及成员/);
});

test('PMO conversation layout matches the centered 72rem page column in wide and collapsed-rail modes without altering bubble styles or reading columns', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }) });
  const page = [...wb.ids.main.walk()].find(node => hasClass(node, 'project-detail'));
  const layout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  const stream = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const composerForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  assert.ok(page);
  assert.ok(hasClass(page, 'page'));
  assert.ok(layout);
  assert.equal(page.contains(layout), true);
  assert.equal(hasClass(layout, 'reading'), false);
  assert.equal(layout.contains(stream), true);
  assert.equal(layout.contains(composerForm), true);

  // Collapsing the member rail keeps the same widened, centered .pmo-layout container.
  wb.ids['rail-toggle'].dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  const layoutCollapsed = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  assert.equal(layoutCollapsed, layout);
  assert.equal(hasClass(layoutCollapsed, 'reading'), false);

  // Other reading columns (settings and workbench fallback) keep .reading at 44rem.
  await wb.goto(routeHash({ ...base, tab: 'settings' }));
  assert.ok([...wb.ids.main.walk()].some(node => hasClass(node, 'reading')));
  await wb.goto('#/workbench');
  const fallback = [...wb.ids.main.walk()].find(node => hasClass(node, 'workbench-fallback'));
  assert.ok(fallback && hasClass(fallback, 'reading'));

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  const pmoLayoutRule = css.match(/\.pmo-layout\s*\{[^}]*\}/);
  assert.ok(pmoLayoutRule);
  assert.doesNotMatch(pmoLayoutRule[0], /44rem/);
  assert.match(css, /\.page\s*\{[^}]*max-width:\s*72rem;[^}]*margin-inline:\s*auto;/);
  assert.match(css, /\.reading\s*\{[^}]*max-width:\s*44rem;/);
  assert.match(css, /\.project-detail\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/);
  assert.match(css, /\.pmo-layout\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);[^}]*width:\s*100%;[^}]*max-width:\s*72rem;[^}]*min-width:\s*0;[^}]*justify-self:\s*center;[^}]*margin-inline:\s*auto;/);
  assert.match(css, /\.chat-bubble\s*\{[^}]*max-width:\s*78%;[^}]*border-radius:\s*var\(--radius-xl\);/);
  assert.match(css, /\.chat-user\s*\{[^}]*justify-self:\s*end;/);
  assert.match(css, /\.chat-agent\s*\{[^}]*justify-self:\s*start;/);
  assert.match(css, /@media\s*\(max-width:\s*767px\)\s*\{[\s\S]*\.chat-bubble\s*\{\s*max-width:\s*88%;\s*\}/);
});

test('PMO conversation hides visible scrollbars while preserving scrolling, bottom-pinned composer, and other page scrollbars', async t => {
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), scrollHeight: 1600, clientHeight: 600 });
  const layout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
  const stream = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-stream'));
  const composerForm = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  assert.ok(layout);
  assert.equal(layout.childNodes.length, 2);
  const [scroller, editorWrap] = layout.childNodes;
  assert.ok(hasClass(scroller, 'project-scroll'));
  assert.equal(scroller.parentNode, layout);
  assert.equal(editorWrap.parentNode, layout);
  assert.equal(scroller.attributes.get('tabindex'), undefined);
  assert.equal(wb.scroll, scroller);
  assert.equal(scroller.contains(stream), true);
  assert.equal(scroller.contains(composerForm), false);
  assert.equal(editorWrap.contains(composerForm), true);

  // Conversation scroller remains programmatically scrollable and keeps reading position.
  assert.equal(scroller.scrollTop, 1000);
  scroller.scrollTop = 320;
  assert.equal(scroller.scrollTop, 320);

  // Tasks and settings keep .project-scroll directly under .project-detail (outside .pmo-layout).
  for (const tab of ['tasks', 'settings']) {
    await wb.goto(routeHash({ ...base, tab }));
    const detail = [...wb.ids.main.walk()].find(node => hasClass(node, 'project-detail'));
    const pmoLayout = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-layout'));
    assert.ok(detail);
    assert.equal(pmoLayout, undefined);
    assert.equal(wb.scroll.parentNode, detail);
    assert.ok(hasClass(wb.scroll, 'project-scroll'));
  }

  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  const mainRule = css.match(/^main\s*\{[^}]*\}/m);
  const projectMainRule = css.match(/\.workspace\[data-page="project"\]\s+main\s*\{[^}]*\}/);
  const pageRule = css.match(/^\.page\s*\{[^}]*\}/m);
  const projectScrollRule = css.match(/^\.project-scroll\s*\{[^}]*\}/m);
  const pmoScrollRule = css.match(/\.pmo-layout\s*>\s*\.project-scroll\s*\{[^}]*\}/);
  const pmoWebkitRule = css.match(/\.pmo-layout\s*>\s*\.project-scroll::-webkit-scrollbar\s*\{[^}]*\}/);
  assert.ok(mainRule && projectMainRule && pageRule && projectScrollRule && pmoScrollRule && pmoWebkitRule);

  // Page/main do not steal scrolling; .project-detail and .pmo-layout keep the composer pinned at the bottom.
  assert.doesNotMatch(mainRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.doesNotMatch(projectMainRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.doesNotMatch(pageRule[0], /\boverflow(?:-[xy])?\s*:\s*(?:auto|scroll)/);
  assert.match(css, /\.workspace\[data-page="project"\]\s*\{[^}]*flex:\s*1 1 auto;[^}]*overflow:\s*hidden;/);
  assert.match(css, /body:has\(\.workspace\[data-page="project"\]:not\(\[hidden\]\)\)\s*\{[^}]*height:\s*100dvh;[^}]*overflow:\s*hidden;/);
  assert.match(css, /\.project-detail\s*\{[^}]*height:\s*100%;[^}]*grid-template-rows:\s*auto minmax\(0,\s*1fr\);/);
  assert.match(css, /\.pmo-layout\s*\{[^}]*grid-template-rows:\s*minmax\(0,\s*1fr\)\s+auto;[^}]*min-height:\s*0;/);

  // Base .project-scroll keeps overflow scrolling and stable gutter for non-PMO pages.
  assert.match(projectScrollRule[0], /min-height:\s*0;[^}]*overflow:\s*auto;[^}]*overscroll-behavior:\s*contain;[^}]*scrollbar-gutter:\s*stable;/);
  assert.doesNotMatch(projectScrollRule[0], /scrollbar-width:\s*none/);
  assert.doesNotMatch(css, /^\.project-scroll::-webkit-scrollbar/m);

  // Only .pmo-layout > .project-scroll hides visible scrollbars and drops the reserved gutter without disabling overflow.
  assert.match(pmoScrollRule[0], /scrollbar-gutter:\s*auto;/);
  assert.match(pmoScrollRule[0], /scrollbar-width:\s*none;/);
  assert.doesNotMatch(pmoScrollRule[0], /\boverflow(?:-[xy])?\s*:\s*hidden/);
  assert.match(pmoWebkitRule[0], /display:\s*none;/);
  assert.match(css, /\.rail-inner\s*\{[^}]*overflow-y:\s*auto;/);
  assert.doesNotMatch(css, /\.rail-inner[^{]*\{[^}]*scrollbar-width:\s*none/);
  assert.doesNotMatch(css, /\.rail-inner::-webkit-scrollbar/);
});

test('member rail width helpers enforce 4px grid, viewport-aware bounds, and strict storage parsing', () => {
  assert.equal(railWidthStorageKey, 'connie-workbench-rail-width');
  assert.equal(railDefaultWidth, 272);
  assert.equal(railCompactDefaultWidth, 240);
  assert.equal(railCollapsedWidth, 52);
  assert.equal(railMinWidth, 180);
  assert.equal(railMaxWidthCap, 560);
  assert.equal(railMinMainWidth, 400);
  assert.equal(railWidthStep, 4);
  assert.equal(railKeyStep, 16);

  assert.equal(railDefaultForViewport(1440), 272);
  assert.equal(railDefaultForViewport(951), 272);
  assert.equal(railDefaultForViewport(950), 240);
  assert.equal(railDefaultForViewport(768), 240);
  assert.equal(railDefaultForViewport(undefined), 272);

  assert.equal(railMaxWidth(1920), 560);
  assert.equal(railMaxWidth(1440), 560);
  assert.equal(railMaxWidth(1280), 560);
  assert.equal(railMaxWidth(1024), 512);
  assert.equal(railMaxWidth(900), 448);
  assert.equal(railMaxWidth(800), 400);
  assert.equal(railMaxWidth(768), 368);
  assert.equal(railMaxWidth(500), 180);
  assert.equal(railMaxWidth(undefined), 560);

  assert.equal(clampRailWidth(100, 1440), 180);
  assert.equal(clampRailWidth(322, 1440), 324);
  assert.equal(clampRailWidth(321, 1440), 320);
  assert.equal(clampRailWidth(700, 1440), 560);
  assert.equal(clampRailWidth(700, 800), 400);
  assert.equal(clampRailWidth(700, 768), 368);
  assert.equal(clampRailWidth(Number.NaN, 1440), 272);
  assert.equal(clampRailWidth(Number.NaN, 900), 240);

  assert.equal(parseRailWidth('320'), 320);
  assert.equal(parseRailWidth(' 322 '), 324);
  assert.equal(parseRailWidth('180'), 180);
  assert.equal(parseRailWidth('560'), 560);
  for (const invalid of ['', '   ', 'abc', '320px', '-200', '0', '52', '179', '561', '9999', 'NaN', 'Infinity', '1e2', null, undefined, 320]) {
    assert.equal(parseRailWidth(invalid), null, String(invalid));
  }
});

test('member rail drag removes the same global listeners on release, cancel, and blur', async t => {
  const wb = await workbench(t, { viewportWidth: 1440 });
  const handle = wb.ids['rail-resize'];
  const pointer = (type, clientX) => Object.assign(new Event(type), { pointerId: 1, button: 0, clientX });
  const types = ['pointermove', 'pointerup', 'pointercancel', 'blur'];
  // The harness forwards global listener methods to wb.window.
  const listenerCounts = () => types.map(type => getEventListeners(wb.window, type).length);
  const baseline = listenerCounts();
  const add = t.mock.method(globalThis, 'addEventListener');
  const remove = t.mock.method(globalThis, 'removeEventListener');

  for (const endType of ['pointerup', 'pointerup', 'pointercancel', 'blur']) {
    add.mock.resetCalls();
    remove.mock.resetCalls();
    handle.dispatchEvent(pointer('pointerdown', 272));
    assert.deepEqual(listenerCounts(), baseline.map(count => count + 1));
    assert.equal(add.mock.callCount(), types.length);
    wb.window.dispatchEvent(pointer('pointermove', 320));
    wb.window.dispatchEvent(endType === 'blur' ? new Event('blur') : pointer(endType, 320));

    assert.equal(remove.mock.callCount(), types.length);
    for (const type of types) {
      const added = add.mock.calls.find(call => call.arguments[0] === type);
      const removed = remove.mock.calls.find(call => call.arguments[0] === type);
      assert.equal(typeof added?.arguments[1], 'function', `${type} registered`);
      assert.strictEqual(removed?.arguments[1], added.arguments[1], `${endType} removes the registered ${type} listener`);
    }
    assert.deepEqual(listenerCounts(), baseline, `listener counts after ${endType}`);
  }
});

test('member rail resizes via pointer drag, clamps to bounds, prevents text selection, and persists across reload', async t => {
  const pointer = (type, clientX, extra = {}) => Object.assign(new Event(type, { cancelable: true }), {
    pointerId: 1, button: 0, clientX, ...extra,
  });

  // Fresh launch with no stored width keeps CSS default without polluting localStorage.
  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), viewportWidth: 1440 });
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.size, 0);
  assert.equal(handle.hidden, false);
  assert.equal(handle.attributes.get('aria-valuemin'), '180');
  assert.equal(handle.attributes.get('aria-valuemax'), '560');
  assert.equal(handle.attributes.get('aria-valuenow'), '272');

  // Non-primary button and click-without-move do not alter width or write localStorage.
  handle.dispatchEvent(pointer('pointerdown', 272, { button: 2 }));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  handle.dispatchEvent(pointer('pointerdown', 272));
  assert.equal(wb.doc.documentElement.dataset.railResizing, 'true');
  assert.equal(handle.dataset.resizing, 'true');
  wb.window.dispatchEvent(pointer('pointerup', 272));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  assert.equal(handle.dataset.resizing, undefined);
  assert.equal(wb.storage.size, 0);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');

  // Pointer drag snaps to 4px grid live, prevents text selection while dragging, and persists on release.
  const down = pointer('pointerdown', 272);
  handle.dispatchEvent(down);
  assert.equal(down.defaultPrevented, true);
  assert.equal(wb.doc.documentElement.dataset.railResizing, 'true');
  wb.window.dispatchEvent(pointer('pointermove', 362));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '364px');
  assert.equal(handle.attributes.get('aria-valuenow'), '364');
  assert.equal(wb.storage.size, 0);
  wb.window.dispatchEvent(pointer('pointerup', 362));
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);
  assert.equal(handle.dataset.resizing, undefined);
  assert.equal(wb.storage.get(railWidthStorageKey), '364');

  // Dragging below minimum and above maximum clamps strictly to [180, max(viewport)].
  handle.dispatchEvent(pointer('pointerdown', 364));
  wb.window.dispatchEvent(pointer('pointermove', 20));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '180px');
  wb.window.dispatchEvent(pointer('pointermove', 1200));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  wb.window.dispatchEvent(pointer('pointerup', 1200));
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Pointer cancel reverts to the width before that drag and keeps the previous persisted value.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.window.dispatchEvent(pointer('pointermove', 300));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '300px');
  wb.window.dispatchEvent(pointer('pointercancel', 300));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);

  // Compact desktop viewport (800px) caps max width so the main pane keeps at least 400px.
  wb.setViewportWidth(800);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(handle.attributes.get('aria-valuemax'), '400');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  handle.dispatchEvent(pointer('pointerdown', 400));
  wb.window.dispatchEvent(pointer('pointermove', 340));
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');

  // Reloading restores the persisted width and preserves it across polls, tab switches, and project changes.
  const reloaded = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: Object.fromEntries(wb.storage),
  });
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(reloaded.ids['rail-resize'].attributes.get('aria-valuenow'), '340');
  await reloaded.tick();
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  await reloaded.goto(routeHash({ ...base, tab: 'tasks' }));
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  await reloaded.goto(routeHash({ serverId, projectId: 'space-b', tab: 'pmo' }));
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
});

test('member rail zero-delta pointerup after mid-drag viewport shrink keeps stored wide preference while genuine drags still persist', async t => {
  const pointer = (type, clientX, extra = {}) => Object.assign(new Event(type, { cancelable: true }), {
    pointerId: 1, button: 0, clientX, ...extra,
  });

  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: { [railWidthStorageKey]: '560' },
  });
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Press without moving, shrink viewport to 800px (display clamps to 400px), then release at the original clientX.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  wb.window.dispatchEvent(pointer('pointerup', 560));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  assert.equal(wb.doc.documentElement.dataset.railResizing, undefined);

  // Returning to 1440px restores the stored 560px preference intact.
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // A zero-delta pointermove during mid-drag viewport shrink also must not overwrite storage.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  wb.window.dispatchEvent(pointer('pointermove', 560));
  wb.window.dispatchEvent(pointer('pointerup', 560));
  assert.equal(wb.storage.get(railWidthStorageKey), '560');
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');

  // Genuinely dragging the handle after viewport shrink persists the new clamped width.
  handle.dispatchEvent(pointer('pointerdown', 560));
  wb.setViewportWidth(800);
  wb.window.dispatchEvent(pointer('pointermove', 340));
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');
  wb.setViewportWidth(1440);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');

  // Moving away and then dragging back to startX (delta = 0) still restores the visual width to startWidth.
  handle.dispatchEvent(pointer('pointerdown', 340));
  wb.window.dispatchEvent(pointer('pointermove', 420));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '420px');
  wb.window.dispatchEvent(pointer('pointermove', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  wb.window.dispatchEvent(pointer('pointerup', 340));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '340px');
  assert.equal(wb.storage.get(railWidthStorageKey), '340');
});

test('member rail ignores invalid storage, tolerates unavailable localStorage, and keeps expanded width across collapse', async t => {
  for (const invalid of ['abc', '', '0', '-100', '52', '179', '561', '9999', '300px']) {
    const wb = await workbench(t, {
      hash: routeHash({ ...base, tab: 'pmo' }),
      viewportWidth: 1440,
      storage: { [railWidthStorageKey]: invalid },
    });
    assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '', invalid);
    assert.equal(wb.ids['rail-resize'].attributes.get('aria-valuenow'), '272', invalid);
  }

  // Unavailable localStorage falls back cleanly and still allows in-memory dragging.
  const noStorage = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storageThrows: true,
  });
  assert.equal(noStorage.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  noStorage.ids['rail-resize'].dispatchEvent(Object.assign(new Event('pointerdown', { cancelable: true }), { pointerId: 1, button: 0, clientX: 272 }));
  noStorage.window.dispatchEvent(Object.assign(new Event('pointermove'), { pointerId: 1, clientX: 352 }));
  noStorage.window.dispatchEvent(Object.assign(new Event('pointerup'), { pointerId: 1, clientX: 352 }));
  assert.equal(noStorage.ids.workspace.style.getPropertyValue('--rail-user-width'), '352px');

  // Collapse uses the 52px collapsed state without persisting collapse, and re-expanding restores the stored width.
  const wb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: { [railWidthStorageKey]: '360' },
  });
  const toggle = wb.ids['rail-toggle'];
  const handle = wb.ids['rail-resize'];
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  assert.equal(wb.ids.members.hidden, true);
  assert.equal(handle.hidden, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(toggle.attributes.get('aria-expanded'), 'false');
  assert.equal(toggle.attributes.get('aria-label'), '展开会话列表');
  assert.deepEqual([...wb.storage.entries()], [[railWidthStorageKey, '360']]);

  // Polling while collapsed keeps the 52px collapsed rail; expanding restores 360px.
  await wb.tick();
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'expanded');
  assert.equal(wb.ids.members.hidden, false);
  assert.equal(handle.hidden, false);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
  assert.equal(toggle.attributes.get('aria-expanded'), 'true');
  assert.equal(toggle.attributes.get('aria-label'), '收起会话列表');

  // Reloading after collapsing still opens expanded at the persisted 360px width.
  toggle.dispatchEvent(new Event('click'));
  assert.equal(wb.ids.workspace.dataset.rail, 'collapsed');
  const reloaded = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 1440,
    storage: Object.fromEntries(wb.storage),
  });
  assert.equal(reloaded.ids.workspace.dataset.rail, undefined);
  assert.equal(reloaded.ids.members.hidden, false);
  assert.equal(reloaded.ids.workspace.style.getPropertyValue('--rail-user-width'), '360px');
});

test('member rail supports keyboard resize, viewport clamping, narrow-screen isolation, and accessible markup', async t => {
  const keydown = (node, key, extra = {}) => {
    const event = Object.assign(new Event('keydown', { cancelable: true }), { key, ...extra });
    node.dispatchEvent(event);
    return event;
  };

  const wb = await workbench(t, { hash: routeHash({ ...base, tab: 'pmo' }), viewportWidth: 1440 });
  const handle = wb.ids['rail-resize'];

  assert.equal(keydown(handle, 'ArrowRight').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '288px');
  assert.equal(wb.storage.get(railWidthStorageKey), '288');

  assert.equal(keydown(handle, 'ArrowRight', { shiftKey: true }).defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '320px');
  assert.equal(wb.storage.get(railWidthStorageKey), '320');

  assert.equal(keydown(handle, 'ArrowLeft').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '304px');
  assert.equal(wb.storage.get(railWidthStorageKey), '304');

  assert.equal(keydown(handle, 'Home').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '180px');
  assert.equal(wb.storage.get(railWidthStorageKey), '180');

  assert.equal(keydown(handle, 'End').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '560px');
  assert.equal(wb.storage.get(railWidthStorageKey), '560');

  // Enter and dblclick reset back to CSS default and clear the stored width.
  assert.equal(keydown(handle, 'Enter').defaultPrevented, true);
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.has(railWidthStorageKey), false);
  assert.equal(handle.attributes.get('aria-valuenow'), '272');

  assert.equal(keydown(handle, 'ArrowRight').defaultPrevented, true);
  assert.equal(wb.storage.get(railWidthStorageKey), '288');
  handle.dispatchEvent(new Event('dblclick'));
  assert.equal(wb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  assert.equal(wb.storage.has(railWidthStorageKey), false);

  // Narrow viewport hides the desktop resize handle, ignores persisted width, and restores on wide return.
  const narrowWb = await workbench(t, {
    hash: routeHash({ ...base, tab: 'pmo' }),
    viewportWidth: 640,
    storage: { [railWidthStorageKey]: '480' },
  });
  assert.equal(narrowWb.ids['rail-resize'].hidden, true);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '');
  narrowWb.ids['rail-resize'].dispatchEvent(Object.assign(new Event('pointerdown', { cancelable: true }), { pointerId: 1, button: 0, clientX: 240 }));
  assert.equal(narrowWb.doc.documentElement.dataset.railResizing, undefined);
  narrowWb.ids.menu.dispatchEvent(new Event('click'));
  assert.equal(narrowWb.ids.layer.open, true);
  assert.equal(narrowWb.ids.layer.dataset.mode, 'nav');

  // Returning to desktop width closes the mobile nav drawer and restores the persisted width clamped to viewport.
  narrowWb.setViewportWidth(800);
  assert.equal(narrowWb.ids.layer.open, false);
  assert.equal(narrowWb.ids['rail-resize'].hidden, false);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '400px');
  assert.equal(narrowWb.storage.get(railWidthStorageKey), '480');
  narrowWb.setViewportWidth(1440);
  assert.equal(narrowWb.ids.workspace.style.getPropertyValue('--rail-user-width'), '480px');

  // Markup and CSS preserve accessible separator attributes, col-resize cursor, 52px collapse, and narrow-screen hiding.
  const html = readFileSync(new URL('../workbench.html', import.meta.url), 'utf8');
  assert.match(html, /id="rail-resize"[^>]*role="separator"[^>]*tabindex="0"[^>]*aria-orientation="vertical"[^>]*aria-label="调整成员列表宽度"/);
  assert.match(html, /id="rail-toggle"[^>]*aria-label="收起会话列表"[^>]*aria-expanded="true"/);
  const css = readFileSync(new URL('../workbench.css', import.meta.url), 'utf8');
  assert.match(css, /\.workspace\[data-page="project"\]\s*\{[^}]*--rail-default-width:\s*272px;[^}]*--rail-width:\s*var\(--rail-user-width,\s*var\(--rail-default-width\)\);/);
  assert.match(css, /\.workspace\[data-page="project"\]\[data-rail="collapsed"\]\s*\{\s*--rail-width:\s*52px;\s*\}/);
  assert.match(css, /\.rail-resize\s*\{[^}]*cursor:\s*col-resize;/);
  assert.match(css, /:root\[data-rail-resizing="true"\][^{]*\{[^}]*user-select:\s*none;[^}]*cursor:\s*col-resize !important;/);
  assert.match(css, /@media\s*\(max-width:\s*950px\)\s*\{[^}]*--rail-default-width:\s*240px;/);
  assert.match(css, /@media\s*\(max-width:\s*767px\)\s*\{[\s\S]*\.rail-resize\s*\{\s*display:\s*none;\s*\}/);
});
