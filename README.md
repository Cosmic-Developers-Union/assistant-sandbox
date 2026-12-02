# assistant-sandbox

Go 沙箱 SDK、Linux ABI 虚拟机和独立执行入口。模块路径为
`github.com/Cosmic-Developers-Union/assistant-sandbox`。

当前主线是 Linux ABI 虚拟机:客体 CPU/地址空间、进程线程、文件系统、
设备与网络由 `vm/`、`executor/` 实现,并在客体中运行真实 CPython 与
Node.js。CLI 内嵌真实 riscv64 GNU Bash 5.2.37 和 BusyBox sh;新检出
请先读 [独立开发入门](docs/getting-started.md),其中给出构建、创建
VM、运行 shell/Python/Node 与关闭的完整命令
(`make getting-started`)。
兼容等级、S3 开发工作流和 LTP/S4 门禁见
[Linux 兼容性门禁](docs/compatibility.md)。
内置 S4 开发合同用 `make compat-s4` 验证；初步嵌套启动用
`make sandbox-in-sandbox` 验证。
设置 `COMPAT_S4_IMAGE` 和 `COMPAT_S4_REPO` 可复验外部 Alpine 的
发行版 init 作为 PID 1、namespace/cgroup 视图与本地 APK 仓库的真实
安装/卸载（含签名校验）。

SDK 的公开执行入口为 `instance` 和 `model` 包。RISC-V Linux ABI VM
不依赖外部 WASM 客体。

Go 版本见 [go.mod](go.mod)。在项目根目录构建和运行：

```sh
make build
./assistant-sandbox --version
./assistant-sandbox --dir . -c 'printf hello'
./assistant-sandbox --dir . --shell sh -c 'printf hello'
```

Linux 上的构建需要 C++17 编译器，生成静态链接的 CLI，并启用 x86-64
页级 JIT、跨页块链接与 C++ 批量执行核心。

CLI 默认执行客体中的真实 Bash；`--shell sh` 切换到 BusyBox sh。
`zsh` 暂不提供 riscv64 客体资产，会返回明确错误；`userland/shell` 的
内建 mvdan/sh 槽位已标记为废弃，只为旧 SDK/模型契约保留。

默认 `--tools=dev` 同时安装 CPython 3.12、Node.js 22、npm、Git、
apk-tools 和 TinyCC：

```sh
assistant-sandbox -c 'python --version; node --version; git --version; apk --version; cc --version'
```

只需要 Bash/BusyBox 时使用 `--tools=minimal`。
该配置自动选择 RISC-V 后端。显式指定 `--backend=linux/amd64` 时需使用
`--tools=dev`。

### 系统盘、工作区和附加盘

Linux x86-64 默认运行内嵌的 amd64 用户态内核。macOS 和 Windows 使用 RISC-V 兼容后端。

默认会话使用临时系统层和临时工作区，退出即丢弃。`--disk` 通过指定 QCOW2 文件启用对应磁盘的持久化。

```sh
./assistant-sandbox --disk "$HOME/assistant-system.qcow2" --dir "$PWD"
./assistant-sandbox --disk "$HOME/assistant-system.qcow2" --disk "/mnt/data=$HOME/assistant-data.qcow2"
./assistant-sandbox --disk "/work=$HOME/assistant-work.qcow2"
```

- **系统根目录**由只读内嵌镜像和 OverlayFS 可写层组成。默认核心是 Alpine，可写层使用内存 QCOW2。
  指定系统盘 `--disk IMAGE` 时，初次使用 Debian 核心和一个空的可写层。APT 使用 Debian 官方仓库。
  amd64 新建系统盘使用 ext4。指定现有的单设备 Btrfs 镜像时，可写层保存在卷顶层的 `assistant-system/`。
  客体同步文件系统时写回宿主原文件。
- **工作区**始终独立挂载到 `/work`，可在客体的 `/proc/self/mountinfo` 中查看。默认使用临时文件系统。
  `--dir DIR` 实时挂载宿主目录，写入直接保存在该目录，可配合 `--read-only`。也可用
  `--disk /work=IMAGE` 挂载独立的持久工作盘。
- **附加盘**使用可重复的 `--disk /客体目录=IMAGE`。amd64 自动识别独立 QCOW2 v3 镜像中覆盖整个虚拟盘的
  ext4 或单设备 Btrfs，挂载后直接读写原文件。镜像不存在时自动创建 ext4。
  授权的宿主工作目录应包含项目文件，QCOW2 镜像存放在该目录之外。
- **运行时临时目录**包括 `/tmp`、`/run` 和 `/dev/shm`。它们使用 `tmpfs`。

