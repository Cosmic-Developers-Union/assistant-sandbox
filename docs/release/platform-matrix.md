# 运行与发布矩阵

目标客体为 Linux / glibc，默认 rootfs 为 Debian 13，目标客体架构为 amd64 与 arm64。

| 宿主 | 客体架构目标 | 当前状态 |
|---|---|---|
| Linux amd64 | amd64 | 内嵌 UML 可运行，发布二进制有真实客体和 PTY 验收 |
| Linux arm64 | arm64 | 待实现执行后端，CI 检查 Go 源码交叉构建 |
| Windows | amd64、arm64 | 待实现执行后端，CI 检查 amd64 和 arm64 Go 源码交叉构建 |
| macOS | amd64、arm64 | 待实现执行后端，CI 检查 amd64 和 arm64 Go 源码交叉构建 |
| Android | amd64、arm64 | 待实现执行后端，CI 检查 arm64 Go 源码交叉构建 |

`make release` 构建 Linux amd64 CLI，生成 SHA256 以及 Go 模块清单。发布工作流先建草稿，从发布服务重新下载产物，验证摘要、架构、版本，并用真实 PTY 验证 Bash 与 Node。CI 的交叉构建属于源码可移植性检查。

RISC-V 执行器及 Web/WASI 目标已退役。旧快照格式保留一次性数据导入。
