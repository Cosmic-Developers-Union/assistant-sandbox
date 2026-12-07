# Assistant Sandbox — 面向 AI Agent 和开发者的本地 Linux 沙箱

Assistant Sandbox 在 Windows x64 和 Linux x86-64 上启动独立的 Debian 13 虚拟机。你可以运行 Bash、Python 和 Node.js，共享指定的项目目录，通过浏览器打开 Linux 桌面，或通过 MCP、Go、Python 和 TypeScript SDK 集成到自动化工作流。

**Assistant Sandbox is a local Debian 13 VM sandbox for AI agents and developers, with a Bash CLI, browser desktop, MCP server, and Go, Python, and TypeScript SDKs.**

## 安装 Assistant Sandbox

| 宿主平台 | CLI | 客体镜像包 |
| --- | --- | --- |
| Windows x64（amd64） | `assistant-sandbox-cli-windows-amd64.exe` | `assistant-sandbox-core-windows-amd64.bundle`，含 QEMU（WHPX / TCG） |
| Linux x86-64（amd64） | `assistant-sandbox-cli-linux-amd64` | `assistant-sandbox-core-linux-amd64.bundle`，含 UML 内核 |

[完整安装指南](docs/installation.md) · [下载便携版](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest) · [平台矩阵](docs/release/platform-matrix.md)

### Windows x64 安装、使用和升级

在 PowerShell 中运行以下命令。安装器校验 SHA-256，并将 `assistant-sandbox` 加入当前用户的 PATH。

```powershell
& { Write-Host 'Downloading Assistant Sandbox installer...'; $response = Invoke-WebRequest -UseBasicParsing -ErrorAction Stop 'https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install-windows.ps1'; & ([scriptblock]::Create($response.Content)) }
```

看到 `Installed at` 后再运行以下命令。安装日志同时写入 `$env:TEMP\assistant-sandbox-install.log`。

```powershell
assistant-sandbox --version
assistant-sandbox --dir "$($PWD.Path)" -c 'pwd; python3 --version; node --version'
```

首次启动沙箱时，CLI 会显示镜像下载进度，并校验和缓存镜像。离线使用时，把 CLI 和对应的 `.bundle` 放在同一个目录。[Windows 安装、便携使用、固定版本和故障排查](docs/windows.md)

### Linux x86-64 安装、使用和升级

安装到 `~/.local/bin`。如果安装器更新了 shell 配置，打开新终端即可直接运行 `assistant-sandbox`。

```sh
curl -fsSL https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install.sh | sh
"$HOME/.local/bin/assistant-sandbox" --version
"$HOME/.local/bin/assistant-sandbox" doctor
"$HOME/.local/bin/assistant-sandbox" --dir "$PWD" -c 'pwd; cat /etc/os-release'
```

通过独立安装器安装后，用 `assistant-sandbox self update` 升级。安装和升级只下载 CLI 及校验清单。CLI 按 SHA-256 复用已有镜像，镜像变化时会在下次使用沙箱时下载。[升级、版本固定和卸载](docs/installation.md)

