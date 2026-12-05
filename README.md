# next-prompt

预测你下一句会对编码 agent 说什么，在回合结束后显示到输入框里；按 Tab 或点按钮填入，由你决定发不发，从不代发。

支持 **macOS**、**Linux** 与 **Windows**，单一静态 Go 二进制运行（运行期所需插件与适配器脚本均已内置嵌入，不再依赖源码仓库目录）。

---

## 支持的宿主

| 宿主 | 平台支持 | 显示方式 | 接入方式 |
| :--- | :--- | :--- | :--- |
| **Lody**（Devin / Antigravity / Kimi / Pi / 12 个 binary-only ACP Registry agent） | macOS / Linux / Windows | 输入框灰字，按 Tab 填入 | `next-prompt install` 自动套 launcher（Unix 写 shell/JS launcher，Windows 写原生 `.exe` sidecar 包装器） |
| **Lody**（npx / uvx / local 类 Registry agent，及任意自定义 ACP agent） | macOS / Linux / Windows | 输入框灰字，按 Tab 填入 | 新建 Custom ACP，command 指向 `runtime/launchers/np-acp`（Windows 为 `np-acp.cmd`）或 `next-prompt np-acp` |
| **Lody（Claude Code）** | macOS / Linux / Windows | 替换/对比原生灰字 | Lody 中将 Claude Code 可执行文件覆盖设为 `runtime/launchers/claude-np`（Windows 为 `claude-np.cmd`）或 `next-prompt claude-shim` |
| **Paseo**（`>= 0.18.1`，任意 provider） | macOS / Linux / Windows | 输入框上方建议按钮，点击填入 | `next-prompt install` 自动释放内置 [`paseo-plugin/`](paseo-plugin/OVERVIEW.md) 到 `$NEXT_PROMPT_HOME/runtime/paseo-plugin` 并登记到 `~/.paseo/config.json`（需开启 Paseo 插件总开关 `pluginsEnabled: true` 并重启 Paseo） |
| **T3 Code**（Devin / Antigravity） | **macOS（Experimental）** | 输入框灰字，按 Tab 填入 | 通过 `$NEXT_PROMPT_HOME/runtime/bin/t3-np` 另起带加载时内存补丁的独立服务（端口 `3783`） |
| **CLI Hooks**（Claude Code / Codex / Devin CLI / AGY；Grok 复用前两者） | macOS / Linux / Windows | 无界面，后台记录与预测；可配合 `next-prompt paste` 或桌面通知 | `next-prompt install` 写入各家 hook |

---

## 快速开始

### 1. 安装 `next-prompt`

**方式 A：从 GitHub Releases 下载预编译二进制**（提供 `darwin` / `linux` / `windows` × `amd64` / `arm64` 静态二进制），解压后将 `next-prompt`（Windows 为 `next-prompt.exe`）放入 `PATH` 目录（例如 `~/.local/bin` 或 `%USERPROFILE%\.local\bin`）。

**方式 B：从源码构建（需要 Go 1.21+）**

```sh
git clone https://github.com/delete-cloud/next-prompt.git
cd next-prompt
go build -o ~/.local/bin/next-prompt ./cmd/next-prompt
```

> Homebrew tap（`delete-cloud/homebrew-tap`）尚未发布，v0.1.0 请先使用方式 A 或方式 B。代码目录与运行数据目录已完全解耦，单二进制可放在任意位置独立运行，无需将仓库克隆到数据目录。

### 2. 配置模型提供方（`next-prompt setup`）

运行交互式首次配置向导（支持自动探测本地多模型代理 Magpie、无回显输入 API key、实时拉取 `/v1/models`、保存前跑 1 次 live probe 验证）：

```sh
next-prompt setup
```

也支持纯非交互脚本模式（推荐通过 `--api-key-stdin` 或 `--api-key-env` 传入密钥，避免出现在 shell 历史和进程参数中）：

