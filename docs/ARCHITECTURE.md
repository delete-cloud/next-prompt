# next-prompt 架构与设计说明

本文档面向维护者与协作编码 agent，说明 Go 单二进制架构、「五句话」协议、统一 LLM 与 `setup` 安全边界、过滤与评估逻辑、三平台宿主接入以及测试体系。日常安装与命令速查见 [`README.md`](../README.md)。

---

## 1. 单二进制与运行期资源解耦

`next-prompt` 是单一 Go 二进制，支持用 `CGO_ENABLED=0` 交叉编译到 `darwin`、`linux`、`windows` 的 `amd64` 和 `arm64`。生产包按下表单向依赖，表中省略标准库和外部依赖。

| 包 | 职责 | 直接依赖的项目包 |
| --- | --- | --- |
| 根包 `nextprompt` | 通过 `assets.go` 嵌入 T3、Paseo、Herdr GUI 和 Alma 资源 | 无 |
| `internal/platform` | 文件锁、私有文件、原子替换、路径、子进程、剪贴板和通知 | 无 |
| `internal/llm` | 模型客户端、协议和提供商定义 | 无 |
| `internal/store` | `App` 路径、配置更新、JSONL、日志、忽略记录、清理、宿主识别及原生建议策略 | platform |
| `internal/install` | 释放资源、安装与卸载、校验 Lody 启动器及其 sidecar | nextprompt、platform、store |
| `internal/engine` | 上下文、过滤、预测、回合、hook、worker 和风格样本提取 | llm、platform、store、install（hook 刷新 Lody 启动器） |
| `internal/eval` | 配对、报告、历史回放和模型评分 | engine、llm、store |
| `internal/shim` | ACP 与 Claude 代理、流式 JSON 扫描及 transcript 处理 | engine、install、platform、store |
| `cmd/next-prompt` | 多入口分派、分组帮助、独立命令参数及 setup、status、doctor | 上述七个 internal 生产包 |

`internal/testutil` 只供测试使用。各包就近测试自身逻辑，CLI 分派、跨包命令及真实二进制黑盒测试保留在 `cmd/next-prompt`。Windows 入口优先处理同名 sidecar，再按可执行文件名和命令分派。宿主程序的参数由代理透传。

- **内嵌资源（`assets.go` + `internal/install/runtime_assets.go`）**：仓库 `bin/` 仅保留随二进制内嵌的 `bin/np-t3`（已移除冗余仓库脚本副本）；通过 `//go:embed` 将 `paseo-plugin/` 的 6 个运行期文件（`paseo-plugin.json`、`OVERVIEW.md`、`index.client.tsx`、`index.server.ts`、`server/turn.ts`、`shared/suggestions.ts`）、`herdr-mod/` 的 4 个运行期文件（`mod.json`、`main.js`、`logic.js`、`OVERVIEW.md`）、`t3-adapter/{hook.mjs,patch.mjs}` 与 `bin/np-t3` 打入二进制。
- **运行期释放与清单校验**：`next-prompt install` 在数据目录 `$NEXT_PROMPT_HOME/runtime/` 下生成当前平台的规范路径并解出内置插件/适配器：
  - Unix：`runtime/launchers/np-acp`、`runtime/launchers/np-claude`、`runtime/launchers/lody/agy`、`runtime/launchers/lody/devin`、`runtime/launchers/t3/agy`、`runtime/launchers/t3/devin` 与 `runtime/bin/np-t3`。
  - Windows：`runtime\launchers\np-acp.cmd`、`runtime\launchers\np-claude.cmd`、`runtime\launchers\lody\agy.cmd` 与 `runtime\launchers\lody\devin.cmd`。
  - 同时生成薄层向后兼容别名（Unix 为 `launchers/claude-np`、`launchers/agy`、`launchers/devin`、`launchers/t3-devin`、`bin/t3-np`；Windows 为 `claude-np.cmd`、`agy.cmd`、`devin.cmd`），与规范文件一并记入带 SHA-256 校验值的 `runtime/.manifest.json`（全程受 `.next-prompt-runtime.lock` 排他锁保护，拒绝写入符号链接目录），确保已有 Lody / T3 / LaunchAgent 配置无需手动修改即可继续工作。
  - **别名弃用计划** 这些兼容路径计划在 v0.3.0 / v1.0.0 移除。本版仍会生成并校验全部别名。更新 Lody 和 T3 配置时请使用上述规范路径，尤其要把 LaunchAgent 中的 `runtime/bin/t3-np` 迁移到 `runtime/bin/np-t3`。
