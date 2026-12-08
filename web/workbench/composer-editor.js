import { clipboardImages, emptyImageSelection } from './api.js';
import { addImages } from './composer.js';
import {
  closeMention, deleteMention, saveDraft, selectMention, syncMentionSelection, syncMentionTokens,
  updateMention,
} from './composer-mentions.js';
import { editMentionTokens, parseLinkSegments, safeHttpHref } from './domain.js';
import { blockedEditorInputTypes, editorMatchesSegments, findAncestorLink, readEditorText } from './editor-dom.js';
import { getEditorSelection, setEditorSelection } from './editor-selection.js';
import { render } from './render.js';

export function initializeEditor(editor) {
  editor.scope = editor.workbench.viewKey(editor.workbench.route);
  editor.id = editor.workbench.route.projectId;
  editor.workerId = editor.workbench.route.workerId;
  editor.key = editor.workbench.composerKey(editor.workbench.route, editor.item);
  editor.pendingKey = editor.item ? editor.workbench.replyDeliveryKey(editor.id, editor.item) : editor.key;
  editor.delivery = editor.workbench.deliveries.get(editor.pendingKey);
  editor.readOnly = ['submitting', 'unknown'].includes(editor.delivery?.state);
  editor.quote = !editor.item && editor.workbench.replyTargets.get(editor.key);
  const workerLabel = editor.workerId ? '发给' + editor.workbench.nameOf(editor.workerId) : undefined;
  const placeholder = editor.quote ? '回复…' : workerLabel ?? '发送消息给 PMO';
  editor.selected = (editor.item || editor.workerId) ? emptyImageSelection : editor.workbench.imageDrafts.get(editor.key) ?? emptyImageSelection;
  const mentionId = 'pmo-mention-listbox';
  editor.mentionMenu = !editor.item && !editor.workerId && editor.workbench.make('div', {
    id: mentionId,
    class: 'mention-menu',
    role: 'listbox',
    'aria-label': '可提及成员',
  });
  if (editor.mentionMenu) editor.workbench.setHidden(editor.mentionMenu, true);
  editor.replyLabelId = editor.item ? 'composer-reply-label-' + (++editor.workbench.composerUid) : undefined;
  editor.area = editor.workbench.make('div', {
    class: editor.item ? 'composer-input composer-reply-input' : 'composer-input',
    contenteditable: editor.readOnly ? 'false' : 'true',
    role: editor.mentionMenu ? 'combobox' : 'textbox',
    'aria-multiline': 'true',
    'aria-required': (editor.item || editor.workerId) ? 'true' : undefined,
    'aria-label': editor.item ? '回复内容' : workerLabel ?? '消息内容',
    'aria-labelledby': editor.replyLabelId,
    'aria-describedby': !editor.item ? 'pmo-composer-shortcuts' : undefined,
    'aria-readonly': editor.readOnly ? 'true' : undefined,
    'data-readonly': editor.readOnly ? 'true' : undefined,
    'data-placeholder': !editor.item ? placeholder : undefined,
    'data-focus': editor.key,
    ...(editor.mentionMenu && {
      'aria-haspopup': 'listbox',
      'aria-autocomplete': 'list',
      'aria-expanded': 'false',
      'aria-controls': mentionId,
    }),
  });
  const openEditorLink = (event, href) => {
    if (event.altKey || (event.button !== undefined && event.button !== 0)) return;
    const sel = document.getSelection?.();
    const draggedSelection = sel && !sel.isCollapsed && editor.area.contains(sel.anchorNode);
    const safe = safeHttpHref(href);
    if (draggedSelection || !safe) return;
    if (!editor.readOnly) {
      event.preventDefault();
      event.stopPropagation?.();
      globalThis.open?.(safe, '_blank', 'noopener,noreferrer');
    }
  };
  editor.syncEmptyState = value => {
    if (value.length === 0) editor.area.setAttribute('data-empty', 'true');
    else editor.area.removeAttribute?.('data-empty');
  };
  editor.renderEditorValue = (value, { preserveSelection = false } = {}) => {
    const normalized = typeof value === 'string' ? value.replace(/\r\n?/g, '\n') : '';
    const segments = parseLinkSegments(normalized);
    const needsSentinel = normalized.endsWith('\n');
    editor.syncEmptyState(normalized);
    if (editorMatchesSegments(editor.area, segments, needsSentinel)) return;
    const focused = document.activeElement === editor.area || editor.area.contains(document.activeElement);
    const saved = preserveSelection && focused ? getEditorSelection(editor.workbench, editor.area) : null;
    const children = segments.map(seg =>
      seg.type === 'link'
        ? editor.workbench.make('a', {
          class: 'inline-link',
          href: seg.href,
          target: '_blank',
          rel: 'noopener noreferrer',
          on: { click: event => openEditorLink(event, seg.href) },
        }, seg.text)
        : seg.value,
    );
    if (needsSentinel) children.push(editor.workbench.make('br', { 'data-composer-sentinel': 'true' }));
    editor.area.replaceChildren(...children);
    if (saved) setEditorSelection(editor.workbench, editor.area, saved.start, saved.end, saved.direction);
  };
  editor.initialDraft = editor.delivery?.state === 'unknown' ? editor.delivery.body.text : editor.workbench.drafts.get(editor.key) ?? '';
  editor.renderEditorValue(editor.initialDraft);
  editor.workbench.editorControllers.set(editor.area, {
    getSelection: () => getEditorSelection(editor.workbench, editor.area),
    setSelection: (start, end, direction) => setEditorSelection(editor.workbench, editor.area, start, end, direction),
  });
}

