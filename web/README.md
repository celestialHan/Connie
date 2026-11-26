# Connie Web 入口

## 观察页

现有 Go 可执行文件将页面和两个本地资源嵌入构建产物，入口为同源
`/observe/`。嵌入文件在 `web/` 维护。观察页的静态允许列表包含
`/observe/`、`/observe/app.css` 与 `/observe/app.js`。自定义 Go 宿主
可以用 `web.Handler(app)` 挂载同一套静态资源。

页面从同源 `/observe/v1/` 读取。在配置观察策略的宿主中，浏览器入口
必须通过固定 HTTPS Origin 服务。现有可执行文件没有注入观察策略，页面会
显示「观察服务尚未启用」。可信宿主的注入接口见 [Observer injection](../server/OBSERVER.md)。
观察功能启用但生产来源尚未接通时，列表展示 API 返回的真实空结果与来源状态。

页面筛选和分页状态只保存在当前页面内存中。列表可刷新为新快照，详情可切换
当前投影与列表时点摘要，事件可独立刷新及分页。

## 工作台

**已实施。** 同一 Go 可执行文件挂载 `/workbench/`。GET 允许列表为
`/workbench/`、`/workbench/workbench.css`、`/workbench/workbench.js`。
JavaScript 以原生 ESM 加载。静态请求沿用 CSP、`no-store`、`nosniff` 和
`no-referrer`，拒绝查询串与请求体。工作台与 `/observe/` 并存。

在顶栏「认证」输入当前源站的用户 Bearer。凭证只留在页面内存。
工作台 API 专用前缀为 `/v1/collab/workbench`，服务端仅允许 `user` 角色，并校验空间所有权。
请求显式使用 `credentials: 'omit'` 并发送 `Authorization: Bearer`，
观察 cookie 继续用于独立观察入口。刷新整个页面需要重新认证。

工作台接入真实项目与概览、会话流、任务、成员、资料库元数据及启动审批。
消息和回复写入会话事件。用户响应的自由文本由服务端遮蔽 Bearer 形态和已知协作凭证，保留公开 ID 和摘要哈希。宿主投递、成员实时在线证明及产物字节下载仍未接通。
见[试用指南](../README.md#本地安装与-macos-工作台试用--local-install-and-macos-workbench-trial)。

**L1 离线验证。** `node --test --test-isolation=none web/workbench.test.mjs`
使用 mock fetch 核对前端状态。Go `./web` 测试核对挂载、静态防护及观察资源。

**L2 与浏览器真机未验证。** 真实 Codex、浏览器键盘和窄屏操作仍需独立验收。