- **安全卸载**：`next-prompt uninstall` 仅删除哈希与 `.manifest.json` 匹配的托管文件，保留任何用户自建或手动修改过的文件，以及 `events.jsonl`、`config.json`、`backups/` 等用户数据；`next-prompt uninstall --only t3` 会明确提示 T3 共用 `runtime/`（不再需要时用 `--only runtime` 清理）且需手动卸载并删除用户级 LaunchAgent（`~/Library/LaunchAgents/local.next-prompt.t3.plist`）。
- **代码目录与数据目录分离**：数据目录默认 `~/.local/share/next-prompt`（Windows 为 `%USERPROFILE%\.local\share\next-prompt`），可通过 `NEXT_PROMPT_HOME` 覆盖。`install.InstallExecutablePath()` 会保留 Homebrew 等稳定符号链接路径，避免升级后指向失效的版本化安装目录（如 Cellar / Caskroom）。

---

## 2. 「五句话」协议与核心不变量

核心把接入端拆成两半：**来源（source）** 报告回合生命周期，**应用（app）** 展示/撤销建议并可选回报采纳：

| 方向 | 消息 | 必填字段 | 可选字段 | 核心行为 |
| :--- | :--- | :--- | :--- | :--- |
| source → core | `turn_started` | `sid` | `source`、`prompt`、`cwd`、`host`、`ts` | 记录 `kind="prompt"`（无文本时记 `kind="start"`），固定返回 `clear` |
| source → core | `turn_ended` | `sid`、`outcome`、`assistant` | `source`、`cwd`、`host`、`ts`、`reason`、`history`、`prompt`、`started_at` | 记录 `kind="stop"`（生成 `stop_id`）；按规则决定预测或直接 `clear` |
| core → app | `suggestion` | `session`、`text`、`id` | `ms`、`model_id` | 展示建议；`id` 即对应的 `stop_id` |
| core → app | `clear` | `session` | `reason` | 移除该会话当前建议 |
| app → core | `accepted` | `id` | `via`、`source` | 记录用户将建议填入输入框，按 `stop_id` 去重 |

### 核心不变量

1. **只预测正常结束的回合**：`outcome` 仅接受 `completed` / `cancelled` / `failed`（其余按 `failed` 处理）。非 `completed`、助手回复以错误横幅开头或回复为空时，写入 `skip`、不调用模型并输出 `clear`。
2. **单会话至多一条有效建议**：新回合开始或任意回合结束都会作废上一条建议，因此即使来源无法上报 `turn_started`（如 AGY），也不会残留过期建议。
3. **过期保护（stale check）**：模型返回前检查 `events.jsonl` 是否已出现该 `sid` 更新的 `prompt` / `start` / 非 `continuation` `stop`；若已推进则标记 `stale: true` 并改发 `clear`。
4. **续跑不视为回合结束**：收到 `stop_hook_active` / `stopHookActive` / `continuationActive` 时只记 `skip: "continuation"`，不预测、不清旧建议、不参与配对。
5. **原子每日上限与影子半额上限**：在 `.next-prompt-daily-cap.lock` 排他锁下原子预占当日配额；当日预测数达到 `NEXT_PROMPT_DAILY_CAP`（默认 `400`）后不再请求模型，记录 `text: null, filter: "daily_cap"` 并返回 `clear`。影子预测（`shadow`）仅可使用上限的前一半（`cap/2`），触达后记录 `filter: "shadow_cap"`，避免挤占实时来源。
6. **跨进程协议命令**：外部插件（如 Paseo）直接调用 `next-prompt turn-start`、`next-prompt turn` 与 `next-prompt accepted <id> [--via <name>]`。所有 JSON stdin 读取（`store.ReadObject`）及配置解码都会剥离前导 UTF-8 BOM，以兼容 Windows PowerShell 5.1 管道。

---

## 3. 统一 LLM 客户端与 `next-prompt setup`

