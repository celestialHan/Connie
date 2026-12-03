# 产品信息架构

本文只描述工作台与项目协作的产品信息架构，不覆盖观察页。目标结构由「工作台」和「项目详情页」两个页面组成，不再把全部状态都塞进单一页面；产品定位与前端设计见 [产品设计](product-design.md)、[工作台前端设计](ui-design.md)。

## 目标结构：两个页面

打开 Connie 后分为工作台与项目详情页两个页面：用户还没创建过项目时先到工作台兜底页，再创建或进入项目；进入某个项目后，左栏显示成员列表，右侧顶部提供「会话」「任务」和「设置」。

```mermaid
flowchart TB
  open["打开 Connie"]
  wb["工作台 /workbench/：兜底页"]
  detail["项目详情页"]

  open -->|"还没创建过项目"| wb
  open -->|"进入某个项目"| detail
  wb -->|"创建或进入项目"| detail

  subgraph collab["项目详情页核心结构"]
    members["左栏：成员列表"]
    pmo["右侧 Tab：会话"]
    tasks["右侧 Tab：任务"]
    settings["右侧 Tab：设置"]
  end

  detail --> members
  detail --> pmo
  detail --> tasks
  detail --> settings
```

- **项目工作台（`#/workbench`）**列出可访问的项目。点击项目进入「会话」，也可以直接创建项目。没有项目时显示空态。
- **创建后的首次对话**：项目创建后进入「会话」并自动唤醒 Router。会话打开约一秒后，显示一条欢迎消息，介绍 Router 如何帮用户拆任务、安排分工和跟进结果。用户可以立即输入消息，启动期间的消息在 Router 就绪后投递。
- **项目详情页**在当前源站下以 hash 路由中的项目区分，默认落到「会话」，任务与设置使用项目下的子路径。

## 项目详情页：页面骨架与导航

项目详情页由顶栏、左栏成员列表与右侧内容区组成。点击顶栏项目名，在按钮下方展开项目列表。创建项目、项目删除确认、成员改名、Worker 删除确认、窄屏成员列表、外观与帮助共用模态对话层（`#layer`）。

```mermaid
flowchart TB
  detail["项目详情页"]
  detail --> top["顶栏：Connie、单行项目选择器、帮助、窄屏导航"]
  detail --> leftCol["左栏：成员列表"]
  detail --> rightPane["右侧内容区"]

  projects["项目下拉列表"]
  subgraph layers["模态浮层"]
    createLayer["创建项目：输入项目名称，创建后进入会话"]
    deleteLayer["确认删除项目"]
    memberLayer["Router / Worker 改名，Worker 删除确认"]
    navLayer["窄屏浮层：小于 768px 承载左栏成员列表"]
    attachLayer["选择本机会话并接入项目"]
    helpLayer["帮助：当前源站、项目读取状态与能力边界"]
  end

  top -->|"项目切换"| projects
  projects -->|"创建项目"| createLayer
  top -->|"窄屏导航"| navLayer
  top -->|"帮助"| helpLayer

  leftCol --> router["上方 Router：所属 Agent"]
  leftCol --> worker["下方 Worker：Session 名称、在线状态、所属 Agent、所属用户"]
  worker -->|"接入已有会话"| attachLayer

  rightPane --> tabPmo["会话"]
  rightPane --> tabTasks["任务"]
  rightPane --> tabSettings["设置"]
  tabSettings -->|"删除项目"| deleteLayer
  leftCol -->|"成员改名 / 删除 Worker"| memberLayer
  navLayer -->|"成员改名 / 删除 Worker"| memberLayer
  memberLayer -->|"关闭后恢复窄屏列表"| navLayer
  deleteLayer -->|"删除成功"| workbench["项目工作台"]
```