```sh
# 1) 本地多模型代理 Magpie（默认 http://127.0.0.1:3425，如已部署）
next-prompt setup --provider magpie --model deepseek/deepseek-flash:nothink

# 2) 任意 OpenAI / Anthropic / Gemini 兼容自定义网关
printf '%s\n' "$MY_API_KEY" | next-prompt setup \
  --provider custom \
  --protocol chat \
  --base-url https://api.example.com/v1 \
  --api-key-stdin \
  --model your-fast-model:nothink

# 3) 内置直连 provider（openai / anthropic / deepseek / openrouter / google / moonshot / zai / ollama）
next-prompt setup --provider deepseek --api-key-env DEEPSEEK_API_KEY --model deepseek-chat
```

支持的协议（`--protocol`）：`chat`（OpenAI Chat Completions）、`messages`（Anthropic Messages）、`responses`（OpenAI Responses）、`gemini`（Google Gemini）。任意模型 ID 末尾可加 `:nothink` 关闭思考以降低延迟；多个模型用逗号分隔作为回退链（如 `fast:nothink,backup`）。

### 3. 安装宿主集成并检查状态

```sh
next-prompt install          # 释放 runtime 资源，写入 CLI hooks、Lody launcher 与 Paseo 插件配置
next-prompt seed             # 可选：从近期 Claude Code 记录提取初始短消息口吻样本
next-prompt status           # 检查各宿主接入、模型提供方（密钥已脱敏）与事件统计
```

---

## 隐私、密钥与数据目录

- **发往模型的内容**：仅在回合正常结束（`completed`）并触发预测时，发送最近几轮对话片段、当前工作目录 `git status --short --branch`（最多 25 行）与近期短消息口吻样本；主模型失败时按回退链依次尝试。`replay --models a,b` 与 `report --judge` 仅在你显式运行时发送对应历史回合。
- **凭据存储与安全**：`next-prompt setup` 将模型与 provider 配置原子写入 `$NEXT_PROMPT_HOME/config.json`（Unix 权限 `0600`；Windows 创建时直接施加受保护的仅当前用户可读 DACL，含配置备份），保证 Lody / Paseo 等 GUI 宿主在不继承 shell 环境变量时也能正常工作。CLI 输出、错误摘要与 `status` 均不打印原始 API key；变更 `--base-url` 的 origin 时会拒绝静默复用旧密钥或转发环境变量中的密钥（可通过 `--clear-api-key` 显式清理）。
- **留在本地的数据**：所有事件日志（`events.jsonl`）、口吻样本（`style_seed.json`）、配置（`config.json`）、配置备份（`backups/`）与释放出的运行期适配器（`runtime/`）均存放在数据目录 `$NEXT_PROMPT_HOME`：
  - macOS / Linux 默认：`~/.local/share/next-prompt`
  - Windows 默认：`%USERPROFILE%\.local\share\next-prompt`
- **干净卸载**：`next-prompt uninstall` 按 SHA-256 清单（`runtime/.manifest.json`）仅清理未修改的托管文件、移除 hook 与 Paseo 登记并还原 Lody 包装，保留你的 `events.jsonl` 与配置数据。

---

## 各宿主接入说明

### 1. Lody（Tier 1）

`next-prompt install`（或 `--only lody`）会自动扫描 Lody 数据目录（默认 `~/.lody`，可通过 `LODY_DATA_DIR` 覆盖）：

- **零配置托管 agent**：自动包装 `agent-binaries` 下的 Devin、Antigravity、Kimi Code、Pi，以及 `acp-bin` 下 12 个 binary-only ACP Registry agent（`amp-acp`、`autohand`、`cortex-code`、`corust-agent`、`crow-cli`、`harn`、`kimchi`、`kiro`、`muse-code`、`opencode-v2`、`poolside`、`vtcode`）。
  - macOS / Linux：以硬链接保留原件并原子写入极小 shell / JS launcher。
  - Windows：以原生 `.exe` 自派发副本 + `.next-prompt-launcher.json` sidecar（含 `shim_sha256` 校验）包装，支持 Lody 原地修复覆盖保护与 `uninstall` 幂等还原。
  - 注意：如果在 Lody Agent Config 中手填了自定义运行时路径，托管目录 launcher 不会生效。