- **多协议直连与连接池（`internal/llm/`）**：支持 4 种协议（`chat`、`messages`、`responses`、`gemini`）与 10 个 provider 标识（`magpie`、`custom`、`openai`、`anthropic`、`deepseek`、`openrouter`、`google`、`moonshot`、`zai`、`ollama`）。按 `ConnectTimeout` 复用持久化 `http.Transport` 连接池以保持 TCP/TLS keep-alive，并严格拦截 HTTP 200 错误载荷及空响应包（确保探测不假成功且 fallback 正常触发）。模型 ID 采用 `<provider>:<model>[:nothink]` 格式；同时向后兼容遗留裸模型名（依赖 `NEXT_PROMPT_BASE_URL` + `NEXT_PROMPT_TOKEN`）。
- **持久化配置（`config.json`）**：
  - `custom` 配置沿用 `config.json["custom"]`（`base_url`、`api_key`、`protocol`、`dual_auth`）。
  - 其他内置 provider 的持久化覆盖存于 `config.json["providers"][name]`，使 Lody / Paseo 等 GUI 宿主无需依赖登录 shell 环境变量即可调用模型；解码时按目标 provider 隔离读取，避免无关坏字段影响当前 provider。
- **并发与安全边界（`setup.go` + `store.go` + `platform_*.go`）**：
  - **无回显与有界读取**：交互式输入密钥使用 `golang.org/x/term.ReadPassword` 关闭终端回显；`--api-key-stdin` 单行有界读取（上限 8192 字节，读到换行即停且拒绝超长截断）。
  - **防跨源密钥泄露**：`validateBaseURL` 拒绝内嵌 userinfo、query string 与 fragment 且错误消息不回显原始 URL；变更 `base_url` origin 时清除继承的旧密钥、要求显式选择凭据（或 `--clear-api-key`），并拒绝将内置 provider 的环境变量密钥静默发往外部源。
  - **受保护文件权限**：Unix 以 `0600` 创建配置与备份文件；Windows 在 `CreateFile` 时直接附加受保护的仅当前用户可读 DACL（`SE_DACL_PROTECTED` + 当前用户 SID `GENERIC_ALL`），消除共享数据目录的继承 ACL 窗口。
  - **锁内合并与 CAS**：`store.App.MutateConfig` 在 `.next-prompt-config.lock` 排他锁下重读最新 `config.json`，校验目标 provider 的快照未被并发修改（冲突即报错退出），并仅合并当前 provider，保留其他 provider 的并发变更。

---

## 4. 上下文拼装、口吻样本与过滤

### 4.1 上下文段落（`context.go`）

空输入框的下一步建议（`prompt.go`）优先贴合用户原意。若回答中缺少影响决策的信息，可用用户口吻点名追问影响、风险、依据、边界条件或兼容性。若可能漏掉前置条件，可提出有本轮依据的只读核查。风格样本只供模仿措辞，不能作为同意的依据。禁止代授权高风险操作、擅自扩大删改范围、虚构手动验证结果、空泛反问、助手口吻和寒暄。只写一句（最多 12 个英文词或 30 个汉字），没有合适建议时输出 `<next>NONE</next>`。生成约束与下游启发式过滤都不能替代实际授权。

按前缀稳定度从静到动分两段拼装，以最大化 LLM KV Cache 命中率：
- **稳定前缀（`CacheBlocks` / `CachePrefix`；仅当 `provider == "anthropic"`（Anthropic 官方 `messages` 协议）时按块独立发送并在末块附加 `cache_control: {"type": "ephemeral"}`，利用 20-block lookback 实现增量命中；通用的 `custom` + `protocol: "messages"` 网关不会附加 `cache_control`）**：
  - `<style_samples>`：最多 25 条去重短消息（不足时由 `style_seed.json` 补齐）；在存在至少 5 条当日零点前的样本时按本地自然日冻结，使同一天内跨会话共享全局前缀；处于热锚点跑道内的活跃会话通过 `prefix_style_day` 跨午夜延续同一份快照，避免深夜打穿 KV 缓存。
  - `<turn>`：统一格式的会话轮次列表（**含本轮刚结束的对话**；`USER` 经 `engine.CleanPrompt` 剥离宿主标签后头尾截断 300/200，`AGENT` 头尾截断 200/1000），使第 `t` 轮落缓存后在第 `t+1` 轮最大化复用前缀 KV 缓存。历史轮次按优先级合并宿主主动传入的 `history`（`turn.go`）、可选外部 `recall`（由 `next-prompt history [recall|none]` 控制）、transcript 补全（`hook.go` / `claude_wire.go`）以及 hooks 自身日志 `events.jsonl`。每次有效预测把首块 `<turn>` 的回合身份与渲染哈希记入 `events.jsonl` 的 `prefix_anchor`，后续轮次钉住同一首块单调追加至最多 16 轮（免疫 4 MB `store.EventTail` 头部丢弃及重复回合内容误锚定）；`np-claude`（`claude-shim`）对恢复会话按会话缓存一次初始 transcript 前缀，避免 Turn 2+ 重复扫盘或丢锚。冷启动、超出 16 轮或同会话空闲超过 45 分钟（上游 KV 已冷）时重置为最近 4 轮，开启新一轮长跑道。
