# 性能基线

> 此文件记录旧执行器的设计或验收。当前运行目标见 [Linux 客体和宿主平台](../adr/linux-guest-platform.md)。

状态:2026-11-26,AMD Ryzen 7 5700G(x86_64 宿主)。VM 默认 2 CPU、
4 GiB;多核正确性门禁固定覆盖 1/2/4 三档。

## 当前执行后端

- Go 侧按 2 字节边界预译码指令页,支持 RV64IM、压缩指令、AMO、
  LR/SC,以及 CPython 热路径使用的单精度浮点子集。
- x86-64 宿主使用页级 JIT。生成代码位于宿主私有映射:先以 RW
  写入,再 `mprotect` 为 RX;客体地址空间仍执行 W^X,绝不暴露
  RWX 页。
- JIT 内联最近页缓存、32 项直接映射 TLB 与 512 项软件 TLB;跨页、
  文件后端、特殊浮点值、CSR、系统调用和不支持指令回退到 C++ 批量
  解释器或 Go 单步语义基准。TLB 快路径复用页内偏移，写保护检查
  合并为单个可写位测试。
- 热点 JIT 对跨页 JAL、分支和顺序落页维护 256 项目标缓存，命中后
  直接跳到目标页入口；JALR 复用同一缓存，不再为每个动态目标返回
  C++ 页调度器。`ASSISTANT_SANDBOX_DISABLE_JIT_LINK=1` 可关闭链接
  做 A/B，默认开启。
- 批量译码页缓存为 4096 项，跨系统调用保留 Node/V8 的代码页；
  只在实际代码失效时按代际淘汰，避免每次代码写入展开全部译码页。
- 原生批量执行的内存视图按页号增量维护。新增页二分插入，Protect/
  Unmap 分别只失效区域表或页表，不再在每次 `AcquireMemoryView` 时
  收集并排序全部页。
- 页面连续进入 32 次后才编译，避免 Node/Python 启动时把一次性代码
  页展开成数百 KB 机器码。
- JIT/批量路径识别只读 cycle/time/instret 读取和单 hart fence；
  地址空间只失效实际被写保护的指令页，避免 V8 写代码页时清空
  全部翻译缓存。
- 已支持运行 linux/riscv64 Go ELF runtime；`RDTIME` 使用与
  cycle/instret 相同的单调退休指令计数。
- `ASSISTANT_SANDBOX_DISABLE_JIT=1` 可强制使用解释路径做对拍。

## 原始执行核心

`go test ./executor/cpu/riscv64 -run '^$' -bench . -benchtime=2s -count=2`

| 路径 | 吞吐 |
| --- | --- |
| x86-64 页级 JIT(热点整数/分支/访存) | 2.1–2.4 GIPS |
| 同页 JAL 热循环(3 指令，无换页) | 1.49–1.51 GIPS |
| 跨页 JAL 热循环，启用块链接 | 415–445 MIPS |
| 跨页 JALR 热循环，启用目标缓存 | 419–481 MIPS |
| 跨页 JAL/JALR，关闭块链接 | 70–76 MIPS |
| Go 单步解释 | 约 55 MIPS |

JIT 相对 Go 单步约快 38–43 倍。页级 JIT 的执行上限由宿主代码缓存、
客体指令密度和访存局部性决定;不是单纯扩大批量或缓存能继续
线性提升。

跨页微基准每轮执行 `addi`、JAL/JALR 和目标页分支三条指令，两个
代码页各进入一次；同页 JAL 基线执行同样三条指令但不换页。关闭
链接时跨页循环约 70–76 MIPS，启用后约 415–481 MIPS，块链接收益
约 5.5–6.8 倍；同页基线为 1.49–1.51 GIPS，说明换页本身仍带来约
3.1–3.6 倍开销。

## 端到端

