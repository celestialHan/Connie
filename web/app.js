"use strict";

const byId = (id) => document.getElementById(id);
const workspace = byId("workspace");
const status = byId("status");
const login = byId("login");
const retry = byId("retry");
const tasks = byId("tasks");
const detailContent = byId("detail-content");
const detailStatus = byId("detail-status");
const eventStatus = byId("event-status");
const events = byId("events");

const execution = {
  accepted: "已接收", running: "执行中", unknown: "未知",
  succeeded: "已完成", failed: "执行失败", cancelled: "已取消",
};
const confirmation = {
  none: "无待确认", pending: "待处理", approve: "已批准",
  deny: "已拒绝", expired: "已过期",
};
const replies = { none: "未回传", sent: "已回传", unknown: "结果未知" };
const formatTime = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai", dateStyle: "medium", timeStyle: "medium", hourCycle: "h23",
});
let filters = new URLSearchParams();
let snapshotID = "";
let taskCursor = null;
let eventCursor = null;
let selected = "";
let selectedButton = null;
const activeRequests = new Map();

function time(value) {
  const date = new Date(value);
  return value != null && Number.isFinite(date.getTime())
    ? formatTime.format(date) + " Asia/Shanghai"
    : "时间未知";
}

function mapStatus(labels, value, fallback = "未知") {
  return Object.hasOwn(labels, value) ? labels[value] : fallback;
}

function filterOptions(id, labels) {
  const select = byId(id);
  select.add(new Option("全部", ""));
  for (const [value, label] of Object.entries(labels)) {
    select.add(new Option(label, value));
  }
}
filterOptions("execution-filter", execution);
filterOptions("confirmation-filter", confirmation);

function resetDetail() {
  activeRequests.get(detailStatus)?.abort();
  activeRequests.get(eventStatus)?.abort();
  byId("detail-actions").hidden = true;
  selected = "";
  selectedButton?.removeAttribute("aria-current");
  selectedButton = null;
  delete workspace.dataset.selected;
  byId("back").hidden = true;
  detailStatus.textContent = "请选择一个任务。";
  detailContent.hidden = true;
  byId("facts").replaceChildren();
  clearEvents();
}

function clearEvents() {
  eventCursor = null;
  events.replaceChildren();
  eventStatus.textContent = "";
  byId("more-events").hidden = true;
  byId("refresh-events").textContent = "读取业务事件";
}

function clearProtected() {
  resetDetail();
  tasks.replaceChildren();
  byId("list-meta").textContent = "";
  taskCursor = null;
  snapshotID = "";
  byId("more-tasks").hidden = true;
  workspace.hidden = true;
}

function reportError(error, destination) {
  if (error.status === 401 || error.status === 403 || error.code === "observer_disabled") {
    for (const controller of activeRequests.values()) controller.abort();
    clearProtected();
    login.hidden = error.status !== 401;
    retry.hidden = !login.hidden;
    retry.textContent = "重新读取";
    if (error.status === 401) {
      status.textContent = "请使用观察凭据登录。若刚提交，请检查凭据后重试。";
    } else if (error.status === 403) {
      status.textContent = "当前观察请求无权读取。";
    } else {
      status.textContent = "观察服务尚未启用。";
    }
    if (login.hidden) retry.focus();
    else byId("credential").focus();
    return;
  }
  const messages = {
    invalid_request: "请求格式无效。请检查筛选条件。",
    invalid_cursor: "分页参数已失效，请重新读取。",
    cursor_expired: "快照已过期，请重新读取以建立新快照。",
    not_found: "当前任务不可读取。",
    unavailable: "存储或观察容量暂不可用，请稍后重新读取。",
    throttled: "尝试次数过多，请稍后重试。",
  };
  destination.textContent = mapStatus(messages, error.code, "本次读取中断，请重新读取。");
  if (error.code === "throttled" && /^\d{1,3}$/.test(error.retry ?? "")) {
    destination.textContent += ` 建议等待 ${error.retry} 秒。`;
  }
  if (workspace.hidden && login.hidden) retry.hidden = false;
}

