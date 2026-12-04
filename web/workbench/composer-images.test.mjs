import assert from 'node:assert/strict';
import test from 'node:test';
import { parse, response, hasClass, composerInputs, flush, workbench } from './test-helpers.mjs';

test('PMO selects, pastes and drops image previews, removes individual images, and sends image-only and mixed messages', async t => {
  const png = new File([Uint8Array.of(137, 80, 78, 71)], 'sample.png', { type: 'image/png' });
  const gif = new File(['GIF89a'], 'sample.gif', { type: 'image/gif' });
  const messages = [];
  const source = { cursor: 1, kind: 'reply', data: { reply_id: 'source', text: '请补充截图' } };
  const wbLog = [];
  const wb = await workbench(t, {
    fetch: async (path, options) => {
      if (path.startsWith('/spaces/space-a/log')) return response({ items: [source, ...wbLog] });
      if (!path.endsWith('/messages') || options.method !== 'POST') return undefined;
      assert.ok(options.body instanceof FormData);
      assert.equal(options.headers, undefined);
      const draft = JSON.parse(options.body.get('message'));
      const files = options.body.getAll('images');
      messages.push({ draft, files });
      if (messages.length === 2) throw new Error('response lost');
      const data = { space_id: 'space-a', message_id: 'message-image-' + messages.length, text: draft.text,
        images: files.map((file, index) => ({ image_id: 'image-' + index, media_type: file.type, size: file.size })) };
      if (draft.reply_to_cursor) data.reply_to = { cursor: draft.reply_to_cursor, text: source.data.text };
      wbLog.push({ cursor: wbLog.length + 2, kind: 'message', data });
      return response(data, 202);
    },
  });
  const form = () => [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const field = () => composerInputs(form())[0];
  const byLabel = label => [...form().walk()].find(node => node.attributes.get('aria-label') === label);
  const previews = () => form().querySelectorAll('img');
  const paste = (files, items = []) => field().dispatchEvent(Object.assign(new Event('paste', { cancelable: true }),
    { clipboardData: { files, items } }));
  const enter = () => field().dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key: 'Enter' }));

  const choose = byLabel('添加图片');
  const bar = form().querySelectorAll('div').find(node => hasClass(node, 'composer-bar'));
  assert.deepEqual(bar.childNodes.filter(node => node.localName === 'button' || hasClass(node, 'composer-input')),
    [choose, field(), byLabel('发送消息')]);
  assert.equal(choose.attributes.get('title'), '添加图片');
  assert.equal(choose.querySelectorAll('path')[0].attributes.get('d'), 'M12 5v14M5 12h14');
  assert.equal(field().attributes.has('aria-required'), false);
  assert.equal(paste([new File(['text'], 'text.txt', { type: 'text/plain' })]), false);
  assert.match(form().textContent, /请选择 PNG/);
  assert.equal(previews().length, 0);
  assert.equal(paste([], [{ kind: 'file', getAsFile: () => png }]), false);
  const firstPreview = previews()[0];
  assert.match(firstPreview.attributes.get('src'), /^blob:/);
  assert.ok(form().querySelectorAll('div').find(node => hasClass(node, 'composer-images')).contains(firstPreview));

  const picker = form().querySelectorAll('input')[0];
  assert.equal(picker.hidden, true);
  let pickerClicks = 0;
  picker.click = () => { pickerClicks++; };
  choose.dispatchEvent(new Event('click'));
  assert.equal(pickerClicks, 1);
  picker.files = [gif];
  picker.dispatchEvent(new Event('change'));
  assert.equal(previews().length, 2);
  byLabel('移除图片 1').dispatchEvent(new Event('click'));
  assert.equal(previews().length, 1);
  assert.equal(byLabel('发送消息').disabled, false);
  assert.equal(enter(), false);
  await flush();
  assert.equal(messages[0].draft.text, '');
  assert.deepEqual(messages[0].files.map(file => file.name), ['sample.gif']);
  assert.equal(previews().length, 0);
  assert.equal(byLabel('发送消息').disabled, true);
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-user') && node.querySelectorAll('img').length);
  assert.equal(bubble.querySelectorAll('img')[0].attributes.get('src'),
    '/v1/collab/workbench/spaces/space-a/messages/message-image-1/images/image-0');

  const dataTransfer = { types: ['Files'], files: [png] };
  for (const type of ['dragover', 'drop']) {
    assert.equal(form().dispatchEvent(Object.assign(new Event(type, { cancelable: true }), { dataTransfer })), false);
  }
  wb.ids.main.querySelectorAll('button').find(button => button.dataset.focus === 'quote-message:1')
    .dispatchEvent(new Event('click'));
  assert.equal(previews().length, 1);
  field().textContent = '说明';
  field().dispatchEvent(new Event('input'));
  enter();
  await flush();
  assert.equal(field().attributes.get('contenteditable'), 'true');
  assert.equal(field().attributes.get('aria-readonly'), undefined);
  assert.equal(previews().length, 0);
  const retry = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-retry'));
  assert.match(retry.attributes.get('aria-label'), /结果待核实/);
  assert.match(retry.parentNode.querySelectorAll('img')[0].attributes.get('src'), /^blob:/);
  assert.equal(retry.parentNode.querySelectorAll('blockquote')[0].textContent, source.data.text);
  retry.dispatchEvent(new Event('click'));
  await flush();
  assert.deepEqual(messages[2].draft, messages[1].draft);
  assert.equal(messages[2].draft.text, '说明');
  assert.equal(messages[2].draft.reply_to_cursor, source.cursor);
  assert.deepEqual(messages[2].files.map(file => file.name), ['sample.png']);
  assert.equal(previews().length, 0);
  assert.equal(field().textContent, '');
});

