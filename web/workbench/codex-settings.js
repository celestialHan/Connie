import { sessionRequest } from './login.js';
import { render } from './render.js';

export const codexIssues = {
  codex_missing: '未找到 Codex。安装后会自动检测，指定过路径时请检查 CONNIE_CODEX_BIN。',
  version_below_minimum: '请将 Codex 升级到 0.165.0 或更高版本。',
  version_unknown: '无法确认 Codex 版本。',
  isolated_home_not_logged_in: '独立账号尚未登录。',
  shared_login_unavailable: '本机登录不可用。请检查文件凭据或切回独立登录。',
  unsafe_codex_home: 'Codex 目录或文件权限不符合要求。',
  codex_profile_invalid: '无法准备本机配置。请检查配置格式、文件权限和同名文件。',
  native_policy_unverified: 'Codex 未通过运行权限校验。',
  native_thread_unverified: 'Codex 未通过会话启动检查。',
  resume_failed: '原会话恢复失败，请检查本机历史和工作目录。',
};

async function load(wb, pane, action = 'codex_settings') {
  if (pane.pending) return;
  pane.pending = true;
  pane.message = '';
  render(wb);
  try {
    if (action === 'codex_save') await sessionRequest(action, { settings: pane.data.policy, revision: pane.data.revision });
    if (action === 'codex_scan') await sessionRequest(action);
    for (;;) {
      const result = await sessionRequest('codex_settings', { space_id: pane.project });
      if (wb.codexPane !== pane) return;
      if (!result.busy) {
        pane.data = result;
        if (action === 'codex_save') {
          const failed = [result.router, result.worker].some(role => role.reason && role.reason !== 'isolated_home_not_logged_in');
          pane.message = failed ? '设置已保存，但部分环境不可用，请检查上方提示。' : '已保存。新启动或恢复的会话会应用这些设置。';
        }
        if (action === 'codex_scan') pane.message = '检测完成。';
        if (action !== 'codex_settings') globalThis.dispatchEvent?.(new Event('connie-codex-change'));
        break;
      }
      await new Promise(resolve => globalThis.setTimeout(resolve, 1000));
    }
  } catch (error) {
    if (error.message === 'profile_stale') {
      pane.data = null;
      pane.message = '其他页面已修改环境授权，本次未保存。请重新读取设置，核对后再修改。';
      return;
    }
    pane.message = error.message === 'conflict'
      ? '保存失败。请检查本机凭据和配置，已有独立登录不会被覆盖。'
      : '无法读取或更新本机 Codex 环境，请稍后重试。';
  } finally {
    pane.pending = false;
    if (wb.codexPane === pane) render(wb);
  }
}

function check(wb, key, label, checked, disabled, change) {
  const input = wb.make('input', { type: 'checkbox', disabled, 'data-focus': 'codex-' + key,
    on: { change: event => change(event.target.checked) } });
  input.checked = checked;
  return wb.make('label', { class: 'row' }, input, label);
}

function selection(wb, pane, key, label, selection, names, labels = {}) {
  const options = [['off', '不使用'], ['selected', '仅使用勾选项'], ['all', '全部（含以后新增）']];
  const field = wb.make('select', { disabled: pane.pending, 'data-focus': 'codex-' + key, on: {
    change: event => {
      selection.mode = event.target.value;
      selection.names = [];
      pane.message = '';
      render(wb);
    },
  } }, options.map(([value, title]) => wb.make('option', { value }, title)));
  field.value = selection.mode;
  const choices = [...new Set([...names, ...(selection.names ?? [])])];
  return wb.make('div', { class: 'stack' }, wb.make('label', { class: 'row spread' }, label, field),
    selection.mode === 'selected' && wb.make('div', { class: 'codex-choices' },
      choices.map(name => check(wb, key + '-' + name, Object.hasOwn(labels, name) && labels[name] || name, selection.names?.includes(name) ?? false,
        pane.pending, enabled => {
          const chosen = new Set(selection.names);
          if (enabled) chosen.add(name);
          else chosen.delete(name);
          selection.names = [...chosen];
        })),
      !choices.length && key !== 'history' && wb.text('未发现可用项', 'muted')));
}

