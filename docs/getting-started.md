# 独立开发入门(R09)

本文从全新检出开始,验证构建 CLI、创建 VM、运行 shell/Python/Node
并关闭。所有命令都可在仓库根目录执行,CI 的 `getting-started` 任务
运行同一组命令。

## 1. 安装工具链

使用 [go.mod](../go.mod) 声明的 Go 版本。Linux 构建还需要 C++17
编译器（`g++`）。可用 `make toolchain` 检查 Go 版本。

在仓库根目录构建 CLI。

```sh
make build
```

产物为 `assistant-sandbox`。在 Linux x86-64 上，默认开发配置优先使用原生
后端，运行镜像内的 x86-64 Bash、Node 与 Python。普通用户可运行原生后端，
前提是当前会话允许创建 user namespace、使用 fd 挂载 API、安装 seccomp
过滤器，并能访问可写的 cgroup v2 委派。

原生隔离能力缺失时，默认 Bash、交互终端和使用临时工作区的单次命令可以
自动使用内嵌的 x86-64 用户态内核。宿主目录挂载、严格 W^X 或用户态内核
无法启动时使用现有兼容路径。自动回退到 RISC-V 会显示性能警告及原因。
`--backend=linux/amd64` 要求 namespace 原生后端，`--backend=riscv64` 直接选择兼容后端。
其他平台、严格 W^X 和 `--tools=minimal` 默认使用 RISC-V。交互启动行
和客体环境变量 `ASSISTANT_SANDBOX_BACKEND` 均显示实际后端。

## 2. 创建 VM 并运行 Bash

```sh
./assistant-sandbox --dir "$PWD" -c 'printf bash-ok'
./assistant-sandbox --dir "$PWD" --shell sh -c 'printf sh-ok'
```

默认 `--shell bash` 执行内嵌的 GNU Bash;`--shell sh` 执行 BusyBox sh。
`zsh` 暂不支持,因为没有对应的 riscv64 客体资产。旧的
`userland/shell` mvdan/sh 槽位已废弃,只保留给既有 SDK/模型契约。

VM 默认 2 个 CPU、4 GiB 内存。`--cpus` 支持 1–8,`--memory` 支持
256 MiB–16 GiB 的任意规范值:

```sh
./assistant-sandbox --cpus 4 --memory 1.5g -c 'nproc; free -h'
```

默认会话的系统修改和 `/work` 随会话退出丢弃。用 `--disk IMAGE` 指定持久系统盘，用
`--disk /mnt/data=IMAGE` 挂载独立的数据盘。amd64 的系统盘和附加盘支持 ext4 和单设备 Btrfs。
`--dir DIR` 将宿主目录独立挂载到 `/work`，可通过客体的 `/proc/self/mountinfo` 确认。
写入共享目录会直接保存到宿主。单次命令执行结束后 CLI 负责
Shutdown。持续会话使用 `--session` 运行一个原生 shell 进程,或用
下方 Go API。

在交互终端直接运行 `./assistant-sandbox --dir "$PWD"` 会自动进入同一
原生 Bash 会话(输入 `Ctrl-D` 退出);从管道或文件输入且未指定 `-c`
时,仍会把 stdin 作为完整脚本读取到 EOF。交互会话经 VM PTY 支持终端
回显、控制字符与作业控制;Bash 使用内嵌 readline 提供左右编辑、
命令历史和 Tab 补全,Python/Node REPL 的 readline 也直接工作。CLI 会在
`SIGINT`/`SIGTERM`/`SIGHUP`/`SIGQUIT`
时恢复宿主终端;若终端模拟器崩溃或进程被 `SIGKILL`,先运行
`stty sane` 或 `reset`。终端兼容问题可用 `--no-pty` 退回管道会话。
可重复的脚本路径应使用 `-c`。

## 3. 运行真实 CPython 与 Node.js

固定版本运行时资产随 `internal/guest/testdata` 提供;以下测试在
客体内核中执行真实 riscv64 ELF,不调用宿主解释器:

```sh
go test ./internal/guest/ -run TestPython312MinimalStartup -count=1
go test ./internal/guest/ -run TestNode22MinimalStartup -count=1
```

Python 测试解包固定 CPython 3.12.16 APK;Node 测试解包固定
Node.js 22.23.5 运行时。完整语言场景见
[`internal/guest/python_q*_test.go`](../internal/guest) 与
[`internal/guest/node_q*_test.go`](../internal/guest)。

## 4. 用 Go API 创建、使用和关闭 VM

```go
ctx := context.Background()
machine, err := native.NewModelVM(ctx, native.Options{Seed: 1})
if err != nil {
	panic(err)
}
defer func() { _ = machine.Shutdown(ctx) }()

if err := machine.Filesystem().WriteFile(ctx, "note.txt", []byte("hello")); err != nil {
	panic(err)
}
terminal, err := machine.Connect(ctx)
if err != nil {
	panic(err)
}
result, err := terminal.Bash().Run(ctx, "printf bash-ok")
if err != nil {
	panic(err)
}
fmt.Println(result.Output) // bash-ok
```

可运行版本见
[`deployment/native/example_test.go`](../deployment/native/example_test.go)。
错误用 `model.ErrClosed` 等判别;`Shutdown` 幂等并等待客体资源回收。

## 5. 一键复验

```sh
make getting-started
```

该目标依次构建 CLI、执行 Bash 命令、运行公开 model 示例、运行
Python/Node 最小启动测试;CI 的 `getting-started` 任务执行同一目标。

## 6. 原生后端与性能复验

具备 Linux 隔离能力的 linux/amd64 宿主可运行完整原生契约、PTY、
五轮 REPL 与六个语言场景门禁：

```sh
make native-ci
```

该目标使用固定 Go 1.27.0、Node 22.23.5、Python 3.12.16 的特权容器，
要求 namespace、bind mount、seccomp 和可写 cgroup v2 真实可用；原始
JSON 与 PTY 记录写入 `native-evidence/`。只运行本机性能测量：

```sh
make perf-native HOST_NODE=/path/to/node-v22.23.5/bin/node \
  HOST_PYTHON=/path/to/python3.12
```

平台构建与运行时验证范围见
[`docs/release/platform-matrix.md`](../docs/release/platform-matrix.md)。
