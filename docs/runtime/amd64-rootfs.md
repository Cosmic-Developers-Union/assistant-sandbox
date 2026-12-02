# Debian 13 基础镜像

`make build` 使用仓库中已生成的镜像，产物运行时自带 Linux 内核、glibc 和 Debian 用户态。

维护者在 Debian amd64 构建机上安装 mmdebstrap、Debian 归档密钥、e2fsprogs、tar 和 zstd，然后运行 `make rootfs`。生成器从 Debian trixie 归档安装基础包，把 rootfs 打包为只读 ext4 QCOW2，并生成启动助手和空白写层。包清单由 [build-debian-rootfs.sh](../../guest/hostroot/build-debian-rootfs.sh) 管理。

同一 rootfs 生成器接受 `amd64` 和 `arm64`。原生 arm64 构建机可用它生成 Debian tar，arm64 的宿主执行后端独立实现。

宿主只读镜像与客体的 OverlayFS 可写层有独立的生命周期。默认写层留在内存中。`--disk IMAGE` 让系统写层保存在指定的 QCOW2 文件。APT 通过客体的 Debian 归档代理访问 Debian 官方仓库。

构建工具说明见 [Debian mmdebstrap 手册](https://manpages.debian.org/trixie/mmdebstrap/mmdebstrap.1.en.html)。
