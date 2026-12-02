# 命令行与本机家目录

`cli` 负责解析参数、组装请求、分发子命令、绑定本机会话和执行制品上传预检。`cmd/connie` 仅调用此包。服务的常驻逻辑由对应进程执行。

- `up`、`stop`、`status`、`doctor` 交给 `home` 初始化 `$CONNIE_HOME` 并启停、巡检受管子进程。文件锁、启动门禁、进程身份校验和健康挑战归 `home`。
- `server` 交给 `internal/server`，`daemon run` 交给 `local/daemon`，宿主终端入口交给 `local/host`。
- CLI 与 `home` 只作为客户端调用 `local/ipc`。Socket 协议与监听实现留在本机端，协调服务端通过启动时注入的回调取得工作台本机会话信息。
- 修改生命周期时保持短进程模型。命令解析留在 `cli`，本机进程控制留在 `home`，服务或宿主逻辑在各自子进程运行。
