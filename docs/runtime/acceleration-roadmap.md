# 加速路线与 3× 可行性

> 此文件记录旧执行器的设计或验收。当前运行目标见 [Linux 客体和宿主平台](../adr/linux-guest-platform.md)。

状态:2026-11-26。测量环境为 AMD Ryzen 7 5700G，x86-64 宿主，
客体为 linux/riscv64。当前执行后端为页级 x86-64 JIT，宿主代码缓存
严格 W^X。

## 当前差距

`make perf-languages` 的分进程基线:

| 运行时 | VM | 宿主 | 差距 |
| --- | ---: | ---: | ---: |
| Go 10M 整数循环 | 55–62 ms | 6.4–7.5 ms | 约 8–9× |
| Python 1M 整数循环 | 4.46–4.52 s | 57–63 ms | 约 72–77× |
| Node 22 jitless, 100k 循环 | 1.72–1.80 s | 26–33 ms | 约 55–70× |
| Node 22 标准 V8 JIT, 100k 循环 | 8.6 s | 28 ms | 约 305× |

标准 V8 JIT 仍比 jitless 慢，因为 V8 生成的仍是 RISC-V 机器码，
还要经过 RISC-V→x86 翻译，且频繁写代码页会触发翻译失效，因此不能
达到宿主原生 Node 的性能。

跨页块链接和 JALR 目标缓存已完成（2026-11-26）。同一 Python
场景关闭 `ASSISTANT_SANDBOX_DISABLE_JIT_LINK` 时为 5.98–6.00 s，
开启后为 4.46–4.52 s，端到端约 1.33×；两页热循环微基准从
70–76 MIPS 提升到 415–481 MIPS，约 5.5–6.8×。标准 V8 数字仍是
上一轮基线，未在本轮重新测量。

Node/libm 的 FSGNJ、FCVT、FMV 与 fcsr CSR 覆盖已完成（2026-11-27）。
1M 次 `Math.sqrt` 从 5.69 s 降到 2.00–2.13 s，约 2.7–2.8×。FMA 暂留
Go 单步以保持精确零/异常语义；它不是当前主要阻塞。

## 为什么 Python 的 3× 不能靠页 JIT 达到

CPython 3.12 的 1M 次整数循环在客体中约退休 1.5×10^9 条 RISC-V
指令。若目标是宿主耗时的 3×，即约 200 ms，需要约 7.5 GIPS 的
**退休客体指令吞吐**，高于 3.8 GHz 宿主时钟的单发射上限。即使
把每条客体指令压到接近一个宿主周期，也不够；必须减少实际执行的
客体指令数。

因此 Python 3× 只有两类可行方向:

1. 宿主原生 Python 后端。不是 RISC-V ELF 兼容执行，不能在现有
   A02 架构内宣称等价。
2. CPython 专用语义加速。不修改 CPython 源码，但识别
   `_PyEval_EvalFrameDefault`/字节码热点，把多组客体指令折叠成宿主
   辅助操作。工作量和维护风险最高。

## 可实施的通用加速

按收益排序:

1. **Trace/Superblock JIT + 跨块寄存器分配**
   - 8–12 个 guest GPR 常驻宿主寄存器。
   - 融合比较+分支、地址计算+访存。
   - 统一跨页寄存器映射，消除页入口/出口的保存恢复。
   - 预期整数负载 2–4×。

2. **Guest 影地址空间**
   - 用宿主虚拟地址承载 guest 页，消除大部分软件 TLB 查询。
   - 对 Python/Node 内存密集代码预期 1.2–1.4×。

3. **持久化/JIT 代码缓存**
   - 按 ELF build ID + 页摘要跨进程复用翻译块。
   - 改善 Node/Python 反复启动，不改变单进程稳态上限。

4. **标准 V8 JIT / 受控可执行页**
   - 需要 `--allow-guest-rwx` 实验模式或更完整的 guest W^X 切换。
   - 当前只带来约 1.2×，因为 V8 生成的 RISC-V 代码仍要二次翻译。