- **项目选择器**：顶栏单行显示项目名，点击展开下拉列表。当前项目带选中标记，列表底部提供「创建项目」入口。源站地址显示在「帮助」中。
- **左栏成员列表**：上方显示 Router 名称及其使用的 Agent，悬停或键盘聚焦时显示「改名」。下方展示 Worker 会话。只有一位 Worker 用户时直接显示其会话。有多位用户时按「所属用户」分组，组可展开或收起，折叠状态保留在当前页内存中。会话行展示 Session 名称、在线状态圆点和所属 Agent 图标，悬停或键盘聚焦时在右侧显示「改名」「删除」。操作使用共用对话层，从窄屏成员列表进入时，关闭对话框后回到成员列表。选择 Router 或 Worker 打开对应会话，当前成员显示选中态。窄屏选择后关闭成员浮层，并把焦点移到会话标题。
- **右侧 Tab 切换**时清除当前条目并恢复目标视图的滚动位置。各会话首次打开时定位到底部，返回时恢复各自的草稿和滚动位置。「任务」和「设置」从顶部开始，返回「会话」时优先恢复离开前的成员。通过项目选择器进入新项目时打开 Router。
- **设置**提供「关联 IM」、Worker 启动审批、「修改项目名称」和「删除项目」。项目所有者可以选择 Server 已接入的渠道和机器人，绑定一个会话并设置授权成员。Router 或 Worker 会话启用始终批准时，这里按会话显示状态并提供「恢复逐次审批」。删除项目的确认弹窗显示当前项目名称，默认聚焦「取消」。删除成功后，从项目列表移除该项目并返回工作台（`#/workbench`）。
- **会话滚动**：会话记录在切换栏和消息输入框之间独立滚动。「Router 请求创建新的 Worker」审批卡按发起顺序嵌在会话中，后续状态更新显示在原卡片上。
- **任务**按「待执行」「进行中」「已结束」分栏展示。点击任务卡片打开右侧详情抽屉，关闭后回到看板原位置。
- **宽屏与窄屏**：宽屏下左栏与右侧内容区并排展示。左栏顶端显示「成员列表」和收起按钮，下方依次展示 Router 和 Worker。收起后在窄栏保留展开按钮。视口小于 768px 时，从顶栏打开成员列表浮层，任务看板可横向滚动。

## 项目详情页：路由策略

项目详情页不另设新的 URL 路径，工作台同页只绑定当前源站，通过 hash 保存项目、右侧 Tab、Worker 会话与任务条目，返回来源保存在当前浏览历史状态（`history.state`）中而不写入 URL。进入不同项目走各自独立的项目详情页路由（以 `#/p/{项目}` 隔离），切换项目时进入目标项目的默认「会话」，不能把上一个项目的标识、条目或返回来源带到下一个项目使用。刷新、前进、后退或打开深链均按 hash 还原对应项目的指定视图并重读服务端数据；带旧源站段、`/tab/...` 或查询参数的旧 hash 在校验通过后正规化到新形态；输入草稿、滚动位置与折叠状态只在当前页内存保留，重载不恢复草稿，也不重放已提交操作。

```mermaid
flowchart TB
  subgraph projIso["不同项目各自独立路由"]
    projA["项目 A 详情页：hash 含项目 A"]
    projB["项目 B 详情页：hash 含项目 B"]
    projA -->|"切换项目：进入目标项目默认 会话，不带入项目 A 标识、条目与返回来源"| projB
  end

  subgraph history["刷新、前进、后退与深链还原"]
    event["刷新、前进、后退或打开深链"] --> parse["按 hash 解析项目、右侧 Tab 与条目，并读取返回来源状态"]
    parse --> valid["项目有效（旧链接源站匹配）"]
    parse --> unavail["项目不可用、旧链接源站不匹配，或 hash 无效"]
    valid --> restore["还原该项目对应 Tab 或条目并重读服务端数据"]
    restore --> memOnly["草稿、滚动位置与折叠状态仅留当前页内存，不重放已提交操作"]
    restore --> partial["局部参数无效时回退到该项目 会话或任务"]
    unavail --> isolate["不跨源站跳同名项目，不复用旧项目标识"]
  end
```

```mermaid
flowchart LR
  pmo["会话"] -->|"切到任务"| tasks["任务"]
  tasks -->|"切到会话"| pmo
  pmo <-->|"切换 Tab"| settings["设置"]
  tasks <-->|"切换 Tab"| settings
  tasks -->|"进入条目"| taskItem["任务条目"]
  taskItem -->|"回到列表"| tasks
  pmo -->|"带来源进入任务条目"| taskFromPmo["来自「会话」的任务条目"]
  taskFromPmo -->|"按来源返回"| pmo
  taskFromPmo -->|"来源失效回退"| tasks
```

| 视图位置 | hash 形态 | 说明 |
| --- | --- | --- |
| Router 会话（默认） | `#/p/{项目}` | 进入项目默认落点；不同项目以项目段隔离 |
| Worker 会话 | `#/p/{项目}/w/{worker_id}` | 成员读取成功后，如目标不可用则返回 Router 并提示；读取失败时自动重试 |
| 任务 | `#/p/{项目}/tasks` | 切换到右侧「任务」Tab |
| 设置 | `#/p/{项目}/settings` | 切换到右侧「设置」Tab |
| 任务指定条目 | `#/p/{项目}/tasks/{任务}` | 定位当前项目内的具体任务条目 |
| 从「会话」进入任务条目 | `#/p/{项目}/tasks/{任务}`（`history.state` 保留来源） | URL 不携带来源。若从 Worker 会话打开，`history.state` 保存项目与来源 Worker，关闭详情时返回原会话，来源失效时返回任务列表 |
