# 安装、升级和卸载 Assistant Sandbox

Assistant Sandbox 为 Windows x64 和 Linux x86-64 分别发布 CLI 和 Debian 13 镜像包。独立安装器使用发行版的 `SHA256SUMS` 校验 CLI，再将 CLI 安装到当前用户目录。首次运行沙箱时，CLI 下载对应的镜像包，在标准错误输出显示进度，校验内置的 SHA-256 后保存到用户缓存。

## 安装方式

| 方式 | 适用场景 |
| --- | --- |
| 独立安装器 | 一条命令安装，之后通过 `assistant-sandbox self update` 升级 |
| GitHub Releases 便携安装 | 下载 CLI 并自行管理 PATH，首次启动沙箱时自动获取镜像 |
| 离线安装 | 使用预先下载的 CLI 和 `SHA256SUMS`，运行时指向本地镜像包 |
| Go、PyPI 和 npm | 安装开发用 SDK，通过代码调用沙箱运行时 |

### Windows x64 安装

打开 PowerShell 并执行以下命令。

```powershell
& { Write-Host 'Downloading Assistant Sandbox installer...'; $response = Invoke-WebRequest -UseBasicParsing -ErrorAction Stop 'https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install-windows.ps1'; & ([scriptblock]::Create($response.Content)) }
```

看到 `Installed at` 后再运行以下命令。

```powershell
assistant-sandbox --version
assistant-sandbox -c 'echo sandbox-ok'
```

默认安装到 `%LOCALAPPDATA%\Programs\AssistantSandbox\assistant-sandbox.exe`，并加入用户 PATH。日志保存在 `%TEMP%\assistant-sandbox-install.log`。[PowerShell 安装脚本](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install-windows.ps1) · [Windows 使用指南](windows.md)

### Linux x86-64 安装

```sh
curl -fsSL https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install.sh | sh
"$HOME/.local/bin/assistant-sandbox" --version
"$HOME/.local/bin/assistant-sandbox" doctor
```

没有 `curl` 时，可以用 `wget -qO-` 下载相同的脚本。安装器在需要时为默认的 `~/.local/bin` 更新 shell 配置。打开新终端即可使用 PATH 中的命令。[Shell 安装脚本](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest/download/install.sh)

### GitHub Releases 便携版

Windows 下载 `assistant-sandbox-cli-windows-amd64.exe`。Linux 下载 `assistant-sandbox-cli-linux-amd64`，执行 `chmod +x assistant-sandbox-cli-linux-amd64`。离线使用时，从同一发行版下载对应的 `assistant-sandbox-core-*.bundle`，放在 CLI 旁，或将 `ASSISTANT_SANDBOX_BUNDLE` 设为镜像的完整路径。用同一发行版的 `SHA256SUMS` 校验文件。[GitHub Releases](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest)

## 管理客体镜像

| 命令 | 用途 |
| --- | --- |
| `assistant-sandbox images list` | 查看缓存镜像的 SHA-256、大小和路径，以及它是否匹配当前 CLI 的默认镜像 |
| `assistant-sandbox images pull` | 提前下载并校验当前 CLI 对应的镜像，供下次启动时使用 |
| `assistant-sandbox images update` | 通过签名 APT 源更新客体代理，复用已有 Debian 基础镜像 |
| `assistant-sandbox images update --debian` | 同时应用当前 Debian 发行版的软件和安全更新 |
| `assistant-sandbox images rm SHA256` | 退出沙箱后，使用列表中的完整 SHA-256 删除缓存镜像 |

镜像缓存和 CLI 分开管理。删除当前镜像后，如果没有可用的本地镜像，下次启动沙箱会重新下载。随 CLI 携带的镜像、手动下载的镜像文件和通过 `ASSISTANT_SANDBOX_BUNDLE` 指定的文件可继续直接使用。

基础镜像当前使用 Debian 13（`trixie`）。软件更新成功后，新启动的沙箱以只读方式共享更新层，普通会话写入各自的会话层。已有会话继续使用启动时的版本。更新失败时，原软件层继续可用。长期运行的 `serve` 进程重启后加载最新软件层。

发行版可以内置 APT 源和它的验证公钥。使用自建仓库时，首次更新提供 HTTPS 地址和仓库公钥文件，之后可直接运行 `images update`。

```sh
assistant-sandbox images update --source https://packages.example.org/apt --keyring ./assistant-sandbox-archive.gpg
```

## 升级和固定版本

退出正在运行的沙箱后，使用以下命令更新由独立安装器安装的 CLI。

```sh
assistant-sandbox self update
```

`self update` 由 Go 完成下载、校验和替换，也可以使用别名 `self upgrade`。更新只获取 CLI 和校验清单。如果旧版自更新失败，可以重新运行最新安装器来升级。

CLI 按 SHA-256 查找本地基础镜像。代理的小版本更新通过 APT 发布，只需下载软件包和必要的仓库元数据或依赖。切换 Debian 版本或重新发布底层镜像时，可以用 `images pull` 提前下载新的镜像。

Linux 安装器和 `self update` 接受 `--version TAG`，Windows 安装器接受 `-Version TAG`。固定到 `v0.4.0` 时，请提供同一发行版的本地镜像。

```sh
sh ./install.sh --version vX.Y.Z
assistant-sandbox self update --version vX.Y.Z
```

```powershell
.\install-windows.ps1 -Version vX.Y.Z
```

如需离线安装，从同一发行版下载对应平台的 CLI、镜像包和 `SHA256SUMS`。Linux 执行 `sh ./install.sh --asset-dir ./release-assets`，Windows 执行 `.\install-windows.ps1 -AssetDirectory .\release-assets`。独立安装后的 CLI 也接受 `self update --asset-dir`。运行沙箱前，把镜像放到 CLI 安装目录，或设置 `ASSISTANT_SANDBOX_BUNDLE` 指向原文件。

## 安装目录和 PATH

设置 `ASSISTANT_SANDBOX_INSTALL_DIR` 可选择安装目录。设置 `ASSISTANT_SANDBOX_NO_MODIFY_PATH=1` 可保留现有 PATH 和 shell 配置。`self update` 使用当前独立安装的目录，沿用现有 PATH 设置。

设置 `ASSISTANT_SANDBOX_RELEASE_REPOSITORY=OWNER/REPO` 可从兼容的 GitHub 包仓库安装。安装器会记录该来源，供后续 `self update` 使用。[发布包仓库配置](release/manifest.md)

## 卸载

退出沙箱后，可删除安装目录中的 CLI、`.assistant-sandbox-install`、`.assistant-sandbox-release-repository`、`.assistant-sandbox-update.lock`、`.assistant-sandbox-previous.exe` 和 `.assistant-sandbox-bundles`。CLI 下载的镜像按 SHA-256 保存在 Linux 的 `$XDG_CACHE_HOME/assistant-sandbox/bundles`（默认 `~/.cache/assistant-sandbox/bundles`）或 Windows 的 `%LOCALAPPDATA%\assistant-sandbox\bundles`，退出沙箱后可清理旧缓存。Linux 用户可以删除 shell 配置中带 `# assistant-sandbox` 的 PATH 行，fish 用户可以删除相应的 `assistant-sandbox.fish`。Windows 用户可以在系统的用户环境变量中移除安装目录。通过 `--dir` 和 `--disk` 使用的数据仍在各自的路径。