- **动态尾段（`Dynamic`）**：
  - `<git_status>`：回合 `cwd` 下的 `git status --short --branch`（最多 10 行 + 省略计数，3 秒超时）。
  - 末尾单行输出约束 `Reply with <next>…</next> only.`。
- OpenAI / Magpie 的 `chat` 与 `responses` 请求附带按会话 ID 生成的 `prompt_cache_key` 以提升集群路由粘性。

### 4.2 输出清洗与过滤（`filter.go`、`followup.go`、`unconfirmed.go`、`wait.go`）

新写入的 `prediction` 事件包含 `filter_version: "r4"`，包括未调用模型的抑制事件。旧记录缺少版本时按未知版本处理。进入模型循环后，`total_ms` 记录整个预测尝试链的毫秒数，包含失败、重试、回退及输出过滤，不含上下文构造和交付。`ms` 仍只计最终成功模型这轮的耗时，`api_error` 只记录 `total_ms`。未进入模型循环时两个耗时字段都省略。

提取最后一个 `<next>...</next>` 内容并剥离成对引号后，依次检查以下过滤规则（命中即抑制展示并记录 `filter`）：
- `empty` / `truncated` / `no_model` / `daily_cap` / `shadow_cap` / `inter_agent`（Lody agent 间派发消息自动跳过，不调用模型）
- `none`（模型显式回复 `NONE` / `nothing` / `no suggestion` / `stay silent` 等）
- `meta`（整条被括号包裹）
- `formatting`（含换行、`**` 或以 `# ` / `## ` Markdown 标题、`- ` / `* ` 列表开头；`#123` 等 issue 引用放行）
- `label`（带 `suggestion:` / `next:` 等前缀）
- `error_text`（含 `api error` / `prompt is too long` / `request timed out` 等）
- `too_long`（超过 100 字符或 `words*5 + cjk*2 > 60`）
- `too_few_words`（无 CJK 字符、少于 2 个英文词、非 `/` 命令、不在 `allowedSingle` 白名单，且非助手明确给出选项后的单字母/数字回复）
- `multi_sentence` / `question`（保留试探性猜测、委婉指令。具体追问要求上轮回答非空且未命中助手反问特征，通过后仍需接受后续检查。）
  - 中文单句至少含 6 个 CJK 字符，询问具体影响、依据、办法或兼容性等，并与上轮回答有共同词语或指向列出的事项。
  - 英文单句（无 CJK 字符）至少 4 词，以 `what`、`why`、`which`、`can`、`any` 等疑问词或助动词开头，与去除 URL 的上轮回答至少共享一个英文实词或标识符（忽略大小写，排除常见停用词、纯数字和单字符）。请求执行变更（含被动式或逗号、`and then` 后的独立指令）仍受拦截，解释合并失败或询问删除后果时不会仅因出现动作词而被拦截。
- `evaluative` / `agent_voice`（区分助手汇报口吻与用户状态陈述）
- `empty_wait`（纯等待话术，除非助手最后在发问）
- `self_action`（用户宣告自己去做的动作，除非助手最后在发问）
- `implied_approval`（代用户同意操作或在待授权时直接确认）、`scope_expansion`（把暂缓的对象一并删改）、`unverified_result`（需要用户验证时提前声称成功）。这些规则仅按文本线索抑制建议，不能证明已获授权或已验证。
  - 英文保留词边界，统一大小写和弯引号，按分句识别否定与条件。中英文分别识别助手的明确授权请求或手动验证要求，可匹配另一种语言的简短答复。一般性提议（如 `Want me to commit?`）不视为待授权。
  - 英文删除、停用等指令须与上文明确保留或暂缓的对象有共同实词才触发 `scope_expansion`。英文手动验证成功声明仅在上文要求核验时触发 `unverified_result`。
- `style_copy`（原样照抄了某条风格样本，而且其中的仓库、分支、主机、编号或英文里程碑（如 `Phase G`、`PR #14`、`3.1.2`）等标识符在当前会话上下文里从未出现；`继续`、`push 并开 PR`、`再跑 10 次` 这类通用回复不受影响）

---

## 5. 命中率评估与回放

`next-prompt report` 将每条非 `continuation` 的 `stop` 与同会话下一条人工输入配对，分离统计两个指标：

