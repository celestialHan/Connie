import { fillLayer } from './dialogs.js';
import { memberAgent } from './domain.js';
import { agentAvatar, setProjectMenuOpen } from './members.js';
import { navigate, whileWriting } from './polling.js';

export function initializeSessionPicker(workbench) {
  workbench.pickerSessionTitle = item => item.title || '未命名会话';
  workbench.pickerUnavailableReason = item => item.availability === 'attached_to_current'
    ? '已接入当前项目' : item.availability === 'bound_to_other' ? '已绑定到其他项目' : '';
}

export function showLayer(workbench, mode, trigger) {
  setProjectMenuOpen(workbench, false);
  if (workbench.opener !== trigger) workbench.opener?.setAttribute('aria-expanded', 'false');
  workbench.opener = trigger;
  if (workbench.opener !== workbench.projectTrigger) workbench.opener?.setAttribute('aria-expanded', 'true');
  workbench.layer.dataset.mode = mode;
  const titles = {
    nav: '成员列表',
    appearance: '外观',
    help: '工作台帮助',
    create: '创建项目',
    delete: '删除项目',
    attach: '接入已有会话',
    member: workbench.memberEdit?.action === 'rename' ? '改名' : '删除成员',
  };
  workbench.$('layer-title').textContent = titles[mode];
  fillLayer(workbench, mode);
  if (!workbench.layer.open) workbench.layer.showModal();
  if (mode === 'create' || mode === 'delete' || mode === 'member') {
    const focusKey = { create: 'create-name', delete: 'delete-cancel',
      member: workbench.memberEdit?.action === 'rename' ? 'worker-name' : 'worker-cancel' }[mode];
    [...workbench.$('layer-content').querySelectorAll('[data-focus]')]
      .find(node => node.dataset.focus === focusKey)?.focus();
  }
}

export async function showSessionPicker(workbench, trigger) {
  if (workbench.sessionPicker?.state === 'submitting') return;
  workbench.sessionPicker?.controller.abort();
  const current = { id: workbench.route.projectId, state: 'loading', controller: new AbortController(),
    selected: new Set(), requests: new Map(), failures: [] };
  workbench.sessionPicker = current;
  showLayer(workbench, 'attach', trigger);
  const result = await workbench.api.localSessions(current.id, crypto.randomUUID(), current.controller.signal);
  if (workbench.sessionPicker !== current) return;
  current.state = result.state;
  current.items = result.value?.filter(session => /^cs_[a-f0-9]{64}$/.test(session.id)) ?? [];
  fillLayer(workbench, 'attach');
}

async function attachSessions(workbench, event) {
  event.preventDefault();
  const current = workbench.sessionPicker;
  if (current?.state !== 'ready' || workbench.route?.projectId !== current.id) return;
  const selected = current.items.filter(item => item.tool === current.tool &&
    current.selected.has(item.id) && !workbench.pickerUnavailableReason(item));
  if (!selected.length) return;
  current.state = 'submitting';
  current.failures = [];
  fillLayer(workbench, 'attach');
  const attached = new Set();
  await whileWriting(workbench, async () => {
    for (const item of selected) {
      if (workbench.sessionPicker !== current || workbench.route?.projectId !== current.id) return;
      const requestId = current.requests.get(item.id) ?? crypto.randomUUID();
      current.requests.set(item.id, requestId);
      const result = await workbench.api.attachLocalSession(current.id, { request_id: requestId, session_id: item.id });
      if (result.state === 'ready') {
        attached.add(item.id);
        current.selected.delete(item.id);
        current.requests.delete(item.id);
      } else {
        const reason = result.code === 'binding_conflict' ? '会话已绑定到其他项目。'
          : result.code === 'not_found' ? '未找到会话，请重新打开列表。'
            : result.state === 'unknown' ? '暂未确认接入结果，可重试。'
              : '接入失败，请确认本机 Daemon 与原会话可用。';
        current.failures.push({ item, reason });
      }
    }
  });
  if (workbench.sessionPicker !== current) return;
  current.items = current.items.filter(item => !attached.has(item.id));
  current.state = 'ready';
  if (current.failures.length) fillLayer(workbench, 'attach');
  else workbench.layer.close();
  if (attached.size) {
    workbench.announce(`已接入 ${attached.size} 个会话。`);
    void navigate(workbench);
  }
}

