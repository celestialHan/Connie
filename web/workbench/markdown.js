import { marked } from './marked.js';
import { safeHttpHref } from './domain.js';

export function hasMarkdown(source) {
  const inline = tokens => (tokens ?? []).some(token => {
    if (['strong', 'em', 'del', 'codespan', 'br', 'image', 'escape'].includes(token.type)) return true;
    if (token.type === 'link' && /^[<[!]/.test(token.raw)) return true;
    return token.tokens && inline(token.tokens);
  });
  return marked.lexer(source).some(token => {
    if (token.type === 'space' || token.type === 'def') return false;
    return token.type !== 'paragraph' && token.type !== 'text' || inline(token.tokens);
  });
}

// Construct DOM nodes from tokens; never interpret message HTML as markup.
export function markdown(workbench, source, parts = [], mentionNode = () => null) {
  const make = workbench.make;
  let marker = '\ue000';
  while (source.includes(marker)) marker += '\ue000';
  const mentions = [];
  if (parts.length) source = parts.map(part => {
    if (!part.worker) return part.text;
    const key = marker + mentions.length + '\ue001';
    mentions.push({ key, part });
    return key;
  }).join('');
  const restore = value => mentions.reduce((text, item) => text.replaceAll(item.key, item.part.text), String(value ?? ''));
  const richText = (value, linkify = true) => {
    let pieces = [String(value ?? '')];
    for (const item of mentions) pieces = pieces.flatMap(piece => {
      if (typeof piece !== 'string') return [piece];
      const fragments = piece.split(item.key);
      return fragments.flatMap((fragment, index) => index ? [mentionNode(item.part), fragment] : [fragment]);
    });
    return pieces.flatMap(piece => typeof piece === 'string' && linkify ? workbench.linkifyNodes(piece) : [piece]);
  };
  const inline = (tokens, allowLinks = true) => (tokens ?? []).flatMap(token => {
    switch (token.type) {
      case 'text': return token.tokens ? inline(token.tokens, allowLinks) : richText(token.text, allowLinks);
      case 'escape': return richText(token.text, false);
      case 'strong': return [make('strong', {}, inline(token.tokens, allowLinks))];
      case 'em': return [make('em', {}, inline(token.tokens, allowLinks))];
      case 'del': return [make('del', {}, inline(token.tokens, allowLinks))];
      case 'codespan': return [make('code', {}, richText(token.text, false))];
      case 'br': return [make('br')];
      case 'link': {
        if (!token.raw.startsWith('[') && !token.raw.startsWith('<')) return richText(token.raw);
        const href = safeHttpHref(restore(token.href));
        return href ? [make('a', { class: 'inline-link', href, target: '_blank', rel: 'noopener noreferrer' }, inline(token.tokens, false))]
          : inline(token.tokens, false);
      }
      case 'image': return richText(token.text, false);
      default: return richText(token.raw ?? token.text ?? '', false);
    }
  });
  const blocks = tokens => (tokens ?? []).flatMap(token => {
    switch (token.type) {
      case 'space': return [];
      case 'paragraph': return [make('p', {}, inline(token.tokens))];
      case 'text': return [make('p', {}, inline(token.tokens ?? [token]))];
      case 'heading': return [make('h' + token.depth, {}, inline(token.tokens))];
      case 'code': return [make('pre', {}, make('code', {}, richText(token.text, false)))];
      case 'blockquote': return [make('blockquote', {}, blocks(token.tokens))];
      case 'list': return [make(token.ordered ? 'ol' : 'ul', token.ordered && token.start !== 1 ? { start: token.start } : {},
        token.items.map(item => make('li', {}, blocks(item.tokens))))];
      case 'hr': return [make('hr')];
      case 'table': return [make('div', { class: 'markdown-table' }, make('table', {},
        make('thead', {}, make('tr', {}, token.header.map(cell => make('th', {}, inline(cell.tokens))))),
        make('tbody', {}, token.rows.map(row => make('tr', {}, row.map(cell => make('td', {}, inline(cell.tokens))))))))];
      default: return [make('p', {}, richText(token.raw ?? token.text ?? '', false))];
    }
  });
  return make('div', { class: 'prose markdown' }, blocks(marked.lexer(source)));
}
