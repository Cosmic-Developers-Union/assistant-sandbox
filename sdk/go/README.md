# Go SDK

Go SDK 使用 cgo 调用 Rust 静态库。在仓库根目录运行 `make build` 后，可以用内嵌的客体镜像运行[示例](examples/shell/main.go)。

```sh
go run ./sdk/go/examples/shell ./assistant-sandbox
```

示例在同一个 Bash 中执行两次命令，输出 `hello from /tmp`，随后销毁客体。

其他 Go 模块可以导入 `github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go`。解压与模块版本及宿主平台相符的 `assistant-sandbox-go-*.tar.gz`，然后将静态库目录加入链接器搜索路径。

```sh
CGO_ENABLED=1 CGO_LDFLAGS="-L/absolute/path/to/library" go build ./...
```

Linux amd64 使用 `assistant-sandbox-core-linux-amd64.bundle`，Windows amd64 使用 `assistant-sandbox-core-windows-amd64.bundle`。Windows 使用 MinGW-w64 GCC 链接静态库。
