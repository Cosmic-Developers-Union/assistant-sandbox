# Python SDK

Python SDK 使用 PyO3 绑定 Rust。安装与宿主平台相符的发布 wheel，然后将 CLI 作为镜像路径传给[示例](examples/shell.py)。

```sh
python3 -m pip install ./assistant_sandbox-*-linux_x86_64.whl
python3 sdk/python/examples/shell.py ./assistant-sandbox
```

从源码开发时，在仓库根目录运行 `make build` 和 `make sdk-packages`，wheel 输出到 `dist/`。示例输出 `hello from /tmp`。Linux 也可以传入发布的 `assistant-sandbox-core-linux-amd64.bundle`。
