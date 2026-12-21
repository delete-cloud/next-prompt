# Next prompt

预测你下一条最可能发给 Agent 的消息。每轮对话结束后，输入框上方会出现一条建议按钮。点击即可填入输入框，修改后由你自行发送，绝不会自动代发。

## 工作原理

回合结束时，守护进程侧会从该 Agent 的时间线读取本轮与前三轮对话，交给本机的 `next-prompt` 预测器，由快速小模型生成一句贴合你风格的简短建议。建议会保留到下一轮开始，删掉输入框文字后也可以再次点击填入。被取消、失败的回合以及后台 Agent 不会产生建议。关闭或归档 Agent（`agent.close.after` / `agent.archive.after`）会中止正在进行的预测子进程并清理状态。

Paseo 不展示 Claude Code 的原生建议，因此插件会对包括 Claude 在内的所有服务商生成建议。你可以通过原生策略按服务商调整：`next-prompt native claude respect` 会让插件在 Claude 回合完全静默且不落盘，`shadow` 仅静默预测用于评估，`override`（宿主集成默认）会直接展示 `next-prompt` 的建议。若宿主上报某回合已有 `native_suggestions: true`，除非用户明确覆盖，否则插件会尊重宿主原生建议。

## 配置说明

插件依赖本机安装的 `next-prompt` CLI，按以下顺序查找：

1. `NEXT_PROMPT_BIN`（若已设置）。
2. `NEXT_PROMPT_SCRIPT`（或旧变量 `NP_SHADOW_SCRIPT`），可配合 `NEXT_PROMPT_PYTHON`（或 `NP_SHADOW_PYTHON`）用于测试或遗留脚本。仅设置 `NEXT_PROMPT_PYTHON` 而不设置 `NEXT_PROMPT_SCRIPT` 会报错。
3. 守护进程 `PATH` 中的 `next-prompt`（Windows 为 `next-prompt.exe`，按 `;` 分隔的 `PATH`/`Path`）。
4. 各平台标准安装位置：
   - macOS 与 Linux：`/opt/homebrew/bin/next-prompt`、`/usr/local/bin/next-prompt`、`~/.local/bin/next-prompt` 与 `~/go/bin/next-prompt`。
   - Windows：`%USERPROFILE%\.local\bin\next-prompt.exe`、`%USERPROFILE%\go\bin\next-prompt.exe`、`%USERPROFILE%\scoop\shims\next-prompt.exe` 与 `%LOCALAPPDATA%\next-prompt\next-prompt.exe`。

如果以上路径均不存在可执行文件（Windows 上为常规文件），插件会在守护进程日志中记录 `next-prompt binary not found`，并在 **设置 > 插件 > Next prompt** 显示安装引导卡片；不再隐式回退到 Python。

在守护进程主机安装好 `next-prompt` CLI 后，即可在桌面端、Web、iOS 或 Android 打开 **设置 > 插件 > Next prompt**，选择服务商（DeepSeek、Magpie、OpenAI、Anthropic、OpenRouter、Google Gemini、Moonshot、Z.ai、Ollama 或自定义端点）、填写或清除 API Key、选择或拉取预测模型、测试连接、暂停/恢复建议，并调整 Claude 原生建议策略。凭据仅通过 `next-prompt setup --api-key-stdin` 发送到守护进程主机并保存在仅本人可读的 `config.json`（`0600`）中，原始 API Key 绝不会回传给 Paseo 客户端。`next-prompt install` 会将此插件复制到 `$NEXT_PROMPT_HOME/runtime/paseo-plugin` 并注册到 Paseo 配置中。

## 数据说明

最近几轮对话文本会发送给你为 `next-prompt` 配置的模型。回合、建议与采纳记录会写入本地事件日志用于命中率统计。插件会在启动的每个 Agent 环境中设置 `NEXT_PROMPT_SHIM=1`，避免 CLI hooks 重复记录同一回合；调用核心 CLI 本身时，`coreEnv()` 会移除 `NEXT_PROMPT_SHIM` 和 `NP_SHADOW_SHIM`。
