# 安装、升级和卸载 Assistant Sandbox

Assistant Sandbox 为 Windows x64 和 Linux x86-64 分别发布 CLI 和 Debian 13 镜像包。独立安装器校验发行版的 `SHA256SUMS`，把 CLI 和对应镜像安装到当前用户目录。

## 安装方式

| 方式 | 适用场景 |
| --- | --- |
| 独立安装器 | 一条命令安装，之后通过 `assistant-sandbox self update` 升级 |
| GitHub Releases 便携安装 | 把同一发行版的 CLI 和 `.bundle` 放在同一个目录，自行管理 PATH |
| 离线安装 | 使用预先下载的 CLI、镜像包和同一发行版的 `SHA256SUMS` |
| Go、PyPI 和 npm | 安装开发用 SDK，通过代码调用沙箱运行时 |

### Windows x64 安装

打开 PowerShell 并执行以下命令。

```powershell
& { Write-Host 'Downloading Assistant Sandbox installer...'; $response = Invoke-WebRequest -UseBasicParsing -ErrorAction Stop 'https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install-windows.ps1'; & ([scriptblock]::Create($response.Content)) }
```

看到 `Installed at` 后再运行以下命令。

```powershell
assistant-sandbox --version
assistant-sandbox -c 'echo sandbox-ok'
```

默认安装到 `%LOCALAPPDATA%\Programs\AssistantSandbox\assistant-sandbox.exe`，并加入用户 PATH。日志保存在 `%TEMP%\assistant-sandbox-install.log`。[PowerShell 安装脚本](https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install-windows.ps1) · [Windows 使用指南](windows.md)

### Linux x86-64 安装

```sh
curl -fsSL https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install.sh | sh
"$HOME/.local/bin/assistant-sandbox" --version
"$HOME/.local/bin/assistant-sandbox" doctor
```

没有 `curl` 时，可以用 `wget -qO-` 下载相同的脚本。安装器在需要时为默认的 `~/.local/bin` 更新 shell 配置。打开新终端即可使用 PATH 中的命令。[Shell 安装脚本](https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install.sh)

### GitHub Releases 便携版

Windows 下载 `assistant-sandbox-cli-windows-amd64.exe` 和 `assistant-sandbox-core-windows-amd64.bundle`。Linux 下载 `assistant-sandbox-cli-linux-amd64` 和 `assistant-sandbox-core-linux-amd64.bundle`，执行 `chmod +x assistant-sandbox-cli-linux-amd64`。两个文件放在同一个目录。若镜像保存在其他位置，可用 `ASSISTANT_SANDBOX_BUNDLE` 指定其完整路径。用同一发行版的 `SHA256SUMS` 校验文件。[GitHub Releases](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases/latest)

## 升级和固定版本

退出正在运行的沙箱后，使用以下命令更新由独立安装器安装的 CLI。

```sh
assistant-sandbox self update
```

镜像的 SHA-256 与本地缓存一致时，升级只下载 CLI。Windows 会在当前 CLI 进程退出后完成替换。此前安装内嵌镜像版的用户须重新运行当前页面的独立安装器一次，再用 `self update` 升级。

通过 `--version` 选择已发布的标签。以下命令以 `v0.4.0` 为例。

```sh
curl -fsSL https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install.sh |
  sh -s -- --version v0.4.0
assistant-sandbox self update --version v0.4.0
```

```powershell
$url = 'https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install-windows.ps1'
$installer = [scriptblock]::Create((Invoke-WebRequest -UseBasicParsing -ErrorAction Stop $url).Content)
& $installer -Version v0.4.0
```

如需离线安装，从同一发行版下载对应平台的 CLI、镜像包和 `SHA256SUMS`。Linux 执行 `sh ./install.sh --asset-dir ./release-assets`，Windows 执行 `.\install-windows.ps1 -AssetDirectory .\release-assets`。独立安装后的 CLI 也接受 `self update --asset-dir`。

## 安装目录和 PATH

设置 `ASSISTANT_SANDBOX_INSTALL_DIR` 可选择安装目录。设置 `ASSISTANT_SANDBOX_NO_MODIFY_PATH=1` 可保留现有 PATH 和 shell 配置。`self update` 使用当前独立安装的目录，沿用现有 PATH 设置。

设置 `ASSISTANT_SANDBOX_RELEASE_REPOSITORY=OWNER/REPO` 可从兼容的 GitHub 包仓库安装。安装器会记录该来源，供后续 `self update` 使用。[发布包仓库配置](release/manifest.md)

## 卸载

退出沙箱后，可删除安装目录中的 CLI、`.assistant-sandbox-install`、`.assistant-sandbox-release-repository` 和 `.assistant-sandbox-bundles`。镜像按 SHA-256 缓存，旧缓存可在停止使用对应版本后清理。Linux 用户可以删除 shell 配置中带 `# assistant-sandbox` 的 PATH 行，fish 用户可以删除相应的 `assistant-sandbox.fish`。Windows 用户可以在系统的用户环境变量中移除安装目录。通过 `--dir` 和 `--disk` 使用的数据仍在各自的路径。