test('PMO mixed paste inserts caption at selection even when files are rejected', async t => {
  const wb = await workbench(t);
  const form = [...wb.ids.main.walk()].find(node => hasClass(node, 'pmo-composer'));
  const [area] = composerInputs(form);
  const paste = (caption, files) => area.dispatchEvent(Object.assign(new Event('paste', { cancelable: true }),
    { clipboardData: { files, getData: type => type === 'text/plain' ? caption : '' } }));
  const png = new File(['image'], 'sample.png', { type: 'image/png' });
  const txt = new File(['text'], 'sample.txt', { type: 'text/plain' });
  area.textContent = 'before OLD after';
  area.dispatchEvent(new Event('input'));
  area.setSelectionRange(7, 10);

  // Plain-text paste without files is intercepted by the contenteditable editor to insert plain text only.
  assert.equal(paste('plain', []), false);
  assert.equal(area.textContent, 'before plain after');
  assert.equal(area.selectionStart, 12);
  assert.equal(area.selectionEnd, 12);
  area.setSelectionRange(7, 12);
  assert.equal(paste('caption', [txt]), false);
  assert.equal(area.textContent, 'before caption after');
  assert.equal(area.selectionStart, 14);
  assert.equal(area.selectionEnd, 14);
  assert.equal(form.querySelectorAll('img').length, 0);
  assert.match(form.textContent, /请选择 PNG/);

  assert.equal(paste(' and image', [png]), false);
  assert.equal(area.textContent, 'before caption and image after');
  assert.equal(form.querySelectorAll('img').length, 1);
  assert.equal(paste(' plus text', [png, png, png, png]), false);
  assert.equal(area.textContent, 'before caption and image plus text after');
  assert.equal(form.querySelectorAll('img').length, 1);
  assert.match(form.textContent, /最多发送 4 张图片/);
  const send = form.querySelectorAll('button').find(node => node.attributes.get('type') === 'submit');
  assert.equal(send.disabled, false);
});

test('PMO user bubble shows an application placeholder when one image fails to load', async t => {
  const wb = await workbench(t);
  wb.log.push({ cursor: 999, kind: 'message', data: {
    message_id: 'message-with-images', space_id: 'space-a', text: '',
    images: ['first', 'second'].map(image_id => ({ image_id, media_type: 'image/png', size: 4 })),
  } });
  await wb.tick();
  const bubble = [...wb.ids.main.walk()].find(node => hasClass(node, 'chat-user') && node.querySelectorAll('img').length);
  const [first, second] = bubble.querySelectorAll('img');
  const placeholders = [...bubble.walk()].filter(node => hasClass(node, 'message-image-error'));
  assert.equal(placeholders.length, 2);
  assert.ok(placeholders.every(node => node.hidden));
  second.dispatchEvent(new Event('error'));
  assert.ok(second.hidden);
  assert.ok(!first.hidden);
  assert.ok(placeholders[0].hidden);
  assert.ok(!placeholders[1].hidden);
  assert.equal(placeholders[1].textContent, '图片加载失败');
});
