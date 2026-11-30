# Connie 文档

- `engineering/` 收录研发规范，见[代码审查规范](engineering/code-review.md)。
  - [engineering/code-review.md](engineering/code-review.md)（代码审查规范）
    - **该写**：面向代码审查 Agent 的入口与核对要求，以及已确认需在 CR 中执行的研发规范（目前仅收录日志规范）。
    - **不该写**：产品信息架构或页面结构、视觉 Token 与动效、协作协议与 HTTP 流程、存储表结构；也不在此另编一套文档阅读索引。
- `product-design/` 收录产品交互设计，见[产品设计](product-design/product-design.md)、[产品信息架构](product-design/information-architecture.md)与[工作台设计](product-design/ui-design.md)。
  - [product-design/product-design.md](product-design/product-design.md)（产品设计）
    - **该写**：产品定位、产品形态、产品设计原则、交互设计原则、已确认的功能设计，以及指向详细设计的入口。
    - **不该写**：工作台与项目详情页的页面骨架、导航及 hash 路由（见 [information-architecture.md](product-design/information-architecture.md)）；视觉原则、Token、字阶、图标与动效（见 [ui-design.md](product-design/ui-design.md)）；组件职责、协作协议、HTTP、存储或技术决策（见 `technical-design/`）。
  - [product-design/information-architecture.md](product-design/information-architecture.md)（产品信息架构）
    - **该写**：工作台与项目详情页的信息架构，包括两页结构、页面骨架与导航、视图组成，以及项目详情页的 hash 路由、项目隔离与还原规则。
    - **不该写**：观察页结构；产品定位、原则与功能基线（见 [product-design.md](product-design/product-design.md)）；视觉 Token、样式与动效规范（见 [ui-design.md](product-design/ui-design.md)）；接口协议、权限实现或存储（见 `technical-design/`）。
  - [product-design/ui-design.md](product-design/ui-design.md)（工作台前端设计）
    - **该写**：工作台前端的视觉原则、视觉 Token、排版与图标规则、动效规则，以及该文档已有的维护指针。
    - **不该写**：页面信息架构、导航与 hash 路由（见 [information-architecture.md](product-design/information-architecture.md)）；产品定位与功能设计（见 [product-design.md](product-design/product-design.md)）；接口、权限或协议细节（见 `technical-design/`）。