| 场景 | 客体 | 宿主原生 | 说明 |
| --- | ---: | ---: | --- |
| C 100M 次整数循环(TCC `-O0`) | 1.31–1.71 s | 0.06–0.07 s | 含约 0.57 s CLI 启动 |
| Python 3.12 启动 | 约 0.87 s | 约 0.009 s | 含开发根初始化 |
| Node.js 22 jitless 启动 | 约 2.4 s | 约 0.03 s | 含开发根初始化与两次启动 |
| Python 1M 次整数循环 | 4.46–4.52 s | 0.057–0.063 s | 块链接开启，约 72–77×；关闭链接 5.98–6.00 s |
| Node.js 22 jitless, 100k 次循环 | 1.72–1.80 s | 0.026–0.033 s | 约 55–70×；关闭链接 1.76–1.93 s |
| Node.js 22 标准 V8 JIT, 100k 次循环 | 3.8–4.6 s | 0.032–0.034 s | 约 131–143×，标准 V8 |
| Go 10M 次整数循环 | 0.055–0.062 s | 0.0064–0.0075 s | 约 8–9×；关闭链接 0.058–0.059 s |
| CPython `test_os` | 171.7 s | n/a | 完整上游模块 |
| S3 开发工作流 | 88.9 s | n/a | Bash/Python/Node/TCC/git/apk |

按去掉 CLI 启动后的计算阶段比较:

- C 100M 循环约 12–18×,已接近但不是严格 10×。
- Python 1M 循环约 72–77×，仍显著高于 10×。同一代码关闭块链接时
  约 102–105×，本轮链接收益约 1.33 倍。
- Node jitless 十万次循环约 55–70×。相对更早版本的 379× 的主要收益来自
  批量译码页缓存与内存视图增量维护；Node 空脚本启动从约 5.6 s
  降到约 1.25 s。标准 V8 因为频繁写客体代码页，仍比 jitless 慢。
- Go 10M 循环约 8–9×,已达到 10× 目标附近。

## 跨页链接后的剩余瓶颈

块链接已经把跨页热循环从约 70–76 MIPS 提升到约 415–481 MIPS，但
同样三条指令的同页循环仍有 1.49–1.51 GIPS，换页约慢 3.1–3.6 倍。
剩余成本主要来自每次换页都要：

1. 把当前页的脏寄存器写回 `JitCall.registers`；
2. 退出当前页的栈帧；
3. 在目标页重新建立栈帧，并按目标页自己的寄存器分配重新装入。

也就是说，块链接消除了 C++ 页调度，但还没有消除页边界的寄存器
保存/恢复。要跨过这部分差距，需要把多个热点页组合成 superblock
或 trace，在同一个寄存器分配域内跨块执行，并直接链接后继块。

当前证据给出的收益判断：

- 对“每次都换页”的微循环，superblock/trace 的理论上限接近同页
  三指令循环，即相对当前块链接还有约 **3.5 倍** 空间；
- 对 Python 这类控制流分散、但并非每三条指令换页的工作负载，按路线图
  的 2–4 倍作为工程预期，需用两页或三页 superblock 原型验证；
- 对 Go/Node 这类页内局部性较好的负载，收益会明显低于 Python，主要
  体现在间接跳转和跨页回边。

因此下一步不应继续扩大页缓存，而应做一个两页 superblock 原型：
统一跨页寄存器映射、消除页入口/出口、记录 JALR 目标并直接链接。

## Node/libm FP 指令覆盖

Node 的 `Math.sqrt` 负载暴露出比页边界更直接的阻塞：V8/libm 热路径大量
使用 FSGNJ、FCVT、FMV 和 fcsr CSR，而原批量译码器只覆盖部分 OP-FP。
每条未覆盖指令都会让 JIT 停止、回退 C++ 解释器或 Go 单步，再重新进入
批量执行。

已补充：

- `FSGNJ/FSGNJN/FSGNJX`
- `FCVT.S.D`、`FCVT.D.S`
- `FCVT.W/WU/L/LU.S/D`
- `FCVT.S/D.W/WU/L/LU`
- `FMV.X.W/D`、`FMV.W/D.X`、`FCLASS`
- fflags/frm/fcsr 的 CSR 读写

FMA 仍回退 Go 单步，以避免当前 libm 对精确零和异常标志的差异；它不再是
主要阻塞。本机同一 Node 22 jitless 负载：

| 场景 | 优化前 | 优化后 |
| --- | ---: | ---: |
| Node 1M 次 `Math.sqrt` 循环（`console.time`） | 5.69 s | 2.00–2.13 s |
| 推算 100M 次循环 | 约 9.5 min | 约 3.3 min |

