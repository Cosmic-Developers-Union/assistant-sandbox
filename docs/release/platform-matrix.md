# 发布平台与后端验证矩阵（X13）

“交叉构建”验证目标二进制可生成。“运行验证”表示目标在实际 CI
宿主上执行了对应测试。Linux x86-64 的默认开发配置优先使用原生后端，
能力探测失败时自动回退到 RISC-V。其他平台默认使用 RISC-V。

| Release 目标 | 构建 | 运行验证 | 默认后端 | 显式兼容入口 |
| --- | --- | --- | --- | --- |
| linux/amd64 | 静态 CGO CLI，内嵌 amd64 rootfs | `native-amd64` 特权容器：隔离、文件、网络、cgroup、PTY、语言扩展、3× 性能与下载产物 PTY | 优先 `linux/amd64`，能力不足时回退到 `riscv64` | `--backend=riscv64` |
| linux/arm64 | 纯 Go CLI | `integration (ubuntu-24.04-arm)` 的 RISC-V 回归 | `riscv64` | `--backend=riscv64` |
| darwin/amd64 | 纯 Go CLI | 仅交叉构建，未声明运行验证 | `riscv64` | `--backend=riscv64` |
| darwin/arm64 | 纯 Go CLI | 仅交叉构建，未声明运行验证 | `riscv64` | `--backend=riscv64` |
| windows/amd64 | 纯 Go CLI | 仅交叉构建，未声明运行验证 | `riscv64` | `--backend=riscv64` |

## 原生 CI 能力要求

`native-amd64` 使用 `testdata/release/native-ci.Dockerfile`，并以
`--privileged --cgroupns=host` 挂载可写 cgroup v2。测试设置
`ASSISTANT_REQUIRE_NATIVE=1`：namespace、bind mount、seccomp 或 cgroup
委派缺失时测试直接失败，不允许静默跳过。该任务同时运行显式 RISC-V
CLI 入口，因此同一提交具备两种后端的 CI 证据。

## 性能门禁

- 五对真实 PTY 测量默认 CLI 到 Bash、输入 `node` 到 Node、Ctrl-C 恢复
  和 `.exit` 返回 Bash 的时延。中位数与单次上限见 [性能门禁](../runtime/performance.md#linuxamd64-原生后端性能门禁x12)。
- Node REPL 的 `Math.sqrt`、整数异或与六个 Python/Node 场景执行宿主/客体
  对比。中位数比值超过 3 时失败，并保存原始 JSON 与 PTY 记录。
- 显式 RISC-V 另测 Bash 和 Node 就绪，以及 Ctrl-C 后 `.exit` 返回 Bash。
- 固定 3.03× 样本和启动超标样本必须返回退出码 1。

## 发布产物复验

Release 创建 draft，重跑时仅复用同标签的 draft 并更新构建产物。用
`gh release download` 下载到空目录后，先与本次构建的清单比对，再执行：

1. 核对五个平台二进制、`SBOM.txt` 与 `SHA256SUMS`；
2. 用 `file` 核对架构，恢复下载文件的执行位，并执行 linux/amd64 `--version`。
3. 在特权容器中以 `PATH=/nonexistent` 运行下载的默认 CLI，通过真实
   PTY 的 X11 验收，检查 Bash 与 Node 就绪上限及 Ctrl-C 后退出。
4. 全部通过后才取消 draft。

## 验收记录

2026-11-27，提交 `5163cd5089d7948d0bb890d66f03a6ddfa7719ef` 的
[Test 工作流](https://github.com/Cosmic-Developers-Union/assistant-sandbox/actions/runs/46073818033)
全部通过：`native-amd64` 在固定特权容器内完成隔离、资源、网络、PTY、
语言扩展、五轮 REPL/六场景性能、五平台候选产物和空目录默认 CLI 复验；
amd64 与 arm64 的 RISC-V integration 和 differential 同时通过。原始
`native-x12-performance.json`、逐轮 PTY、超阈值结果、SBOM 与 SHA256SUMS
保存在该运行的 `native-amd64-evidence` 工件中。
