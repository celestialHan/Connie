import { applyMention, editMentionTokens, mentionCandidates, mentionQuery } from './domain.js';
import { readEditorText } from './editor-dom.js';
import { getEditorSelection, setEditorSelection } from './editor-selection.js';
import { agentAvatar, statusDot } from './members.js';

export function initializeMentions(editor) {
  editor.tokens = editor.mentionMenu ? editor.workbench.mentionDrafts.get(editor.key) ?? [] : [];
  editor.previousText = editor.initialDraft;
  editor.mentionMatch = null;
  editor.mentionItems = [];
  editor.mentionOptionNodes = [];
  editor.mentionIndex = 0;
  editor.mentionDismissedAt = null;
}

export function closeMention(editor, { dismiss = false } = {}) {
  if (!editor.mentionMenu) return;
  if (dismiss && editor.mentionMatch) editor.mentionDismissedAt = editor.mentionMatch.start;
  editor.mentionMatch = null;
  editor.mentionItems = [];
  editor.mentionOptionNodes = [];
  editor.mentionIndex = 0;
  editor.workbench.setHidden(editor.mentionMenu, true);
  editor.mentionMenu.replaceChildren();
  editor.area.setAttribute('aria-expanded', 'false');
  editor.area.removeAttribute?.('aria-activedescendant');
}

export function syncMentionSelection(editor) {
  if (!editor.mentionMenu) return;
  for (let i = 0; i < editor.mentionOptionNodes.length; i++) {
    editor.mentionOptionNodes[i].setAttribute('aria-selected', String(i === editor.mentionIndex));
  }
  const activeOption = editor.mentionOptionNodes[editor.mentionIndex];
  if (activeOption) {
    editor.area.setAttribute('aria-activedescendant', 'pmo-mention-option-' + editor.mentionIndex);
    activeOption.scrollIntoView?.({ block: 'nearest' });
  } else {
    editor.area.removeAttribute?.('aria-activedescendant');
  }
}

export function saveDraft(editor) {
  if (editor.mentionMenu) {
    if (editor.tokens.length) editor.workbench.mentionDrafts.set(editor.key, editor.tokens);
    else editor.workbench.mentionDrafts.delete(editor.key);
  }
  editor.previousText = readEditorText(editor.area);
  editor.workbench.drafts.set(editor.key, editor.previousText);
  if (!editor.item && !editor.readOnly) editor.updateSend();
}

export function syncMentionTokens(editor) {
  const next = readEditorText(editor.area);
  if (editor.previousText !== next && editor.tokens.length) {
    let [start, end] = editor.editSelection ?? [0, editor.previousText.length];
    let nextEnd = next.length - (editor.previousText.length - end);
    if (!editor.editSelection || nextEnd < start ||
        next.slice(0, start) !== editor.previousText.slice(0, start) ||
        next.slice(nextEnd) !== editor.previousText.slice(end)) {
      start = 0;
      end = editor.previousText.length;
      nextEnd = next.length;
      while (start < end && start < nextEnd && editor.previousText[start] === next[start]) start++;
      while (end > start && nextEnd > start && editor.previousText[end - 1] === next[nextEnd - 1]) {
        end--;
        nextEnd--;
      }
    }
    editor.tokens = editMentionTokens(editor.tokens, start, end, nextEnd - start);
  }
  editor.editSelection = undefined;
}

export function deleteMention(editor, backward) {
  let { start, end } = getEditorSelection(editor.workbench, editor.area);
  const value = readEditorText(editor.area);
  if (start === end) {
    if (backward) {
      start--;
      // Selection inserts a separating space and places the caret after it.
      if (value[start] === ' ' && editor.tokens.some(token => token.end === start)) start--;
    } else end++;
  }
  const touched = editor.tokens.filter(token => token.start < end && token.end > start);
  if (!touched.length) return false;
  start = Math.min(start, ...touched.map(token => token.start));
  end = Math.max(end, ...touched.map(token => token.end));
  editor.tokens = editMentionTokens(editor.tokens, start, end, 0);
  editor.renderEditorValue(value.slice(0, start) + value.slice(end));
  setEditorSelection(editor.workbench, editor.area, start);
  saveDraft(editor);
  updateMention(editor);
  return true;
}

