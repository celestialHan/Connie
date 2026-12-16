import { emptyImageSelection, imageSelectionError, messageImageAccept } from './api.js';
import { initializeEditor, listenToInput, listenToKeyboard } from './composer-editor.js';
import { closeMention, initializeMentions } from './composer-mentions.js';
import { notices } from './constants.js';
import { setComposerQuote } from './conversation-cards.js';
import { submitPmoMessage } from './deliveries.js';
import { readEditorText } from './editor-dom.js';
import { setEditorSelection } from './editor-selection.js';
import { navigate, whileWriting } from './polling.js';
import { render } from './render.js';

export function composer(workbench, item) {
  const editor = { workbench, item };
  initializeEditor(editor);
  initializeMentions(editor);
  initializeSend(editor);
  initializeImages(editor);
  initializeForm(editor);
  listenToInput(editor);
  listenToKeyboard(editor);
  return editor.form;
}

export function initializeSend(editor) {
  const sendLabel = editor.delivery?.state === 'unknown' ? '重试相同提交' : editor.item ? '发送回复' : '发送消息';
  editor.send = editor.workbench.make('button', {
    type: 'submit', class: editor.item ? 'primary' : 'primary composer-send',
    'data-focus': editor.key + ':send', 'aria-label': !editor.item ? sendLabel : undefined, title: !editor.item ? sendLabel : undefined,
  }, editor.item ? sendLabel : editor.workbench.icon('send', 22));
  editor.hasContent = () => Boolean(readEditorText(editor.area).trim() || (!editor.workerId && editor.selected.length));
  const limit = 50;
  editor.mentionWarning = editor.mentionMenu && editor.workbench.make('p', { class: 'composer-warning', role: 'status' });
  editor.overLimit = () => editor.tokens.length > limit;
  editor.updateSend = () => {
    if (editor.mentionWarning) {
      editor.mentionWarning.textContent = editor.overLimit() ? `每条消息最多提及 ${limit} 次，重复提及也计入次数。请减少提及后再发送。` : '';
      editor.workbench.setHidden(editor.mentionWarning, !editor.overLimit());
    }
    editor.send.disabled = editor.overLimit() || editor.delivery?.state === 'submitting' || (!editor.item && !editor.hasContent());
  };
  editor.updateSend();
  const sendErrors = { not_ready: '当前无法发送，请等待成员与项目状态更新。', too_large: '消息过长，请缩短后重试。' };
  editor.status = editor.delivery && !['ready', 'submitting'].includes(editor.delivery.state) &&
    editor.workbench.make('p', { class: 'composer-warning', role: 'status' },
      sendErrors[editor.delivery.code ?? editor.delivery.state] ?? notices[editor.delivery.state] ?? '发送失败，请重试。');
  editor.shortcuts = 'Enter 发送 · Shift+Enter 换行';
}


export function initializeImages(editor) {
  editor.imageStatus = !editor.item && !editor.workerId && editor.workbench.make('p', { class: 'muted', role: 'status', hidden: true });
  editor.preview = !editor.item && !editor.workerId && editor.workbench.make('div', { class: 'composer-images' });
  editor.picker = !editor.item && !editor.workerId && editor.workbench.make('input', { type: 'file', hidden: true, multiple: true,
    accept: messageImageAccept, disabled: editor.readOnly, on: { change: event => {
      addImages(editor, Array.from(event.target.files));
      event.target.value = '';
      editor.area.focus?.();
    } } });
  editor.choose = !editor.item && !editor.workerId && editor.workbench.button(editor.workbench.icon('add'), () => editor.picker.click(), {
    class: 'composer-choose-image', 'aria-label': '添加图片', title: '添加图片', disabled: editor.readOnly,
    'data-focus': editor.key + ':image',
  });
  if (editor.preview) renderImages(editor);
}

export function renderImages(editor) {
  editor.workbench.setHidden(editor.preview, !editor.selected.length);
  editor.preview.replaceChildren(...editor.selected.map(({ url }, index) => editor.workbench.make('div', { class: 'composer-image' },
    editor.workbench.make('img', { src: url, alt: '待发送图片 ' + (index + 1) }),
    editor.workbench.button('×', () => {
      URL.revokeObjectURL(url);
      editor.selected = editor.selected.filter((_, i) => i !== index);
      if (editor.selected.length) editor.workbench.imageDrafts.set(editor.key, editor.selected);
      else {
        editor.workbench.imageDrafts.delete(editor.key);
        editor.selected = emptyImageSelection;
      }
      showImageError(editor, '');
      renderImages(editor);
      editor.updateSend();
      editor.area.focus?.();
    }, { class: 'composer-image-remove', 'aria-label': '移除图片 ' + (index + 1), disabled: editor.readOnly }),
  )));
}

export function showImageError(editor, message) {
  editor.imageStatus.textContent = message;
  editor.workbench.setHidden(editor.imageStatus, !message);
}

export function addImages(editor, files) {
  if (editor.readOnly || !files.length) return;
  const error = imageSelectionError([...editor.selected.map(image => image.file), ...files]);
  showImageError(editor, error);
  if (error) return;
  editor.selected = [...editor.selected, ...files.map(file => ({ file, url: URL.createObjectURL(file) }))];
  editor.workbench.imageDrafts.set(editor.key, editor.selected);
  renderImages(editor);
  editor.updateSend();
}


