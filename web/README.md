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

打开回环工作台即读取 `local-user` 的项目和待审批项。请求显式使用
`credentials: 'omit'`。遇到 403 时页面提示检查 Server 监听地址和访问地址。
工作台 API 按 `user` 角色及空间所有权授权。非回环监听和显式 Bearer 请求
使用服务端原有鉴权。工作台拒绝观察 cookie，POST 要求 JSON 并校验随请求发送的 Origin。

创建项目 API 为 `POST /v1/collab/workbench/spaces`，提交 JSON `request_id` 和 `goal`，成功返回 `201` 和公开项目视图。Server 按所有者绑定唯一有效 Daemon，缺少绑定或绑定有歧义时返回 `409 not_ready`。

工作台接入真实项目与概览、会话流、任务、成员、资料库元数据及启动审批。
成员列表和详情以会话名为标题。会话流、任务和审批通过成员 ID 查找会话名。
完整 Worker ID 可在成员详情的事实表查看。
消息和回复写入会话事件。用户响应的自由文本由服务端遮蔽 Bearer 形态和已知协作凭证，保留公开 ID 和摘要哈希。宿主投递已接线，真实模型回执和成员实时在线证明待验，产物字节下载待接通。
见[试用指南](../README.md#安装--install)。

**L1 离线验证。** `node --test --test-isolation=none web/workbench.test.mjs`
使用 mock fetch 核对前端状态。Go `./web` 测试核对挂载、静态防护及观察资源。

**L2 与浏览器真机未验证。** 真实 Codex、浏览器键盘和窄屏操作仍需独立验收。

工作台可见时自动同步，正常间隔为 2 秒，读取失败时退避至最多 15 秒。各视图均无手动刷新按钮，启动审批卡提供「回查状态」。

工作台的会话流按 `delivery_id` 关联消息、回复及宿主投递状态。过期审批票据优先显示「已过期」并禁用批准和拒绝，历史启动证据仍可提示核对。

受管入口的 `/workbench/host.json` 提供顶栏宿主模式。模拟实例显示「Mock 模拟」。

工作台成员列表显示会话名、模式和活动状态。点击成员可查完整 ID、挂载状态和最近 CLI 交互。自主任务的详情展示会话自报依据。字段通过工作台 API 白名单读取，并以 DOM 文本节点渲染。