1. **采纳回执（`taken` / `accepted`）**：统计 `kind="accepted"`（目前由 Paseo、Herdr GUI、Alma 与 `next-prompt paste` 上报）及其实际发出后命中情况。
2. **文本匹配与语义裁判（覆盖全部宿主）**：
   - 文本匹配（`report.go`）：NFKC 归一化去标点空白后计算 `exact` / `near`（`SequenceMatcher` 比率 `>= 0.7` 或子串规则）/ `miss`，输出 `precision`、覆盖率、`filt-hit`、`late` 与 prompt-cache 命中率（`--all` 额外包含 `sdk-cli` 无头回合）；模型对比按 `(primary, alternative)` 成对分桶，并在主模型可见、备选模型隐藏时标注 `exposure bias`。
   - 语义裁判（`--judge`，标准 `v2`）：调用裁判模型判定 `SAME` / `PARTIAL` / `DIFFERENT`，结果按模型与版本缓存于独立的 `eval.jsonl`（不污染热路径 `events.jsonl`）。
   - 模型回放（`replay --models a,b [--scope all|shadow] [--since <ts>] [--days 30] [--limit 40] [--show] [--judge]`）：按历史回合上下文离线重跑指定模型、输出 prompt-cache 对比并可配合 `--judge`；`--since` 支持 `RFC3339`、`YYYY-MM-DD` 或 Unix 秒并与显式 `--days` 取交集；`replay --run <name>` 默认不加隐式 30 天截断，可随时查看历史回放。

---

## 6. `NEXT_PROMPT_SHIM=1` 去重机制

同一台机器常同时安装 CLI hooks 与 Lody / Paseo / T3 适配器。去重分两层：
1. **宿主接管与全局暂停标记**：Go ACP 代理、Claude shim 与 Paseo 插件的 `agent.open.before` 都会向子进程注入 `NEXT_PROMPT_SHIM=1`。`next-prompt hook` 检测到 `NEXT_PROMPT_SHIM`（或旧名 `NP_SHADOW_SHIM`）、`LODY_TITLE_AGENT`、`disabled` 文件或 `NEXT_PROMPT_DISABLE`（Windows 下 Confer 等编排器用其静默暂停，`status`/`doctor`/`on` 均会提示该环境变量）时立即静默退出；协议命令 `turn-start` / `turn` / `accepted` 不受 `NEXT_PROMPT_SHIM` 影响，但受 `disabled` / `NEXT_PROMPT_DISABLE` 暂停控制。
2. **短窗口内容去重**：针对同时读取多家 hook 文件的 harness（如 Grok），`hook` 在 `dedupe/` 下以 `sha1(sid|event|sha1(content))` 建立排他标记，20 秒内丢弃重复事件。

---

## 7. 跨平台宿主实现细节

### 7.1 平台抽象（`platform_{unix,windows}.go`、`output_{darwin,linux,windows}.go`）

- **文件锁**：Unix 用 `syscall.Flock`，Windows 用 `golang.org/x/sys/windows.LockFileEx`（写日志时使用读写句柄以满足 Windows 强制锁要求）。
- **后台分离**：Unix 用 `Setsid`，Windows 用 `CREATE_NEW_PROCESS_GROUP | DETACHED_PROCESS` + `HideWindow: true`。
- **可执行检测与透传**：Unix 走 `syscall.Access` 与 `syscall.Exec`；Windows 走 `PATHEXT` 与子进程透传。
- **Hook 命令格式化**：Windows 下无空格路径直接输出（PowerShell 与 `cmd.exe` 通用），含空格路径对 Claude/Codex 输出 `& '...'` 以兼容 PowerShell。
- **剪贴板与通知**：macOS 用 `pbcopy` + `System Events` 粘贴与 `terminal-notifier`；Linux 依次尝试 `wl-copy`/`xclip`/`xsel` 与 `notify-send`；Windows 用 Base64 UTF-8 传给 PowerShell `Set-Clipboard`。

### 7.2 Go ACP 代理与 Claude Code Shim（`acp_*.go`、`claude_*.go`）

