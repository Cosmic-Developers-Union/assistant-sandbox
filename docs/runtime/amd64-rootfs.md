# Debian 13 基础镜像

`make build` 用 Debian 构建容器生成客体内核和用户态，再把它们嵌入独立可执行文件。构建缓存按源码输入的摘要复用。GitHub Actions 使用同一个构建入口，生成的镜像通过工作流缓存复用。

## 更新与发布

1. 在 [build-debian-rootfs.sh](../../guest/hostroot/build-debian-rootfs.sh) 维护基础包清单。同一包清单需要刷新时，更新脚本的 `SOURCE_DATE_EPOCH`，构建会生成新的镜像缓存。Python 环境用 `python3 -m venv .venv`，随后用 `.venv/bin/python -m pip` 管理项目依赖。
2. 运行 `make build`。构建容器从 Debian trixie 归档安装软件包，生成只读 ext4 QCOW2、启动助手和空白写层。内核源码使用 Debian Snapshot 地址并校验 SHA256。
3. 提交源码和包清单。测试工作流生成镜像并执行 Shell、PTY 和 Work 验收。给通过验收的提交打版本标签，发布工作流会生成、下载验证并发布独立二进制。

同一 rootfs 生成器接受 `amd64` 和 `arm64`。原生 arm64 构建机可用它生成 Debian tar，arm64 的宿主执行后端独立实现。

宿主只读镜像与客体的 OverlayFS 可写层有独立的生命周期。默认写层留在内存中。`--disk IMAGE` 让系统写层保存在指定的 QCOW2 文件。更换 CLI 会更新基础镜像，持久写层中的文件优先于基础镜像。APT 通过客体的 Debian 归档代理访问 Debian 官方仓库。

构建工具说明见 [Debian mmdebstrap 手册](https://manpages.debian.org/trixie/mmdebstrap/mmdebstrap.1.en.html)。
