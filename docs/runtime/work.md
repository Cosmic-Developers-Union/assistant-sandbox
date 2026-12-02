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

- `shell_call_output` 按命令顺序返回独立的 stdout、stderr 与退出码或超时结果。每条命令使用独立的非交互 Bash，文件及图形会话在请求间共享。超时覆盖整批命令，最长五分钟。输出按流截取，最大 64 KiB。
- `computer_call_output` 返回动作完成后捕获的 PNG。桌面为 1280×800。支持截图、移动、单击、双击、拖拽、滚动、按键、输入文本和等待。
- 调用方负责模型循环和用户审批。存在 `pending_safety_checks` 时，会话返回本地 `approval_required` 错误并暂停该调用。调用方负责处理本地错误，再决定如何继续与模型交互。

在 Shell 中运行以下命令可将普通文件或本地 Web 应用打开到同一个桌面。

```sh
mousepad notes.txt >/tmp/editor.log 2>&1 &
firefox-esr http://127.0.0.1:8000 >/tmp/browser.log 2>&1 &
```

客体默认外部访问仅通过 Debian APT 归档代理，浏览器可访问同一客体上的本地服务。
Work 中 Firefox 的内容、媒体解码和 GPU 进程沙箱已关闭，隔离由客体执行后端提供。

`assistant-sandbox desktop` 直接提供鼠标、键盘和屏幕。Go SDK 的 `Runtime.CreateDesktop`、`Desktop.Frame` 和 `Desktop.Destroy` 可供其他客户端调用。