- `technical-design/` 收录技术设计，主要技术决策记在 [decisions.md](technical-design/decisions.md)。见[技术设计目录](technical-design/AGENTS.md)。
  - [technical-design/AGENTS.md](technical-design/AGENTS.md)（技术设计目录）
    - **该写**：`technical-design/` 目录的阅读入口与现有文档索引。
    - **不该写**：架构、存储或技术决策正文，也不在此增加尚未落地的文档条目。
  - [technical-design/architecture.md](technical-design/architecture.md)（架构）
    - **该写**：分组件架构图与跨组件核心业务流程图，涵盖冷启动与健康接管、空间创建唤醒与 Router 启动、受控 Worker 审批启动、受控任务派发执行取消结算、已有会话自主协作、跨端重启与状态对账恢复、F1 任务信封模拟派发。
    - **不该写**：Server 模块内部设计、HTTP 路由与状态机细节（见 [server.md](technical-design/server.md)）；CLI 命令入口、参数与角色分流细节（见 [cli.md](technical-design/cli.md)）；Daemon 模块内部设计、本机启停门禁与控制通道细节（见 [daemon.md](technical-design/daemon.md)）；SQLite 表结构、列约束、索引与文件存储细节（见 [storage.md](technical-design/storage.md)）；主要技术决策（见 [decisions.md](technical-design/decisions.md)）；产品页面结构或视觉样式（见 `product-design/`）；CR 日志规范正文（见 [code-review.md](engineering/code-review.md)）。
  - [technical-design/cli.md](technical-design/cli.md)（CLI 模块设计）
    - **该写**：单二进制 `connie` 的命令入口与分发模型、标志解析差异、输出格式与退出码、环境变量、角色分流与路由规则（本地会话绑定 vs 直连 HTTP）、CLI 侧脱敏与制品安全拦截、当前保留的子命令清单，以及隐藏内部诊断、仅测试覆盖与兼容入口边界。
    - **不该写**：架构总图与跨组件流程图（见 [architecture.md](technical-design/architecture.md)）；受管生命周期门禁实现、Unix Socket 控制协议、Daemon 主循环与 Codex 宿主运行时（见 [daemon.md](technical-design/daemon.md)）；Server 协议与 HTTP 状态机细节（见 [server.md](technical-design/server.md)）；SQLite 表结构与文件字段定义（见 [storage.md](technical-design/storage.md)）；主要技术决策（见 [decisions.md](technical-design/decisions.md)）；产品页面结构或视觉样式（见 `product-design/`）；CR 日志规范正文（见 [code-review.md](engineering/code-review.md)）。
  - [technical-design/daemon.md](technical-design/daemon.md)（Daemon 与宿主模块设计）
    - **该写**：`$CONNIE_HOME` 私有文件边界、受管实例启停门禁与诊断实现、Unix Socket 控制通道、Daemon 扫描、恢复与投递主循环、自主会话在 Daemon 侧的桥接及 Codex 宿主适配。
    - **不该写**：架构总图与跨组件流程图（见 [architecture.md](technical-design/architecture.md)）；CLI 命令入口、参数、退出码与角色分流（见 [cli.md](technical-design/cli.md)）；Server 协议与 HTTP 状态机细节（见 [server.md](technical-design/server.md)）；存储表结构（见 [storage.md](technical-design/storage.md)）；产品页面结构或视觉样式（见 `product-design/`）；CR 日志规范正文（见 [code-review.md](engineering/code-review.md)）。
  - [technical-design/server.md](technical-design/server.md)（Server 模块设计）
    - **该写**：受管启动门禁、HTTP 路由分层、`/v1/collab` 与 `/v1/collab/workbench` 的状态机与凭据鉴权、F1 任务信封与模拟入口、只读观察页（`/observe/v1`）及飞书回调校验库方法。
    - **不该写**：架构总图与跨组件流程图（见 [architecture.md](technical-design/architecture.md)）；CLI 命令入口与标志清单（见 [cli.md](technical-design/cli.md)）；Daemon 与宿主细节（见 [daemon.md](technical-design/daemon.md)）；存储表结构（见 [storage.md](technical-design/storage.md)）；产品页面结构或视觉样式（见 `product-design/`）；CR 日志规范正文（见 [code-review.md](engineering/code-review.md)）。
  - [technical-design/storage.md](technical-design/storage.md)（存储）
    - **该写**：两端数据库与本机文件的数据归属、实体定义与实体关系图、存储选型、SQLite 表、列、约束、索引与事务，以及磁盘制品、受管实例文件、自主成员、CLI 会话绑定与本机协作库状态。
    - **不该写**：协作协议、HTTP 接口与 Server 状态机（见 [server.md](technical-design/server.md)）；CLI 命令入口、参数与角色分流（见 [cli.md](technical-design/cli.md)）；本机启停、运行与 Daemon 恢复细节（见 [daemon.md](technical-design/daemon.md)）；跨端对账恢复流程（见 [architecture.md](technical-design/architecture.md)）；主要技术决策记录（见 [decisions.md](technical-design/decisions.md)）；产品信息架构或 UI 样式（见 `product-design/`）。
  - [technical-design/decisions.md](technical-design/decisions.md)（主要技术决策）
    - **该写**：当前实现遵循的主要技术决策。
    - **不该写**：协作协议、HTTP 接口与 Server 状态机（见 [server.md](technical-design/server.md)）；CLI 命令手册与参数细节（见 [cli.md](technical-design/cli.md)）；本机启停、运行与 Daemon 恢复细节（见 [daemon.md](technical-design/daemon.md)）；跨端对账恢复流程（见 [architecture.md](technical-design/architecture.md)）；数据库表结构与文件存储细节（见 [storage.md](technical-design/storage.md)）。

`docs/` 根目录只保留 `AGENTS.md`。编码 Agent 的入口仍是仓库根目录的 [AGENTS.md](../AGENTS.md)。
