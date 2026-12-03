# TypeScript SDK

TypeScript SDK 在 Node.js 22 及以上版本加载 Node-API 原生模块。使用与你的宿主平台匹配的发布 tarball，例如 Linux amd64。

```sh
npm install ./assistant-sandbox-0.1.0-linux-x64.tgz
```

在源码仓库中运行 `make build` 和 `make sdk-packages` 后，可以运行[示例](examples/shell.ts)。

```sh
node sdk/typescript/examples/shell.ts ./assistant-sandbox
```

示例输出 `hello from /tmp`。Linux 也可以传入发布的 `assistant-sandbox-core-linux-amd64.bundle`。