// Editor offsets are UTF-16 units. Wire offsets count code points after trimming.
export function messageMentions(value, tokens) {
  let cursor = value.length - value.trimStart().length;
  let end = 0;
  return [...tokens].sort((a, b) => a.start - b.start).map(token => {
    const label = value.slice(token.start, token.end);
    const start = end + [...value.slice(cursor, token.start)].length;
    end = start + [...label].length;
    cursor = token.end;
    return { worker_id: token.worker_id, start, end, label };
  });
}

export function initializeForm(editor) {
  const quote = editor.quote && editor.workbench.make('div', { class: 'composer-quote', 'aria-label': '回复引用' },
    editor.workbench.quoteExcerpt(editor.quote),
    editor.workbench.button(editor.workbench.icon('close', 16), () => setComposerQuote(editor.workbench, editor.key), {
      class: 'composer-quote-remove', title: '取消引用', 'aria-label': '取消引用',
      disabled: editor.readOnly, 'data-focus': editor.key + ':clear-reply',
    }));
  const controls = quote ? [editor.area, editor.choose] : [editor.choose, editor.area];
  editor.form = editor.workbench.make('form', { class: editor.item ? 'card composer stack' : 'pmo-composer', on: { submit: async event => {
    event.preventDefault();
    closeMention(editor);
    const value = readEditorText(editor.area);
    const content = value.trim();
    if (!editor.item && !editor.workerId) {
      if (editor.overLimit() || !editor.hasContent() || editor.workbench.composing?.area === editor.area) return;
      const selection = editor.selected;
      const mentions = messageMentions(value, editor.tokens);
      const body = { request_id: crypto.randomUUID(), text: content,
        ...(selection.length && { images: selection.map(image => image.file) }),
        ...(mentions.length && { mentions }) };
      editor.workbench.drafts.delete(editor.key);
      editor.workbench.imageDrafts.delete(editor.key);
      editor.workbench.replyTargets.delete(editor.key);
      editor.selected = emptyImageSelection;
      editor.workbench.mentionDrafts.delete(editor.key);
      editor.tokens = [];
      editor.previousText = '';
      editor.renderEditorValue('');
      if (document.activeElement === editor.area || !document.getSelection) setEditorSelection(editor.workbench, editor.area, 0, 0);
      renderImages(editor);
      showImageError(editor, '');
      editor.updateSend();
      void submitPmoMessage(editor.workbench, {
        scope: editor.scope, spaceId: editor.id, selection, quote: editor.quote,
        body: { ...body, ...(editor.quote && { reply_to_cursor: editor.quote.cursor }) },
      });
      return;
    }
    const prior = editor.workbench.deliveries.get(editor.pendingKey);
    if (!content || editor.workbench.composing?.area === editor.area || prior?.state === 'submitting' || editor.item && prior?.state === 'ready') return;
    const sameBody = prior?.body.text === content && prior.body.reply_to_cursor === editor.quote?.cursor;
    if (prior?.state === 'unknown' && !sameBody) {
      editor.workbench.announce('请先核对提交结果。');
      return;
    }
    const body = prior?.state !== 'ready' && sameBody
      ? prior.body : { request_id: crypto.randomUUID(), text: content, ...(editor.quote && { reply_to_cursor: editor.quote.cursor }) };
    editor.workbench.deliveries.set(editor.pendingKey, { state: 'submitting', body });
    render(editor.workbench);
    const result = await whileWriting(editor.workbench, () => editor.item ? editor.workbench.api.reply(editor.id, editor.item, body) : editor.workbench.api.workerMessage(editor.id, editor.workerId, body));
    if (result.state === 'ready') {
      if (editor.workbench.drafts.get(editor.key)?.trim() === content || prior?.state === 'unknown') editor.workbench.drafts.delete(editor.key);
      const record = { state: 'ready', body, response: result.value };
      if (editor.item) editor.workbench.deliveries.set(editor.pendingKey, record);
      else {
        if (editor.workbench.replyTargets.get(editor.key) === editor.quote) editor.workbench.replyTargets.delete(editor.key);
        editor.workbench.deliveries.delete(editor.pendingKey);
        editor.workbench.deliveries.set(editor.workbench.pmoDeliveryKey(editor.scope, body.request_id), { ...record, kind: 'worker-message', spaceId: editor.id, workerId: editor.workerId });
      }
    } else {
      editor.workbench.deliveries.set(editor.pendingKey, { state: result.state, code: result.code, body });
    }
    const active = editor.workbench.route?.state === 'ready' && editor.scope === editor.workbench.viewKey(editor.workbench.route);
    if (active || editor.item && editor.workbench.route?.projectId === editor.id && editor.workbench.route.tab === 'pmo') {
      render(editor.workbench);
      if (result.state === 'ready') {
        if (active) editor.workbench.announce(editor.item ? '回复已保存。' : '消息已入收件箱。');
        void navigate(editor.workbench);
      }
    }
  } } }, editor.item
    ? [editor.workbench.make('div', { class: 'stack' },
      editor.workbench.make('span', {
        id: editor.replyLabelId,
        class: 'composer-label',
        on: { click: () => { if (!editor.readOnly) editor.area.focus?.(); } },
      }, '回复待确认项'),
      editor.area),
    !editor.readOnly && editor.workbench.text(editor.shortcuts, 'meta'), editor.status,
    editor.workbench.make('div', { class: 'row form-actions' }, editor.send)]
    : [editor.imageStatus, editor.mentionMenu, editor.mentionWarning, editor.status,
      editor.workbench.make('div', { class: 'composer-bar' }, quote, editor.preview, editor.picker, controls, editor.send),
      editor.workbench.make('span', { class: 'sr-only', id: 'pmo-composer-shortcuts' }, editor.shortcuts)]);
}
