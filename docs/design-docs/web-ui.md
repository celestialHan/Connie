# 工作台前端设计：按项目查看协作、处理授权与取回产物

## 摘要与文档状态

工作台要让人把协作进度、待决定事项和产物对应起来。已拍板采用按 Server 分组的项目入口、三 Tab 和 Router 双子视图；建议延续同源单页静态架构。收益是保留项目上下文，代价是必须补齐用户态读取与浏览器认证边界，不能直接复用 Router 的权限。

- **已实施。** 同源 `/workbench/` 挂载 W1–W3 工作台，接入 `/v1/collab/workbench` 专用用户态 API。
  `/observe/` 继续提供独立的只读入口。原型用于核对交互，产品数据来自协作 Server。
- **L1 离线验证。** Node 通过 mock fetch 验证路由、状态、请求隔离和审批逻辑。
  Go 组件测试验证静态资源和 W-A 用户接口。见[质量规范](../testing/README.md)。
- **L2 与浏览器真机未验证。** 真实 Codex 轮次、浏览器键盘和移动设备体验仍须验收。

## 业务对象与前端边界

同源 Server 是数据和授权边界。项目对应一个协作空间，`project_id = space_id`。
项目选择器只列当前源站，路由用 `location.origin` 标识该组。任务属于空间，产物标识在任务内唯一，
资料库深链携带任务与产物 ID，兼容项目内唯一的单产物 ID。原生会话标识不用于项目定位。

浏览器专用命名空间仅允许 `user` 角色，目标空间按 owner 校验。浏览器直接请求当前源站，
使用 `credentials: 'omit'`。服务端对由回环监听器接收、使用回环 Host 且省略 Authorization 的
工作台请求注入 `local-user`。URL 不承载凭证、正文或审批秘密。草稿、阅读位置、展开状态和待回查提交只保存在当前页面。
服务端保存业务事实。工作台不使用观察 cookie 或 Router/Worker 凭证。用户响应的目标、摘要、提问、指令、理由和正文由服务端脱敏。服务端遮蔽不区分大小写的 Bearer 形态，并用候选串的 SHA-256 摘要核对已签发或已登记凭证，保留公开 ID、绑定摘要和产物哈希。原角色 API 继续服务 CLI 和 Daemon。

## 组件边界与布局

信息架构图见[产品设计](../PRODUCT_DESIGN.md)。最新布局取消旧右侧目标/产物抽屉及顶栏重复入口。

| 组件 | 职责与边界 |
| --- | --- |
| 顶栏项目切换 | 左上按 Server 分组；无全局导航，不提供未经实现的机器发现。切换后重建当前项目数据范围，不能串用同名 ID。右侧保留帮助。 |
| 左栏三 Tab | 固定 `Router 视角` / `成员` / `资料库`，约 232px。角标只能来自真实数据；未知数量不显示为 0，空项目不伪造 Router 状态点。 |
| 会话流 | Router 默认子视图，主标题「Router 会话流」。展示消息、结论、产物引用、审批卡与可折叠过程/证据。发送后以已保存的服务端事件刷新，空会话无输入条。 |
| 任务列表/详情 | Router 的「任务」子视图，主标题「项目任务」。卡片展示标题、状态、摘要、待决定提示与关联产物；无聊天输入条。宽屏主从布局，窄屏列表到详情并可返回。 |
| 审批卡 | 展示服务端请求绑定与期限，明确批准/拒绝。提交状态与业务审批状态分开；所有待确认授权含 `worker spawn` 均须走真实服务端契约。 |
| 成员列表/只读动态 | 宽屏列表约 260–280px 加详情；窄屏列表到详情。标明「工作动态 · 只读」，无发送框。成员以会话名为标题，长名称单行省略，状态徽章保持单行。在线、离线、未知使用文字与不同图形。 |
| 资料库列表/详情 | 展示产物元数据、关联任务和发布状态，保留会话流或任务来源。正文和下载未接通。 |
| 帮助 | 解释当前连接、权限与功能边界；产品不照搬原型免责声明或伪装已上线。关闭或 Escape 后焦点回到触发按钮。 |
| 窄屏覆盖层 | 小于 768px 时左栏由汉堡按钮呼出；导航、项目菜单和帮助一次只开一层。选 Tab 后收起；Escape/遮罩关闭，焦点回触发点。 |

