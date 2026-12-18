# Slack (Gode Plugin)

面向 Gode IDE 的 Slack 协作插件，提供左侧原生侧栏、三级自适应「Slack 工作台」面板（`ui.webview/1`、`ui.widgets/1` 原生富组件与 `ui.native/1` 备选）、虚拟文档阅读、一键将讨论发给 AI 排查，以及 6 个内置 MCP 工具。

## 核心能力

- **双后端无缝切换**
  - **Claude 中转模式（`claude_relay`，默认）**：复用本机已登录 Claude Code 的 `claude.ai Slack` 授权，**免公司 Slack App 审批**即可读取公开/私密频道、私信、Thread、跨频道搜索并发送回复。插件后台保活单个精简 `stream-json` 进程（禁用所有无关 MCP 与内置工具，仅保留 30 个 Slack 工具并直接解析原始 `tool_result`），配合本地 TTL 缓存大幅降低延迟与消耗。
  - **原生 Token 直连模式（`token`）**：配置 Slack User Token（`xoxp-`）或 Bot Token（`xoxb-`），直接调用 `https://slack.com/api/*`，零 AI 额度消耗、毫秒级响应。
- **三级自适应「Slack 工作台」面板（`slack_workspace`）**
  - **WebView 渲染（`ui.webview/1`）**：多频道标签页、频道/私信/搜索切换、消息流、Emoji 反应、右侧 Thread 抽屉、快捷发送与回复。
  - **原生富组件渲染（`ui.widgets/1`）**：基于 Gode 最新原生组件 SDK，使用 `split`、`list`（支持本地筛选）、`card`、`markdown`、`badge`、`divider` 原生渲染完整双栏聊天界面。
  - **经典原生备选（`ui.native/1`）**：兼容旧版宿主。
- **侧栏与虚拟文档**
  - 侧栏支持「频道 / 私信 / 搜索」三个标签、粘贴 `*.slack.com/archives/...` 链接直达、置顶常用频道。
  - 打开频道或 Thread 虚拟文档时自动提取消息中的 Jira 工单号和代码路径（`file:line`），点击 **发给 AI 分析** 直接注入 Gode AI 侧栏。
- **内置 MCP 工具（`mcp:register`）**
  - `slack_list_channels`
  - `slack_get_channel_history`
  - `slack_get_thread`
  - `slack_search_messages`
  - `slack_post_message`（写操作）
  - `slack_add_reaction`（写操作）

## 本地开发与校验

```sh
gofmt -l plugins/gode.slack
go vet ./plugins/gode.slack/...
go test -race -count=1 ./plugins/gode.slack/...
python3 -B scripts/build-dev.py plugins/gode.slack --output dist/development/slack
```
