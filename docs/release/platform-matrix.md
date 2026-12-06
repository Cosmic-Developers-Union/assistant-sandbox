# 运行与发布矩阵

目标客体为 Linux / glibc，默认 rootfs 为 Debian 13，目标客体架构为 amd64 与 arm64。

| 宿主 | 客体架构目标 | 当前状态 |
|---|---|---|
| Linux amd64 | amd64 | Rust 核心通过内嵌 UML 运行，CLI 与三个 SDK 有真实客体验收 |
| Linux arm64 | arm64 | 待实现执行后端，CI 检查 Nano 交叉构建 |
| Windows | amd64、arm64 | amd64 使用自包含 QEMU TCG，支持共享工作区、QCOW2、MCP 和 noVNC。Windows arm64 后端待实现 |
| macOS | amd64、arm64 | 待实现执行后端，CI 检查 Nano 的 amd64 和 arm64 交叉构建 |
| Android | amd64、arm64 | 待实现执行后端，CI 检查 Nano 的 arm64 交叉构建 |

`make release` 构建 Linux amd64 CLI、客体镜像、Go 静态库、PyO3 wheel 和 Node-API npm 包，打包 Windows 安装脚本，并生成 SHA256 与依赖清单。`make windows` 构建 Windows amd64 CLI。标签工作流验证 Windows 安装、升级、`doctor` 及标准用户会话，再将 Windows 与 Linux 的可执行文件发布到同一个 GitHub Release。发布工作流从草稿重新下载文件并核对摘要与架构，在 Linux 上运行 Bash、Node、MCP 和桌面验收。[Windows 安装和升级](../windows.md)

标签发布验收完成后，GitHub Actions 将 Linux amd64 Python wheel 上传到 PyPI，并将含 Linux amd64 Node-API 模块的包上传到 npm。Linux 构建工具需要 Zig 和 cargo-zigbuild，Python wheel 使用 `manylinux_2_28_x86_64`。

PyPI 的 Publishing 设置需授权 GitHub 仓库 `Cosmic-Developers-Union/assistant-sandbox`、`release.yml` 和环境 `pypi`。首次发布前使用 Pending Publisher。npm 的 Trusted Publisher 使用同一仓库和工作流，指定环境 `npm` 并允许直接发布。首次注册 npm 包时，通过 npm 账号发布 GitHub Release 中已经验收的 tarball。完成 Trusted Publisher 配置后，标签发布会通过 GitHub Actions 上传新版本，并等到 npm 返回与验收产物一致的完整性摘要。 [PyPI 首次发布](https://docs.pypi.org/trusted-publishers/creating-a-project-through-oidc/) [npm Trusted Publishing](https://docs.npmjs.com/trusted-publishers/)


Windows 工作区使用 NTFS 权限和大小写规则。需要 Linux 符号链接或完整的 Unix 文件权限时，可以用 QCOW2 作为工作区。

RISC-V 执行器已退役。旧快照格式由 UML 路线提供一次性数据导入。Nano 的 Bash 兼容解释器和虚拟文件系统可编译为浏览器 WebAssembly。
