const sessionKey = 'connie.workbench.session';
const home = '/workbench/';
const login = home + 'login/';

function currentSession() {
  try { return localStorage.getItem(sessionKey); }
  catch { return null; }
}

export async function sessionRequest(action, params = {}, session = currentSession()) {
  const result = await fetch('/workbench/session', {
    method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(8000),
    headers: { 'Content-Type': 'application/json', ...(session && { 'X-Connie-Session': session }) },
    body: JSON.stringify({ action, ...params }),
  });
  if (result.status === 404 && action === 'status') return { mode: 'local' };
  if (result.status === 409) {
    const { code } = await result.json();
    throw new Error(code === 'profile_stale' ? 'profile_stale' : 'conflict');
  }
  if (!result.ok) throw new Error(result.status === 403 ? 'denied' : 'unavailable');
  return result.json();
}

function showLogin(token) {
  if (currentSession() !== token) return location.reload();
  if (token) localStorage.removeItem(sessionKey);
  location.replace(login + location.hash);
}

export async function logout() {
  const token = currentSession();
  const result = await sessionRequest('logout', {}, token);
  if (result.authenticated !== false) throw new Error('unavailable');
  showLogin(token);
}

export function authenticatedFetch(fetcher, token, expired) {
  return async (path, options = {}) => {
    if (typeof path !== 'string' || !path.startsWith('/v1/collab/workbench/')) return fetcher(path, options);
    const result = await fetcher(path, { ...options, credentials: 'same-origin', redirect: 'error',
      headers: { ...options.headers, 'X-Connie-Session': token } });
    if (result.status === 401) expired();
    return result;
  };
}

// Only foreground use extends a session. Polling and Codex status checks do not.
export function activityRenewal(token, now = Date.now) {
  let next = 0;
  return async event => {
    if ((event && !event.isTrusted) || document.visibilityState !== 'visible' || now() < next) return;
    if (currentSession() !== token) return location.reload();
    next = now() + 15 * 60 * 1000;
    try {
      const result = await sessionRequest('renew', {}, token);
      if (!result.authenticated) showLogin(token);
    } catch {
      // A transient failure is not a logout. Retry on a later interaction.
      next = now() + 30_000;
    }
  };
}

function watchSession(token) {
  const renew = activityRenewal(token);
  for (const type of ['pointerdown', 'keydown', 'visibilitychange']) {
    document.addEventListener(type, renew, { capture: true, passive: true });
  }
  globalThis.addEventListener('storage', event => {
    if ((event.key === sessionKey || event.key === null) && currentSession() !== token) location.reload();
  });
  globalThis.addEventListener('pageshow', event => { if (event.persisted) location.reload(); });
  void renew();
}

function codexLogin(info, token) {
  const banner = document.getElementById('codex-login');
  const status = document.getElementById('codex-status');
  const connect = document.getElementById('connect-codex');
  const show = current => {
    if (!current.authenticated) return showLogin(token);
    banner.hidden = !current.codex_login;
    if (banner.hidden) { connect.disabled = false; return; }
    const role = current.codex_login === 'router' ? 'Router' : 'Worker';
    connect.disabled = Boolean(current.signing_in);
    connect.textContent = connect.disabled ? '等待授权…' : '登录 Codex';
    status.textContent = connect.disabled
      ? '请在系统浏览器中完成 ' + role + ' 授权。已排队的消息会自动继续。'
      : role + ' 尚未登录 Codex。登录后将自动恢复，无需重发消息。';
    if (connect.disabled) globalThis.setTimeout(() => void refresh('status'), 2000);
  };
  const refresh = async action => {
    connect.disabled = true;
    try { show(await sessionRequest(action, {}, token)); }
    catch {
      status.textContent = '暂时无法检查 Codex 登录状态。';
      connect.textContent = '重试';
      connect.disabled = false;
    }
  };
  connect.onclick = () => void refresh('codex_login');
  globalThis.addEventListener('connie-codex-change', () => void refresh('status'));
  globalThis.setInterval(() => {
    if (!document.hidden && !connect.disabled) void refresh('status');
  }, 120_000);
  show(info);
}

export async function enterWorkbench(start) {
  const status = document.getElementById('startup');
  try {
    const saved = currentSession();
    const info = await sessionRequest('status', {}, saved);
    const local = info.mode === 'local';
    const token = local ? null : saved;
    if (!local && (!info.authenticated || !token)) return showLogin(saved);
    if (token) {
      codexLogin(info, token);
      watchSession(token);
    }
    document.querySelector('.topbar').hidden = false;
    document.getElementById('workspace').hidden = false;
    status.hidden = true;
    start(token ? { signedIn: true, fetcher: authenticatedFetch(fetch.bind(globalThis), token, () => showLogin(token)) } : {});
  } catch {
    status.hidden = false;
    status.textContent = '无法确认工作台登录状态，请检查 Connie 是否已启动。';
    const retry = document.createElement('button');
    retry.textContent = '重试';
    retry.onclick = () => location.reload();
    status.append(retry);
  }
}

async function googleLogin() {
  const message = document.getElementById('login-status');
  const button = document.getElementById('google-button');
  const retry = document.getElementById('retry-login');
  retry.onclick = () => location.reload();
  const failed = error => {
    message.textContent = error?.message === 'denied'
      ? '账号与本机配置不匹配或验证已过期，请重新登录。'
      : '无法连接登录服务。请在系统浏览器中打开此页并重试。';
    button.replaceChildren();
    retry.hidden = false;
  };
  try {
    const { client_id, nonce } = await sessionRequest('begin');
    if (!client_id || !nonce) return location.replace(home + location.hash);
    const script = document.createElement('script');
    script.src = 'https://accounts.google.com/gsi/client';
    await new Promise((resolve, reject) => {
      script.onload = resolve;
      script.onerror = reject;
      document.head.append(script);
    });
    const callback = async ({ credential }) => {
      message.textContent = '正在验证账号…';
      try {
        const result = await sessionRequest('finish', { credential, nonce });
        if (!/^[a-f0-9]{32}$/.test(result.session)) throw new Error();
        localStorage.setItem(sessionKey, result.session);
        location.replace(home + location.hash);
      } catch (error) { failed(error); }
    };
    globalThis.google.accounts.id.initialize({ client_id, nonce, callback, auto_select: false });
    globalThis.google.accounts.id.renderButton(button, { size: 'large', width: 264, text: 'signin_with' });
    message.textContent = '请使用此实例的授权账号登录。';
  } catch (error) { failed(error); }
}

if (typeof document !== 'undefined' && document.getElementById('google-button')) void googleLogin();
