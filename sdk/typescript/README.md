# TypeScript SDK

```sh
npm install assistant-sandbox
```

首版 npm 发行包提供 Linux amd64 的 Node-API 模块。Windows amd64 仍在验收。需要 Node.js 22 或更新版本。

[示例](examples/shell.ts) 在同一个 Bash 中执行两次命令，输出 `hello from /tmp`。从 [GitHub Releases](https://github.com/Cosmic-Developers-Union/assistant-sandbox/releases) 下载客体镜像后运行示例。

```sh
node sdk/typescript/examples/shell.ts ./assistant-sandbox-core-linux-amd64.bundle
```

Windows amd64 可传入下载的 `assistant-sandbox-core-windows-amd64.bundle`。从源码开发时，使用 `make sdk-packages` 构建本机 npm 包。

社区使用适用 [PolyForm Noncommercial 1.0.0](https://polyformproject.org/licenses/noncommercial/1.0.0)。商业使用需要与项目权利人另行签署商业授权协议。
