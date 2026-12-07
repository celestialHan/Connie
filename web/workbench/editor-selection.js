import { domPositionToTextOffset, readEditorText, textOffsetToDomPosition } from './editor-dom.js';

export function getEditorSelection(workbench, area) {
  const textLength = readEditorText(area).length;
  const sel = document.getSelection?.();
  if (sel && sel.rangeCount > 0 && area.contains(sel.anchorNode) && area.contains(sel.focusNode)) {
    const anchor = domPositionToTextOffset(area, sel.anchorNode, sel.anchorOffset);
    const focus = domPositionToTextOffset(area, sel.focusNode, sel.focusOffset);
    return {
      start: Math.min(anchor, focus),
      end: Math.max(anchor, focus),
      direction: anchor > focus ? 'backward' : 'forward',
    };
  }
  const start = Number.isInteger(area.selectionStart) ? Math.max(0, Math.min(area.selectionStart, textLength)) : textLength;
  const end = Number.isInteger(area.selectionEnd) ? Math.max(start, Math.min(area.selectionEnd, textLength)) : start;
  return {
    start,
    end,
    direction: area.selectionDirection ?? 'forward',
  };
}

export function setEditorSelection(workbench, area, start, end = start, direction = 'forward') {
  const textLength = readEditorText(area).length;
  const clampedStart = Math.max(0, Math.min(Number.isInteger(start) ? start : textLength, textLength));
  const clampedEnd = Math.max(clampedStart, Math.min(Number.isInteger(end) ? end : clampedStart, textLength));
  const sel = document.getSelection?.();
  if (sel && typeof document.createRange === 'function') {
    const startPos = textOffsetToDomPosition(area, clampedStart);
    const endPos = textOffsetToDomPosition(area, clampedEnd);
    if (direction === 'backward' && typeof sel.setBaseAndExtent === 'function') {
      sel.setBaseAndExtent(endPos.node, endPos.offset, startPos.node, startPos.offset);
    } else {
      const range = document.createRange();
      range.setStart(startPos.node, startPos.offset);
      range.setEnd(endPos.node, endPos.offset);
      sel.removeAllRanges();
      sel.addRange(range);
    }
  } else {
    area.setSelectionRange?.(clampedStart, clampedEnd, direction);
  }
}

export function captureEditorSelection(workbench, node) {
  const controller = node && workbench.editorControllers.get(node);
  if (controller) return controller.getSelection();
  if (typeof node?.setSelectionRange === 'function' && node.selectionStart !== null) {
    return {
      start: node.selectionStart,
      end: node.selectionEnd,
      direction: node.selectionDirection,
    };
  }
  return null;
}