顶栏高 52px；约 314–320px 宽时不换行，项目名与 Server 副标题单行省略，其容器允许收缩，帮助与汉堡按钮不收缩。200% 缩放和窄屏保持正文可读、长 ID 可断行、触控目标至少 44px；不挤成三栏。键盘焦点可见，模态层约束焦点并使背景不可交互。深色主题后置，不宣称已交付。

## 视图状态机与 hash 路由

路由状态由 `(serverId, projectId, tab, view, item, from, fromItem)` 构成。`tab=router|members|library` 是状态枚举，在 hash 中编码为 `/tab/{tab}` 路径段；以下花括号为真实身份的占位符，不是示例数据。

| 视图状态 | hash |
| --- | --- |
| 默认会话流 | `#/s/{serverId}/p/{projectId}/tab/router` |
| 任务列表 | `#/s/{serverId}/p/{projectId}/tab/router?view=tasks` |
| 任务详情 | `#/s/{serverId}/p/{projectId}/tab/router?view=tasks&item={taskId}` |
| 成员详情 | `#/s/{serverId}/p/{projectId}/tab/members?item={memberId}` |
| 资料库详情 | `#/s/{serverId}/p/{projectId}/tab/library?item={artifactId}` |
| 会话流进入产物 | `#/s/{serverId}/p/{projectId}/tab/library?item={artifactId}&from=router` |
| 任务详情进入产物 | `#/s/{serverId}/p/{projectId}/tab/library?item={artifactId}&from=router-tasks&fromItem={taskId}` |

成员和资料库省略 `item` 即为列表。无 hash 时只能选择真实可访问的默认项目；没有可用项目则展示未连接或空态，不能复制原型“首个预置项目”的逻辑。

| 事件 | 状态转移与约束 |
| --- | --- |
| 选择项目 | 进入该项目默认会话流；取消或忽略旧上下文在途响应。草稿、滚动和筛选按 Server/项目/视图/条目隔离。 |
| 切 Tab / Router 子视图 | 只改变当前项目内视图；Router 固定「会话流 / 任务」，默认会话流。空项目也保留双子视图。 |
| 点击任务或成员 | 进入当前项目内对应详情；返回列表清除 `item`，保留项目。 |
| 点击产物 / 返回 | `from=router` 返回会话流；`from=router-tasks` 携带合法 `fromItem` 返回原任务，原任务失效则回任务列表；来源缺失或非法则返回资料库列表。 |
| 刷新 / 前进 / 后退 / 深链 | 根据 hash 还原视图并重新读取授权数据；不重放发送或审批。内存草稿刷新丢失，业务状态从 Server 恢复。 |
| 非法参数 | `tab` 缺省或非法时在已确认项目内提示并回 Router；`view` 只在 Router 解析，唯一显式合法值为 `tasks`，其余回会话流并对非法值提示。非法 `item` 局部提示并提供对应列表返回。 |

`item` 按 Tab 分别解析为任务、成员、产物；`from`/`fromItem` 仅用于资料库返回导航，不授予读取权限。所有 ID 必须在当前 Server 和项目对应的真实空间内校验；未知 Server/项目停在不可用状态，不跳另一 Server 的同名项目。

旧 `/session/` 与 `?drawer=` 没有可验证的兼容映射。无效地址提示重新选择项目。
前端在已确认项目中接受旧任务深链的 `?goal=` 并规范化为 `?view=tasks&item=`。
阅读位置和展开状态只保存在当前页面内存。

## 数据流与真实审批

以下为已实施的浏览器到 Server 数据流。Daemon 和 Worker 分支的真实 Codex 行为见 L2 验收范围。

