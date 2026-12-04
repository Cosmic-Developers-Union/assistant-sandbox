# 发布资产

`make release` 生成 Linux 发布文件。GitHub 标签工作流使用 `make windows` 构建并验收 Windows 可执行文件，然后将它加入发布目录和校验清单。

| 资产 | 内容 |
|---|---|
| `assistant-sandbox-linux-amd64` | CLI、内嵌 Linux 用户态内核、Debian 13 基础镜像和 QCOW2 模板 |
| `assistant-sandbox-windows-amd64.exe` | CLI、内嵌 QEMU、Debian 13 基础镜像和 QCOW2 模板 |
| `assistant-sandbox-core-linux-amd64.bundle` | 三个 Linux SDK 共用的客体镜像 |
| `assistant-sandbox-go-linux-amd64.tar.gz` | Go SDK 的 Rust 静态库 |
| `assistant_sandbox-*.whl`、`assistant-sandbox-*.tgz` | Linux amd64 Python 和 TypeScript SDK |
| `SBOM.txt` | Go 和 Rust 构建依赖 |
| `SHA256SUMS` | 发布文件的校验值 |

基础包清单由 [Debian 镜像生成器](../../guest/hostroot/build-debian-rootfs.sh) 管理。
运行验证范围见 [平台矩阵](platform-matrix.md)，第三方来源见 [许可清单](../../THIRD_PARTY.md)。
