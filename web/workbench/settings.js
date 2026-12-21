import { codexSettings } from './codex-settings.js';
import { notices } from './constants.js';
import { commandApprovalControls } from './conversation.js';
import { fillLayer } from './dialogs.js';
import { logout } from './login.js';
import { whileWriting } from './polling.js';
import { render } from './render.js';
import { validID } from './routing.js';
import { showLayer } from './session-picker.js';

async function submitProjectName(workbench, event, current) {
  event.preventDefault();
  if (workbench.projectEdit !== current || current.pending) return;
  const name = current.draft.trim();
  if (!name) {
    current.message = '请输入项目名称。';
    render(workbench);
    workbench.announce(current.message);
    return;
  }
  if (current.body?.name !== name) current.body = { request_id: crypto.randomUUID(), name };
  current.pending = true;
  current.message = '';
  render(workbench);
  const result = await whileWriting(workbench, () => workbench.api.renameSpace(current.id, current.body));
  current.pending = false;
  if (result.state === 'ready') {
    workbench.projects = { ...workbench.projects, value: workbench.projectList().map(project => project.project_id === current.id
      ? { ...project, name: result.value.name } : project) };
    if (workbench.route?.projectId === current.id && workbench.view?.overview?.state === 'ready') {
      workbench.view.overview.value.space.name = result.value.name;
    }
    current.draft = result.value.name;
    current.body = undefined;
    if (workbench.layer.open && workbench.layer.dataset.mode === 'delete' && workbench.deletion?.id === current.id && workbench.deletion.state !== 'submitting') {
      fillLayer(workbench, 'delete');
    }
    workbench.announce('项目已改名。');
  } else {
    if (result.state !== 'unknown') current.body = undefined;
    current.message = result.code === 'invalid_display_name' ? '此名称不可用，请修改后重试。'
      : result.state === 'unknown' ? notices.unknown : '改名失败，请重试。';
    workbench.announce(current.message);
  }
  render(workbench);
}

function projectNameForm(workbench, projectTitle) {
  const current = workbench.projectEdit;
  if (!current) {
    const edit = workbench.button('修改项目名称', () => {
      workbench.projectEdit = { id: workbench.route.projectId, draft: projectTitle };
      render(workbench);
      workbench.main.querySelectorAll('input')[0]?.focus();
    }, { 'data-focus': 'edit-project-name' });
    return workbench.make('div', { class: 'row' }, edit);
  }
  const field = workbench.make('input', {
    id: 'settings-project-name', name: 'name', readonly: current.pending,
    value: current.draft, 'data-focus': 'settings-project-name',
  });
  field.addEventListener('input', () => { current.draft = field.value; });
  const cancel = workbench.button('取消', () => {
    workbench.projectEdit = undefined;
    render(workbench);
    [...workbench.main.querySelectorAll('[data-focus]')].find(node => node.dataset.focus === 'edit-project-name')?.focus();
  }, { disabled: current.pending, 'data-focus': 'cancel-project-name' });
  return workbench.make('form', { class: 'stack create-form', on: { submit: event => void submitProjectName(workbench, event, current) } },
    workbench.make('label', { class: 'stack', for: 'settings-project-name' }, '项目名称', field),
    current.message && workbench.make('p', { class: 'callout create-status', role: 'alert' }, current.message),
    current.pending && workbench.text('正在提交…', 'muted'),
    workbench.make('div', { class: 'row form-actions' }, cancel,
      workbench.make('button', { type: 'submit', class: 'primary', disabled: current.pending, 'data-focus': 'save-project-name' }, '保存')));
}

export function accountSettings(workbench) {
  if (!workbench.signedIn) return null;
  const signOut = async () => {
    if (workbench.loggingOut) return;
    workbench.loggingOut = true;
    workbench.logoutFailed = false;
    render(workbench);
    try { await logout(); }
    catch {
      workbench.loggingOut = false;
      workbench.logoutFailed = true;
      render(workbench);
    }
  };
  return workbench.make('section', { class: 'row spread account-settings', 'aria-label': '工作台账号' },
    workbench.make('div', {}, workbench.make('h2', {}, '工作台账号'),
      workbench.logoutFailed ? workbench.make('p', { role: 'alert' }, '无法确认退出成功，登录可能仍有效。请重试。')
        : workbench.text('已通过 Google 登录', 'muted')),
    workbench.button(workbench.loggingOut ? '正在退出…' : '退出登录', signOut,
      { disabled: workbench.loggingOut, 'data-focus': 'logout' }));
}