```mermaid
flowchart LR
  U["用户操作"] --> B["浏览器工作台：用户态身份"]
  B --> R["用户态读取与事件写入"]
  R --> S["Server：验权、绑定与事实状态"]
  B --> A["审批卡：GET /v1/collab/workbench/approvals"]
  A --> S
  B --> P["批准/拒绝：POST /v1/collab/workbench/approvals/{spawn_id}"]
  P --> S
  S --> V["服务端审批状态与读取结果"]
  V --> B
  S --> D["仅批准后：审批票据经控制通道到 Daemon"]
  D --> W["核验启动资格后启动显性 Worker"]
  B --- N["无前端本地批准成功；审批通过不等于已启动"]
```

审批卡先通过用户态 `GET /v1/collab/workbench/approvals` 展示指定用户可决定的请求，包括空间、角色、目录、工具、原因、期限和绑定内容。点击按钮才向 `POST /v1/collab/workbench/approvals/{spawn_id}` 提交 `{request_id, decision: approve 或 reject, binding_hash}`。绑定取自服务端，不通过改字段扩大原申请范围。原型的“输入批准不会形成真实授权”在产品中升级为真实按钮调用；输入文本仍不能直接消除待决定卡。

服务端审批状态按任务书为 `pending → approved | rejected | expired`；页面的加载中、提交中、结果未知只是请求状态。成功保存决定后按服务端结果展示；必要时重读列表，列表中消失不等于已批准。网络超时保留“提交结果未知”，不得本地变为 `approved` 或 `expired`。重复提交遵守原 `request_id` 的幂等规则；409 冲突先核对现态，不能自动反向决定；410 按服务端过期结果呈现。不得自动同意、默认选中同意或在刷新后重放决定。

`launch_state` 与审批分开：获准、认领、已启动、启动失败、结果未知不能互相替代。`approval_ticket` 仅经 Daemon 控制通道传递，不交给页面。一般待确认项通过独立回复接口写事件，不使用 spawn 审批。已批准的申请可从会话中的 spawn 事件回查。
用户态审批列表只返回待处理申请，完整历史仍缺少列表端点，拒绝结果可在当前页面会话内回查。

## 用户态接口映射

以下路径已接通，`S` 代表 `/v1/collab/workbench/spaces/{space_id}`。Server 先核验 `user` 角色，再按 owner 鉴权。凭证有效的用户查询本人集合时可得到真实空列表。

| 页面 / 操作 | 用户态接口 | 页面证据范围 |
| --- | --- | --- |
| 项目与概览 | `GET /v1/collab/workbench/spaces`、`GET S` | 当前源站、真实空间与任务摘要 |
| 会话流 | `GET S/log?after=0` | 公开事件字段，浏览器刷新重读 |
| 消息与待确认回复 | `POST S/messages`、`POST S/inbox/:item/replies` | 幂等保存事件。自主成员 ACK 用户回复后，会话流显示「成员已确认接收」 |
| 任务列表与详情 | `GET S/tasks`、`GET S/tasks/:task` | 状态、结果摘要及产物引用 |
| 成员与动态 | `GET S/workers`、`GET S/log` | 挂载状态、可关联只读事件，实时活动证据缺失时为未知 |
| 资料库 | `GET S/artifacts` | 元数据与发布状态，下载禁用 |
| 启动审批 | `GET /v1/collab/workbench/approvals`、`POST /v1/collab/workbench/approvals/:spawn` | 待办、绑定摘要、明确决定与幂等重试 |
| 启动结果 | `GET S/spawns/:spawn` | `publicSpawn` 中的独立启动状态 |

## 诚实的数据态、错误与降级

