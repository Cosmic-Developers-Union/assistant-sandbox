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
| CLI 终端 | `cmd/assistant-sandbox/pty.go`、`native_linux_amd64.go`、`signals_*.go` | 仅把宿主 stdin/stdout 桥接为客体 PTY 或显式流文件；使用 `term` 切换 raw 模式、处理 SIGWINCH 并恢复终端，不读取宿主文件 |
| x86-64 用户态内核 | `cmd/assistant-sandbox/uml_linux_amd64.go` | 在私有临时目录启动随构建分发的 UML 内核，以独立控制台管道桥接输入和输出。内核配置关闭宿主文件系统及联网驱动 |
| Work 工具执行 | `guest/hostroot/work` | 该程序仅嵌入并启动于 UML 客体。Shell 进程、X11 输入、截图与超时控制使用客体 Linux 的资源，宿主侧只转发标准输入和输出 |
| QCOW2 持久化 | `platform/filesystem/qcow.go` | 打开用户授权的磁盘路径。amd64 使用互斥锁保护原文件并直接同步块写入。首次创建使用同目录发布 |
| amd64 工作区 | `platform/filesystem/share_linux_amd64.go` | 从授权的 `os.Root` 提供 9P 文件操作，按句柄限制设备和套接字打开 |
| amd64 块设备与 APT | `cmd/assistant-sandbox/uml_block_linux_amd64.go`、`cmd/assistant-sandbox/uml_archive_linux_amd64.go` | 经继承的匿名套接字提供内存 QCOW2 和限定的 Debian 仓库访问 |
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
