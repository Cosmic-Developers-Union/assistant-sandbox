# 在 Windows x64 安装、使用和升级 Assistant Sandbox

Assistant Sandbox Windows x64 版分为 CLI 和客体镜像包。镜像包含 QEMU TCG、Linux 内核和 Debian 13。普通 Windows 用户可以从 PowerShell 启动 Bash、运行脚本或打开浏览器桌面。运行发行版无需开启 WSL、Hyper-V 或 Docker。

## 安装到当前用户

在 PowerShell 中执行以下命令。脚本校验下载后安装到 `$env:LOCALAPPDATA\Programs\AssistantSandbox\assistant-sandbox.exe`，并将目录添加到当前用户的 PATH。[下载 PowerShell 安装脚本](https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install-windows.ps1) · [完整安装指南](installation.md)

```powershell
& { Write-Host 'Downloading Assistant Sandbox installer...'; $response = Invoke-WebRequest -UseBasicParsing -ErrorAction Stop 'https://raw.githubusercontent.com/Cosmic-Developers-Union/assistant-sandbox/main/internal/installer/install-windows.ps1'; & ([scriptblock]::Create($response.Content)) }
```

下载安装包时，PowerShell 会显示已下载大小和速度，服务器提供文件大小时也会显示百分比。安装日志每隔约五秒记录一次进度。看到 `Installed at` 后，检查安装版本和 Bash。

```powershell
assistant-sandbox --version
assistant-sandbox -c 'echo sandbox-ok'
```

如果 PowerShell 因下载标记拒绝执行，请在确认脚本来源并检查脚本后对该文件运行 `Unblock-File -LiteralPath .\install-windows.ps1`。如果单位策略仍禁止执行 PowerShell 脚本，可使用下方的便携模式。

## 运行 Bash、共享项目和打开桌面

先将 PowerShell 切到你的项目目录。传给 `-c` 的 Bash 脚本使用单引号，避免 PowerShell 提前展开脚本中的 `$变量`。

```powershell
assistant-sandbox --dir "$($PWD.Path)"
assistant-sandbox --dir "$($PWD.Path)" -c 'pwd; cat /etc/os-release; python3 --version; node --version'
assistant-sandbox desktop --dir "$($PWD.Path)" --open
```

`--dir` 将 Windows 目录挂载到 `/root/workspace`。如只需读取项目文件，可加 `--read-only`。NTFS 工作区沿用 Windows 权限和大小写规则；需要 Linux 文件权限或符号链接时，可使用独立 QCOW2 工作盘。[存储说明](../README.md#存储和目录)

在当前项目目录之外创建独立的系统盘目录，可以保留客体中通过 APT 安装的软件。

```powershell
$dataDir = Join-Path $env:LOCALAPPDATA 'AssistantSandbox\Data'
New-Item -ItemType Directory -Force -Path $dataDir | Out-Null
$systemDisk = Join-Path $dataDir 'debian.qcow2'
assistant-sandbox --dir "$($PWD.Path)" --disk "$systemDisk"
```

## 更新或升级 Windows CLI

1. 在 Bash 中执行 `exit`，关闭正在运行的沙箱和桌面会话。
2. 运行 `assistant-sandbox self update`，并等待安装器报告结果。本地已有同一 SHA-256 的镜像时，只下载 CLI。首次从内嵌镜像版迁移时，重新运行本页的安装脚本。
3. 运行 `assistant-sandbox --version` 和 `assistant-sandbox doctor`，然后用原来的 `--dir` 和 `--disk` 路径启动项目。

使用 `-Version` 可以固定到已发布标签。离线安装时，把该发行版的 CLI、Windows `.bundle` 和 `SHA256SUMS` 放在同一个目录，并通过 `-AssetDirectory` 指向它。

```powershell
.\install-windows.ps1 -Version vX.Y.Z
.\install-windows.ps1 -AssetDirectory .\release-assets
```

## 便携运行

下载 `assistant-sandbox-cli-windows-amd64.exe` 和 `assistant-sandbox-core-windows-amd64.bundle`，并把它们放在同一个目录。可以用 `Get-FileHash -Algorithm SHA256` 核对同一发行版的 `SHA256SUMS`。

```powershell
.\assistant-sandbox-cli-windows-amd64.exe --version
.\assistant-sandbox-cli-windows-amd64.exe --dir "$($PWD.Path)" -c 'echo sandbox-ok'
```

升级便携版时，先退出沙箱，再使用新发行版配套的 CLI 和镜像文件。

## 故障排查

| 现象 | 操作 |
| --- | --- |
| 找不到 `assistant-sandbox`，或仍执行旧版 | 用 `Get-Command assistant-sandbox -All` 查看命令实际指向，重新打开 PowerShell，或直接运行安装目录中的 EXE。 |
| 安装失败或长时间停在下载 | 用 `Get-Content (Join-Path $env:TEMP 'assistant-sandbox-install.log') -Tail 30` 查看下载地址、校验和失败日志。若 GitHub 下载不可用，可使用离线安装。 |
| `doctor` 显示 `guest startup` 或启动超时 | 运行 `assistant-sandbox doctor --memory 768m --debug`，查看客体启动日志。检查可用内存及 `TEMP` 所在本地磁盘的剩余空间。 |
| `doctor` 显示 `workspace` | 运行 `assistant-sandbox doctor --dir "$($PWD.Path)" --debug`，并确认当前 Windows 用户可以读取所选目录。诊断使用只读挂载。 |
| 升级时无法替换 EXE | 退出所有 Assistant Sandbox 进程后重试，包括用 CLI 打开的桌面或 Host API 会话。 |
| 旧发行版没有 `doctor` | 直接用 `-c 'echo sandbox-ok'` 测试客体，或升级到提供 `doctor` 的版本。 |

需要提交问题时，附上 `assistant-sandbox --version` 的输出、运行命令和 `doctor --debug` 日志。[反馈问题](https://github.com/Cosmic-Developers-Union/assistant-sandbox/issues)
