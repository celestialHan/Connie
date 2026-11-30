# Connie 产品设计

## 产品定位

Connie 是面向个人和团队的多 Agent 协作产品。个人可在本地部署 Server 管理本机多个 Agent，团队可部署共享 Server 协同不同成员的 Agent。Connie 负责任务派发、授权审批、执行证据与结果汇总，实际执行交给 Codex、Claude Code 等工具。

## 产品形态

以本地工作台 `/workbench/` 为主入口：左上按 Server 分组切换项目；左栏固定三个视图——`Router 视角`（默认「会话流」+「任务」）、`成员`、`资料库`。只读观察页 `/observe/` 与工作台同源并存。

## 产品设计原则

1. **简洁**：保持结构清晰与概念克制，不堆砌多余入口和复杂配置。
2. **优化管理用户的注意力，用户不感知执行细节**：屏蔽底层执行噪音与中间过程，让用户只关注目标、结果与必要决策。

## 交互设计原则

工作台各视图不提供手动「刷新」按钮；会话、任务、成员与审批状态一律由后台自动轮询实时同步，且轮询刷新不得打断用户正在输入的草稿、焦点与滚动位置。

## 功能设计

1. Router 新创建 Worker 需要经过用户审批，并且 Router 创建的 Worker 用户无法在本机 code agent 看到，默认后台执行。
2. 用户可以把已有的本地 session attach 到协同空间，由 Router 调度。

## 详细设计入口

- [工作台前端设计](ui-design.md)
- [Router 与本地协同](../technical-design/server.md#协作协议面v1collab-与-v1collabworkbench)
- [系统架构](../technical-design/architecture.md)
