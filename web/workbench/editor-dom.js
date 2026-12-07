const editorBlockTags = new Set(['div', 'p', 'li', 'blockquote', 'pre', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6']);
export const blockedEditorInputTypes = new Set([
  'formatBold', 'formatItalic', 'formatUnderline', 'formatStrikeThrough',
  'formatSuperscript', 'formatSubscript', 'formatJustifyFull',
  'formatJustifyCenter', 'formatJustifyRight', 'formatJustifyLeft',
  'formatIndent', 'formatOutdent', 'formatRemove', 'formatSetBlockTextDirection',
  'formatSetInlineTextDirection', 'formatBackColor', 'formatFontColor', 'formatFontName',
]);

const domNodeTag = node => (node?.localName ?? node?.tag ?? node?.tagName ?? '').toLowerCase();
const domNodeAttr = (node, name) => {
  if (!node) return undefined;
  if (typeof node.getAttribute === 'function') {
    const value = node.getAttribute(name);
    return value === null ? undefined : value;
  }
  if (node.attributes instanceof Map) return node.attributes.get(name);
  return node.attributes?.[name];
};
const domNodeChildren = node => {
  if (!node) return [];
  if (Array.isArray(node.childNodes)) return node.childNodes;
  if (node.childNodes && typeof node.childNodes.length === 'number') return [...node.childNodes];
  if (Array.isArray(node.children)) return node.children;
  return [];
};
const isDomTextNode = node => typeof node === 'string' || node?.nodeType === 3 || node?.localName === '#text';
const domTextData = node => (typeof node === 'string' ? node : (node.data ?? node.nodeValue ?? ''))
  .replace(/\r\n?/g, '\n')
  .replace(/\u00a0/g, ' ');
const isSentinelBreak = node => domNodeTag(node) === 'br' && domNodeAttr(node, 'data-composer-sentinel') === 'true';

function inspectEditorDom(root, targetNode = null, targetOffset = -1) {
  let text = '';
  let foundOffset = null;
  const checkTarget = (node, index) => {
    if (foundOffset === null && node === targetNode && index === targetOffset) {
      foundOffset = text.length;
    }
  };
  const isTrailingPlaceholderBr = (children, index, isBlockContainer) => {
    const child = children[index];
    if (domNodeTag(child) !== 'br' || isSentinelBreak(child)) return false;
    if (children.some(isSentinelBreak)) return false;
    if (index !== children.length - 1) return false;
    const meaningfulCount = children.filter(item =>
      !isSentinelBreak(item) && !(isDomTextNode(item) && domTextData(item).length === 0)).length;
    if (meaningfulCount === 1) return true;
    return isBlockContainer && text.endsWith('\n');
  };
  const walk = (container, isRoot) => {
    const children = domNodeChildren(container);
    let hasContent = false;
    for (let i = 0; i < children.length; i++) {
      checkTarget(container, i);
      const child = children[i];
      if (isDomTextNode(child)) {
        const chunk = domTextData(child);
        if (foundOffset === null && child === targetNode) {
          foundOffset = text.length + Math.max(0, Math.min(targetOffset, chunk.length));
        }
        text += chunk;
        if (chunk.length > 0) hasContent = true;
        continue;
      }
      const tag = domNodeTag(child);
      if (tag === 'br') {
        if (isSentinelBreak(child) || isTrailingPlaceholderBr(children, i, isRoot || editorBlockTags.has(domNodeTag(container)))) {
          continue;
        }
        text += '\n';
        hasContent = true;
        continue;
      }
      if (editorBlockTags.has(tag)) {
        if (hasContent) text += '\n';
        walk(child, false);
        hasContent = true;
        continue;
      }
      walk(child, false);
      if (domNodeChildren(child).length > 0) hasContent = true;
    }
    if (foundOffset === null && container === targetNode && targetOffset >= children.length) {
      foundOffset = text.length;
    }
  };
  walk(root, true);
  return { text, offset: foundOffset };
}

export function readEditorText(root) {
  return inspectEditorDom(root).text;
}

export function domPositionToTextOffset(root, targetNode, targetOffset) {
  const { text, offset } = inspectEditorDom(root, targetNode, targetOffset);
  return offset ?? text.length;
}

export function textOffsetToDomPosition(root, targetOffset) {
  let remaining = Math.max(0, targetOffset);
  let lastTextNode = null;
  for (const child of domNodeChildren(root)) {
    if (isDomTextNode(child)) {
      const len = domTextData(child).length;
      if (remaining <= len) return { node: child, offset: remaining };
      remaining -= len;
      lastTextNode = child;
    } else if (domNodeTag(child) === 'a') {
      const inner = domNodeChildren(child)[0];
      if (inner && isDomTextNode(inner)) {
        const len = domTextData(inner).length;
        if (remaining <= len) return { node: inner, offset: remaining };
        remaining -= len;
        lastTextNode = inner;
      }
    }
  }
  if (lastTextNode) return { node: lastTextNode, offset: domTextData(lastTextNode).length };
  return { node: root, offset: 0 };
}

export function editorMatchesSegments(root, segments, needsSentinel) {
  const children = domNodeChildren(root);
  const expectedCount = segments.length + (needsSentinel ? 1 : 0);
  if (children.length !== expectedCount) return false;
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i];
    const child = children[i];
    if (seg.type === 'text') {
      if (!isDomTextNode(child) || domTextData(child) !== seg.value) return false;
    } else {
      if (domNodeTag(child) !== 'a' || domNodeAttr(child, 'href') !== seg.href) return false;
      const linkChildren = domNodeChildren(child);
      if (linkChildren.length !== 1 || !isDomTextNode(linkChildren[0]) || domTextData(linkChildren[0]) !== seg.text) {
        return false;
      }
    }
  }
  if (needsSentinel && !isSentinelBreak(children[expectedCount - 1])) return false;
  return true;
}

export function findAncestorLink(target, boundary) {
  let current = target;
  while (current && current !== boundary) {
    if (domNodeTag(current) === 'a') return current;
    current = current.parentNode;
  }
  return null;
}
