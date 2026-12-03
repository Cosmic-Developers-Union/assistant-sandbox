# Python SDK

[最小示例](examples/shell.py) 启动一个 sandbox，在同一个 Bash 中执行两次命令，最后销毁客体。构建 CLI 后，在仓库根目录运行以下命令。

```sh
python3 -m pip install ./sdk/python
python3 sdk/python/examples/shell.py ./assistant-sandbox
```

输出为 `hello from /tmp`。参数也可以用发布的 `assistant-sandbox-core-linux-amd64.bundle`。