export function replaceSelectionWithText(editor, insertText) {
  const current = readEditorText(editor.area);
  const selection = getEditorSelection(editor.workbench, editor.area);
  const nextValue = current.slice(0, selection.start) + insertText + current.slice(selection.end);
  const nextCursor = selection.start + insertText.length;
  editor.tokens = editMentionTokens(editor.tokens, selection.start, selection.end, insertText.length);
  editor.editSelection = undefined;
  editor.renderEditorValue(nextValue);
  saveDraft(editor);
  const focused = document.activeElement === editor.area || editor.area.contains(document.activeElement);
  if (focused || !document.getSelection) setEditorSelection(editor.workbench, editor.area, nextCursor, nextCursor);
  updateMention(editor);
}


export function listenToInput(editor) {
  editor.area.addEventListener('input', () => {
    if (editor.readOnly) return;
    const value = readEditorText(editor.area);
    if (editor.mentionMenu) syncMentionTokens(editor);
    saveDraft(editor);
    if (editor.workbench.composing?.area !== editor.area) {
      editor.renderEditorValue(value, { preserveSelection: true });
    } else {
      editor.syncEmptyState(value);
    }
    updateMention(editor);
  });
  editor.area.addEventListener('beforeinput', event => {
    if (editor.readOnly || blockedEditorInputTypes.has(event.inputType)) {
      event.preventDefault();
      return;
    }
    if (editor.mentionMenu) {
      const { start, end } = getEditorSelection(editor.workbench, editor.area);
      editor.editSelection = [start, end];
      if (event.cancelable && !event.isComposing && editor.workbench.composing?.area !== editor.area &&
          ['deleteContentBackward', 'deleteContentForward'].includes(event.inputType) &&
          deleteMention(editor, event.inputType === 'deleteContentBackward')) {
        editor.editSelection = undefined;
        event.preventDefault();
        return;
      }
    }
    if ((event.inputType === 'insertLineBreak' || event.inputType === 'insertParagraph') &&
        editor.workbench.composing?.area !== editor.area && !event.isComposing) {
      event.preventDefault();
      replaceSelectionWithText(editor, '\n');
    }
  });
  editor.area.addEventListener('paste', event => {
    if (editor.readOnly) {
      event.preventDefault();
      return;
    }
    const files = (!editor.item && !editor.workerId) ? clipboardImages(event.clipboardData) : [];
    const plain = event.clipboardData?.getData?.('text/plain');
    if (files.length) {
      event.preventDefault();
      if (typeof plain === 'string' && plain) {
        replaceSelectionWithText(editor, plain.replace(/\r\n?/g, '\n'));
      }
      addImages(editor, files);
      return;
    }
    event.preventDefault();
    if (typeof plain === 'string' && plain) replaceSelectionWithText(editor, plain.replace(/\r\n?/g, '\n'));
  });
  editor.area.addEventListener('drop', event => {
    if (editor.readOnly) {
      event.preventDefault();
      return;
    }
    if (!editor.item && !editor.workerId && Array.from(event.dataTransfer?.files ?? []).length) return;
    const plain = event.dataTransfer?.getData?.('text/plain');
    event.preventDefault();
    if (typeof plain === 'string' && plain) replaceSelectionWithText(editor, plain.replace(/\r\n?/g, '\n'));
  });
  if (!editor.item && !editor.workerId) {
    editor.form.addEventListener('dragover', event => {
      if (Array.from(event.dataTransfer?.types ?? []).includes('Files')) event.preventDefault();
    });
    editor.form.addEventListener('drop', event => {
      const files = Array.from(event.dataTransfer?.files ?? []);
      if (!files.length) return;
      event.preventDefault();
      addImages(editor, files);
    });
  }
}


