# 宿主能力审计（O07）

本仓库把宿主能力集中在明确的边界适配器中。客体内核（`vm/`）与客体
用户程序（`userland/`）不得直接访问宿主文件系统、网络、随机源、时钟
或启动宿主进程。新增宿主能力需要：

1. 在 `vm/capability` 中增加端口/能力，并由部署层注入；
2. 更新本文的授权入口表；
3. 更新 `internal/metadata/hostcap_test.go` 的白名单与测试。

## 授权入口

| 能力 | 唯一入口 | 说明 |
| --- | --- | --- |
| 宿主文件系统 | `platform/filesystem`（`os.Root`）、`filesystem/persistent` | 只通过授权根；客体路径由 `vm/fs` 与 allowlist 解析，不直接使用宿主绝对路径 |
| 宿主时间 | `vm/clock`（`clock.Real`） | 客体可见时间只经时钟端口；`time` 包仅用于测量/展示 |
| 宿主随机 | `platform/entropy`（`crypto/rand`） | 生产熵源；确定性模式用 `vm/entropy.Seeded`，无环境旁路 |
| 宿主网络 | `vm/net.Network`、`platform/network`，默认 `Denied` | M09 出口策略在 vm/net 逐地址/端口/协议裁决；未配置时非回环目标 ENETUNREACH；guest socket 回环仍在 VM 命名空间内 |
| 宿主进程 | `internal/diff` | 仅用于差分参考执行；客体执行路径不可达 |
| 原生后端控制面 | `instance/native_linux_amd64.go`、`instance/native_probe_linux.go`、`instance/native_storage_linux_amd64.go` | linux/amd64 创建 user/mount/PID/net/IPC/UTS/cgroup namespace，显式传递 stdio、控制通道和挂载句柄，从校验后密封的 memfd 启动 init。cgroup 迁移探测用固定的宿主 `/bin/sh` 脚本等待探测管道关闭 |
| 原生客体根文件系统 | `guest/hostroot`、`guest/hostroot/init/mounts.go`、`guest/hostroot/init/seccomp.go` | 只在 linux/amd64 嵌入固定归档，解包到有容量和 inode 上限的 tmpfs。可信 init 通过固定目录句柄组装挂载树、切换根目录，再清除 capabilities 并安装 seccomp。向 seccomp 与 Landlock 系统调用传入对应内核 ABI 结构 |
| 原生出站代理 | `instance/native_egress_linux_amd64.go`、`guest/hostroot/init/netproxy.go` | 客体 HTTP 代理只访问私有 Unix socket；父进程按现有 EgressPolicy 逐地址/端口裁决后使用 HostNetwork 拨号，拒绝目标不触发宿主连接 |
| 原生 PTY 与模型会话 | `instance/native_pty_linux_amd64.go`、`instance/native_model_linux_amd64.go` | 父进程只创建显式 PTY 与私有根内临时脚本；`os.Root` 限制共享文件系统，`crypto/rand` 仅生成不可见输出 marker，客体 Bash 在隔离 namespace 内执行 |
| Nano CLI 终端 | `cmd/assistant-nano/main.go` | 把调用者的 stdin、stdout 和 stderr 传给 Nano，不访问宿主工作区 |
| CLI 终端 | `cmd/assistant-sandbox/main.go`、`pty.go`、`signals_*.go` | 将宿主 stdin/stdout 传给 Go SDK，并在交互会话期间切换宿主终端到 raw 模式 |
| CLI 安装诊断 | `cmd/assistant-sandbox/doctor.go` | 检查显式选择的镜像、临时目录和只读工作区。Linux 的 QEMU 探测只查找可执行文件，客体由 SDK 启动 |
| CLI 自升级 | `cmd/assistant-sandbox/self*.go` | 显式执行 `self update` 时读取发行版校验清单，校验暂存的 CLI，再替换独立安装的可执行文件。Windows 保留上一个 EXE 供替换失败时恢复 |
| CLI 镜像管理 | `cmd/assistant-sandbox/bundle.go`、`cmd/assistant-sandbox/images.go` | 从 GitHub 发布端点下载当前 CLI 对应的镜像，按内置 SHA-256 校验后写入用户缓存。只有显式运行 `images rm` 时，CLI 才按完整摘要删除缓存镜像 |
| 客体软件更新 | `cmd/assistant-sandbox/image_update.go` | 在独立维护虚拟机中通过签名 APT 源安装软件，成功后启用只读软件层。更新层绑定到基础镜像。 |
| 桌面预览 | `cmd/assistant-sandbox/desktop.go`、`internal/vncbridge` | 宿主在随机回环端口提供桌面界面。带随机令牌的 WebSocket 转发 RFB 数据。调用者显式传入 `--open` 时，CLI 将通过校验的 HTTP(S) 地址作为独立参数交给系统浏览器 |
| Host API | `cmd/assistant-sandbox/serve.go`、`internal/host` | 回环 HTTP 入口要求 bearer token。宿主管理 sandbox、会话和命令结果 |
| Host API 连接 | `cmd/assistant-sandbox/connect.go`、`sdk/go/host.go` | CLI 从显式环境变量读取令牌。客户端只连接本机回环 Host，SDK 以沙箱 ID 定位资源 |
| 开发网络 | `rust/core/src/network.rs`、`rust/guest-agent/src/network.rs` | 出口验证指定域名、端口和解析地址。预览端口只监听宿主回环，并连接同一客体的回环地址 |
| QEMU 工作区 | `rust/core/src/workspace/windows.rs`、`rust/core/src/workspace/linux.rs` | 工作区授权限定到目录句柄。QEMU 通道在通过客体引导生成的令牌验证后转发 9P |
| x86-64 用户态内核 | `rust/core` | 在私有临时目录启动随构建分发的 UML 内核，以独立控制台和控制套接字桥接输入和输出。内核配置关闭宿主文件系统及联网驱动 |
| 并发命令与 SDK | `sdk/go`、`sdk/python`、`sdk/typescript`、`rust/guest-agent` | SDK 绑定在宿主进程内调用 Rust 核心。Rust 使用调用方提供的镜像启动客体并持有会话。客体代理管理 Bash 和进程组 |
| Go SDK 示例 | `sdk/go/examples/shell/main.go` | 从命令行读取客体镜像路径，并打印 SDK 返回的命令输出 |
| x86-64 QEMU | `rust/core/src/engine/qemu.rs` | 以当前用户启动 QEMU，关闭客体网卡，使用回环字符通道传递客体输入、输出和受限 APT 请求。Windows 用 Job Object 管理子进程生命周期 |
| MCP 工具执行 | `cmd/assistant-sandbox/mcp.go`、`internal/mcpserver` | 通过 stdio 接收标准 MCP 工具调用。宿主启动参数授权共享目录、持久盘和桌面，由 SDK 管理客体会话 |
| QCOW2 持久化 | `rust/core/src/engine/uml/block.rs`、`rust/core/src/engine/uml/migration.rs` | 在授权路径上锁定原文件并同步块写入。旧快照在客体完成导入后才替换 |
| amd64 工作区 | `rust/core/src/workspace/linux.rs` | 从授权目录句柄解析 9P 路径。只打开普通文件和目录 |
| Debian APT | `rust/core/src/archive.rs`、`rust/guest-agent/src/apt.rs` | 经继承的匿名套接字向指定 Debian 归档转发 GET 和 HEAD |
| Debian APT 出口 | `cmd/assistant-sandbox/apt.go` | 通过指定回环端口转发 Debian 官方归档的 HTTP GET 与 HEAD。内置执行器只允许访问该出口 |
| 扩展模块 | `vm/bridge.Bridge`、`capability.Set.Bridge` | 扩展调用必须经能力端口，不能取得宿主引用 |
| 原生批量执行（受控 unsafe） | `executor/cpu/riscv64/batch.go`、`hot_cgo.go`、`vm/memory/table.go` | 仅把持锁期间的页数据/译码指令切片地址传给同进程批量解释器；调用期间锁覆盖生命周期，不读取宿主文件、网络、时钟或进程能力 |

## 已审计的显式例外

- `userland/toolcompat/goawk/interp` 保留上游 `os/exec` 代码，但客体
  `awk` 入口固定 `NoExec: true`，`system()`/管道分支不可达。
- `platform/filesystem/*` 的 `syscall` 只用于文件属性/时间戳适配，
  不启动宿主进程。
- `cmd/*` 是进程入口，不是客体代码。

`internal/metadata/hostcap_test.go` 对生产源码的导入与进程启动调用
做白名单校验：出现新的宿主能力入口会失败，必须先在本文登记。