| 条件 | 页面含义与行动 |
| --- | --- |
| 服务未接通 | 明示具体来源或功能未接通；不以示例数据冒充已连接 Server。原型预置数据不迁入产品。 |
| 已授权读取成功且为空 | 展示真实空态；区分无任务、无成员、无产物与未接通。 |
| 加载或刷新失败 | 显示局部错误与重试入口；旧数据若保留，标明最近读取时间和未刷新，不当成实时状态。 |
| 403 | 协作任务书将缺失、过期、错用或越权凭据统一为 403。显示访问被拒绝并提示检查源站和回环监听。 |
| 404 / 非法路由 | 当前条目不可用并提供本项目返回入口；不跨 Server 猜测替代对象。 |
| 409 / 410 / 503 | 分别呈现冲突需核对、服务端确认的审批过期、服务不可用；不能隐藏为已批准。 |
| 网络超时 | 请求结果未知；服务端审批是否过期另查，不以客户端计时替代。 |
| 在线 / 离线 / 未知 | 在线有依据；离线不等于执行失败；未知不代表失败，也不等于离线。文字与实心/空心/未知图形共同表达，禁止共用红色。 |
| 待决定 / 已受理 / 执行终态 | 待决定不是错误；受理不是完成，取消请求不是已取消，只有匹配服务端证据才展示终态。 |
| 产物存在但未核验 | 展示核验状态及证据范围；存在记录不等于字节可下载，作者自述不等于独立复核。 |

## 视觉 Token：暖纸工作台 · 松柏强调

以下值采用高保真视觉规范第 2 章；未知色明确为 `#7A5C12` 与浅底 `#F5F0E3`，不沿用原型将未知误写为离线色的值。Token 表保留完整体系，布局按第 9、9.7 章覆盖旧抽屉布局；保留阴影 Token 不表示恢复旧抽屉。

| Token | 官方值 | 用途 |
| --- | --- | --- |
| `--bg-canvas` | `#F2F1EC` | 画布 |
| `--bg-sidebar` | `#EBEAE4` | 左栏 |
| `--bg-topbar` | `#FBFBF8` | 顶栏 |
| `--bg-surface` | `#FFFEFB` | 卡片 |
| `--bg-surface-raised` | `#FFFFFF` | 浮层、输入条 |
| `--bg-inset` | `#F6F5F0` | 内嵌信息槽 |
| `--bg-pending` | `#F8F1E3` | 待决定底 |
| `--bg-accent-soft` | `#E7F1EF` | 选中底 |
| `--bg-overlay` | `rgba(28, 25, 23, 0.28)` | 遮罩 |
| `--border-hairline` | `rgba(28, 25, 23, 0.10)` | 装饰性分隔 |
| `--border-hairline-strong` | `rgba(28, 25, 23, 0.16)` | 卡片外沿 |
| `--border-control` | `#6B6560` | 关键控件边界 |
| `--ink-1` | `#1C1917` | 主文、标题 |
| `--ink-2` | `#44403C` | 次级正文 |
| `--ink-3` | `#57534E` | 元信息 |
| `--ink-4` | `#6B6560` | 辅助文字、占位 |
| `--accent` | `#1B5852` | 主按钮、选中、链接 |
| `--accent-hover` | `#164A45` | 主按钮悬停 |
| `--accent-soft` | `#E7F1EF` | 浅强调底 |
| `--status-online` | `#0F6B45` | 在线 |
| `--status-online-bg` | `#E7F5EE` | 在线浅底 |
| `--status-offline` | `#57534E` | 离线，空心点 |
| `--status-unknown` | `#7A5C12` | 未知 |
| `--status-unknown-bg` | `#F5F0E3` | 未知浅底 |
| `--status-pending` | `#8A5A10` | 待决定文字与图标 |
| `--status-pending-border` | `#8A5A10` | 待决定行动边框 |
| `--status-danger` | `#B42318` | 不可逆或破坏性操作说明 |
| `--status-danger-bg` | `#F9E8E6` | 危险浅底 |
| `--focus-ring` | `#1B5852` | `2px solid`，offset `2px` |
| `--radius-sm` | `4px` | 小标记 |
| `--radius-md` | `8px` | 按钮、输入、列表行 |
| `--radius-lg` | `12px` | 内容卡片 |
| `--radius-xl` | `16px` | 下拉、帮助、浮动输入条 |
| `--shadow-card` | `0 1px 2px rgba(28,25,23,0.05), 0 1px 1px rgba(28,25,23,0.04)` | 微阴影 |
| `--shadow-float` | `0 8px 28px rgba(28,25,23,0.12), 0 2px 8px rgba(28,25,23,0.06)` | 浮层 |
| `--shadow-drawer` | `-12px 0 32px rgba(28,25,23,0.10)` | 原规范覆盖面板阴影，不定义新抽屉 |
| `--highlight-inset` | `inset 0 1px 0 rgba(255,254,251,0.8)` | 卡片微弱上沿 |
| `--font-sans` | `"PingFang SC", "Hiragino Sans GB", "Noto Sans CJK SC", "Noto Sans SC", "Microsoft YaHei", "Source Han Sans SC", system-ui, -apple-system, "Segoe UI", sans-serif` | 系统中文黑体栈 |
| `--font-mono` | `ui-monospace, "SF Mono", SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace` | ID、代码 |

