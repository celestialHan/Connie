export const themeStorageKey = 'connie-workbench-theme';
export const normalizeTheme = value => ['light', 'dark', 'system'].includes(value) ? value : 'system';
export const resolveTheme = (preference, prefersDark = false) => {
  const mode = normalizeTheme(preference);
  return mode === 'system' ? (prefersDark ? 'dark' : 'light') : mode;
};
export const railWidthStorageKey = 'connie-workbench-rail-width';
export const railDefaultWidth = 272;
export const railCompactDefaultWidth = 240;
export const railCollapsedWidth = 52;
export const railMinWidth = 180;
export const railMaxWidthCap = 560;
export const railMinMainWidth = 400;
export const railWidthStep = 4;
export const railKeyStep = 16;
export const railDefaultForViewport = viewportWidth =>
  Number.isFinite(viewportWidth) && viewportWidth > 0 && viewportWidth <= 950
    ? railCompactDefaultWidth
    : railDefaultWidth;
export const railMaxWidth = viewportWidth => {
  if (!Number.isFinite(viewportWidth) || viewportWidth <= 0) return railMaxWidthCap;
  const available = Math.min(railMaxWidthCap, viewportWidth - railMinMainWidth, Math.floor(viewportWidth * 0.5));
  return Math.max(railMinWidth, Math.floor(available / railWidthStep) * railWidthStep);
};
export const clampRailWidth = (value, viewportWidth) => {
  const max = railMaxWidth(viewportWidth);
  const raw = Number.isFinite(value) ? value : railDefaultForViewport(viewportWidth);
  const snapped = Math.round(raw / railWidthStep) * railWidthStep;
  return Math.max(railMinWidth, Math.min(max, snapped));
};
export const parseRailWidth = raw => {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!/^\d+(?:\.\d+)?$/.test(trimmed)) return null;
  const value = Number(trimmed);
  if (!Number.isFinite(value) || value < railMinWidth || value > railMaxWidthCap) return null;
  return clampRailWidth(value);
};
