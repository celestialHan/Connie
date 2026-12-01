# 产品信息架构

本文只描述工作台与项目协作的产品信息架构，不覆盖观察页。目标结构由「工作台」和「项目详情页」两个页面组成，不再把全部状态都塞进单一页面；产品定位与前端设计见 [产品设计](product-design.md)、[工作台前端设计](ui-design.md)。

## 目标结构：两个页面

打开 Connie 后分为工作台与项目详情页两个页面：用户还没创建过项目时先到工作台兜底页，再创建或进入项目；进入某个项目后，由项目详情页承接该项目里的左栏成员列表，以及右侧顶部的「PMO对话」与「任务视图」两个 Tab。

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
    pmo["右侧 Tab：PMO对话"]
    tasks["右侧 Tab：任务视图"]
  end

  detail --> members
  detail --> pmo
  detail --> tasks
```

- **工作台（`/workbench/`）**：兜底页，用户还没创建过项目时先到这里，通过「选择项目」或「创建项目」进入项目；已有项目时也可在顶栏「按源站选择项目」浮层中点击「创建项目」新建项目。
- **项目详情页**：进入某个项目后的协作页面，左侧展示成员列表，右侧通过「PMO对话」和「任务视图」两个 Tab 切换；不另设新的 URL 路径，不同项目通过 hash 路由中的源站与项目段区分。

## 项目详情页：页面骨架与导航

进入项目后，项目详情页由顶栏、左栏成员列表与右侧双 Tab 内容区组成。顶栏沿用项目切换、帮助与窄屏导航；所有模态浮层共用单一对话层（`#layer`），一次只打开一层，包括「按源站选择项目」「创建项目」（`mode=create`）、窄屏成员列表、外观与帮助。左栏固定展示当前项目的成员列表，右侧顶部仅设「PMO对话」与「任务视图」两个 Tab。

```mermaid
flowchart TB
  detail["项目详情页"]
  detail --> top["顶栏：Connie、项目切换与当前主机、帮助、窄屏导航"]
  detail --> leftCol["左栏：成员列表"]
  detail --> rightPane["右侧内容区：顶部双 Tab 切换"]

  subgraph layers["单一模态浮层：一次仅开一层"]
    projLayer["按源站选择项目：仅列当前源站项目，含创建项目入口"]
    createLayer["创建项目：复用单一对话层提交项目目标，创建后进入 PMO对话"]
    navLayer["窄屏浮层：小于 768px 承载左栏成员列表"]
    helpLayer["帮助：当前源站、项目读取状态与能力边界"]
  end

  top -->|"项目切换"| projLayer
  projLayer -->|"创建项目"| createLayer
  top -->|"窄屏导航"| navLayer
  top -->|"帮助"| helpLayer

  subgraph memberInfo["成员列表核心信息"]
    mSession["接入的 Session 名称"]
    mStatus["在线状态"]
    mAgent["所属 Agent"]
    mUser["所属用户"]
  end

  leftCol --> mSession
  leftCol --> mStatus
  leftCol --> mAgent
  leftCol --> mUser

  rightPane --> tabPmo["PMO对话"]
  rightPane --> tabTasks["任务视图"]
```

- **左栏成员列表**：展示当前项目成员的核心信息，包括接入的 Session 名称、在线状态、所属 Agent、所属用户。成员列表按「所属用户」分组，组可展开/收起；Session 名称是组内行的主信息，在线状态以圆点展示，所属 Agent 以图标展示。折叠状态只在当前页内存保留。
- **右侧双 Tab 与切换**：右侧顶部仅设「PMO对话」和「任务视图」两个 Tab；跨 Tab 切换时清除当前条目，若当前页内存中已有目标视图的滚动位置则优先恢复，否则落到目标视图默认位置（「PMO对话」为会话流底部，「任务视图」为列表顶部）；再次点击当前已打开的 Tab 时才回到该 Tab 默认位置；通过项目切换进入新项目时，默认进入目标项目的「PMO对话」。
- **宽屏与窄屏**：宽屏下左栏成员列表与右侧内容区并排展示；视口小于 768px 时，左栏成员列表通过顶栏窄屏导航在浮层中展开，避免与右侧内容区同屏挤压，任务视图内的列表与条目详情也不再同屏并排。

## 项目详情页：路由策略

项目详情页不另设新的 URL 路径，通过 hash 保存当前源站、项目、右侧 Tab、任务条目与返回来源。进入不同项目走各自独立的项目详情页路由（以 `#/s/{源站}/p/{项目}` 隔离），切换项目时进入目标项目的默认「PMO对话」，不能把上一个项目的标识、条目或返回来源带到下一个项目使用。刷新、前进、后退或打开深链均按 hash 还原对应项目的指定视图并重读服务端数据；输入草稿、滚动位置与折叠状态只在当前页内存保留，重载不恢复草稿，也不重放已提交操作。

```mermaid
flowchart TB
  subgraph projIso["不同项目各自独立路由"]
    projA["项目 A 详情页：hash 含源站与项目 A"]
    projB["项目 B 详情页：hash 含源站与项目 B"]
    projA -->|"切换项目：进入目标项目默认 PMO对话，不带入项目 A 标识、条目与返回来源"| projB
  end

  subgraph history["刷新、前进、后退与深链还原"]
    event["刷新、前进、后退或打开深链"] --> parse["按 hash 解析源站、项目、右侧 Tab、条目与返回来源"]
    parse --> valid["源站与项目有效"]
    parse --> unavail["源站或项目不可用，或 hash 无效"]
    valid --> restore["还原该项目对应 Tab 或条目并重读服务端数据"]
    restore --> memOnly["草稿、滚动位置与折叠状态仅留当前页内存，不重放已提交操作"]
    restore --> partial["局部参数无效时回退到该项目 PMO对话或任务视图"]
    unavail --> isolate["不跨源站跳同名项目，不复用旧项目标识"]
  end
```

```mermaid
flowchart LR
  pmo["PMO对话"] -->|"切到任务视图"| tasks["任务视图"]
  tasks -->|"切到 PMO对话"| pmo
  tasks -->|"进入条目"| taskItem["任务视图条目"]
  taskItem -->|"回到列表"| tasks
  pmo -->|"带来源进入任务条目"| taskFromPmo["来自 PMO对话 的任务条目"]
  taskFromPmo -->|"按来源返回"| pmo
  taskFromPmo -->|"来源失效回退"| tasks
```

| 视图位置 | hash 形态 | 说明 |
| --- | --- | --- |
| PMO对话（默认） | `#/s/{源站}/p/{项目}/tab/pmo` | 进入项目默认落点；不同项目以源站与项目段隔离 |
| 任务视图 | `#/s/{源站}/p/{项目}/tab/tasks` | 切换到右侧「任务视图」Tab |
| 任务视图指定条目 | `#/s/{源站}/p/{项目}/tab/tasks?item={任务}` | 定位当前项目内的具体任务条目 |
| 从 PMO对话 进入任务条目 | `#/s/{源站}/p/{项目}/tab/tasks?item={任务}&from=pmo` | 保留同项目返回来源；切换项目或切 Tab 时清除 |
