import {
  clampRailWidth, normalizeTheme, parseRailWidth, railDefaultForViewport, railKeyStep, railMaxWidth,
  railMinWidth, railWidthStorageKey, resolveTheme, themeStorageKey,
} from './preferences.js';

export function mountAppearance(workbench) {
  const readTheme = () => {
    try { return normalizeTheme(globalThis.localStorage?.getItem?.(themeStorageKey)); }
    catch { return 'system'; }
  };
  workbench.writeTheme = value => {
    try { globalThis.localStorage?.setItem?.(themeStorageKey, normalizeTheme(value)); }
    catch { /* ignore unavailable storage */ }
  };
  workbench.colorSchemeQuery = globalThis.matchMedia?.('(prefers-color-scheme: dark)');
  workbench.themePreference = readTheme();
  applyTheme(workbench);
}

export function applyTheme(workbench) {
  const resolved = resolveTheme(workbench.themePreference, Boolean(workbench.colorSchemeQuery?.matches));
  const root = document.documentElement;
  if (root) {
    if (root.dataset) root.dataset.theme = resolved;
    root.setAttribute?.('data-theme', resolved);
    if (root.style) root.style.colorScheme = resolved;
  }
  return resolved;
}


export function mountRail(workbench) {
  workbench.serverId = location.origin;
  workbench.projectPicker = workbench.$('project-picker');
  workbench.projectTrigger = workbench.$('projects');
  workbench.projectMenu = workbench.$('project-menu');
  workbench.projectTrigger.append(workbench.icon('chevron'));
  workbench.setHidden(workbench.projectMenu, true);
  for (const name of ['menu', 'appearance', 'help', 'close']) workbench.$(name)?.append(workbench.icon(name, 20));
  workbench.taskDrawerClose.append(workbench.icon('close', 20));
  workbench.setStyleProp = (node, name, value) => {
    if (!node?.style) return;
    if (typeof node.style.setProperty === 'function') node.style.setProperty(name, value);
    else node.style[name] = value;
  };
  workbench.removeStyleProp = (node, name) => {
    if (!node?.style) return;
    if (typeof node.style.removeProperty === 'function') node.style.removeProperty(name);
    else delete node.style[name];
  };
  const readRailWidth = () => {
    try { return parseRailWidth(globalThis.localStorage?.getItem?.(railWidthStorageKey)); }
    catch { return null; }
  };
  workbench.writeRailWidth = value => {
    const parsed = parseRailWidth(String(value));
    if (parsed === null) return;
    try { globalThis.localStorage?.setItem?.(railWidthStorageKey, String(parsed)); }
    catch { /* ignore unavailable storage */ }
  };
  workbench.clearRailWidth = () => {
    try { globalThis.localStorage?.removeItem?.(railWidthStorageKey); }
    catch { /* ignore unavailable storage */ }
  };
  workbench.narrowMediaQuery = globalThis.matchMedia?.('(max-width: 767px)');
  workbench.currentViewportWidth = () => {
    const workspaceWidth = workbench.$('workspace')?.getBoundingClientRect?.()?.width;
    if (Number.isFinite(workspaceWidth) && workspaceWidth > 0) return workspaceWidth;
    const docWidth = document.documentElement?.clientWidth;
    if (Number.isFinite(docWidth) && docWidth > 0) return docWidth;
    const winWidth = globalThis.innerWidth;
    if (Number.isFinite(winWidth) && winWidth > 0) return winWidth;
    return undefined;
  };
  workbench.isNarrowViewport = () => {
    if (workbench.narrowMediaQuery?.matches) return true;
    const width = workbench.currentViewportWidth();
    return Number.isFinite(width) && width > 0 && width <= 767;
  };
  const railToggle = workbench.$('rail-toggle');
  workbench.railResize = workbench.$('rail-resize');
  workbench.railCollapsed = false;
  workbench.railExpandedWidth = readRailWidth();
  workbench.railDrag = null;
  workbench.syncRailViewport = () => {
    if (workbench.isNarrowViewport()) finishRailDrag(workbench, { commit: true });
    applyRailWidth(workbench);
  };
  if (workbench.railResize) {
    workbench.railResize.addEventListener('pointerdown', onRailPointerDown.bind(null, workbench));
    workbench.railResize.addEventListener('pointermove', onRailPointerMove.bind(null, workbench));
    workbench.railResize.addEventListener('pointerup', onRailPointerUp.bind(null, workbench));
    workbench.railResize.addEventListener('pointercancel', onRailPointerCancel.bind(null, workbench));
    workbench.railResize.addEventListener('lostpointercapture', () => finishRailDrag(workbench, { commit: true }));
    workbench.railResize.addEventListener('keydown', onRailKeyDown.bind(null, workbench));
    workbench.railResize.addEventListener('dblclick', resetRailWidth.bind(null, workbench));
  }
  applyRailWidth(workbench);
  railToggle?.append(workbench.icon('railCollapse', 20));
  railToggle?.addEventListener('click', () => {
    finishRailDrag(workbench, { commit: true });
    workbench.railCollapsed = !workbench.railCollapsed;
    workbench.$('workspace').dataset.rail = workbench.railCollapsed ? 'collapsed' : 'expanded';
    workbench.setHidden(workbench.$('members'), workbench.railCollapsed);
    const label = workbench.railCollapsed ? '展开会话列表' : '收起会话列表';
    railToggle.setAttribute('aria-expanded', String(!workbench.railCollapsed));
    railToggle.setAttribute('aria-label', label);
    railToggle.setAttribute('title', label);
    railToggle.replaceChildren(workbench.icon(workbench.railCollapsed ? 'railExpand' : 'railCollapse', 20));
    applyRailWidth(workbench);
  });
}

