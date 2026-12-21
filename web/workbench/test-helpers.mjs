import assert from 'node:assert/strict';
import { parseRoute, routeHash, startWorkbench } from '../workbench.js';

export const serverId = 'http://127.0.0.1:8080';
export const projects = [{ project_id: 'space-a' }, { project_id: 'space-b' }];
export const base = { serverId, projectId: 'space-a' };
export const parse = (hash, state) => parseRoute(hash, serverId, projects, state);
export const response = (value, status = 200) => new Response(JSON.stringify(value), { status });

class TestStyle {
  setProperty(name, value) { this[name] = String(value); }
  removeProperty(name) {
    const previous = this[name] ?? '';
    delete this[name];
    return previous;
  }
  getPropertyValue(name) { return this[name] ?? ''; }
}

// A minimal DOM that blurs a focused node when it is detached, including on moves.
export class TestNode extends EventTarget {
  childNodes = [];
  attributes = new Map();
  dataset = {};
  style = new TestStyle();
  value = '';
  parentNode = null;
  scrollLeft = 0;
  scrollTop = 0;
  hidden = false;

  constructor(name, doc, data = '') {
    super();
    this.localName = name;
    this.nodeName = name;
    this.ownerDocument = doc;
    this.data = data;
  }

  get open() { return this.attributes.has('open'); }
  set open(value) { if (value) this.setAttribute('open', ''); else this.attributes.delete('open'); }
  get tabIndex() { return Number(this.attributes.get('tabindex') ?? -1); }
  set tabIndex(value) { this.setAttribute('tabindex', String(value)); }
  get textContent() { return this.data + this.childNodes.map(node => node.textContent).join(''); }
  set textContent(value) { this.replaceChildren(value); }

  setAttribute(name, value) {
    if (name.toLowerCase() === 'tabindex') name = 'tabindex';
    this.attributes.set(name, value);
    if (name.startsWith('data-')) {
      const prop = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      this.dataset[prop] = value;
    }
    if (name === 'value') this.value = value;
    if (name === 'hidden') this.hidden = true;
  }

  removeAttribute(name) {
    this.attributes.delete(name);
    if (name.startsWith('data-')) {
      const prop = name.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
      delete this.dataset[prop];
    }
    if (name === 'hidden') this.hidden = false;
  }

  contains(node) {
    return !!node && (node === this || this.childNodes.some(child => child.contains(node)));
  }

  remove() {
    if (!this.parentNode) return;
    if (this.contains(this.ownerDocument.activeElement)) this.ownerDocument.activeElement = null;
    this.parentNode.childNodes.splice(this.parentNode.childNodes.indexOf(this), 1);
    this.parentNode = null;
  }

  append(...nodes) {
    for (const value of nodes) {
      const node = value instanceof TestNode ? value : new TestNode('#text', this.ownerDocument, String(value));
      node.remove();
      this.childNodes.push(node);
      node.parentNode = this;
    }
  }

  replaceChildren(...nodes) {
    for (const node of [...this.childNodes]) node.remove();
    this.append(...nodes);
  }

  querySelectorAll(selector) {
    return this.childNodes.flatMap(node => [
      ...(node.localName === selector || selector === '[data-focus]' && node.dataset.focus ? [node] : []),
      ...node.querySelectorAll(selector),
    ]);
  }

  *walk() {
    yield this;
    for (const child of this.childNodes) yield* child.walk();
  }

  focus() { this.ownerDocument.activeElement = this; }
  setSelectionRange(start, end, direction) {
    Object.assign(this, { selectionStart: start, selectionEnd: end, selectionDirection: direction });
  }
  setRangeText(replacement, start, end, mode) {
    this.value = this.value.slice(0, start) + replacement + this.value.slice(end);
    assert.equal(mode, 'end');
    this.setSelectionRange(start + replacement.length, start + replacement.length);
  }
  requestSubmit(submitter) {
    if (submitter && !this.contains(submitter)) throw new Error('Submitter does not belong to this form');
    if (!submitter?.disabled) this.dispatchEvent(new Event('submit', { cancelable: true }));
  }
  showModal() { this.open = true; }
  close() { this.open = false; this.dispatchEvent(new Event('close')); }
}

