import { iconPaths, notices, stateLabels } from './constants.js';
import { parseLinkSegments } from './domain.js';
import { navigate } from './polling.js';
import { routeHash, routeState } from './routing.js';

export function mountDOM(workbench) {
  workbench.$ = id => document.getElementById(id);
  workbench.setHidden = (node, hidden) => {
    if (!node) return;
    node.hidden = hidden;
    if (hidden) node.setAttribute('hidden', '');
    else node.removeAttribute?.('hidden');
  };
  workbench.make = (tag, attrs = {}, ...children) => {
    const node = document.createElement(tag);
    for (const [name, value] of Object.entries(attrs)) {
      if (value === undefined || value === false) continue;
      if (name === 'on') for (const [event, listener] of Object.entries(value)) node.addEventListener(event, listener);
      else if (name === 'value') node.value = value;
      else node.setAttribute(name, value === true ? '' : String(value));
    }
    for (const child of children.flat(Infinity)) if (child != null && child !== false) node.append(child);
    return node;
  };
  workbench.icon = (name, size = 18) => {
    const ns = 'http://www.w3.org/2000/svg';
    const svg = document.createElementNS(ns, 'svg');
    const path = document.createElementNS(ns, 'path');
    for (const [key, value] of Object.entries({ class: 'icon', width: size, height: size, viewBox: '0 0 24 24',
      fill: 'none', stroke: 'currentColor', 'stroke-width': '1.5', 'stroke-linecap': 'round',
      'stroke-linejoin': 'round', 'aria-hidden': 'true', focusable: 'false' })) svg.setAttribute(key, value);
    path.setAttribute('d', iconPaths[name]);
    svg.append(path);
    return svg;
  };
  workbench.button = (label, click, options = {}) => workbench.make('button', { type: 'button', on: { click }, ...options }, label);
  workbench.text = (value, className = 'prose') => workbench.make('p', { class: className }, value);
  workbench.linkifyNodes = value => parseLinkSegments(String(value ?? '')).map(seg =>
    seg.type === 'link'
      ? workbench.make('a', {
        class: 'inline-link',
        href: seg.href,
        target: '_blank',
        rel: 'noopener noreferrer',
      }, seg.text)
      : seg.value,
  );
  workbench.linkifiedText = (value, className = 'prose') => workbench.make('p', { class: className }, workbench.linkifyNodes(value));
  workbench.card = (...children) => workbench.make('section', { class: 'card stack' }, children);
  workbench.notice = (state, message = notices[state]) => workbench.make('p', { class: 'card callout', role: 'status' }, message);
  workbench.facts = (rows, className = 'facts') => workbench.make('dl', { class: className }, rows.filter(([, value]) => value != null && value !== '')
    .map(([label, value, mono]) => [workbench.make('dt', {}, label), workbench.make('dd', { class: mono ? 'mono' : 'prose' }, value)]));
  workbench.badge = (state, caption) => workbench.make('span', { class: 'badge ' + (['online', 'offline', 'unknown', 'pending'].includes(state) ? state : '') },
    state === 'online' ? workbench.make('span', { class: 'dot', 'aria-hidden': 'true' }) :
      ['offline', 'unknown'].includes(state) ? workbench.icon(state, 16) : null,
    caption ?? stateLabels[state] ?? '未知');
  workbench.date = value => Number.isFinite(value) ? new Date(value).toLocaleString('zh-CN') : '未知';
  workbench.main = workbench.$('main');
  workbench.layer = workbench.$('layer');
  workbench.taskDrawer = workbench.$('task-drawer');
  workbench.taskDrawerContent = workbench.$('task-drawer-content');
  workbench.taskDrawerClose = workbench.$('task-drawer-close');
  workbench.routeLink = (label, destination, attrs = {}) => {
    const { on, ...rest } = attrs;
    const href = routeHash(destination);
    const navState = routeState(destination);
    return workbench.make('a', {
      href, ...rest,
      'data-focus': rest['data-focus'] ?? 'link:' + href,
      on: {
        ...on,
        click: event => {
          on?.click?.(event);
          if (workbench.layer.open) workbench.layer.close();
          if (navState && !event.defaultPrevented && !(event.button > 0) &&
              !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey &&
              typeof globalThis.history?.pushState === 'function') {
            try {
              globalThis.history.pushState(navState, '', href);
              event.preventDefault();
              void navigate(workbench, { focus: true });
            } catch { /* fallback to default hash navigation */ }
          }
        },
      },
    }, label);
  };
  workbench.back = destination => workbench.routeLink(
    [workbench.icon('arrow'), destination.tab === 'pmo' ? '返回会话' : '返回列表'],
    destination,
    { class: 'action' },
  );
}