function effectiveRailWidth(workbench, viewportWidth = workbench.currentViewportWidth()) {
  if (workbench.railExpandedWidth !== null) return clampRailWidth(workbench.railExpandedWidth, viewportWidth);
  return clampRailWidth(railDefaultForViewport(viewportWidth), viewportWidth);
}

function applyRailWidth(workbench) {
  const workspace = workbench.$('workspace');
  const viewportWidth = workbench.currentViewportWidth();
  const maxWidth = railMaxWidth(viewportWidth);
  const narrow = workbench.isNarrowViewport();
  const effective = effectiveRailWidth(workbench, viewportWidth);
  if (workspace) {
    if (!workbench.railCollapsed && !narrow && workbench.railExpandedWidth !== null) {
      workbench.setStyleProp(workspace, '--rail-user-width', effective + 'px');
    } else {
      workbench.removeStyleProp(workspace, '--rail-user-width');
    }
  }
  if (workbench.railResize) {
    workbench.setHidden(workbench.railResize, workbench.railCollapsed || narrow);
    workbench.railResize.setAttribute('aria-valuemin', String(railMinWidth));
    workbench.railResize.setAttribute('aria-valuemax', String(maxWidth));
    workbench.railResize.setAttribute('aria-valuenow', String(effective));
  }
  return effective;
}

function setRailResizing(workbench, active) {
  const root = document.documentElement;
  if (root) {
    if (active) {
      if (root.dataset) root.dataset.railResizing = 'true';
      root.setAttribute?.('data-rail-resizing', 'true');
    } else {
      if (root.dataset) delete root.dataset.railResizing;
      root.removeAttribute?.('data-rail-resizing');
    }
  }
  if (workbench.railResize) {
    if (active) workbench.railResize.setAttribute('data-resizing', 'true');
    else workbench.railResize.removeAttribute?.('data-resizing');
  }
}

function onRailPointerMove(workbench, event) {
  if (!workbench.railDrag || event === workbench.lastRailPointerEvent) return;
  if (workbench.railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== workbench.railDrag.pointerId) return;
  workbench.lastRailPointerEvent = event;
  const delta = event.clientX - workbench.railDrag.startX;
  if (!Number.isFinite(delta)) return;
  if (!workbench.railDrag.moved) {
    if (delta === 0) return;
    workbench.railDrag.moved = true;
  }
  const nextWidth = clampRailWidth(workbench.railDrag.startWidth + delta, workbench.currentViewportWidth());
  if (nextWidth !== workbench.railDrag.width) {
    workbench.railDrag.width = nextWidth;
    workbench.railDrag.changed = true;
    workbench.railExpandedWidth = nextWidth;
    applyRailWidth(workbench);
  }
}