export const hasClass = (node, name) => Boolean(node?.attributes?.get?.('class')?.split(' ').includes(name));
export const composerInputs = root => [...root.walk()].filter(node => hasClass(node, 'composer-input'));
export const flush = () => new Promise(resolve => setImmediate(resolve));
export const deferred = () => Promise.withResolvers();

// Dynamic views use native controls. Only focus restoration needs an explicit tabindex.
export function assertFocusAnchors(root) {
  const anchors = [...root.walk()].filter(node => node.attributes.has('tabindex'));
  for (const node of anchors) {
    const label = node.dataset.focus || node.attributes.get('class') || node.localName;
    assert.ok(['article', 'h1'].includes(node.localName), label);
    assert.ok(!node.attributes.has('role') && !node.attributes.has('contenteditable'), label);
    assert.ok(node.dataset.focus, 'expected a programmatic focus anchor');
    assert.equal(node.attributes.get('tabindex'), '-1', label);
  }
  return anchors;
}

export async function workbench(t, {
  fetch, hash = routeHash(base), historyState = null, scrollHeight, clientHeight, viewportWidth,
  storage: initialStorage = {}, storageThrows = false, prefersDark = false, browserGlobals = false, signedIn = false,
} = {}) {
  const doc = new EventTarget(), window = new EventTarget();
  const ids = Object.fromEntries(['workspace', 'rail', 'rail-toggle', 'rail-resize', 'members', 'main', 'layer', 'layer-title', 'layer-content',
    'task-drawer', 'task-drawer-content', 'task-drawer-close',
    'project-name', 'projects', 'project-picker', 'project-menu', 'menu', 'appearance', 'help', 'close', 'announcement']
    .map(id => [id, new TestNode(id, doc)]));
  ids['project-picker'].append(ids.projects, ids['project-menu']);
  ids['task-drawer'].append(ids['task-drawer-close'], ids['task-drawer-content']);
  doc.createElement = name => Object.assign(new TestNode(name, doc), { scrollHeight, clientHeight });
  doc.createElementNS = (_ns, name) => doc.createElement(name);
  doc.getElementById = id => ids[id];
  doc.scrollingElement = new TestNode('html', doc);
  doc.documentElement = doc.scrollingElement;
  if (Number.isFinite(scrollHeight)) doc.scrollingElement.scrollHeight = scrollHeight;
  if (Number.isFinite(clientHeight)) doc.scrollingElement.clientHeight = clientHeight;
  const currentViewportWidth = Number.isFinite(viewportWidth) ? viewportWidth : undefined;
  if (currentViewportWidth !== undefined) doc.scrollingElement.clientWidth = currentViewportWidth;
  doc.scrollingElement.append(ids.workspace);
  ids.workspace.append(ids.rail, ids.main);
  ids.rail.append(ids.members, ids['rail-resize']);
  doc.visibilityState = 'visible';
  const storage = new Map(Object.entries(initialStorage));
  const localStorage = setupStorage(storage, storageThrows);
  const media = setupMedia(doc, window, prefersDark, currentViewportWidth);
  const location = { origin: serverId, host: new URL(serverId).host, hash };
  const history = {
    state: historyState,
    pushState(state, _title, nextHash) { this.state = state; location.hash = nextHash; },
    replaceState(state, _title, nextHash) { this.state = state; location.hash = nextHash; },
  };
  const globals = {
    document: doc, location, localStorage, history,
    addEventListener: browserMethod('addEventListener', window.addEventListener.bind(window)),
    removeEventListener: browserMethod('removeEventListener', window.removeEventListener.bind(window)),
    matchMedia: browserMethod('matchMedia', media.matchMedia), scrollX: 0,
    get innerWidth() { return media.viewportWidth; },
    get scrollY() { return doc.scrollingElement.scrollTop; },
    scrollTo: (_x, y) => { doc.scrollingElement.scrollTop = y; },
  };
  installGlobals(t, globals);
  const timers = new Map();
  const calls = [];
  const log = [{ cursor: 1, kind: 'question', data: { work_id: 'item-a', question: '问题', task_id: 'task-a' } }];
  let timerID = 0, clock = 0;
  const runtime = {
    now: () => clock,
    setTimer: (callback, delay) => { timers.set(++timerID, { callback, delay }); return timerID; },
    clearTimer: id => timers.delete(id),
    fetcher: async (url, options) => {
      if (url === '/workbench/host.json') return await fetch?.(url, options) ?? response(null, 404);
      const path = url.replace('/v1/collab/workbench', '');
      calls.push({ path, options });
      const items = {
        '/spaces': { items: [{ project_id: 'space-a', name: '项目 A', state: 'running' }, { project_id: 'space-b', name: '项目 B', state: 'ready' }] },
        '/spaces/space-a': { space: { space_id: 'space-a', name: '项目 A', state: 'running' }, tasks: [{ task_id: 'task-a', instruction: '任务 A', state: 'running' }] },
        '/spaces/space-b': { space: { space_id: 'space-b', name: '项目 B', state: 'ready' }, tasks: [] },
        '/spaces/space-a/log?after=0': { items: log },
        '/spaces/space-a/im': { binding: null, channels: [], bots: [] },
        '/spaces/space-b/im': { binding: null, channels: [], bots: [] },
        '/spaces/space-b/log?after=0': { items: [{ cursor: 2, kind: 'message', data: { text: '空间 B' } }] },
        '/spaces/space-a/tasks': { items: [{ task_id: 'task-a', instruction: '任务 A', state: 'running' }] },
        '/spaces/space-a/tasks/task-a': { task: { task_id: 'task-a', instruction: '任务 A', state: 'running' }, artifacts: [], result: { summary: '任务 A 摘要' } },
        '/spaces/space-b/tasks': { items: [] },
        '/spaces/space-a/workers': { workers: [{ worker_id: 'worker-a', session_name: '主会话 A', display_name: '张工', tool: 'codex', state: 'attached', activity_state: 'online' }] },
        '/spaces/space-b/workers': { workers: [{ worker_id: 'worker-b', session_name: '主会话 B', display_name: '李工', tool: 'claude_code', state: 'attached', activity_state: 'offline' }] },
        '/approvals': { items: [] },
      };
      return await fetch?.(path, options) ?? response(items[path] ?? {});
    },
  };
  if (browserGlobals) {
    startWithBrowserGlobals({ ...runtime, signedIn });
  } else {
    startWorkbench({ ...runtime, signedIn });
  }
  t.after(() => window.dispatchEvent(new Event('pagehide')));
  await flush();
  const runTimer = async delay => {
    const entry = [...timers].find(([, timer]) => timer.delay === delay);
    assert.ok(entry, `expected a ${delay}ms timer`);
    const [id, timer] = entry;
    timers.delete(id);
    clock += timer.delay;
    void timer.callback();
    await flush();
  };
  return {
    doc, window, ids, calls, log, location, history, storage,
    get scroll() { return [...ids.main.walk()].find(node => hasClass(node, 'project-scroll')) ?? doc.scrollingElement; },
    setPrefersDark: media.setPrefersDark,
    setViewportWidth: media.setViewportWidth,
    advance: ms => { clock += ms; },
    delays: () => [...timers.values()].map(timer => timer.delay),
    goto: async (nextHash, nextState = null) => {
      history.state = nextState;
      location.hash = nextHash;
      window.dispatchEvent(new Event('hashchange'));
      await flush();
    },
    tick: async (delay = 2000) => {
      assert.deepEqual([...timers.values()].map(timer => timer.delay), [delay]);
      await runTimer(delay);
    },
    runTimer,
    visibility: async hidden => {
      doc.hidden = hidden;
      doc.visibilityState = hidden ? 'hidden' : 'visible';
      doc.dispatchEvent(new Event('visibilitychange'));
      await flush();
    },
  };
}

