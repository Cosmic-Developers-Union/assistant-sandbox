# 运行与发布矩阵

目标客体为 Linux / glibc，默认 rootfs 为 Debian 13，目标客体架构为 amd64 与 arm64。

| 宿主 | 客体架构目标 | 当前状态 |
|---|---|---|
| Linux amd64 | amd64 | Rust 核心通过内嵌 UML 运行，CLI 与三个 SDK 有真实客体验收 |
| Linux arm64 | arm64 | 待实现执行后端，CI 检查 Go 源码交叉构建 |
| Windows | amd64、arm64 | amd64 使用自包含 QEMU TCG 构建，Windows CI 验证客体启动和命令执行。宿主目录共享与 arm64 待实现 |
| macOS | amd64、arm64 | 待实现执行后端，CI 检查 amd64 和 arm64 Go 源码交叉构建 |
| Android | amd64、arm64 | 待实现执行后端，CI 检查 arm64 Go 源码交叉构建 |

`make release` 构建 Linux amd64 CLI、独立核心包、Python wheel 和 npm 包，并生成 SHA256 与依赖清单。发布工作流从草稿重新下载产物，验证摘要、架构、版本和核心包，再用真实 PTY 验证 Bash 与 Node。CI 的交叉构建属于源码可移植性检查。

RISC-V 执行器已退役。旧快照格式由 UML 路线提供一次性数据导入。Nano 的 Bash 兼容解释器和虚拟文件系统可编译为浏览器 WebAssembly。