function sessionAgentPicker(workbench, current, pending) {
  const label = [
    current.tool ? [agentAvatar(workbench, current.tool), memberAgent({ tool: current.tool })] : '请选择 Agent',
    workbench.icon('chevron', 16),
  ];
  if (pending) return workbench.make('button', { class: 'session-select', type: 'button', disabled: true }, label);
  const summary = workbench.make('summary', { class: 'session-select', 'data-focus': 'session-agent' }, label);
  const dropdown = workbench.make('details', { class: 'session-dropdown' }, summary,
    workbench.make('div', { class: 'session-options agent-options', role: 'group', 'aria-label': '选择 Agent' },
      ['codex', 'claude_code', 'trae'].map(tool => {
        const selected = current.tool === tool;
        return workbench.button([agentAvatar(workbench, tool), workbench.make('span', {}, memberAgent({ tool })), selected && workbench.icon('check', 16)], () => {
          dropdown.open = false;
          summary.focus();
          if (selected) return;
          current.tool = tool;
          current.selected.clear();
          current.failures = [];
          fillLayer(workbench, 'attach');
        }, { class: 'list-link', 'aria-pressed': String(selected),
          disabled: !current.items.some(item => item.tool === tool) });
      })));
  dropdown.addEventListener('keydown', event => {
    if (event.key !== 'Escape' || !dropdown.open) return;
    event.preventDefault();
    dropdown.open = false;
    summary.focus();
  });
  dropdown.addEventListener('focusout', event => {
    if (event.relatedTarget && !dropdown.contains(event.relatedTarget)) dropdown.open = false;
  });
  return dropdown;
}

export function sessionPickerContent(workbench, current) {
  if (current.state === 'loading') return workbench.text('正在查找本机会话…', 'muted');
  if (!current.items.length) {
    return workbench.text(current.state === 'ready'
      ? '未找到本机已保存的 Codex、Claude Code 或 TRAE CLI 会话。'
      : '无法读取本机会话。请在启动 Connie 的电脑上打开工作台。', 'muted');
  }
  const pending = current.state === 'submitting';
  for (const item of current.items) {
    if (workbench.pickerUnavailableReason(item)) current.selected.delete(item.id);
  }
  const selectionLabel = () => current.selected.size ? `已选 ${current.selected.size} 个会话` : '请选择会话';
  const selection = workbench.make('span', {}, selectionLabel());
  const submit = workbench.make('button', { type: 'submit', class: 'primary', 'data-focus': 'attach-confirm',
    disabled: pending || !current.selected.size }, pending ? '正在接入…' : '接入项目');
  const sessions = current.tool && workbench.make('details', { class: 'session-dropdown' },
    workbench.make('summary', { class: 'session-select', 'data-focus': 'session-list' },
      workbench.make('span', { class: 'sr-only' }, '会话：'), selection, workbench.icon('chevron', 16)),
    workbench.make('fieldset', { class: 'session-options stack' },
      workbench.make('legend', { class: 'sr-only' }, '选择会话'),
      current.items.filter(item => item.tool === current.tool).map(item => {
        const reason = workbench.pickerUnavailableReason(item);
        return workbench.make('label', { class: reason ? 'session-option session-option-unavailable' : 'session-option' },
          workbench.make('input', { type: 'checkbox', name: 'local-session', value: item.id,
            'data-focus': 'session:' + item.id, checked: current.selected.has(item.id), disabled: pending || Boolean(reason),
            on: { change: event => {
              if (current.state !== 'ready' || reason) return;
              if (event.target.checked) current.selected.add(item.id);
              else current.selected.delete(item.id);
              selection.textContent = selectionLabel();
              submit.disabled = !current.selected.size;
            } } }),
          agentAvatar(workbench, item.tool),
          workbench.make('span', { class: 'stack session-option-label' },
            workbench.make('strong', { class: 'session-title' }, workbench.pickerSessionTitle(item)),
            workbench.make('small', { class: 'muted session-meta' }, [item.directory, workbench.date(item.updated_at)].filter(Boolean).join(' · ')),
            reason && workbench.make('small', { class: 'muted' }, reason)));
      })));
  return workbench.make('form', { class: 'stack', on: { submit: event => void attachSessions(workbench, event) } },
    workbench.make('div', { class: 'session-field' }, workbench.make('span', {}, 'Agent'), sessionAgentPicker(workbench, current, pending)),
    sessions && workbench.make('div', { class: 'session-field' }, workbench.make('span', {}, '会话'), sessions),
    current.failures.length > 0 && workbench.make('ul', { class: 'callout session-failures', role: 'alert' },
      current.failures.map(({ item, reason }) => workbench.make('li', {}, `未能接入「${workbench.pickerSessionTitle(item)}」。${reason}`))),
    workbench.make('div', { class: 'row form-actions' },
      workbench.button('取消', () => workbench.layer.close(), { disabled: pending }), submit));
}
