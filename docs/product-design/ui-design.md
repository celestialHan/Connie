# 工作台前端设计

## 视觉设计原则

采用「暖纸工作台 · 松柏强调」体系；纯系统字体、零外部 CDN/字体或图标库；克制动效；在线、离线、未知等状态通过文字与图形清晰区分，不共用红色。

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

信息架构、视觉与状态原则变化时同步[产品设计](product-design.md)。接口与权限决定须和[Router 与本地协同基线](../technical-design/server.md#协作协议面v1collab-与-v1collabworkbench)共同维护，禁止前后端各自发明协议。

观察契约、Go 协作权限与本地宿主行为沿用 W-A。浏览器真实交互、设备可访问性、
真实 Codex 及后续投递继续按验收证据更新。
