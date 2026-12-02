# 客体工具链

Debian 13 trixie 提供 Linux + glibc 的基础工具。系统镜像的包清单由 [build-debian-rootfs.sh](../../guest/hostroot/build-debian-rootfs.sh) 管理。命令行可用 `dpkg-query` 查询当前环境的实际版本。

```sh
./assistant-sandbox -c 'dpkg-query -W bash coreutils libc6 python3 nodejs npm git tcc'
```

[镜像构建](amd64-rootfs.md)描述更新流程。[发布矩阵](../release/platform-matrix.md)记录各宿主的实现状态。