async function request(path, destination, loading, apply, options = {}) {
  activeRequests.get(destination)?.abort();
  const controller = new AbortController();
  activeRequests.set(destination, controller);
  destination.textContent = loading;
  try {
    const response = await fetch("/observe/v1" + path, {
      ...options, signal: controller.signal, mode: "same-origin",
      credentials: "same-origin", cache: "no-store", redirect: "error",
    });
    const body = await response.json();
    if (controller.signal.aborted) return;
    if (!response.ok) {
      reportError({ status: response.status, code: body.code, retry: response.headers.get("Retry-After") }, destination);
      return;
    }
    apply(body);
  } catch {
    if (!controller.signal.aborted) reportError({}, destination);
  } finally {
    if (activeRequests.get(destination) === controller) activeRequests.delete(destination);
  }
}

function taskQuery() {
  const params = new URLSearchParams();
  for (const [param, input] of [
    ["task_id", "task-filter"], ["execution_state", "execution-filter"],
    ["confirmation_state", "confirmation-filter"],
  ]) {
    if (byId(input).value) params.set(param, byId(input).value);
  }
  return params;
}

function loadTasks(continuation = false) {
  const moveFocus = workspace.contains(document.activeElement) || login.contains(document.activeElement) ||
    document.activeElement === retry;
  const params = new URLSearchParams(filters);
  if (continuation && taskCursor) params.set("cursor", taskCursor);
  if (!continuation) {
    clearProtected();
    retry.hidden = true;
  }
  byId("more-tasks").hidden = true;
  const query = params.size ? "?" + params : "";
  return request("/tasks" + query, status, "正在读取任务…", (body) => {
    login.hidden = true;
    retry.hidden = true;
    workspace.hidden = false;
    taskCursor = body.next_cursor;
    snapshotID = body.snapshot_id;
    status.textContent = body.source_status === "not_connected"
      ? "生产任务来源尚未接通。"
      : `读取于 ${time(body.observed_at)}`;
    let firstNewTask;
    for (const row of body.data) {
      const item = document.createElement("li");
      const button = document.createElement("button");
      firstNewTask ??= button;
      button.type = "button";
      const id = document.createElement("code");
      id.textContent = row.task_id;
      button.append(id, mapStatus(execution, row.execution_state, "无已知执行状态"),
        " · ", mapStatus(confirmation, row.confirmation_state));
      button.addEventListener("click", () => {
        resetDetail();
        selected = row.task_id;
        selectedButton = button;
        button.setAttribute("aria-current", "true");
        workspace.dataset.selected = "true";
        byId("back").hidden = false;
        byId("detail-actions").hidden = false;
        byId("historical").hidden = !snapshotID;
        byId("detail-heading").focus();
        loadDetail(false);
      });
      item.append(button);
      tasks.append(item);
    }
    const empty = body.source_status === "not_connected" ? "暂无可观察的生产任务。"
      : filters.size ? "没有符合条件的任务。" : "当前没有任务。";
    byId("list-meta").textContent = tasks.children.length
      ? `已加载 ${tasks.children.length} 条 · 快照于 ${time(body.snapshot_at)}` : empty;
    byId("more-tasks").hidden = !taskCursor;
    if (moveFocus && document.activeElement === document.body) {
      const target = continuation && firstNewTask ? firstNewTask : byId("list-heading");
      target.focus();
    }
  });
}

function addFact(label, value) {
  const term = document.createElement("dt");
  const description = document.createElement("dd");
  term.textContent = label;
  description.textContent = value;
  byId("facts").append(term, description);
}

function taskPath() {
  return "/tasks/" + encodeURIComponent(selected);
}