1M 次循环约提升 **2.7–2.8 倍**；相对宿主 Node 仍约 50 倍差距，说明
剩余成本主要是 V8 jitless 解释器本身和大量客体指令，而不是单一 syscall。
Python 1M 整数循环仍约 4.6 s，Python/Node 的常规回归测试保持通过。

## 10× 目标评估

页级 JIT 已消除逐指令分派、寄存器数组往返和大部分 TLB 慢查,
但不能消除客体程序本身的指令工作量。CPython 3.12 的一次整数
循环在 RISC-V 客体中约执行 1,500 条指令;即使每条只花一个宿主
周期,也高于 x86 原生 CPython 一次循环的周期数。Python 要达到
10×,下一步必须做更高层的热点识别与优化(例如 CPython 字节码
级加速、跨基本块超级块/轨迹、常量传播和冗余装入消除),而不是
继续扩大页缓存或批量。

当前结论必须按工作负载陈述:Go 计算热点已达到约 8×;C 接近
10×;Python 单线程解释循环和 Node 启动仍未达到 10×。Node jitless
从约 379× 降到约 55–70×，Python 从约 122× 降到约 72–77×。

3× 目标的指令级可行性、标准 Node 对比与可选后端决策见
[加速路线](acceleration-roadmap.md)。


## Node 的 1 亿次 Math.sqrt 累加

在 linux/amd64 的 CGO 构建中，以下两条命令运行相同的 CommonJS 文件。
从仓库根目录运行，先用 `make build` 生成 CLI。

```sh
node testdata/performance/node-sqrt.cjs
./assistant-sandbox --dir "$PWD/testdata/performance" \
  -c 'node --single-threaded /work/node-sqrt.cjs'
```

`console.time('bench')` 覆盖循环及 V8 在循环期间的优化开销。
宿主 Node 22.18.0 与客体 Node 22.23.5 的三次交替运行中，宿主中位数为
196 ms，客体中位数为 316 ms，均输出 `666666661666.567`。

标准 V8 的 TurboFan 将模块局部累加器保存在浮点寄存器中。VM 在锁定的
内存视图内识别对应的 RISC-V 计数循环，在剩余指令预算内成对计算平方根，
依原顺序逐项累加。中断轮询字节非零、访存无法直接读取、浮点标志或操作数
越出快速路径时，继续按原指令执行。

开发环境默认允许客体页面同时可写和可执行，降低客体 W^X 隔离。
CLI 开发环境默认使用标准 V8；严格客体 W^X 模式使用 jitless。`node -e` 的顶层变量会生成另一种循环，两种
入口的性能需要分别测量。

### 默认交互 REPL

在真实伪终端直接执行 `./assistant-sandbox`，输入 `node`，将上述循环作为
一行粘贴。linux/amd64 上一次实测的 `bench` 时间为 27.530 秒，宿主
Node 22.18.0 REPL 为 0.813 秒。客体输出 `666666661666.567`，下一条
提示符输入 `s` 可读回相同值。REPL 顶层绑定在循环结束后仍可访问，
V8 为这个循环生成的代码涉及数值对象分配和垃圾回收。

## linux/amd64 原生后端性能门禁（X12）

`tests/acceptance/perf-node-check.py` 按 host/guest、guest/host 顺序交替执行
五对真实 PTY 会话。每对分别测量 `Math.sqrt` 与 1 亿次整数异或循环。测试
核对计算结果，并在运行 JavaScript 时发出 Ctrl-C，验证 Node 恢复提示符、
`.exit` 返回 Bash，以及 Bash 仍能执行命令。

| 原生默认 CLI 阶段 | 中位数上限 | 单次上限 |
| --- | ---: | ---: |
| 启动 CLI 到 Bash 提示符 | 1.00 s | 2.00 s |
| 输入 `node` 到 Node 提示符 | 0.30 s | 0.60 s |
| 启动 CLI 到首个 Node 提示符 | 1.25 s | 2.50 s |
| Ctrl-C 到恢复 Node 提示符 | 2.00 s | 4.00 s |
| 中断后输入 `.exit` 到 Bash 提示符 | 2.00 s | 4.00 s |