- **ACP 代理（`next-prompt acp-shim` / `next-prompt np-acp`）**：挟持 `stdin`/`stdout` JSON-RPC 2.0 流；在 `initialize` 独立识别 agent 原生 `_meta.lody.promptSuggestions` 能力并按 `native_suggestions` 策略决定 `respect` / `shadow` / `override`；按 `session/prompt` 与 `session/update` 跟踪回合（跳过 `subagent` 元数据、遇 `tool_call` 重置片段、对 `>2 MB` 超大帧做免载荷分配的结构扫描与状态清理）；回合结束后异步预测并注入 `_lody/session/prompt_suggestion` 通知。非 ACP 调用（`--version`、`--help`、`--login` 等）、嵌套 `NEXT_PROMPT_SHIM=1` 或启动时暂停直接透传，且运行中执行 `next-prompt off` 会立即暂停并取消在途预测。
- **Claude Code Shim（`next-prompt claude-shim` / `runtime/launchers/np-claude`，兼容别名 `claude-np`）**：定位真实 `claude(.exe)` 时**最优先**使用 `NEXT_PROMPT_CLAUDE_REAL`（最高优先级覆盖），未设置时再扫描 `LODY_DATA_DIR/agent-binaries/claude-code/<ver>/<platform>/metadata.json`，最后回退到 `~/.local/bin/claude(.exe)`；非 `--output-format stream-json` 直接透传；流式模式下拦截 `user`/`assistant`/`result`/`prompt_suggestion`，遵守 `native_suggestions` 策略（`np-claude` / `claude-np` 作为显式 opt-in 默认 `override` 并把原生建议记为 `prediction_alt`；`next-prompt native claude shadow` 保留原生建议仅后台对照，`respect` 或 `next-prompt off` 立即切回纯透传）。

### 7.3 Lody 托管 Launcher（`lody_install.go`、`lody_launcher.go`）

- 扫描 `agent-binaries/{devin,antigravity,kimi-code,pi}` 与 `acp-bin`（13 个 binary-only Registry agent，含 `gitlab-duo`，带 `.lody-complete`）。
- **Unix**：原生二进制写 POSIX shell launcher，JS 入口（`.js`/`.mjs`/`.cjs`）写 Node ESM/CJS launcher，原件硬链接保存为 `.next-prompt-orig`。
- **Windows**：对 `.exe` 入口复制当前 `next-prompt.exe` 到目标位置，旁边写 `<target>.next-prompt-launcher.json` sidecar（含 `source`、`real`、`always`、`shim_sha256` 及升级期两阶段 `pending_shim_sha256`）。`main()` 启动时先检查自身同路径 sidecar，命中即自派发进入 `acp-shim`。若升级中断或 Lody 原地修复覆盖了 `.exe`，sidecar 校验可区分合法升级与真实原件覆盖并安全保留 `.next-prompt-orig`；`uninstall` 幂等还原（Devin CLI hook 卸载同时清理 `%APPDATA%\devin\config.json` 与遗留 `~/.config/devin/config.json`）。

### 7.4 Paseo 插件（`paseo_install.go` + `paseo-plugin/`）

- `next-prompt install` 在排他锁下读取、备份并更新 `~/.paseo/config.json`：写入 `plugins.next-prompt`（首次默认 `enabled: true`，已有受管条目保留其 `enabled` 值，并严格校验归属以免误动非托管条目）。安装器不会擅自修改全局 `pluginsEnabled`；当 Paseo `0.18.1+` 的 `pluginsEnabled` 为 `false` 或缺失时仅打印提示，需用户自行开启并重启 Paseo。
- `paseo-plugin/server/turn.ts` 按固定优先级解析核心命令：`NEXT_PROMPT_BIN` → `NEXT_PROMPT_SCRIPT`（可选配 `NEXT_PROMPT_PYTHON`；若仅设 `NEXT_PROMPT_PYTHON` 而未设 `NEXT_PROMPT_SCRIPT` 则直接抛错）→ `PATH`（含 Windows `;` 分隔与带引号 `PATH`/`Path`、`next-prompt.exe`）→ 各平台标准安装路径（无隐式 Python 回退），并以 `windowsHide: true` 启动子进程；`coreEnv()` 在调用核心 CLI 时会剥离 `NEXT_PROMPT_SHIM` / `NP_SHADOW_SHIM`。`index.server.ts` 注册 `agent.close.after` / `agent.archive.after` 钩子以中止在途预测子进程并清理活跃状态。

### 7.5 Herdr GUI Mod 与实时状态快照（`herdr_install.go` + `herdr_state.go` + `herdr-mod/`）