- **npx / uvx / local 类 Registry agent 与自定义 ACP**：在 Lody 中新建一条 **Custom ACP**，command 指向 `runtime/launchers/np-acp`（Windows 为 `runtime\launchers\np-acp.cmd`）：
  ```jsonc
  {
    "command": "~/.local/share/next-prompt/runtime/launchers/np-acp",
    "args": ["--source", "goose", "--", "goose", "--acp=true"]
  }
  ```
- **Claude Code**：在 Lody 中将 Claude Code 可执行文件覆盖设为 `runtime/launchers/claude-np`（Windows 为 `claude-np.cmd`），可在保留传输稳定性的同时用自定义预测模型替代或对比 Claude 原生建议。

### 2. Paseo（Tier 1）

支持 Paseo `>= 0.18.1` 的所有 provider：

- 运行 `next-prompt install`（或 `next-prompt install --only paseo`）会自动把内置插件释放到 `$NEXT_PROMPT_HOME/runtime/paseo-plugin`，并在已存在的 `~/.paseo/config.json`（支持 `PASEO_HOME` 覆盖；文件不存在时自动跳过）中登记 `plugins.next-prompt`（首次写入 `enabled: true`，改写前自动备份到 `backups/`）。
- `install` **不会**自动修改 Paseo 的全局开关 `pluginsEnabled`；Paseo `>= 0.18.1` 默认该开关为 `false`，请确认在 Paseo 设置中启用插件（或将 `~/.paseo/config.json` 的 `"pluginsEnabled": true`）后重启 Paseo 生效。详见 [`paseo-plugin/OVERVIEW.md`](paseo-plugin/OVERVIEW.md)。

### 3. T3 Code（macOS Experimental）

T3 Code 目前仅支持 **macOS（实验性）**。`next-prompt install` 会把脚本释放到 `$NEXT_PROMPT_HOME/runtime/t3-adapter/` 与 `$NEXT_PROMPT_HOME/runtime/bin/t3-np`，通过独立服务端（端口 `3783`，数据目录 `~/.t3-np`）在加载期做内存补丁，不修改磁盘上的 `.app` 包：

