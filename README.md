# Assistant Sandbox

Assistant Sandbox 启动独立的 Linux 客体，默认使用 Debian 13（trixie）与 glibc。当前可运行的 CLI 是 Linux amd64。它随二进制携带用户态 Linux 内核和基础镜像，以普通用户启动。

## 快速开始

Linux amd64 源码构建需要 Go、Make 和 Docker。GitHub Actions 从源码生成镜像并构建发布二进制。

```sh
make build
./assistant-sandbox
./assistant-sandbox --dir "$PWD" -c 'pwd; cat /etc/os-release; df -hT "$PWD"'
```

默认进入 Bash，也可用 `--shell sh`。基础环境包含 Python（pip、venv 和开发头文件）、Node.js 与 npm，以及 GCC、G++、Make、pkg-config、TinyCC、Git、curl、SSH 客户端和 `ps`、`top` 等常用工具。用 `--no-pty --session` 从标准输入执行连续命令。

`--work` 提供共享同一个工作区的 Shell 和 Linux 桌面，可接收 Responses API 的 Shell 与 Computer Use 调用。 [Work 会话](docs/runtime/work.md)

## 存储和目录

- **基础系统**使用只读的内嵌 Debian 镜像。OverlayFS 用可写层接收 APT 安装及客体修改。默认可写层在内存中，退出即丢弃。
- **系统盘**用 `--disk IMAGE` 启用持久化。指定路径后的写入保存在原 QCOW2 文件。新盘默认 ext4，已有单设备 Btrfs 镜像也可作为系统可写层。
- **工作区**位于 `$HOME/workspace`，当前为 `/root/workspace`。默认独立挂载 tmpfs。`--dir DIR` 把该宿主目录共享到这个挂载点，支持 `--read-only`。Bash 历史放在 `$XDG_STATE_HOME/bash/history`。
- **附加盘**使用可重复的 `--disk /客体挂载点=IMAGE`。单设备 Btrfs 和 ext4 均可使用。`--disk /root/workspace=IMAGE` 为工作区指定磁盘。共享目录和 QCOW2 文件使用不同的宿主路径。

```sh
./assistant-sandbox --disk "$HOME/assistant-system.qcow2" --dir "$PWD"
./assistant-sandbox --disk "/root/workspace=$HOME/assistant-workspace.qcow2"
```

当前后端支持一个客体 CPU，默认内存为 4 GiB，可用 `--memory 512m` 等形式指定。

## 平台设计

目标客体为 Linux + glibc，架构为 amd64 和 arm64。Debian 是默认 rootfs。宿主目标为 Linux、Windows、macOS 和 Android。运行支持及实现状态见 [平台矩阵](docs/release/platform-matrix.md)。

发行版选择与宿主执行后端属于两项能力。其他 rootfs 的接入以同架构 Linux + glibc 的启动契约为基础。参见 [平台和文件布局](docs/adr/linux-guest-platform.md) 与 [Debian 镜像构建](docs/runtime/amd64-rootfs.md)。
