# 发布资产

发布目录由 `make release` 生成。

| 资产 | 内容 |
|---|---|
| `assistant-sandbox-linux-amd64` | CLI、内嵌 Linux 用户态内核、Debian 13 基础镜像和 QCOW2 模板 |
| `SBOM.txt` | Go 模块构建信息 |
| `SHA256SUMS` | 下载二进制及模块清单的校验值 |

基础包清单由 [Debian 镜像生成器](../../guest/hostroot/build-debian-rootfs.sh) 管理。
运行验证范围见 [平台矩阵](platform-matrix.md)，第三方来源见 [许可清单](../../THIRD_PARTY.md)。