function installGlobals(t, globals) {
  for (const [key, descriptor] of Object.entries(Object.getOwnPropertyDescriptors(globals))) {
    const prior = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, descriptor);
    t.after(() => prior ? Object.defineProperty(globalThis, key, prior) : delete globalThis[key]);
  }
}

export function browserMethod(name, fn) {
  return function (...args) {
    assert.ok(this === globalThis, `${name} requires the browser global receiver`);
    return fn(...args);
  };
}

function startWithBrowserGlobals(runtime) {
  // Exercise the default dependencies with the same receiver checks as browser APIs.
  const functions = { setTimeout: runtime.setTimer, clearTimeout: runtime.clearTimer, fetch: runtime.fetcher };
  const originals = Object.fromEntries(Object.keys(functions).map(key => [key, globalThis[key]]));
  for (const [key, fn] of Object.entries(functions)) {
    globalThis[key] = browserMethod(key, fn);
  }
  try {
    startWorkbench({ now: runtime.now, signedIn: runtime.signedIn });
  } finally {
    Object.assign(globalThis, originals);
  }
}

function setupMedia(doc, window, prefersDark, initialViewportWidth) {
  let currentViewportWidth = initialViewportWidth;
  let darkMatches = prefersDark;
  const darkQueries = [];
  const narrowQueries = [];
  const wideQueries = [];
  const matchesMedia = query => {
    if (query === '(prefers-color-scheme: dark)') return darkMatches;
    if (query === '(max-width: 767px)') return currentViewportWidth !== undefined && currentViewportWidth <= 767;
    if (query === '(min-width: 768px)') return currentViewportWidth === undefined || currentViewportWidth >= 768;
    return false;
  };
  const matchMedia = query => {
    const mql = new EventTarget();
    mql.media = query;
    Object.defineProperty(mql, 'matches', {
      configurable: true,
      get: () => matchesMedia(query),
    });
    if (query === '(prefers-color-scheme: dark)') darkQueries.push(mql);
    if (query === '(max-width: 767px)') narrowQueries.push(mql);
    if (query === '(min-width: 768px)') wideQueries.push(mql);
    return mql;
  };
  return {
    matchMedia,
    get viewportWidth() { return currentViewportWidth; },
    setPrefersDark: next => {
      darkMatches = Boolean(next);
      for (const mql of darkQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: darkMatches }));
    },
    setViewportWidth: nextWidth => {
      const wasNarrow = matchesMedia('(max-width: 767px)');
      currentViewportWidth = nextWidth;
      doc.scrollingElement.clientWidth = nextWidth;
      const isNarrow = matchesMedia('(max-width: 767px)');
      if (isNarrow !== wasNarrow) {
        for (const mql of narrowQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: isNarrow }));
        for (const mql of wideQueries) mql.dispatchEvent(Object.assign(new Event('change'), { matches: !isNarrow }));
      }
      window.dispatchEvent(new Event('resize'));
    },
  };
}

function setupStorage(storage, storageThrows) {
  return storageThrows
    ? {
      get length() { throw new Error('storage disabled'); },
      key: () => { throw new Error('storage disabled'); },
      getItem: () => { throw new Error('storage disabled'); },
      setItem: () => { throw new Error('storage disabled'); },
      removeItem: () => { throw new Error('storage disabled'); },
      clear: () => { throw new Error('storage disabled'); },
    }
    : {
      get length() { return storage.size; },
      key: index => [...storage.keys()][index] ?? null,
      getItem: key => storage.has(key) ? storage.get(key) : null,
      setItem: (key, value) => { storage.set(String(key), String(value)); },
      removeItem: key => { storage.delete(key); },
      clear: () => { storage.clear(); },
    };
}