用 `assistant-sandbox images update` 从签名 APT 源更新 Debian 客体软件层。继续使用已有的基础镜像时，只下载必要的包和索引。用 `assistant-sandbox images pull` 提前下载基础镜像，用 `assistant-sandbox images list` 查看缓存。[镜像管理和离线使用](docs/installation.md#管理客体镜像)

## 用 Bash 运行命令和开发工具

默认进入 Bash，也可用 `--shell sh`。基础环境包含 Python（pip、venv 和开发头文件）、Node.js 与 npm，以及 GCC、G++、Make、pkg-config、TinyCC、Git、curl、SSH 客户端和 `tree`、`ps`、`top` 等常用工具。用 `--no-pty --session` 从标准输入执行连续命令。

`exec` 在同一客体内并发执行最多八段 Bash 脚本。每段脚本单独流式输出，多段脚本的输出带命令编号。单条命令的 stdout 或 stderr 超过 64 KiB 时，`exec` 返回失败状态。

```sh
assistant-sandbox exec --dir "$PWD" 'sleep 1; echo first' 'python3 --version'
```

## 桌面和 Nano

```sh
assistant-sandbox desktop --open
assistant-sandbox nano
assistant-sandbox nano -c 'printf "hello\n" > notes.txt; cat notes.txt'
```

`desktop` 启动 Debian 图形会话并打印 noVNC 地址。加上 `--open` 会在默认浏览器中打开桌面。浏览器可切换全屏和缩放，桌面包含 Bash 终端。可以用 `--dir` 共享工作区，用 `--disk` 保留已安装的软件和系统状态。

Nano 为 Windows、macOS、Linux 和 Web 提供 Bash 兼容解释器、内置命令和虚拟文件系统。Nano 可以在各端运行同一套脚本和文件操作。`make nano` 生成独立的 `dist/assistant-nano`，构建只需要 Go。`make nano-web` 生成 `dist/nano-web`，通过 localhost 或 HTTPS 提供该目录即可打开浏览器终端。页面可将工作区快照保存到浏览器存储。

## SDK、MCP 和 Host API

Rust 核心持有 `Sandbox`、`ShellSession` 和 `Execution`，并负责客体启动、并发执行、工作区和 QCOW2。Go 通过 cgo 调用 C ABI，Python 加载 PyO3 扩展，TypeScript 加载 Node-API 模块。CLI 通过 Go SDK 静态链接同一 Rust 核心。

| SDK | 入口 | 最小示例 |
| --- | --- | --- |
| Go | `github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go` | [Go](sdk/go/README.md) |
| Python | `assistant_sandbox.Runtime` | [Python](sdk/python/README.md) |
| TypeScript | `import { Runtime } from "assistant-sandbox"`（Node.js 22+） | [TypeScript](sdk/typescript/README.md) |

三个 SDK 接收客体镜像路径。Linux 使用 `assistant-sandbox-core-linux-amd64.bundle`，Windows 使用 `assistant-sandbox-core-windows-amd64.bundle`。

三个示例都在同一个 Bash 中执行两次命令。第一次设置目录和变量，第二次打印 `hello from /tmp`。

`make release` 生成 Linux amd64 CLI、客体镜像、Go 静态库、Python wheel 和 npm 包。标签工作流同时验收并发布 Windows amd64 CLI，并将 Linux amd64 的 Python 和 TypeScript SDK 发布到 PyPI 和 npm。

连续 Bash 会话可通过 Go 的 `OpenShell`、Python 的 `open_shell` 或 TypeScript 的 `openShell` 打开。会话内多次执行共享目录、变量和函数。三个 SDK 均可在同一 sandbox 上操作桌面并获取截图。

`assistant-sandbox mcp` 通过标准输入输出为 MCP 客户端提供连续 Bash。添加 `--desktop` 可使用同一客体的截图和键鼠工具。 [MCP 配置](docs/runtime/sessions.md#mcp)

`assistant-sandbox serve` 提供带身份验证的本地 Host API。三个 SDK、MCP 和浏览器可以按 ID 接入同一台客体，命令事件也可从指定序号继续读取。 [Host API](docs/runtime/sessions.md#host-api)

## 从源码构建

Linux x86-64 需要 Go、Rust、C 工具链、Zig、Python 3、Make 和 Docker。先运行 `rustup target add x86_64-unknown-linux-musl`。在仓库根目录运行 `make build`，然后执行 `./assistant-sandbox doctor`。GitHub Actions 从源码生成镜像并构建发布产物。

在 Linux 构建机安装 MinGW-w64 GCC、7-Zip 和 `x86_64-pc-windows-gnu` Rust target 后，运行 `make windows` 在 `dist/` 生成 Windows CLI 和镜像包。`make windows-cli` 可针对现有镜像单独构建 CLI。[发布产物和独立包仓库](docs/release/manifest.md) · [QEMU Windows 运行文件来源](https://qemu.weilnetz.de/w64/2026/)

| 路径 | 内容 |
| --- | --- |
| `rust/` | Cargo workspace，包含运行时核心、客体代理、会话协议和三种原生绑定 |
| `sdk/` | Go、Python、TypeScript 的 SDK、测试和示例 |
| `cmd/` | Assistant Sandbox 与 Nano 的命令行入口 |
| `internal/` | Host API、MCP 和桌面转发的 Go 实现 |
| `tools/` | 生成 SDK 类型、打包客体镜像和制作发行产物 |
| `tests/acceptance/` | 真实客体、PTY、桌面和发行产物验收脚本 |

## 开发网络

用 `--allow-egress HOST[:PORT]` 授权客体的 HTTPS 代理访问指定域名。用 `--publish HOST_PORT:GUEST_PORT` 从宿主回环地址访问监听在客体回环地址的 Web 服务。这两个选项可重复。 [网络配置](docs/runtime/sessions.md#开发网络)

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

## 常见问题

### Windows 上需要 WSL、Hyper-V、Docker 或管理员权限吗？

运行 Windows x64 发行版无需 WSL、Hyper-V、Docker 或管理员权限。发行版通过内嵌的 QEMU 运行 Debian 13，优先使用 WHPX 硬件加速，无法初始化时回退到 TCG 并显示警告。Docker 用于从源码构建客体镜像。

### 怎样保留项目文件和用 APT 安装的软件？

用 `--dir` 把项目文件保存在宿主目录，用 `--disk` 把客体系统修改保存在独立的 QCOW2 文件。升级 CLI 后继续传入相同的路径即可复用数据。[存储和目录](#存储和目录)

### CLI 能启动，但 Debian 客体启动失败怎么办？

先运行 `assistant-sandbox doctor --debug`。它会检查宿主、可执行文件或镜像的可读性、临时目录、客体启动、Bash 执行和关机。若怀疑内存不足，可加 `--memory 768m`。若怀疑项目目录权限，可加 `--dir` 检查只读挂载。[Windows 故障排查](docs/windows.md#故障排查)

## 平台设计

目标客体为 Linux + glibc，架构为 amd64 和 arm64。Debian 是默认 rootfs。宿主目标为 Linux、Windows、macOS 和 Android。运行支持及实现状态见 [平台矩阵](docs/release/platform-matrix.md)。

发行版选择与宿主执行后端属于两项能力。其他 rootfs 的接入以同架构 Linux + glibc 的启动契约为基础。参见 [平台和文件布局](docs/adr/linux-guest-platform.md) 与 [Debian 镜像构建](docs/runtime/amd64-rootfs.md)。

## Lean 形式化验证

在仓库根目录运行 `lake build` 即可检查证明。Elan 会读取 `lean-toolchain` 锁定的 Lean 版本。Lean 包只依赖标准库，验证时无需构建或启动客体。

验证方可在自己的 `lakefile.lean` 中添加 `require assistantSandbox from "../assistant-sandbox"`，并使用本仓库的 `lean-toolchain`。只需导入公开根模块即可访问规格与定理。

```lean
import AssistantSandbox

open AssistantSandbox

example {state : Execution.State} (h : Execution.Reachable state) :
    state.pendingCommands ≤ Execution.maxRunning :=
  Execution.reachable_command_limit h

#guard !({ sharedWorkspace := true, mountTargets := ["/work"] } : Launch.Config).accepted

#print axioms Execution.reachable_command_limit
```

[`Launch`](AssistantSandbox/Launch.lean) 对应 Rust `prepare` 的纯参数检查，覆盖内存范围、只读工作区要求、挂载目标规范化、重复与保留路径检查。[`Execution`](AssistantSandbox/Execution.lean) 对应 Rust 主机端的执行参数检查和待处理命令计数，证明从初始状态可达的状态都满足并发上限。证明范围限于这些 Lean 模型。Rust 实现与模型的一致性、实际文件系统操作及客体隔离仍需单独验证。 [启动实现](rust/core/src/lib.rs) · [会话实现](rust/core/src/session.rs) · [协议常量](rust/protocol/src/lib.rs)

## 许可

Assistant Sandbox 的自有代码采用双重许可。

- 社区使用采用 PolyForm Noncommercial 1.0.0，以 [LICENSE](LICENSE) 的完整条款为准。
- 商业使用需要与项目权利人另行签署商业授权协议。商业授权请联系项目维护者。

第三方组件按各自的许可分发，详见 [第三方来源与许可](THIRD_PARTY.md)。
