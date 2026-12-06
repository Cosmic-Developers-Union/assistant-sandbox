# Sandbox 会话

Go、Python、TypeScript SDK 管理 sandbox 的生命周期、连续 Bash 和图形桌面。Shell 和桌面应用共享 `/root/workspace`。接入模型 API 时，由应用管理模型请求和用户审批，并通过 SDK 提交 Shell 或桌面动作。

## MCP

`assistant-sandbox mcp` 提供 MCP stdio 服务。将可执行文件的绝对路径和参数加入客户端的 MCP 配置。

```json
{
  "mcpServers": {
    "assistant-sandbox": {
      "command": "/absolute/path/to/assistant-sandbox",
      "args": ["mcp", "--dir", "/absolute/path/to/workspace"]
    }
  }
}
```

首个工具调用启动客体。客户端断开后，服务销毁客体。省略 `--dir` 时使用临时工作区。用 `--read-only` 以只读方式共享宿主目录，用 `--disk` 保存客体软件和系统状态。

- `shell_run` 接收 `script` 和可选的 `timeout_ms`，返回 stdout、stderr、状态和退出码。多次调用共享 Bash 的目录、变量和函数。Bash 退出后，下次调用会创建新 Shell。默认超时 30 秒，单个输出流最多 64 KiB。
- 在客户端配置的 `args` 中加入 `--desktop` 后，`desktop_frame` 可以提交键鼠动作并返回 PNG。省略 `actions` 可单独截图。Shell 启动的图形应用出现在同一桌面。

将 Host 返回的令牌设为 MCP 进程的 `ASSISTANT_SANDBOX_HOST_TOKEN` 环境变量。配置中的参数可以指向已有的客体和 Bash。

```json
["mcp", "--desktop", "--host", "http://127.0.0.1:8765", "--sandbox", "<sandbox-id>", "--shell-id", "1"]
```

省略 `--shell-id` 时，MCP 在已有客体里打开自己的 Bash。MCP 断开时，客体和指定 ID 的 Bash 仍由 Host 管理。

## 浏览器桌面

`assistant-sandbox --desktop` 在终端打印 noVNC 地址。浏览器可以操作 Openbox、Bash 终端、Mousepad 和 Firefox ESR。桌面为 1280×800，通过 RFB 连接客体的 TigerVNC。客体外部访问通过 Debian APT 归档代理，Firefox 可以访问同一客体上的本地服务。Firefox 的内容、媒体解码和 GPU 进程沙箱已关闭，隔离由客体执行后端提供。

已有 Host 客体可用 `assistant-sandbox --desktop --host http://127.0.0.1:8765 --sandbox <sandbox-id>` 获取它的 noVNC 地址。命令从 `ASSISTANT_SANDBOX_HOST_TOKEN` 读取令牌。

## Host API

`assistant-sandbox serve` 在回环地址启动 Host，并在 stdout 报告 JSON 对象中的 `url` 和 `token`。请求使用 `Authorization: Bearer <token>`。调用方用 sandbox 和 Shell ID 接回现有资源。关闭一个客户端连接后，资源仍由运行中的 Host 持有。

Go SDK 使用 `ConnectHost` 和 `Attach`。Python 与 TypeScript 使用 `Host(url, token)` 和 `attach`。三个客户端也可以创建 sandbox、打开 Shell，或取得现有客体的 noVNC 地址。

| 请求 | 结果 |
| --- | --- |
| `POST /v1/sandboxes` | 接收启动选项，返回 sandbox ID |
| `GET /v1/sandboxes`、`GET /v1/sandboxes/{id}` | 查询已有 sandbox 或单个 sandbox 及其 Shell ID |
| `DELETE /v1/sandboxes/{id}` | 销毁 sandbox |
| `POST /v1/sandboxes/{id}/shells` | 打开持有 Bash 状态的 Shell |
| `DELETE /v1/sandboxes/{id}/shells/{shell}` | 关闭指定 Shell |
| `POST /v1/sandboxes/{id}/shells/{shell}/runs` | 向该 Shell 提交 `{"script":"…","timeout_ms":1000}`，返回执行 ID |
| `POST /v1/sandboxes/{id}/runs` | 在新 Bash 中运行一次命令 |
| `GET /v1/sandboxes/{id}/runs/{run}/events?after=0` | 读取 NDJSON 事件。用已收到的 `sequence` 继续读取，输出字节以 Base64 表示 |
| `POST /v1/sandboxes/{id}/runs/{run}/cancel` | 中断指定命令 |
| `POST /v1/sandboxes/{id}/desktop/frames` | 提交动作数组并返回 PNG |
| `POST /v1/sandboxes/{id}/desktop/view` | 返回浏览器预览 URL。该 URL 与 SDK 操作的是同一台客体 |
| `GET /v1/sandboxes/{id}/desktop/vnc` | 通过二进制 WebSocket 收发标准 RFB |

每个 sandbox 保留最近 64 次执行的命令事件供重读。SDK 和 Host 的连续 Shell 先用 SIGINT 中断前台命令。如果 Bash 在宽限期内保持运行，下一条命令可继续使用其状态。Bash 退出时，结束事件包含 `shell_closed`。

## 开发网络

默认出口仅用于 Debian APT。按项目授权时，用 `--allow-egress` 添加 HTTPS CONNECT 目标。端口默认是 443。域名精确匹配，解析目标限公共地址。Git HTTPS、npm 和 pip 可以沿用客体的 `HTTPS_PROXY`。项目需要多个域名时，分别授权每个目标，包括重定向用的域名。

```sh
assistant-sandbox --dir . \
  --allow-egress github.com \
  --allow-egress registry.npmjs.org \
  --allow-egress pypi.org \
  --allow-egress files.pythonhosted.org \
  --publish 8080:3000
```

客体应用监听 `127.0.0.1:3000` 后，从宿主访问 `http://127.0.0.1:8080`。预览端口只绑定宿主回环地址。用 `0:3000` 可让系统选择宿主端口，实际地址会写入诊断输出。Host API 和 SDK 的创建选项使用 `allow_egress` 和 `publish` 数组。

平台验收对冷启动首条命令和首张桌面帧分别设置后端时限。平台与 MCP 验收使用同一个临时 Firefox 配置，停用地区探测、Remote Settings 和 Normandy 等与回环预览无关的启动请求，并单独记录预览就绪耗时。150 秒内未见预览时会输出 Firefox 和预览 HTTP 服务的日志。Linux 交互 PTY 另有 Bash、Node 和退出测试。