function loadDetail(historical) {
  const query = historical ? "?" + new URLSearchParams({ snapshot_id: snapshotID }) : "";
  detailContent.hidden = true;
  activeRequests.get(eventStatus)?.abort();
  clearEvents();
  return request(taskPath() + query, detailStatus, "正在读取任务详情…", (body) => {
    const row = body.data;
    detailContent.hidden = false;
    byId("historical").hidden = !snapshotID;
    detailStatus.textContent = body.snapshot_at
      ? `列表时点摘要 · ${time(body.snapshot_at)} · 本次读取于 ${time(body.observed_at)}`
      : `当前 SQLite 投影 · 读取于 ${time(body.observed_at)}`;
    byId("facts").replaceChildren();
    addFact("观察任务标识", row.task_id);
    addFact("执行状态", mapStatus(execution, row.execution_state,
      body.field_status.execution_state === "absent" ? "暂无执行记录" : "未知"));
    addFact("确认状态", mapStatus(confirmation, row.confirmation_state));
    if (row.confirmation_expires_at != null) addFact("确认期限", time(row.confirmation_expires_at));
    if (row.confirmation_state === "pending") addFact("待确认", "请在原飞书对话查看并处理。");
    addFact("回传状态", mapStatus(replies, row.reply_state));
    addFact("已请求取消", row.cancel_requested ? "是" : "否");
    addFact("详情事件水位", String(row.last_event_seq));
    if (row.task_id_hash != null) addFact("日志关联哈希", row.task_id_hash);
  });
}

function loadEvents(continuation) {
  const restoreFocus = continuation && document.activeElement === byId("more-events");
  const params = continuation ? "?" + new URLSearchParams({ cursor: eventCursor }) : "";
  if (!continuation) clearEvents();
  byId("more-events").hidden = true;
  return request(taskPath() + "/events" + params, eventStatus, "正在读取业务事件…", (body) => {
    eventCursor = body.next_cursor;
    const coverage = body.coverage;
    const range = coverage.first_event_seq == null ? "此快照无可显示业务事件"
      : `覆盖序号 ${coverage.first_event_seq}–${coverage.last_event_seq}`;
    eventStatus.textContent = `${range} · 水位 ${body.watermark} · 快照于 ${time(body.snapshot_at)}`;
    if (coverage.missing_sequences) eventStatus.textContent += " · 持久化事件序列存在缺段";
    for (const row of body.data) {
      const item = document.createElement("li");
      item.textContent = `#${row.event_seq} · ${row.kind === "result" ? "结果" : "状态"} · ${mapStatus(execution, row.execution_state)}`;
      if (row.message_id_hash != null) {
        const hash = document.createElement("code");
        hash.textContent = "消息关联 " + row.message_id_hash;
        item.append(document.createElement("br"), hash);
      }
      events.append(item);
    }
    byId("more-events").hidden = !eventCursor;
    byId("refresh-events").textContent = "刷新业务事件";
    if (restoreFocus && document.activeElement === document.body) {
      (eventCursor ? byId("more-events") : byId("refresh-events")).focus();
    }
  });
}

login.addEventListener("submit", (event) => {
  event.preventDefault();
  const input = byId("credential");
  const body = JSON.stringify({ credential: input.value });
  input.value = "";
  const button = login.querySelector("button");
  button.disabled = true;
  request("/session", status, "正在验证观察身份…", () => {
    login.hidden = true;
    loadTasks();
  }, { method: "POST", headers: { "Content-Type": "application/json" }, body })
    .finally(() => { button.disabled = false; });
});

byId("filters").addEventListener("submit", (event) => {
  event.preventDefault();
  filters = taskQuery();
  loadTasks();
});
byId("clear").addEventListener("click", () => {
  byId("filters").reset();
  filters = taskQuery();
  loadTasks();
});
retry.addEventListener("click", () => loadTasks());
byId("refresh").addEventListener("click", () => loadTasks());
byId("more-tasks").addEventListener("click", () => loadTasks(true));
byId("back").addEventListener("click", () => {
  const previous = selectedButton;
  resetDetail();
  previous?.focus();
});
byId("current").addEventListener("click", () => loadDetail(false));
byId("historical").addEventListener("click", () => loadDetail(true));
byId("refresh-events").addEventListener("click", () => loadEvents(false));
byId("more-events").addEventListener("click", () => loadEvents(true));
loadTasks();