function roleOptions(wb, pane, role) {
  const data = pane.data;
  const profile = data.policy[role];
  const status = data[role];
  const locked = !profile.auth && (status.has_auth || !data.auth_available);
  const state = status.api_key_configured ? '已配置 API Key，待请求验证' : status.authenticated ? '已登录' : status.reason === 'isolated_home_not_logged_in' ? '未登录' : '登录未确认';
  const recovery = { failed: '恢复失败', restored: '已恢复', unverified: '未尝试恢复' }[status.recovery];
  return wb.make('section', { class: 'stack codex-role' },
    wb.make('h3', {}, role === 'router' ? 'Router' : 'Worker'),
    wb.text([status.cli ? 'CLI ' + (status.version || '已找到') : '未找到 CLI', state,
      status.ready ? '可启动' : '不可启动', recovery].join(' · '), 'meta'),
    status.reason && wb.text(codexIssues[status.reason] ?? '请检查 Codex 运行环境。', 'muted'),
    check(wb, role + '-auth', '复用本机 Codex 登录', profile.auth, pane.pending || locked, value => {
      profile.auth = value;
    }),
    locked && wb.text(status.has_auth ? '已保留此角色的独立登录。' : '未找到可复用的本机文件凭据。', 'meta'),
    check(wb, role + '-preferences', '使用个人模型偏好和指令', profile.preferences,
      pane.pending || (!profile.preferences && !data.preferences_available), value => { profile.preferences = value; }),
    selection(wb, pane, role + '-skills', '个人技能', profile.skills, data.skills ?? []),
    selection(wb, pane, role + '-mcp', 'MCP 服务', profile.mcp, data.servers ?? []));
}

async function historyList(wb, pane) {
  try { pane.history = (await sessionRequest('codex_history')).history; }
  catch { pane.message = '读取本机会话失败。'; }
  if (wb.codexPane === pane) render(wb);
}

export function codexSettings(wb) {
  if (!wb.signedIn) return null;
  const project = wb.route?.projectId ?? '';
  const pane = wb.codexPane?.project === project ? wb.codexPane : null;
  const toggle = () => {
    if (pane) { wb.codexPane = null; render(wb); }
    else {
      wb.codexPane = { project };
      void load(wb, wb.codexPane);
    }
  };
  const data = pane?.data;
  return wb.make('section', { class: 'stack codex-settings' },
    wb.make('div', { class: 'row spread' }, wb.make('h2', {}, 'Codex 环境'),
      wb.button(pane ? '收起' : '管理', toggle, { 'aria-expanded': String(Boolean(pane)), 'data-focus': 'codex-toggle' })),
    data && [
      wb.text('应用到本机所有项目。新会话不导入个人历史。复用登录会共享凭据，MCP 服务可能运行本机程序，请只启用可信项。', 'muted'),
      roleOptions(wb, pane, 'router'), roleOptions(wb, pane, 'worker'),
      selection(wb, pane, 'history', '可接入的已有 Codex 会话', data.policy.history, Object.keys(pane.history ?? {}), pane.history),
      data.policy.history.mode === 'selected' && wb.button('读取本机会话供选择', () => void historyList(wb, pane), { disabled: pane.pending }),
      wb.text('已有会话需要手动接入。取消授权也会停止向相应会话投递提醒。', 'meta'),
    ],
    pane && wb.make('div', { class: 'row' },
      !data && !pane.pending && wb.button('重新读取设置', () => void load(wb, pane)),
      wb.button('重新检测', () => void load(wb, pane, 'codex_scan'), { disabled: pane.pending }),
      data && wb.button('保存环境设置', () => void load(wb, pane, 'codex_save'), { class: 'primary', disabled: pane.pending })),
    pane && (pane.message || pane.pending) && wb.make('p', { role: 'status', class: 'muted' }, pane.pending ? '正在检测本机环境…' : pane.message));
}
