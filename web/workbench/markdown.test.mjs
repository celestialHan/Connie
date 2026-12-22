import assert from 'node:assert/strict';
import test from 'node:test';
import { markdown } from './markdown.js';
import { TestNode, hasClass, response, workbench } from './test-helpers.mjs';

test('Markdown builds safe DOM nodes for messages', () => {
  const doc = {};
  const make = (tag, attrs = {}, ...children) => {
    const node = new TestNode(tag, doc);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    node.append(...children.flat(Infinity));
    return node;
  };
  const node = markdown({ make, linkifyNodes: value => [value] },
    '# Title\n\n**bold** and [safe](https://example.com) [bad](javascript:alert(1))\n\n- one\n- two\n\n```mermaid\nA-->B\n```\n\n<script>alert(1)</script>');
  const nodes = [...node.walk()];
  assert.equal(nodes.find(item => item.localName === 'h1').textContent, 'Title');
  assert.equal(nodes.find(item => item.localName === 'strong').textContent, 'bold');
  assert.equal(nodes.filter(item => item.localName === 'li').length, 2);
  assert.equal(nodes.find(item => item.localName === 'code').textContent, 'A-->B');
  assert.deepEqual(nodes.filter(item => item.localName === 'a').map(item => item.attributes.get('href')), ['https://example.com']);
  assert.equal(nodes.some(item => item.localName === 'script'), false);
});

test('Markdown link targets use strict HTTP validation', () => {
  const make = (tag, attrs = {}, ...children) => {
    const node = new TestNode(tag, {});
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    node.append(...children.flat(Infinity));
    return node;
  };
  const node = markdown({ make, linkifyNodes: value => [value] },
    '[ok](HTTPS://example.com/a%20b) [js](javascript:alert(1)) [file](file:///tmp/a) [bad](http://-invalid.example)');
  const links = [...node.walk()].filter(item => item.localName === 'a');
  assert.deepEqual(links.map(link => link.attributes.get('href')), ['https://example.com/a%20b']);
  assert.equal(links[0].attributes.get('rel'), 'noopener noreferrer');
});

test('messages render setext headings, parenthesized lists and strike through', async t => {
  const items = [
    { cursor: 1, kind: 'message', data: { message_id: 'm1', text: 'Heading\n=======\n\n1) first\n2) second\n\n~~deleted~~' } },
    { cursor: 2, kind: 'router_message', data: { text: '[doc]\n\n[doc]: https://example.com' } },
    { cursor: 3, kind: 'router_message', data: { text: 'A | B\n--- | ---\n1 | 2' } },
  ];
  const wb = await workbench(t, { fetch: path => path.startsWith('/spaces/space-a/log') ? response({ items }) : undefined });
  const bubbles = [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-bubble'));
  assert.equal(bubbles[0].querySelectorAll('h1')[0].textContent, 'Heading');
  assert.equal(bubbles[0].querySelectorAll('li').length, 2);
  assert.equal(bubbles[0].querySelectorAll('del')[0].textContent, 'deleted');
  assert.equal(bubbles[1].querySelectorAll('a')[0].attributes.get('href'), 'https://example.com');
  assert.equal(bubbles[2].querySelectorAll('td').length, 2);
});

test('structured mentions survive Markdown, Unicode, code and safe link boundaries', async t => {
  const workers = [
    { worker_id: 'a', session_name: 'A', tool: 'codex' },
    { worker_id: 'b', session_name: 'B', tool: 'codex' },
  ];
  const text = '**😀 @A** [@B](https://example.com/@B) `@A`\n\n```\n@B\n```\n\n[bad](javascript:alert(1)) <script>evil()</script>';
  const points = [...text];
  const mentions = [];
  for (let i = 0; i < points.length; i++) {
    if (points[i] === '@') mentions.push({ worker_id: points[i + 1].toLowerCase(), start: i, end: i + 2 });
  }
  const items = [{ cursor: 1, kind: 'message', data: { message_id: 'm', text, mentions } }];
  const wb = await workbench(t, { fetch: path => {
    if (path.endsWith('/workers')) return response({ workers });
    if (path.startsWith('/spaces/space-a/log')) return response({ items });
  } });
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-bubble'));
  const chips = [...bubble.walk()].filter(node => hasClass(node, 'message-mention'));
  assert.deepEqual(chips.map(chip => chip.textContent), ['@A', '@B', '@A', '@B']);
  assert.equal(bubble.querySelectorAll('strong')[0].textContent, '😀 @A');
  const links = bubble.querySelectorAll('a');
  assert.equal(links.length, 1);
  assert.equal(links[0].attributes.get('href'), 'https://example.com/@B');
  assert.equal(links[0].querySelectorAll('a').length, 0);
  assert.equal(bubble.querySelectorAll('code').length, 2);
  assert.equal(bubble.querySelectorAll('script').length, 0);
  assert.ok(bubble.textContent.includes('<script>evil()</script>'));
  assert.doesNotMatch(bubble.textContent, /[\ue000\ue001]/u);
});

test('plain messages retain newlines and ordinary URL linking', async t => {
  const text = '第一行\n第二行 https://example.com/path';
  const wb = await workbench(t, { fetch: path => path.startsWith('/spaces/space-a/log')
    ? response({ items: [{ cursor: 1, kind: 'message', data: { message_id: 'm', text } }] }) : undefined });
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-bubble'));
  assert.equal(bubble.textContent, text);
  assert.equal(bubble.querySelectorAll('a')[0].attributes.get('href'), 'https://example.com/path');
});

test('Markdown keeps named identities distinct and refuses invalid mention ranges', async t => {
  const workers = ['a', 'b'].map(worker_id => ({ worker_id, session_name: '小明', display_name: 'Bob', tool: 'codex' }));
  const items = [
    { cursor: 1, kind: 'message', data: { message_id: 'a', text: '**😀@小明 @小明**', mentions: [
      { worker_id: 'a', start: 3, end: 6 }, { worker_id: 'b', start: 7, end: 10 },
    ] } },
    { cursor: 2, kind: 'message', data: { message_id: 'b', text: '**@小明**', mentions: [
      { worker_id: 'a', start: 2, end: 5, label: '@other' },
    ] } },
  ];
  const wb = await workbench(t, { fetch: path => {
    if (path.endsWith('/workers')) return response({ workers });
    if (path.startsWith('/spaces/space-a/log')) return response({ items });
  } });
  const bubbles = [...wb.ids.main.walk()].filter(node => hasClass(node, 'chat-bubble'));
  assert.deepEqual([...bubbles[0].walk()].filter(node => hasClass(node, 'message-mention')).map(node => node.textContent),
    ['@小明（#a）', '@小明（#b）']);
  assert.equal(bubbles[1].querySelectorAll('strong')[0].textContent, '@小明');
  assert.equal([...bubbles[1].walk()].some(node => hasClass(node, 'message-mention')), false);
});