两个 REPL 循环与六个 Python/Node 场景继续使用客体/宿主中位数比值
上限 3×。六个场景在已启动的客体 Bash 中逐次启动解释器。原生 CI
另用显式 RISC-V 回归 Ctrl-C 后退出，要求 Bash 在 3 秒内就绪，
输入 `node` 后在 10 秒内看到 Node 提示符。

### 2026-11-27 历史基线

2026-11-27 在 AMD Ryzen 7 5700G（16 逻辑 CPU、8 物理核心、
Linux `7.0.0-43-generic`）上实测。宿主与客体 Node 均为
`v22.23.5`，Python 均为 `3.12.16`；Go 为 `1.27.0`。候选二进制
`x12-candidate` 的 sha256 为
`abe3ef5e86f3a207db4281c1eccdfa834ce73d69343c53f2b3ffeec51bc0e9c3`，
源码提交为 `4410716f08124d56bd624ad506078c291247504d`。

历史基线逐轮验证 `666666661666.567` 与 `s` 读回。原始样本、逐对比值、
启动时间、硬件、内核、版本和 `execArgv` 见
[`native-x12-performance.json`](native-x12-performance.json)。

| 指标 | 宿主中位数 | 客体中位数 | 比值 |
| --- | ---: | ---: | ---: |
| Node REPL `bench` | 703.236 ms | 778.717 ms | 1.107× |
| Node REPL 启动到首个提示符 | 29.709 ms | 1.409 s | 47.423×（仅记录） |
| Python 启动 | 24.771 ms | 16.315 ms | 0.659× |
| Python 1M 次整数累加 | 84.500 ms | 107.019 ms | 1.266× |
| Python 1 MiB 文件读写 | 24.260 ms | 32.855 ms | 1.354× |
| Node 启动 | 25.704 ms | 42.967 ms | 1.672× |
| Node 100k 次整数累加 | 27.134 ms | 37.395 ms | 1.378× |
| Node 1 MiB 文件读写 | 25.173 ms | 37.685 ms | 1.497× |

该基线的七项计算和脚本测量均低于 3×。完整 REPL 冷启动数据包括
镜像解包、VM 和 namespace 创建，以及 Bash 和 Node 启动。

复验命令：

```sh
make build
python3 tests/acceptance/perf-node-check.py ./assistant-sandbox \
  --host-node /path/to/node-v22.23.5/bin/node \
  --host-python /path/to/python3.12 \
  --output native-performance.json \
  --transcript-dir native-performance-transcripts
python3 -m unittest discover -s tests/acceptance -p 'test_perf_samples.py' -v
```

固定超阈值样本 `perf-over-threshold.json` 的中位数比值为 3.03，
评估器返回退出码 1。单测还验证计算正常时启动超标会失败，以及单次退出
卡顿超过上限会失败。

### 受限会话的默认 CLI

2026-12-02，接入用户态 Linux 前，在当前工作区以普通用户启动同一个
`./assistant-sandbox`。
该会话禁止 user namespace 的 UID 映射，并将 cgroup v2 挂为只读，
默认回退到 RISC-V。两次实测从启动到 Bash 提示符为 0.280–0.295 秒，
从输入 `node` 到 Node 提示符为 2.671–2.736 秒。两次 1 亿次整数
异或循环均超出 45 秒观测窗口。复测时 Ctrl-C 在 0.202 秒内恢复 Node
提示符，`.exit` 在 0.192 秒内返回 Bash。同一二进制在可使用原生后端
的普通用户会话中，五次该循环的中位数为 1.256 秒。

受限会话须在现有宿主权限下运行默认 CLI。启动与计算均按上节同一负载
和门槛验收。接入前的 Node 就绪时间和整数异或循环均未达到该目标。

接入后，同一受限会话的默认 CLI 真实 PTY 复测从启动到 Bash 为 0.769 秒，
从输入 `node` 到提示符为 0.283 秒，整数异或循环在 2.004 秒返回。
计算结果、Ctrl-C 恢复及退出均通过。完整五对性能门禁待复测。