export function selectMention(editor, index) {
  const chosen = editor.mentionItems[index];
  if (!chosen || !editor.mentionMatch || editor.workbench.composing?.area === editor.area || editor.readOnly) return;
  const { start, end } = editor.mentionMatch;
  const value = readEditorText(editor.area);
  const applied = applyMention(value, editor.mentionMatch, chosen.name);
  editor.tokens = [...editMentionTokens(editor.tokens, start, end, applied.value.length - value.length + end - start),
    { start, end: start + chosen.name.length + 1, worker_id: chosen.worker.worker_id }];
  editor.renderEditorValue(applied.value);
  saveDraft(editor);
  editor.mentionDismissedAt = null;
  closeMention(editor);
  editor.area.focus?.();
  setEditorSelection(editor.workbench, editor.area, applied.cursor, applied.cursor);
}

export function updateMention(editor) {
  if (!editor.mentionMenu) return;
  if (editor.readOnly || editor.workbench.composing?.area === editor.area) {
    closeMention(editor);
    return;
  }
  const value = readEditorText(editor.area);
  const selection = getEditorSelection(editor.workbench, editor.area);
  if (selection.start !== selection.end) {
    closeMention(editor);
    return;
  }
  const nextMatch = mentionQuery(value, selection.start);
  if (!nextMatch || editor.tokens.some(token => token.start < nextMatch.end && token.end > nextMatch.start)) {
    editor.mentionDismissedAt = null;
    closeMention(editor);
    return;
  }
  if (editor.mentionDismissedAt === nextMatch.start) {
    closeMention(editor);
    return;
  }
  editor.mentionDismissedAt = null;
  const previousWorker = editor.mentionItems[editor.mentionIndex]?.worker;
  const workers = editor.workbench.workerList();
  editor.mentionMatch = nextMatch;
  editor.mentionItems = mentionCandidates(workers, nextMatch.query);
  const kept = previousWorker?.worker_id
    ? editor.mentionItems.findIndex(candidate => candidate.worker.worker_id === previousWorker.worker_id)
    : -1;
  editor.mentionIndex = kept >= 0 ? kept : Math.min(editor.mentionIndex, Math.max(0, editor.mentionItems.length - 1));
  if (editor.mentionItems.length > 0) {
    editor.mentionOptionNodes = editor.mentionItems.map((candidate, index) => {
      const metaText = [
        candidate.user !== '未知' ? candidate.user : null,
        candidate.agent !== '未知' ? candidate.agent : null,
      ].filter(Boolean).join(' · ');
      return editor.workbench.make('div', {
        id: 'pmo-mention-option-' + index,
        class: 'mention-option',
        role: 'option',
        'aria-selected': String(index === editor.mentionIndex),
        'data-mention-index': String(index),
        on: {
          pointerdown: event => { event.preventDefault(); },
          mousedown: event => { event.preventDefault(); },
          pointerenter: () => {
            if (editor.mentionIndex === index) return;
            editor.mentionIndex = index;
            syncMentionSelection(editor);
          },
          click: () => selectMention(editor, index),
        },
      },
        statusDot(editor.workbench, candidate.status),
        agentAvatar(editor.workbench, candidate.worker.tool, candidate.agent),
        editor.workbench.make('span', { class: 'mention-name' }, candidate.name),
        metaText && editor.workbench.make('span', { class: 'mention-meta muted' }, metaText));
    });
    editor.mentionMenu.replaceChildren(...editor.mentionOptionNodes);
    editor.area.setAttribute('aria-activedescendant', 'pmo-mention-option-' + editor.mentionIndex);
  } else {
    editor.mentionOptionNodes = [];
    editor.mentionMenu.replaceChildren(
      editor.workbench.make('p', { class: 'mention-empty muted', role: 'status' }, mentionCandidates(workers).length ? '无匹配成员' : '暂无可提及成员'),
    );
    editor.area.removeAttribute?.('aria-activedescendant');
  }
  editor.workbench.setHidden(editor.mentionMenu, false);
  editor.area.setAttribute('aria-expanded', 'true');
}
