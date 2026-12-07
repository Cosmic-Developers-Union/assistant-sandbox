# 发布资产

`make release` 生成 Linux 发布文件。Linux CLI 和它链接的宿主 Rust 运行时使用 Zig 和 musl 静态链接。Debian guest 镜像继续使用 glibc，Go SDK 静态库继续使用 GNU 工具链。GitHub 标签工作流构建 Windows CLI 和镜像包，将两者加入校验清单，并在发布前验收组合。

| 资产 | 内容 |
|---|---|
| `assistant-sandbox-cli-linux-amd64` | Linux CLI 和宿主运行时 |
| `assistant-sandbox-cli-windows-amd64.exe` | Windows CLI 和宿主运行时 |
| `assistant-sandbox-core-linux-amd64.bundle` | Debian 13、UML 和 QEMU 客体内核、客体代理和 QCOW2 模板 |
| `assistant-sandbox-core-windows-amd64.bundle` | Windows CLI 和 SDK 共用的 Debian 13 客体包，含内嵌 QEMU（WHPX / TCG） |
| `assistant-sandbox-guest-agent-amd64.deb` | Linux 和 Windows 客体共用的 Debian 13（`trixie`）代理包 |
| `assistant-sandbox-go-linux-amd64.tar.gz` | Go SDK 的 Rust 静态库 |
| `assistant_sandbox-*.whl`、`assistant-sandbox-*.tgz` | Linux amd64 Python 和 TypeScript SDK |
| `SBOM.txt` | Go 和 Rust 构建依赖 |
| `SHA256SUMS` | 发布文件的校验值 |

## 单独构建和复用镜像

- `make linux-bundle` 和 `make windows-bundle` 单独生成镜像包。
- `make linux-cli LINUX_BUNDLE=/path/to/linux.bundle` 和 `make windows-cli WINDOWS_BUNDLE=/path/to/windows.bundle` 针对现有包构建 CLI。CLI 记录默认镜像包的 SHA-256，并在首次需要时从当前版本的发布仓库下载。独立安装器只下载 CLI 和校验清单。
- 发布时自动比较上一公开发行版的基础镜像构建输入。Debian 构建脚本、内核、协议、依赖和 QEMU 打包输入相同时，复用两个平台的 `.bundle` 文件及其 SHA-256。仅修改客体代理时，发布新 `.deb`。如果代理改动也要求更新镜像内的初始代理，主动刷新基础镜像。
- 需要主动刷新 Debian 软件包或工具链产物时，设置 GitHub Actions 变量 `REFRESH_GUEST_BUNDLE=true`。如需指定镜像来源，可设置 `GUEST_BUNDLE_RELEASE_TAG` 和 `GUEST_BUNDLE_REPOSITORY`。显式指定的标签优先于自动选择。

## 签名 APT 仓库

在源码仓库的 GitHub Pages 上托管 `/apt/`。GitHub Releases 继续承载安装器、CLI 和基础 bundle。APT 客户端通过 Pages 的固定 HTTPS 地址访问 `dists/` 和 `pool/`。

在 Pages 的 `apt/pool/` 中，把发布产物 `assistant-sandbox-guest-agent-amd64.deb` 存为含版本号的文件，例如 `apt/pool/assistant-sandbox-guest-agent_0.4.4_amd64.deb`。在持有签名密钥的环境生成仓库索引，再部署整个目录。

```sh
sh tools/release/index-guest-apt.sh /path/to/apt-repository SIGNING_KEY_FINGERPRINT
```

发布工作流通过 `GUEST_APT_REPOSITORY` 读取仓库根 HTTPS URL，通过 `GUEST_APT_PUBLIC_KEY_BASE64` 读取 `assistant-sandbox-archive.gpg` 的单行 Base64。将两个变量设置在源码仓库，即可把源和验证公钥内置到 Linux 和 Windows CLI 中。APT 在客体内验证 `InRelease` 和包的校验值。保留旧的包文件和 `by-hash` 索引，使用同一个签名密钥发布同一发行版的更新。

首个支持 APT 更新的版本发布一套新的 Debian 13 基础 bundle。后续代理更新以这套基础镜像为起点。此前发布的 bundle 和软件层不参与迁移。

## 独立包仓库

可将 `Cosmic-Developers-Union/assistant-sandbox-pkg` 用作公开的发行物仓库。先创建一个已初始化的 GitHub 仓库，再在源码仓库设置 `PACKAGE_RELEASE_REPOSITORY` 为目标的 `OWNER/REPO`，并配置能写入该目标仓库 Contents 的 `PACKAGE_RELEASE_TOKEN`。源码仓库的发布验收通过后，`packages` job 会重新下载产物、核对 `SHA256SUMS`，并在包仓库发布相同版本。

安装时设置 `ASSISTANT_SANDBOX_RELEASE_REPOSITORY=OWNER/REPO` 可选用包仓库，安装器会记住来源。也可以手动运行 `sh tools/release/publish-packages.sh SOURCE_OWNER/REPO PACKAGE_OWNER/REPO VERSION` 同步已经发布的版本。

基础包清单由 [Debian 镜像生成器](../../guest/hostroot/build-debian-rootfs.sh) 管理。
运行验证范围见 [平台矩阵](platform-matrix.md)，第三方来源见 [许可清单](../../THIRD_PARTY.md)。