- **安装与卸载（`internal/install/herdr_install.go`）**：默认 `next-prompt install` 在检测到 `HERDR_APP_HOME`（默认 `~/.config/herdr-app`）、`PATH` 上的 `herdr-app` 或 macOS `/Applications/Herdr.app` / `~/Applications/Herdr.app` 时自动安装；也支持 `next-prompt install --only herdr` 显式安装。安装器在 `.next-prompt-herdr.lock` 排他锁下向 `$HERDR_APP_HOME/mods/next-prompt/` 写入内嵌的 `mod.json`、`main.js`、`logic.js`、`OVERVIEW.md` 及 SHA-256 `.manifest.json`，执行符号链接祖先检查与写入前 TOCTOU 校验，拒绝覆盖用户修改或无清单的非托管目录。`uninstall [--only herdr]` 仅删除哈希匹配的托管文件以及该托管目录内 Herdr 自动生成的常规文件 `gpui-kit.d.ts` 与 `jsconfig.json`，保留所有用户文件并在目录为空时清理 `mods/next-prompt/`。`status` 与 `doctor` 通过 `install.InspectHerdrMod` 报告 `installed` / `not_installed` / `modified` / `incomplete` / `unmanaged` 状态。
- **实时状态快照（`internal/engine/herdr_state.go`）**：当 CLI hook 运行在 Herdr 终端（携带 `HC_TERMINAL_ID` 或 `HERDR_PANE_ID`）中时，引擎在 `.next-prompt-herdr-state.lock` 锁下原子更新 `$NEXT_PROMPT_HOME/herdr/state.json`（保留最多 64 个终端槽位，按最旧 `ts` 淘汰；`off`/`on` 同步更新 `paused` 字段；非 Herdr 用户不创建 `herdr/` 目录）。`herdr-mod/` 通过 `watchFolder` 监听本地状态文件并对远端机器使用 `{ on: machine }` 轮询，点击 Insert 或触发 `next-prompt.insert` 时经剪贴板与 `terminal.paste` 粘贴（绝不按 Enter），在 Herdr 允许读取剪贴板时于 500 ms 后按原值未变条件还原剪贴板，同时异步上报 `next-prompt accepted <id> --via herdr`。`last`/`paste` 支持 `--terminal <id>` 按窗格过滤，`paste` 支持 `--clipboard-only`。

### 7.6 Alma 插件（`alma_install.go` + `alma-plugin/`）

- **安装**：与 Herdr GUI Mod 共用 `internal/install/managed_dir.go`（清单、哈希校验、刷新与只删自己文件的卸载）；两者各自只保留检测逻辑、目标目录和提示。检测到 `~/.config/alma` 时自动安装，目录可由 Alma 自己的 `ALMA_PLUGINS_DIR` 覆盖。
- **通信**：安装时把 `paseo-plugin/server/turn.ts` 一并写入插件目录，两个插件共用同一份核心协议代码。`alma-plugin/main.ts` 只负责把 Alma 的 hook（`willSend` / `didReceive` / `thread.activated` / `thread.deleted`）翻译成协议消息。
- **读对话**：`didReceive` 后用 GET 读一次 Alma 本机 HTTP API（`/api/threads/:id?tail=60`，端口取 `ALMA_PORT`，旧版为 `API_SERVER_PORT`，默认 23001）。不用插件接口 `chat.getMessages`，因为它按时间返回所有行，混有子代理记录和已作废的分支，也不带元数据和项目目录。HTTP API 不检查插件权限，所以先调用 `chat.getThread`，没有 `chat:read` 时它会报错。插件跳过子代理、压缩提示和 Alma 自动发出的用户消息；最后一条不是 hook 报告的那条回复时，说明已切换分支或有了新消息，不预测。隐身对话、读到的 60 条里没有用户消息或读取失败时也不预测。项目目录最多等 0.5 秒，远程项目不传 `cwd`。
- **显示**：Alma 没有让插件写输入框的接口，因此建议显示在输入框下方的工具行，点击后复制并上报 `accepted --via alma`。不改 Alma 源码，不写它的数据库，也不修改它的进程环境变量。
- **范围**：首次收到 `thread.activated` 后，插件只处理打开过的会话。此前为兼容旧版，所有会话都视为已打开。插件跳过的会话仍可走 CLI hook。
- **ACP 消息匹配**：插件在 `didReceive` 将 `message.id` 放入 `host.message_id`，核心用 `threadId--message.id` 对应 ACP 的存储 ID。hook 只读 `ALMA_TURN_FILE`，校验其中的 `threadId` 与 `ALMA_THREAD_ID` 一致。若 Alma 已清空文件中的 `messageId`，则从同一 agent 会话尚未结束的 prompt 找回同线程的 ID。Alma 自带 bash 工具只传线程和消息环境变量，嵌套 CLI 照常工作。
- **预测去重**：两路各自记录回合。hook 返回后，后台 worker 等 1.5 秒，让插件优先预测。可预测的 `turn` 和 worker 按消息 ID 复用 `dedupe/` 的原子占位，20 秒内只有先到的一方调用预测逻辑。异步 `turn-start` 不占位，因此插件未加载、停用或只报告了开始时，hook 仍按原策略执行。
- **限制**：旧版缺少 ACP 消息 ID、两端 ID 不同、数据目录不同或间隔超过 20 秒时可能重复。插件迟到时可能只有 hook 的结果，Alma 工具行没有建议。占位后进程异常退出也不会自动补预测。