1. 手动建立 LaunchAgent `~/Library/LaunchAgents/local.next-prompt.t3.plist`（模板见 [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md#t3-code-launchagent-模板)），执行 `launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/local.next-prompt.t3.plist`。
2. 在 `~/.t3-np/userdata/settings.json` 开启 `"promptSuggestionsEnabled": true`，并将 `devin` / `antigravity` 分别配置为展开后的绝对路径（默认数据目录下为 `<HOME>/.local/share/next-prompt/runtime/launchers/t3-devin` 与 `<HOME>/.local/share/next-prompt/runtime/launchers/t3/agy`，若自定义了 `NEXT_PROMPT_HOME` 请替换为对应绝对路径）。
3. 运行配对命令将其连接为第二个环境，并在该环境内打开会话：
   ```sh
   "${NEXT_PROMPT_HOME:-${NP_SHADOW_HOME:-$HOME/.local/share/next-prompt}}/runtime/bin/t3-np" connect
   ```

### 4. CLI Hooks 与终端回退

- `next-prompt install` 支持 `--only claude,codex,devin,agy,lody,paseo,t3,runtime` 按项安装或卸载：
  - Claude Code：`~/.claude/settings.json`（`Stop` + `UserPromptSubmit`）
  - Codex：`~/.codex/hooks.json`（`Stop` + `UserPromptSubmit`）
  - Devin：`~/.config/devin/config.json`（`Stop` + `UserPromptSubmit`）
  - AGY：`~/.gemini/config/hooks.json`（仅 `Stop`）
  - Grok 复用 Claude Code / Codex hook 文件，无需单独安装。
- **取用建议（`next-prompt paste`）**：
  - macOS：复制到剪贴板并尝试通过 `System Events` 自动粘贴（需辅助功能权限；无权限时保留在剪贴板中）。[`raycast/paste-next-prompt.sh`](raycast/paste-next-prompt.sh) 仅作 macOS Raycast 快捷键示例。
  - Linux：自动尝试 `wl-copy`（Wayland）/ `xclip` / `xsel`（X11）复制到剪贴板。
  - Windows：通过 UTF-8 Base64 传输调用 `Set-Clipboard` 复制到剪贴板。
- **桌面通知（`next-prompt notify on`）**：无界面 hook 产出建议时，macOS 通过 `terminal-notifier`、Linux 通过 `notify-send` 弹出提示（有界面的宿主不会重复弹）。

---

## 常用命令速查

| 命令 | 作用 |
| :--- | :--- |
| `next-prompt setup` | 交互式或参数化配置 provider、API key 与预测模型（含 probe 验证） |
| `next-prompt install [--only ...]` | 释放 `runtime/` 资源并安装 CLI hooks、Lody launcher 与 Paseo 插件 |
| `next-prompt uninstall [--only ...]` | 清理托管资源、移除 hooks/Paseo 登记并还原 Lody 托管原程序 |
| `next-prompt status` | 查看各宿主状态、脱敏后的 provider/模型链、事件统计与最近报错 |
| `next-prompt models [--provider <name>] [--all] [filter]` | 列举当前主端点或指定 provider 的可用模型 |
| `next-prompt model [id1,id2]` / `judge [id]` | 查看或设置主/备用模型与语义裁判模型 |
| `next-prompt probe [id ...]` | 向指定模型发送一条测试预测并测量耗时与输出 token |
| `next-prompt last [--json]` / `paste` | 输出或复制/粘贴最新一条有效建议 |
| `next-prompt report [--days 7] [--show 15] [--judge]` | 统计文本命中率、采纳数与可选语义裁判结果 |
| `next-prompt replay --models a,b` | 用历史回合对比多个模型（`--run <name>` 查看已存结果） |
| `next-prompt off` / `on` | 立即暂停或恢复全部 hook 与 launcher（直通原程序） |
| `next-prompt ignore <sid>` | 将测试会话排除出风格样本与报告统计 |
| `next-prompt seed [--days 30]` | 从近期 Claude Code 会话记录生成初始口吻样本 |
| `next-prompt version` | 输出版本号 |

### 常见排查

- **当天突然不出建议**：检查是否触及每日上限 `NEXT_PROMPT_DAILY_CAP`（默认 `400`）；超限后会记录 `filter: "daily_cap"` 并清掉旧建议。
- **Lody 没灰字**：运行 `next-prompt status` 确认对应条目为 `launcher`，且未在 Lody Agent Config 中手填运行时路径覆盖；走 Custom ACP 时检查 `events.jsonl` 是否有对应 `source` 的 `kind="adapter", state="active"`。
- **Windows PowerShell hook 异常**：`next-prompt` 已自动剥离 PowerShell 管道可能附带的前导 UTF-8 BOM，并为含空格路径生成 `& '...'` 调用格式；排查错误可直接查看 `$NEXT_PROMPT_HOME/errors.log`。

---

## 开发与测试

```sh
# macOS / Linux 完整测试套件（go vet, go test -race, 黑盒 CLI/ACP/Claude/Lody/Standalone/Paseo 测试）
sh tests/run.sh

# 跨平台纯 Go 测试（含无 Python 依赖的黑盒 E2E）
go test -race -count=1 ./...   # macOS / Linux
go test -count=1 ./...         # Windows（无需 CGO）
```

完整架构、协议规范、过滤规则、跨平台实现与安全细节见 [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md)。

## 历史命名兼容

项目曾用名 `np-shadow`（`np-acp`、`t3-np` 中的 `np` 为 `next-prompt` 缩写）。环境变量优先读取 `NEXT_PROMPT_*`，同时继续兼容 `NP_SHADOW_*`；`install` / `uninstall` 也会识别并清理旧版 hook 标记。

## License

[MIT](LICENSE)
