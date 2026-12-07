# 发布资产

`make release` 生成 Linux 发布文件。Linux CLI 和它链接的宿主 Rust 运行时使用 Zig 和 musl 静态链接。Debian guest 镜像继续使用 glibc，Go SDK 静态库继续使用 GNU 工具链。GitHub 标签工作流构建 Windows CLI 和镜像包，将两者加入校验清单，并在发布前验收组合。

| 资产 | 内容 |
|---|---|
| `assistant-sandbox-cli-linux-amd64` | Linux CLI 和宿主运行时 |
| `assistant-sandbox-cli-windows-amd64.exe` | Windows CLI 和宿主运行时 |
| `assistant-sandbox-core-linux-amd64.bundle` | Debian 13、UML 和 QEMU 客体内核、客体代理和 QCOW2 模板 |
| `assistant-sandbox-core-windows-amd64.bundle` | Windows CLI 和 SDK 共用的 Debian 13 客体包，含内嵌 QEMU（WHPX / TCG） |
| `assistant-sandbox-go-linux-amd64.tar.gz` | Go SDK 的 Rust 静态库 |
| `assistant_sandbox-*.whl`、`assistant-sandbox-*.tgz` | Linux amd64 Python 和 TypeScript SDK |
| `SBOM.txt` | Go 和 Rust 构建依赖 |
| `SHA256SUMS` | 发布文件的校验值 |

## 单独构建和复用镜像

- `make linux-bundle` 和 `make windows-bundle` 单独生成镜像包。
- `make linux-cli LINUX_BUNDLE=/path/to/linux.bundle` 和 `make windows-cli WINDOWS_BUNDLE=/path/to/windows.bundle` 针对现有包构建 CLI。CLI 记录默认镜像包的 SHA-256，并在首次需要时从当前版本的发布仓库下载。独立安装器只下载 CLI 和校验清单。
- 对于仅更新 CLI 的标签发布，在源码仓库设置 GitHub Actions 变量 `GUEST_BUNDLE_RELEASE_TAG`，指向一个已有的分包发行版。可通过 `GUEST_BUNDLE_REPOSITORY` 指定镜像所在仓库。工作流会校验并复用两个平台的镜像，照常验收新 CLI。清除该标签变量后，下次发布重新构建镜像。

## 独立包仓库

可将 `Cosmic-Developers-Union/assistant-sandbox-pkg` 用作公开的发行物仓库。先创建一个已初始化的 GitHub 仓库，再在源码仓库设置 `PACKAGE_RELEASE_REPOSITORY` 为目标的 `OWNER/REPO`，并配置能写入该目标仓库 Contents 的 `PACKAGE_RELEASE_TOKEN`。源码仓库的发布验收通过后，`packages` job 会重新下载产物、核对 `SHA256SUMS`，并在包仓库发布相同版本。

安装时设置 `ASSISTANT_SANDBOX_RELEASE_REPOSITORY=OWNER/REPO` 可选用包仓库，安装器会记住来源。也可以手动运行 `sh tools/release/publish-packages.sh SOURCE_OWNER/REPO PACKAGE_OWNER/REPO VERSION` 同步已经发布的版本。

基础包清单由 [Debian 镜像生成器](../../guest/hostroot/build-debian-rootfs.sh) 管理。
运行验证范围见 [平台矩阵](platform-matrix.md)，第三方来源见 [许可清单](../../THIRD_PARTY.md)。