### 7.7 T3 Code 加载时补丁（macOS Experimental，`t3-adapter/` + `bin/np-t3`）

- 使用已安装 T3 Code 的 Electron 运行时，以 `ELECTRON_RUN_AS_NODE=1` 和 `--import file://<percent-encoded-hook.mjs>` 启动独立服务端（端口 `NP_T3_PORT` 默认 `3783`，`T3CODE_HOME` 由 `NP_T3_HOME` 控制、默认 `~/.t3-np`，支持 `NP_T3_APP` / `NP_T3_LABEL` / `NP_T3_POLL`）。
- `t3-adapter/hook.mjs` 通过 Node `module.registerHooks` 在内存中应用 `patch.mjs`（同时支持未压缩及压缩版 rolldown T3 Code Nightly bundle，并在生效前通过 `node --input-type=module --check` 校验 ESM 语法），不改动磁盘上的 `.app` 包；任意匹配点不唯一或语法校验未通过时安全跳过并记录状态到 `$NEXT_PROMPT_T3_STATE/hook.log`（默认 `$NEXT_PROMPT_HOME/t3/hook.log`）。

#### T3 Code LaunchAgent 模板

路径：`~/Library/LaunchAgents/local.next-prompt.t3.plist`（将 `<HOME>` 替换为实际家目录路径，例如 `/Users/yourname`）：

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>local.next-prompt.t3</string>
  <key>ProgramArguments</key>
  <array>
    <string>/bin/sh</string>
    <string><HOME>/.local/share/next-prompt/runtime/bin/np-t3</string>
    <string>service</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>30</integer>
  <key>Umask</key>
  <integer>63</integer>
  <key>StandardOutPath</key>
  <string><HOME>/.t3-np/service.log</string>
  <key>StandardErrorPath</key>
  <string><HOME>/.t3-np/service.log</string>
</dict>
</plist>
```

> 说明：T3 Code 的 `~/.t3-np/userdata/settings.json` 推荐使用规范路径 `runtime/launchers/t3/devin` 与 `runtime/launchers/t3/agy`；旧别名 `runtime/bin/t3-np` 与 `runtime/launchers/t3-devin` 仍受兼容支持。

---

## 8. 测试与发布流水线

- **Unix 全量套件（`sh tests/run.sh`）**：运行 `go vet`、`go test -race ./...`、CLI/ACP/Lody/Standalone/T3/Claude 黑盒脚本以及 Node `test_paseo_turn.mjs` / `test_t3_patch.mjs` / `test_herdr_mod.mjs` / `test_alma_plugin.mjs`。
- **跨平台纯 Go 黑盒 E2E（`cmd/next-prompt/e2e_blackbox_test.go`）**：零 Python/Node 依赖，通过 `TestMain` fixture 模式与本地 `httptest` 假模型，在 macOS / Linux / Windows 上直接驱动真实 `next-prompt(.exe)` 验证 `hook -> detached worker -> prediction`、`turn/turn-start`、`np-acp` + `runtime/launchers/np-acp(.cmd)`（含双空格路径）、`claude-shim`、Lody 原生包装与还原，以及 `setup --api-key-stdin` 鉴权闭环。
- **Windows 独立 PowerShell E2E（`.github/scripts/test-windows-e2e.ps1`）**：在 Windows PowerShell 5.1 下验证空格路径安装、hook 管道执行、Paseo 配置与卸载。
- **CI & 发版（`.github/workflows/{ci,release}.yml` + `.goreleaser.yaml`）**：PR 与 `main` 自动跑 `ubuntu-latest` / `macos-latest` / `windows-latest` + 6 平台交叉编译 + GoReleaser 配置校验；打 `v*` tag 时由 GoReleaser v2 发布 6 平台压缩包、SHA-256 校验和及可选 Homebrew Cask。