5. **原生 libc/syscall 快路径**
   - memcpy/memmove/strlen/futex/clock 等宿主实现。
   - 对启动和 I/O 有效，对纯解释器循环收益有限。

## Superblock 原型验收

跨页链接后的两页热循环为 415–481 MIPS，执行同样三条指令的同页
循环为 1.49–1.51 GIPS，说明页边界仍有约 3.1–3.6 倍的可消除开销。
下一步原型只需覆盖两到三个热点页，验收：

- 同一条跨页循环达到至少 1.5× 当前块链接吞吐；
- Python 1M 循环相对当前 4.46–4.52 s 再降低至少 20%；
- 与 Go 单步语义逐寄存器、内存、FCSR 和 trap 对拍；
- 页代码失效、预算耗尽和 JALR miss 都能安全退出。

## 决策边界

- 若坚持“真实 RISC-V ELF、用户态 Linux ABI”：短期内合理目标是
  Go/C 接近 10×，Python/Node 仍显著高于 10×；3× 需要 CPython
  专用语义 JIT。
- 若 3× 是硬性产品要求：应增加显式的“宿主原生运行时”后端，
  Python/Node/Go 直接运行宿主二进制，使用 namespace/seccomp/挂载
  提供隔离；代价是放弃 RISC-V ELF 兼容承诺，必须新增 ADR。

## 受限会话的 x86-64 原型

2026-12-02，在拒绝 user namespace UID 映射、cgroup v2 只读的会话中，
以 UID 1000、有效 capabilities 为零启动 User-Mode Linux（UML）。
使用签名 Debian 软件包中的 UML 6.12.113 和现有 x86-64 客体镜像的
Bash 与 Node v22.23.5。测试仅运行已知测试程序。软件包来源见
[Debian UML 软件包](https://packages.debian.org/trixie/user-mode-linux)。

| 三次真实 PTY 测试的中位数 | initramfs | 只读磁盘镜像 |
| --- | ---: | ---: |
| 启动到 Bash 提示符 | 1.314 s | 0.984 s |
| 输入 `node` 到 Node 提示符 | 0.278 s | 0.363 s |
| 1 亿次整数异或循环 | 1.953 s | 1.516 s |

六次均确认 `process.arch === 'x64'`、计算结果为 `0`，并在退出 Node
后返回 Bash。只读磁盘镜像的 Bash 启动达到现有门槛，Node 就绪仍超出
0.30 秒的门槛。完整启动及计算仍需按 [现有性能门禁](performance.md#linuxamd64-原生后端性能门禁x12)
用发布构建复测。

另用签名 Debian 6.12.117 源包从 `ARCH=um` 的 x86-64 defconfig 构建内核，
关闭 `HOSTFS`、`UML_NET`、`MCONSOLE`、`VIRTIO_UML` 与模块加载。
只读磁盘与内存镜像各完成五次 PTY 测试，均确认客体内无 `hostfs`，
并取得以下中位数。

| 指标 | 只读磁盘镜像 | initramfs |
| --- | ---: | ---: |
| 启动到 Bash 提示符 | 0.127 s | 0.433 s |
| 输入 `node` 到 Node 提示符 | 0.370 s | 0.286 s |
| 1 亿次整数异或循环 | 1.726 s | 2.108 s |
| Ctrl-C 恢复 Node 提示符 | 0.019 s | 0.018 s |
| `.exit` 返回 Bash 提示符 | 0.033 s | 0.032 s |

内存镜像通过现有的启动、交互和退出时延门槛。完整 3× 计算与语言
场景门禁仍待运行。

CLI 已将同配置的内核随 linux/amd64 产物分发。在原生隔离能力不足时，默认
交互会话与使用临时工作区的单次命令自动使用内嵌内核。其余不支持的配置
仍可通过 RISC-V 兼容后端运行。完整语言场景和受限环境下的宿主目录映射仍待验证。
