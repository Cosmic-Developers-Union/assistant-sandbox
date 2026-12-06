# 第三方来源与许可

模块依赖(与 [go.mod](go.mod)/[go.sum](go.sum) 固定版本一一对应,
由 [许可核对测试](internal/metadata/licenses_test.go) 在 CI 强制):

- github.com/coder/websocket v1.8.15，ISC。完整许可见 [coder-websocket-LICENSE](licenses/coder-websocket-LICENSE)。
- mvdan.cc/sh/v3 v3.14.0，BSD-3-Clause。来源：https://github.com/mvdan/sh/tree/v3.14.0 ，完整许可见 [mvdan-sh-LICENSE](licenses/mvdan-sh-LICENSE)。
- github.com/mattn/go-runewidth v0.0.23，MIT。来源：https://github.com/mattn/go-runewidth/tree/v0.0.23 ，完整许可见 [go-runewidth-LICENSE](licenses/go-runewidth-LICENSE)。
- github.com/spf13/cobra v1.10.2，Apache-2.0。完整许可见 [spf13-cobra-LICENSE](licenses/spf13-cobra-LICENSE)。
- github.com/inconshreveable/mousetrap v1.1.0（间接），Apache-2.0。完整许可见 [mousetrap-LICENSE](licenses/mousetrap-LICENSE)。
- github.com/spf13/pflag v1.0.10，BSD-3-Clause。来源：https://github.com/spf13/pflag/tree/v1.0.10 ，完整许可见 [spf13-pflag-LICENSE](licenses/spf13-pflag-LICENSE)。
- golang.org/x/crypto v0.56.0，BSD-3-Clause(Go 许可)。来源：https://cs.opensource.google/go/x/crypto/+/v0.56.0 ，完整许可见 [x-crypto-LICENSE](licenses/x-crypto-LICENSE)。
- github.com/klauspost/compress v1.20.5，BSD-3-Clause（`zstd` 等包；`gzhttp` 子包为 Apache-2.0）。来源：https://github.com/klauspost/compress/tree/v1.20.5 ，完整许可见 [klauspost-compress-LICENSE](licenses/klauspost-compress-LICENSE)。
- github.com/clipperhouse/uax29/v2 v2.7.0(间接)，MIT。来源：https://github.com/clipperhouse/uax29/tree/v2.7.0 ，完整许可见 [uax29-LICENSE](licenses/uax29-LICENSE)。
- golang.org/x/sys v0.49.0，BSD-3-Clause(Go 许可)。完整许可见 [x-sys-LICENSE](licenses/x-sys-LICENSE)。
- github.com/hugelgupf/p9 v0.5.1，Apache-2.0。完整许可见 [hugelgupf-p9-LICENSE](licenses/hugelgupf-p9-LICENSE)。
- github.com/u-root/uio，BSD-3-Clause。完整许可见 [u-root-uio-LICENSE](licenses/u-root-uio-LICENSE)。
- github.com/gofrs/flock v0.13.0，BSD-3-Clause。完整许可见 [gofrs-flock-LICENSE](licenses/gofrs-flock-LICENSE)。
- golang.org/x/term v0.46.0，BSD-3-Clause(Go 许可)。完整许可见 [x-term-LICENSE](licenses/x-term-LICENSE)。
- github.com/klauspost/compress v1.20.5，BSD-3-Clause。来源：https://github.com/klauspost/compress/tree/v1.20.5 ，完整许可见 [klauspost-compress-LICENSE](licenses/klauspost-compress-LICENSE)。
- github.com/modelcontextprotocol/go-sdk v1.9.0，Apache-2.0 和 MIT。完整许可见 [mcp-go-sdk-LICENSE](licenses/mcp-go-sdk-LICENSE)。
- github.com/google/jsonschema-go v0.4.3，MIT。完整许可见 [jsonschema-go-LICENSE](licenses/jsonschema-go-LICENSE)。
- github.com/segmentio/asm v1.1.3 和 github.com/segmentio/encoding v0.5.4，MIT。完整许可见 [segmentio-asm-LICENSE](licenses/segmentio-asm-LICENSE) 和 [segmentio-encoding-LICENSE](licenses/segmentio-encoding-LICENSE)。
- github.com/yosida95/uritemplate/v3 v3.0.2，BSD-3-Clause。完整许可见 [uritemplate-LICENSE](licenses/uritemplate-LICENSE)。
- golang.org/x/oauth2 v0.35.0、golang.org/x/sync v0.24.0 和 golang.org/x/time v0.15.0，BSD-3-Clause。三者使用相同的 [Go 许可文本](licenses/x-crypto-LICENSE)。

内嵌与适配代码:

- Windows 工作区通过 cap-std 和 cap-fs-ext v4.0.3 限制访问范围。采用 [MIT 许可](licenses/cap-std-MIT)。
- QEMU 通道用 getrandom v0.4.3 生成会话令牌。采用 [MIT 许可](licenses/getrandom-MIT)。
- noVNC v1.7.0，MPL-2.0。浏览器发行文件和源码地址见 [noVNC 许可清单](internal/desktopview/viewer/LICENSE.txt)。

- 内嵌 UML 的加载器与 libc 来自 Debian trixie amd64 的 glibc 2.41-12+deb13u5。
  来源为 [Debian glibc 源码包](https://sources.debian.org/src/glibc/2.41-12%2Bdeb13u5/)。
  许可见 [Debian 版权清单](licenses/debian-glibc-COPYRIGHT) 和 [LGPL-2.1](licenses/LGPL-2.1.txt)。

- github.com/dypflying/go-qcow2lib v1.0.0，MIT。来源提交为
  `388d1f6ce009bd05dd3fe0893502a5416c5b3a50`，适配后由调用方提供内存或文件 I/O。
  完整许可见 [go-qcow2lib LICENSE](internal/third_party/qcow2lib/LICENSE)。

- qiangli/coreutils 命令适配来源，MIT。来源：https://github.com/qiangli/coreutils ，保留许可见 [qiangli-coreutils-LICENSE](licenses/qiangli-coreutils-LICENSE)。
- GoAWK 客体适配代码，MIT；保留的版权与许可见 [LICENSE.txt](userland/toolcompat/goawk/LICENSE.txt)。

- 内嵌 Linux 6.18.66 用户态内核，GPL-2.0-only。源码与补丁的构建入口见
  [build-uml.sh](guest/hostroot/build-uml.sh) 和 [Linux 源码包](https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.66.tar.xz)。
  完整许可见 [GPL-2.0](licenses/GPL-2.0.txt)。
- Debian 13 基础镜像由 [mmdebstrap 包清单](guest/hostroot/build-debian-rootfs.sh) 生成。
  Debian 用户态软件的版权及许可随客体各包的 `/usr/share/doc/*/copyright` 提供。
  启动用 BusyBox 来自同一镜像的 `busybox-static` 包。
- `xterm-ghostty` 的 terminfo 来自 [Ghostty v1.4.0 源码](https://github.com/ghostty-org/ghostty/blob/v1.4.0/src/terminfo/ghostty.zig)，使用 `tic -x` 编译。完整许可见 [Ghostty LICENSE](licenses/ghostty-LICENSE)。
