# Linux 客体和宿主平台

本决策取代旧的 RISC-V 与 Web 运行目标。历史 ADR 和基准保留了各自版本的设计记录。

## 客体契约

客体为 Linux，使用 glibc ABI。目标架构为 amd64 和 arm64，基础用户空间使用 Debian 13，通过 mmdebstrap 管理。Linux amd64 使用内嵌的 UML 内核。其余宿主与架构的实现状态见 [平台矩阵](../release/platform-matrix.md)。

rootfs 与执行后端之间的契约是可引导的同架构基础镜像及明确的用户态 ABI。接入其他发行版属于独立特性。它需要单独选择基础镜像并验证持久层与所选镜像相容。

## 文件布局

下表描述 CLI 与 Go、Python、TypeScript SDK 共用的客体布局。旧 `instance` 接口沿用历史布局。

| 路径 | 用途 |
|---|---|
| `/` | OverlayFS 合并视图。内嵌基础块设备按只读挂载，系统修改进入可写层。 |
| `/usr` | 发行版软件和 glibc，使用 Debian 的 merged-/usr 布局。APT 的修改写入系统可写层。 |
| `/etc` | 系统配置。 |
| `/var/lib`、`/var/cache`、`/var/log` | APT、dpkg 和服务的状态、缓存及日志，随系统可写层生命周期管理。 |
| `/run`、`/tmp`、`/dev/shm` | 临时运行数据，使用 tmpfs。客体启动辅助文件位于 `/run/assistant-sandbox`。 |
| `/root` | 当前交互用户的主目录。客体内的 root 可直接运行 APT。 |
| `$HOME/workspace` | 独立工作区。默认 tmpfs，也可挂载授权的宿主目录或独立 QCOW2。 |
| `$XDG_CONFIG_HOME`、`$XDG_DATA_HOME`、`$XDG_STATE_HOME`、`$XDG_CACHE_HOME` | 分别对应 `$HOME/.config`、`$HOME/.local/share`、`$HOME/.local/state` 和 `$HOME/.cache`。 |
| `$XDG_RUNTIME_DIR` | `/run/user/0`，权限为 `0700`，退出后随客体销毁。 |

将来提供独立用户身份时，工作区和 XDG 路径随客体账户的 `HOME` 和 UID 调整。目录布局依据 [UAPI.9](https://uapi-group.org/specifications/specs/linux_file_system_hierarchy/)、[FHS](https://refspecs.linuxfoundation.org/FHS_3.0/fhs/index.html) 与 [XDG Base Directory](https://specifications.freedesktop.org/basedir/)。
