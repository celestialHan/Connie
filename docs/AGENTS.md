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
    - **该写**：组件职责、任务与协作协议、HTTP 入口与回执语义、执行/取消/结算与协作恢复流程、自主会话协作、边界约束，以及受管本机部署与单二进制运行说明（可在架构层说明存储所有权）。
    - **不该写**：SQLite 表结构、列约束、索引、迁移与文件存储布局细节（见 [storage.md](technical-design/storage.md)）；主要技术决策的专门记录（见 [decisions.md](technical-design/decisions.md)）；产品页面结构或视觉样式（见 `product-design/`）；CR 日志规范正文（见 [code-review.md](engineering/code-review.md)）。
  - [technical-design/storage.md](technical-design/storage.md)（存储）
    - **该写**：两端数据归属，SQLite 表、列、约束、索引与事务，磁盘制品与受管实例文件存储，以及自主成员、CLI 会话绑定和本机协作库状态。
    - **不该写**：协作协议步骤、HTTP 接口语义、恢复流程或本机启停与运行说明（见 [architecture.md](technical-design/architecture.md)）；主要技术决策记录（见 [decisions.md](technical-design/decisions.md)）；产品信息架构或 UI 样式（见 `product-design/`）。
  - [technical-design/decisions.md](technical-design/decisions.md)（主要技术决策）
    - **该写**：已经确认的主要技术决策。
    - **不该写**：完整协议、HTTP 接口、恢复流程或运行说明（见 [architecture.md](technical-design/architecture.md)）；数据库表结构与文件存储细节（见 [storage.md](technical-design/storage.md)）。

`docs/` 根目录只保留 `AGENTS.md`。编码 Agent 的入口仍是仓库根目录的 [AGENTS.md](../AGENTS.md)。
