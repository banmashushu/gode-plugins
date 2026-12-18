# Slack (Gode 纯原生插件)

面向 Gode IDE 的纯原生 Slack 协作插件，基于最新 Gode M0–M4 `ui.widgets/1` 原生渲染 SDK 构建（无 WebView），提供左侧原生侧栏、原生双栏「Slack 工作台」、虚拟文档阅读、一键将讨论发给 AI 排查，以及 6 个内置 MCP 工具。

## 核心能力

- **纯原生「Slack 工作台」（`ui.widgets/1` + `events/1`）**
  - 使用 Gode 原生 `split`、`list`（可本地搜索）、`card`、`markdown`、`badge`、`divider`、`tabs`、`progress` 渲染完整双栏聊天体验，与 Gode 主题、字体与快捷键完全融合。
  - **非阻塞加载进度条**：点击频道/私信、刷新、搜索或发消息时立即展示原生 `progress`（`indeterminate`）加载条，后台拉取完成后自动刷新。
  - 兼容旧版宿主自动回退至 `ui.native/1`。
- **智能排序、手动排序与会话隐藏**
  - **私信智能默认排序**：置顶 → 手动排序 → 最近打开 → 1v1 私信优先于多人旧群聊，支持筛选「私信优先 / 仅 1v1 / 仅群聊 / 已置顶 / 按名称 / 已隐藏」。
  - **手动排序持久化**：支持在侧栏右键菜单或工作台顶部一键 **★ 置顶 / ↑ 上移 / ↓ 下移**，顺序自动保存到插件配置。
  - **一键隐藏不关注内容**：不想看的群聊或频道可一键 **✕ 隐藏会话**（随时在「已隐藏」视图恢复），支持关闭当前聊天视图、默认自动过滤 `has joined the channel` 系统提示及隐藏单条消息。
- **双后端无缝切换**
  - **Claude 中转模式（`claude_relay`，默认）**：复用本机 Claude Code 已授权的 `claude.ai Slack`，免公司 Slack App 审批。后台保活单个精简 `stream-json` 进程并直接解析原始 `tool_result`，配合本地 TTL 缓存大幅降低延迟与消耗。
  - **原生 Token 直连模式（`token`）**：配置 Slack User Token（`xoxp-`）或 Bot Token（`xoxb-`）直连 `https://slack.com/api/*`。
- **内置 MCP 工具（`mcp:register`）**
  - `slack_list_channels`、`slack_get_channel_history`、`slack_get_thread`、`slack_search_messages`、`slack_post_message`、`slack_add_reaction`。