export function finishRailDrag(workbench, { commit = true } = {}) {
  const active = workbench.railDrag;
  if (!active) return;
  workbench.railDrag = null;
  workbench.lastRailPointerEvent = undefined;
  setRailResizing(workbench, false);
  globalThis.removeEventListener?.('pointermove', onRailPointerMove.bind(null, workbench));
  globalThis.removeEventListener?.('pointerup', onRailPointerUp.bind(null, workbench));
  globalThis.removeEventListener?.('pointercancel', onRailPointerCancel.bind(null, workbench));
  globalThis.removeEventListener?.('blur', onRailWindowBlur.bind(null, workbench));
  if (active.pointerId !== undefined) {
    try {
      if (workbench.railResize?.hasPointerCapture?.(active.pointerId)) {
        workbench.railResize.releasePointerCapture?.(active.pointerId);
      }
    } catch { /* ignore */ }
  }
  if (!commit) {
    workbench.railExpandedWidth = active.previousExpandedWidth;
    applyRailWidth(workbench);
  } else if (active.changed && workbench.railExpandedWidth !== null) {
    workbench.writeRailWidth(workbench.railExpandedWidth);
  }
}

function onRailPointerUp(workbench, event) {
  if (!workbench.railDrag) return;
  if (workbench.railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== workbench.railDrag.pointerId) return;
  if (Number.isFinite(event.clientX)) onRailPointerMove(workbench, event);
  finishRailDrag(workbench, { commit: true });
}

function onRailPointerCancel(workbench, event) {
  if (!workbench.railDrag) return;
  if (workbench.railDrag.pointerId !== undefined && event.pointerId !== undefined && event.pointerId !== workbench.railDrag.pointerId) return;
  finishRailDrag(workbench, { commit: false });
}

function onRailWindowBlur(workbench) {
  finishRailDrag(workbench, { commit: true });
}

function onRailPointerDown(workbench, event) {
  if (workbench.railCollapsed || workbench.isNarrowViewport() || workbench.$('workspace')?.dataset?.page !== 'project') return;
  if (event.button !== undefined && event.button !== 0) return;
  if (!Number.isFinite(event.clientX)) return;
  event.preventDefault?.();
  if (workbench.railDrag) finishRailDrag(workbench, { commit: true });
  const viewportWidth = workbench.currentViewportWidth();
  const measured = workbench.$('rail')?.getBoundingClientRect?.()?.width;
  const startWidth = Number.isFinite(measured) && measured > 0
    ? clampRailWidth(measured, viewportWidth)
    : effectiveRailWidth(workbench, viewportWidth);
  workbench.railDrag = {
    pointerId: event.pointerId,
    startX: event.clientX,
    startWidth,
    width: startWidth,
    previousExpandedWidth: workbench.railExpandedWidth,
    moved: false,
    changed: false,
  };
  setRailResizing(workbench, true);
  if (event.pointerId !== undefined) {
    try { workbench.railResize?.setPointerCapture?.(event.pointerId); }
    catch { /* ignore synthetic or unsupported pointer capture */ }
  }
  globalThis.addEventListener?.('pointermove', onRailPointerMove.bind(null, workbench));
  globalThis.addEventListener?.('pointerup', onRailPointerUp.bind(null, workbench));
  globalThis.addEventListener?.('pointercancel', onRailPointerCancel.bind(null, workbench));
  globalThis.addEventListener?.('blur', onRailWindowBlur.bind(null, workbench));
}

function resetRailWidth(workbench) {
  if (workbench.railCollapsed || workbench.isNarrowViewport() || workbench.$('workspace')?.dataset?.page !== 'project') return;
  finishRailDrag(workbench, { commit: false });
  workbench.railExpandedWidth = null;
  workbench.clearRailWidth();
  const width = applyRailWidth(workbench);
  workbench.announce(`成员列表宽度已恢复默认（${width}px）。`);
}

function onRailKeyDown(workbench, event) {
  if (workbench.railCollapsed || workbench.isNarrowViewport() || workbench.$('workspace')?.dataset?.page !== 'project') return;
  const viewportWidth = workbench.currentViewportWidth();
  const current = effectiveRailWidth(workbench, viewportWidth);
  const step = event.shiftKey ? railKeyStep * 2 : railKeyStep;
  let next;
  if (event.key === 'ArrowLeft') next = clampRailWidth(current - step, viewportWidth);
  else if (event.key === 'ArrowRight') next = clampRailWidth(current + step, viewportWidth);
  else if (event.key === 'Home') next = railMinWidth;
  else if (event.key === 'End') next = railMaxWidth(viewportWidth);
  else if (event.key === 'Enter') {
    event.preventDefault?.();
    resetRailWidth(workbench);
    return;
  } else return;
  event.preventDefault?.();
  if (next === current) return;
  workbench.railExpandedWidth = next;
  const applied = applyRailWidth(workbench);
  workbench.writeRailWidth(applied);
}
