本页用于记录主要技术决策。

- 受控新建 Worker 须经用户明确批准。批准后由 Daemon 使用隔离 `worker-home` 与私有 stdio 在后台拉起并登记。成功证据为 `visible=false`、`intervenable=false`。原生初始化通过后自动委派并接单。启动失败保留证据，禁止自动重启或回退到弹出终端。已有会话仍通过自主协议（`connie attach`）登记。