正文与持续阅读文字实际底色对比至少 4.5:1，关键控件边界至少 3:1；装饰性发丝线不能作为可点击的唯一边界。禁止默认蓝紫皮肤、发光玻璃、装饰性仪表盘墙；零外部 CDN、字体与图标库。

字阶采用元信息 11/16/500、辅助 12/18/400、紧凑正文 13/20/400、正文 14/23/400、正文强调 14/23/600、分区标题 16/24/600、主标题 18/26/600（字号/行高 px/字重）；对应字距依次为 0.02em、0.01em、0、0、0、-0.01em、-0.015em。主线最大阅读宽度 44rem；4px 基网格，常用间距 8/12/16/24/32px，卡片内边距 16px。时间和计数用等宽数字。

UI 图标使用内联 SVG：`viewBox="0 0 24 24"`、`fill="none"`、`stroke="currentColor"`、`stroke-width="1.5"`、圆头圆角；尺寸 16/18/20px。Router 使用专属节点图标；不以 emoji、字符或外部图标字体代替。8px 在线实心状态点为明确例外。装饰图标隐藏于辅助技术，无文字按钮须有可访问名称。

## 动效解释状态变化

只过渡 `transform`、`opacity` 与颜色（背景、边框、文字）。不动画宽高、位置布局属性或阴影，不使用无限闪光、循环脉冲或多次回弹。新操作即时接管，可打断旧动画；不强制把正在上翻阅读的用户滚到底部。

| 建议 Token | 建议起点，须实测 |
| --- | --- |
| `--ease-out` | `cubic-bezier(0.22, 1, 0.36, 1)` |
| `--ease-in` | `cubic-bezier(0.4, 0, 1, 1)` |
| `--duration-sm` | `120ms`，悬停、按下、颜色 |
| `--duration-md` | `180ms`，内容与双子视图切换 |
| `--duration-lg` | `220ms`，下拉、覆盖层；上限建议 240ms |

展开过程/证据时高度即时变化，只让内部内容淡入和轻移；项目下拉与窄屏层打开/关闭解释来源与去向。消息入场仅用于真实新增消息，不能通过动画制造后端回应。上述数值不是 Apple 官方标准，也不是已测性能结论，须在目标设备上实测调整。

`prefers-reduced-motion: reduce` 下取消动画、过渡和 smooth 滚动；位移、缩放、旋转、颜色和遮罩均瞬时切换，功能与焦点管理不依赖动画完成事件。尚未进行浏览器或设备验证。

## 维护与后续确认

信息架构、视觉与状态原则变化时同步[产品设计](../PRODUCT_DESIGN.md)、[设计索引](index.md)及[技术债](../exec-plans/tech-debt-tracker.md)。接口与权限决定须和[Router 与本地协同基线](router-local-collab.md)共同维护，禁止前后端各自发明协议。来源取舍见[来源矩阵](source-map.md)。

本轮同步试用指南、入口说明、设计总纲、接口用例、测试和技术债。
观察契约、Go 协作权限与本地宿主行为沿用 W-A。浏览器真实交互、设备可访问性、
真实 Codex 及后续投递继续按验收证据更新。历史归档计划保留原记录。
