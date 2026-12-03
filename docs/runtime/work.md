# Work 会话

`assistant-sandbox --work` 启动一个 Debian 客体，Shell、桌面和图形应用共享 `/root/workspace`。桌面提供 Openbox、终端、Mousepad 和 Firefox ESR。可以沿用 `--dir` 共享宿主目录，也可以用 `--disk` 持久化客体软件和状态。

```sh
./assistant-sandbox --work --dir "$PWD"
```

标准输入和输出均使用 NDJSON，每行分别接收一个工具调用和返回一个结果。标准错误承载诊断。关闭标准输入会结束 Work 会话。

```jsonl
{"type":"shell_call","call_id":"call_ls","action":{"commands":["pwd","ls -la"],"timeout_ms":5000,"max_output_length":4096}}
{"type":"computer_call","call_id":"call_screen","actions":[{"type":"screenshot"}]}
```

调用方可在 Responses API 中注册 `{"type":"shell","environment":{"type":"local"}}` 和 `{"type":"computer"}`，将 `response.output` 中对应的调用项写入该子进程，再把每个返回项作为下一次请求的输入。使用 `previous_response_id` 延续模型上下文，在同一子进程中延续客体状态。 [Shell 指南](https://developers.openai.com/api/docs/guides/tools-shell) · [Computer Use 集成](https://developers.openai.com/api/docs/guides/tools-computer-use-integration)

- `shell_call_output` 按命令顺序返回独立的 stdout、stderr 与退出码或超时结果。命令在同一个常驻 Bash 中顺序执行，目录、变量、函数、文件及图形会话在请求间共享。Bash 退出后，下一个命令会打开新会话。超时覆盖整批命令，最长五分钟。输出按流截取，最大 64 KiB。
- `computer_call_output` 返回动作完成后捕获的 PNG。桌面为 1280×800。支持截图、移动、单击、双击、拖拽、滚动、按键、输入文本和等待。
- 调用方负责模型循环和用户审批。存在 `pending_safety_checks` 时，会话返回本地 `approval_required` 错误并暂停该调用。调用方负责处理本地错误，再决定如何继续与模型交互。

在 Shell 中运行以下命令可将普通文件或本地 Web 应用打开到同一个桌面。

```sh
mousepad notes.txt >/tmp/editor.log 2>&1 &
firefox-esr http://127.0.0.1:8000 >/tmp/browser.log 2>&1 &
```

客体默认外部访问仅通过 Debian APT 归档代理，浏览器可访问同一客体上的本地服务。
Work 中 Firefox 的内容、媒体解码和 GPU 进程沙箱已关闭，隔离由客体执行后端提供。

`assistant-sandbox desktop` 使用 noVNC 连接客体的 TigerVNC。Go、Python、TypeScript SDK 可以在同一 sandbox 上打开 Shell 和桌面并提交动作。`--work` 的 Responses 适配器在宿主侧调用这些接口。

## Host API

`assistant-sandbox serve` 在回环地址启动 Host，并在 stdout 报告 JSON 对象中的 `url` 和 `token`。请求使用 `Authorization: Bearer <token>`。调用方用 sandbox 和 Shell ID 接回现有资源。关闭一个客户端连接后，资源仍由运行中的 Host 持有。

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
