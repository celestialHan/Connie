export const iconPaths = {
  menu: 'M4 6h16M4 12h16M4 18h16',
  railCollapse: 'M4 6h16M4 12h8M4 18h6M20 10l-4 4 4 4z',
  railExpand: 'M4 6h16M4 12h8M4 18h6M16 10l4 4-4 4z',
  close: 'M6 6l12 12M18 6L6 18',
  appearance: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18ZM12 3v18M12 7.5h7.8M12 12h9M12 16.5h7.8',
  help: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM9.5 9a2.5 2.5 0 1 1 4 2c-1 .7-1.5 1-1.5 2M12 16h.01',
  arrow: 'M19 12H5m7-7-7 7 7 7',
  reply: 'm9 5-5 5 5 5m-5-5h11a5 5 0 0 1 0 10h-2',
  add: 'M12 5v14M5 12h14',
  image: 'M4 4h16v16H4z M4 16l5-5 4 4 2-2 5 5 M15 8h1',
  send: 'M12 19V5m-6 6 6-6 6 6',
  chevron: 'm6 9 6 6 6-6',
  check: 'm5 12 4.5 4.5L19 7',
  person: 'M12 11.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7ZM5 19.5a7 7 0 0 1 14 0',
  terminal: 'M6 5h12a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Zm2 5 3 2.5L8 15m5 0h3',
  unknown: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM10 8.5a2 2 0 1 1 3 2c-.7.5-1 1-1 2M12 16h.01',
  alert: 'M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18ZM12 8v4.5M12 16h.01',
  offline: 'M12 20a8 8 0 1 0 0-16 8 8 0 0 0 0 16Z',
};
export const themeOptions = [
  ['light', '浅色'],
  ['dark', '深色'],
  ['system', '跟随系统'],
];
export const stateLabels = {
  awaiting_attach: '等待挂载', ready: '就绪', running: '运行中', waiting_user: '等待用户', finished: '已结束',
  accepted: '已受理', succeeded: '已完成', failed: '失败', cancelled: '已取消',
  attached: '已挂载', detaching: '正在解除挂载', detached: '已解除挂载',
  online: '在线', offline: '离线', unknown: '未知', pending: '待审批', approved: '已批准', rejected: '已拒绝', expired: '已过期',
  denied: '已拒绝',
};
export const eventNames = {
  message: '用户消息', reply: '用户回复', question: 'Worker 提问', decision: 'Router 待确认项',
  wake: 'Router 唤醒请求', result: '任务结果', blocked: '任务受阻', failed: '失败记录',
};
export const routerReplyOutcomeLabels = new Map([
  ['failed', 'Router 回合失败'],
  ['cancelled', 'Router 回合已取消'],
  ['no_answer', 'Router 已结束，未生成回复'],
]);
export const notices = {
  passkey_setup_required: '请在本机终端运行 connie approvals setup 绑定通行密钥，然后重试。',
  passkey_invalid: '审批验证失败或已过期，请重新核对申请。',
  passkey_origin: '请通过 connie status 显示的 localhost 地址打开工作台，再进行审批。',
  passkey_unsupported: '请使用支持通行密钥的新版浏览器进行审批。',
  passkey_cancelled: '未完成通行密钥验证，未授予权限。',
  loading: '正在读取…',
  forbidden: '工作台访问被拒绝。请确认 Server 监听本机回环地址，并使用该地址打开工作台。',
  unconnected: '此服务尚未接通。', missing: '该条目不可用。', failed: '读取失败。请检查网络或 Server，工作台会自动重试。',
  empty: '暂无记录。', conflict: '发生冲突，请核对服务端现态。', expired: '服务端确认请求已过期。',
  unknown: '提交结果未知。请核对最新记录，或重试相同提交。',
};
export function createSpaceErrorMessage(result) {
  if (!result || result.state === 'ready' || result.state === 'submitting') return '';
  if (result.code === 'invalid_display_name') return '此名称不可用，请修改后重试。';
  if (result.state === 'not_ready') {
    const base = '无法创建项目：本机 Daemon 未就绪，或当前用户存在多台 Daemon 无法自动绑定。请检查本机 Daemon 状态后重试。';
    return result.message ? base + '（' + result.message + '）' : base;
  }
  return notices[result.state] ?? notices.failed;
}
