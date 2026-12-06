# 从源码构建并运行 Assistant Sandbox

预编译发行版的安装和升级步骤见 [Windows x64 指南](windows.md) 和 [Linux x86-64 安装说明](../README.md#linux-x86-64-安装使用和升级)。以下命令用于从源码构建。

在 Linux amd64 上安装 Go、Rust、C 工具链、Python 3、Make 和 Docker，再执行以下命令。首次构建会生成客体内核和 Debian 镜像。

```sh
make build
./assistant-sandbox
```

CLI 启动内嵌的 Debian 13 客体。Bash 从 `$HOME/workspace` 开始，输入 `exit` 或 Ctrl-D 退出。命令行使用 `-c`，交互与管道会话可通过 `--session` 指定。

```sh
./assistant-sandbox -c 'python3 --version; node --version; apt --version'
./assistant-sandbox --dir "$PWD" -c 'pwd; df -hT "$PWD"'
```

`--dir` 指定一项实际挂载，读写直接作用于对应的宿主目录。`--read-only` 将它设为只读。未提供 `--dir` 的默认工作区在内存中。工作区和 Bash 历史分开，后者位于 `$XDG_STATE_HOME/bash/history`。

默认系统修改随会话退出丢弃。指定系统镜像后，APT 安装和其他系统修改会写回原 QCOW2 文件。附加盘和工作盘可独立挂载。

```sh
./assistant-sandbox --disk "$HOME/assistant-system.qcow2" -c 'apt update && apt install -y hello'
./assistant-sandbox --disk "$HOME/assistant-system.qcow2" -c 'hello'
./assistant-sandbox --disk "/root/workspace=$HOME/assistant-workspace.qcow2"
```

旧版完整根盘可用 `--disk /mnt/legacy=IMAGE` 挂载并取回数据。旧可移植快照首次打开时会导入个人目录，原有 `/work` 内容保存在 `/var/lib/assistant/legacy-work`。

Linux amd64 以外的宿主实现状态见 [平台矩阵](release/platform-matrix.md)。
