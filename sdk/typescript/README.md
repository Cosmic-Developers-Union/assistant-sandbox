# TypeScript SDK

[最小示例](examples/shell.ts) 启动一个 sandbox，在同一个 Bash 中执行两次命令，最后销毁客体。构建 CLI 后，在仓库根目录运行以下命令。

```sh
npm ci --prefix sdk/typescript
npm run build --prefix sdk/typescript
node sdk/typescript/examples/shell.ts ./assistant-sandbox
```

输出为 `hello from /tmp`。参数也可以用发布的 `assistant-sandbox-core-linux-amd64.bundle`。