早期 amd64 完整根盘可直接打开并就地写入。该盘原来的 `/work` 内容仍在原盘，可将其作为附加盘访问。
旧 RISC-V 系统盘首次迁移到 amd64 时，原文件保留为 `.riscv64.bak`。`/root` 和 `/home` 导入新的系统层，
原 `/work` 文件保存在 `/var/lib/assistant/legacy-work`。显式使用 RISC-V 时，可继续打开其原有快照格式。

VM 默认 2 CPU、4 GiB；`--cpus` 取 1–8，`--memory` 取 256 MiB–16 GiB，
支持任意规范值而不是只支持 2 的幂：

```sh
assistant-sandbox --cpus 4 --memory 1.5g -c 'nproc; head -1 /proc/meminfo'
assistant-sandbox --cpus 8 --memory 16g -c 'python -c "import os; print(len(os.sched_getaffinity(0)))"'
```

Go `linux/riscv64` ELF runtime 可直接在客体中运行，测试使用宿主 Go
交叉编译 fixture；dev 根当前不内置客体 `go` 编译器。

直接运行 `./assistant-sandbox`，在客体 shell 输入 `node` 即可进入 Node REPL。
交互启动显示一行版本和实际后端，例如 `assistant-sandbox v0.2.0 (linux/amd64)`。
默认 Linux x86-64 会话使用内嵌用户态内核。运行环境无法使用 x86-64 时，自动回退到 RISC-V。
自动回退到 RISC-V 时，CLI 在 stderr 显示性能警告和原因。
`--backend=riscv64` 可显式选择兼容后端。
CLI 的开发环境默认允许客体申请同时可写可执行的内存页，供标准 V8 JIT 使用。
无参数 Node REPL 在前台完成 V8 编译与垃圾回收。需要严格客体 W^X 时，
使用 `--allow-guest-rwx=false`，此时 Node 包装器使用 jitless。
严格模式自动选择 RISC-V 后端，显式选择 `linux/amd64` 会返回配置错误。
宿主翻译缓存继续执行先写后执行的 W^X 策略。

当前解释器吞吐、Python/Node/Go 端到端倍率与多核扩展见
[性能基线](docs/runtime/performance.md);`make bench` 可重跑 CPU 核心
基准，`make perf-languages` 可重跑 VM 三语言基线。
版本历史见 [CHANGELOG.md](CHANGELOG.md)。

单次 `-c` 执行会创建一台新 VM，开发根需要装入该 VM 的 memfs；当前
使用并行 zstd 解包。交互 `--session` 只在启动时装入一次。

在终端直接运行 `assistant-sandbox --dir .` 会进入客体 Bash 会话；
交互会话通过 VM PTY 提供回显、`Ctrl-C`/`Ctrl-D` 与作业控制。Bash
使用内嵌 readline 提供左右编辑、命令历史和 Tab 补全；在 Bash 中
启动的 Python/Node REPL 也直接使用各自的 readline。脚本和 CI 建议
使用 `-c` 或从管道传入完整脚本。
CLI 会捕获 `SIGINT`/`SIGTERM`/`SIGHUP`/`SIGQUIT` 并恢复宿主终端；
若终端模拟器自身崩溃或 CLI 被 `SIGKILL` 强制终止，可先执行
`stty sane` 或 `reset`。终端兼容问题可用 `--no-pty` 退回普通管道会话。
默认不挂载宿主目录：只有显式传入 `--dir` 才把该目录映射到客体
`/work`；不传时使用临时内存工作区。

`make install` 将 CLI 安装到 `$(PREFIX)/bin`，默认前缀为 `$HOME/.local`。
`--help` 和 `--dry-run` 无需加载客体。单次 CLI 执行支持 `-c` 或从标准输入读取脚本；
`--session` 在同一个 VM 中运行一个持续的原生 shell 进程。

[测试工作流](.github/workflows/test.yml)在 GitHub 标准托管 runner 上执行
golangci-lint 和 Go 测试；[发布工作流](.github/workflows/release.yml)
在 `v*` 标签上构建多平台 CLI 和 SHA-256 清单，上传 GitHub Release。
固定的 N10 原生 shell 资产作为 `go:embed` 输入直接纳入源码，并由
[THIRD_PARTY.md](THIRD_PARTY.md) 记录版本、摘要与许可。

开发时安装 lefthook 后执行 `lefthook install`，提交钩子执行 `golangci-lint run`。
`make lint` 执行静态检查，`make test` 先构建 CLI 再运行测试。
完整测试由 GitHub CI 承担。

项目原创代码采用 [GNU AGPL v3](LICENSE)（`AGPL-3.0-only`）。
第三方代码保留其原有许可，来源见 [THIRD_PARTY.md](THIRD_PARTY.md)。
拆分范围与验收见 [需求](docs/requirements/extraction.md)和[决策](docs/adr/standalone-module.md)。