export function settingsView(workbench, projectTitle) {
  const remove = workbench.button('删除项目', () => {
    if (workbench.deletion?.id !== workbench.route.projectId) workbench.deletion = { id: workbench.route.projectId };
    showLayer(workbench, 'delete', remove);
  }, { class: 'danger', 'data-focus': 'delete-project', 'aria-haspopup': 'dialog',
    'aria-expanded': String(Boolean(workbench.layer.open && workbench.layer.dataset.mode === 'delete')) });
  const id = workbench.route.projectId;
  const enabled = workbench.view.overview.value.space.auto_approve_spawn === true;
  const change = async event => {
    if (workbench.savingSpawnAutoApproval.has(id)) return;
    const next = event.currentTarget.value === 'true';
    if (next && !workbench.signedIn) return;
    workbench.savingSpawnAutoApproval.set(id, next);
    render(workbench);
    const result = await whileWriting(workbench, () => workbench.api.setSpawnAutoApproval(id, next, crypto.randomUUID()));
    workbench.savingSpawnAutoApproval.delete(id);
    if (workbench.route?.projectId !== id) return;
    if (result.state === 'ready' && workbench.view?.overview?.state === 'ready') {
      workbench.view.overview.value.space.auto_approve_spawn = result.value.auto_approve_spawn;
    }
    workbench.announce(result.state === 'ready' ? 'Worker 启动审批已设为' + (next ? '始终确认。' : '每次确认。') :
      notices[result.state] ?? notices.failed);
    render(workbench);
  };
  const select = workbench.make('select', {
    id: 'spawn-auto-approval', disabled: (!enabled && !workbench.signedIn) || workbench.savingSpawnAutoApproval.has(id),
    'data-focus': 'spawn-auto-approval', on: { change },
  }, workbench.make('option', { value: 'false' }, '每次确认'), workbench.make('option', { value: 'true', disabled: !workbench.signedIn }, '始终确认'));
  select.value = String(workbench.savingSpawnAutoApproval.get(id) ?? enabled);
  return workbench.make('div', { class: 'reading stack' },
    accountSettings(workbench), codexSettings(workbench),
    projectNameForm(workbench, projectTitle),
    workbench.make('label', { class: 'stack' }, 'Worker 启动审批', select),
    !workbench.signedIn && workbench.text('启用 Google 登录后，实例所有者可批准 Worker 启动或开启自动批准。', 'muted'),
    commandApprovalControls(workbench, 'session', { id: workbench.view.routerApproval?.value?.sessionApprovalID }),
    ...(workbench.view.routerApproval?.value?.workerSessionApprovals ?? []).map(grant => commandApprovalControls(workbench, 'worker-session', grant)),
    imSettings(workbench), workbench.make('div', {}, remove));
}