export function listenToKeyboard(editor) {
  editor.area.addEventListener('click', event => {
    if (editor.mentionMenu && !findAncestorLink(event.target, editor.area)) updateMention(editor);
  });
  if (editor.mentionMenu) {
    editor.area.addEventListener('keyup', event => {
      if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) updateMention(editor);
    });
    editor.form.addEventListener('focusout', event => {
      if (!editor.mentionMenu.hidden && event.relatedTarget && !editor.form.contains(event.relatedTarget)) closeMention(editor);
    });
    editor.workbench.mentionControllers.set(editor.form, {
      refresh: () => { if (!editor.mentionMenu.hidden) updateMention(editor); },
      dismissOutside: target => { if (!editor.mentionMenu.hidden && !editor.form.contains(target)) closeMention(editor); },
    });
  }
  editor.area.addEventListener('keydown', event => {
    if (event.isComposing || event.keyCode === 229 || editor.workbench.composing?.area === editor.area || editor.readOnly) return;
    if (event.target !== editor.area && findAncestorLink(event.target, editor.area)) return;
    if (editor.mentionMenu && ['Backspace', 'Delete'].includes(event.key) && deleteMention(editor, event.key === 'Backspace')) {
      event.preventDefault();
      return;
    }
    if (editor.mentionMenu && !editor.mentionMenu.hidden) {
      if (event.key === 'Escape') {
        event.preventDefault();
        closeMention(editor, { dismiss: true });
        return;
      }
      if (editor.mentionItems.length > 0) {
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          event.preventDefault();
          editor.mentionIndex = (editor.mentionIndex + (event.key === 'ArrowDown' ? 1 : editor.mentionItems.length - 1)) % editor.mentionItems.length;
          syncMentionSelection(editor);
          return;
        }
        if ((event.key === 'Enter' || event.key === 'Tab') &&
            !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey) {
          event.preventDefault();
          if (!event.repeat) selectMention(editor, editor.mentionIndex);
          return;
        }
      }
      if (event.key === 'Enter' && !event.shiftKey && !event.altKey && !event.ctrlKey && !event.metaKey) {
        event.preventDefault();
        return;
      }
    }
    if (event.key !== 'Enter' || event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return;
    event.preventDefault();
    if (!event.repeat && editor.hasContent()) editor.form.requestSubmit(editor.send);
  });
  editor.area.addEventListener('compositionstart', () => { editor.workbench.composing = { area: editor.area }; });
  editor.area.addEventListener('compositionend', () => {
    const composition = editor.workbench.composing;
    if (composition?.area !== editor.area) return;
    // Let the IME commit and its Enter/input events finish before rendering.
    setTimeout(() => {
      if (editor.workbench.composing !== composition) return;
      const value = readEditorText(editor.area);
      if (editor.mentionMenu) syncMentionTokens(editor);
      saveDraft(editor);
      if (!editor.readOnly) editor.renderEditorValue(value, { preserveSelection: true });
      else editor.syncEmptyState(value);
      editor.workbench.composing = undefined;
      render(editor.workbench);
      if (editor.workbench.main.contains(editor.area)) updateMention(editor);
    }, 0);
  });
}