function imSettings(workbench) {
  const project = workbench.route.projectId;
  const source = workbench.view.im;
  const heading = workbench.make('h2', {}, '关联 IM');
  if (source?.state !== 'ready') {
    return workbench.make('section', { class: 'card stack' }, heading, workbench.notice(source?.state ?? 'loading'));
  }
  const { binding, bots, channels } = source.value;
  const draft = workbench.imDrafts.get(project) ?? { provider: binding?.provider ?? 'none', bot_id: binding?.bot_id ?? '',
    chat_id: binding?.chat_id ?? '', chat_name: binding?.chat_name ?? '', disable_reactions: Boolean(binding?.disable_reactions),
    senders: Object.entries(binding?.allowed_senders ?? {}).map(([id, name]) => name ? `${id}=${name}` : id).join('\n') };
  const busy = draft.state === 'submitting';
  const channel = channels.find(item => item.id === draft.provider);
  const savedChannel = channels.find(item => item.id === binding?.provider);
  const availableBots = bots.filter(bot => bot.provider === draft.provider);
  const set = (key, value) => {
    workbench.imDrafts.set(project, draft);
    if (key === 'provider' && value !== draft.provider) {
      Object.assign(draft, { bot_id: '', chat_id: '', chat_name: '', senders: '', disable_reactions: false });
    }
    draft[key] = value;
    draft.message = '';
  };
  const select = (key, label, options, refresh = false) => {
    const field = workbench.make('select', { 'data-focus': 'im:' + key, disabled: busy, on: { change: event => {
      set(key, event.target.value);
      if (refresh) render(workbench);
    } } }, options.map(([value, label]) => workbench.make('option', { value, selected: value === draft[key] }, label)));
    field.value = draft[key];
    return workbench.make('label', { class: 'stack im-field' }, label, field);
  };
  const input = (key, label, tag = 'input', attrs = {}, description) => workbench.make('label', { class: 'stack im-field' }, label,
    workbench.make(tag, { value: draft[key], 'data-focus': 'im:' + key, disabled: busy,
      on: {
        input: event => set(key, event.target.value),
        compositionstart: event => { workbench.composing = event.target; },
        compositionend: event => { workbench.composing = undefined; set(key, event.target.value); render(workbench); },
      }, ...attrs }), description);
  const showError = message => {
    draft.message = message;
    if (workbench.route?.projectId === project && workbench.route.tab === 'settings') {
      workbench.announce(message);
      render(workbench);
    }
  };
  const submit = async event => {
    event.preventDefault();
    if (busy || draft.state === 'submitting') return;
    workbench.imDrafts.set(project, draft);
    let settings = { provider: 'none' };
    if (draft.provider !== 'none') {
      const pairs = draft.senders.split('\n').map(line => line.trim()).filter(Boolean).map(line => {
        const separator = line.indexOf('=');
        return separator === -1 ? [line, ''] : [line.slice(0, separator).trim(), line.slice(separator + 1).trim()];
      });
      const senders = Object.fromEntries(pairs);
      const chat = draft.chat_id.trim(), name = draft.chat_name.trim();
      if (!channel || !availableBots.some(bot => bot.id === draft.bot_id) || !validID(chat) || [...name].length > 160 ||
          !pairs.length || pairs.length > 100 || Object.keys(senders).length !== pairs.length ||
          pairs.some(([id, label]) => !validID(id) || [...label].length > 160)) {
        return showError('请选择机器人，填写会话 ID 和至少一位授权成员。成员 ID 不能重复。');
      }
      settings = { provider: channel.id, bot_id: draft.bot_id, chat_id: chat, allowed_senders: senders,
        ...(name && { chat_name: name }), ...(channel.reactions && draft.disable_reactions && { disable_reactions: true }) };
    }
    const input = JSON.stringify(settings);
    if (draft.pending?.input !== input) draft.pending = { input, id: crypto.randomUUID() };
    draft.state = 'submitting';
    render(workbench);
    const result = await whileWriting(workbench, () => workbench.api.saveIM(project, { ...settings, request_id: draft.pending.id }));
    draft.state = 'idle';
    if (result.state === 'ready') {
      workbench.imDrafts.delete(project);
      if (workbench.route?.projectId === project && workbench.route.tab === 'settings' && workbench.view) {
        workbench.view.im = result;
        workbench.announce(result.value.binding ? 'IM 关联已保存。' : '已取消 IM 关联。');
        render(workbench);
      }
    } else {
      showError(result.state === 'conflict' ? '保存发生冲突，请确认该机器人和群是否已关联其他项目，以及当前项目的状态。'
        : result.state === 'unknown' ? notices.unknown : '保存失败，请检查关联配置后重试。');
    }
  };
  const channelOptions = [['none', '未关联'], ...channels.map(item => [item.id, item.display_name])];
  if (binding && !savedChannel) channelOptions.push([binding.provider, '原渠道已不可用']);
  const botOptions = [['', '请选择机器人'], ...availableBots.map(bot => [bot.id, bot.display_name])];
  if (binding?.provider === draft.provider && !availableBots.some(bot => bot.id === binding.bot_id)) {
    botOptions.push([binding.bot_id, '原机器人已不可用']);
  }
  return workbench.make('section', { class: 'card stack im-setting' }, heading,
    binding && workbench.text('已关联 ' + (savedChannel?.display_name ?? binding.provider) + ' · ' + (binding.chat_name || binding.chat_id), 'muted'),
    workbench.make('form', { class: 'stack', on: { submit } }, select('provider', '渠道', channelOptions, true),
      channel && [
        select('bot_id', '机器人', botOptions),
        !availableBots.length && workbench.text('请先在 Server 注册该渠道的机器人。', 'muted'),
        input('chat_id', '会话 ID', 'input', { placeholder: channel.chat_hint, required: true }),
        input('chat_name', '会话名称（可选）'),
        input('senders', '授权成员', 'textarea', { rows: 3, required: true },
          workbench.make('small', { class: 'muted' }, channel.sender_hint ?? '每行一个成员 ID，可写成 ID=显示名。')),
        channel.reactions && workbench.make('label', { class: 'row' }, workbench.make('input', { type: 'checkbox', checked: !draft.disable_reactions,
          'data-focus': 'im:reactions', disabled: busy, on: { change: event => set('disable_reactions', !event.target.checked) } }), '发送表情回执'),
      ],
      draft.message && workbench.make('p', { role: 'alert' }, draft.message),
      workbench.make('div', { class: 'row form-actions' }, workbench.make('button', { class: 'primary', type: 'submit', disabled: busy,
        'data-focus': 'im:save' }, busy ? '正在保存…' : '保存关联'))));
}
