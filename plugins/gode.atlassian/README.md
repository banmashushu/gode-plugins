# Atlassian Cloud (Confluence & Jira)

Gode 官方 0 号插件，基于标准 `stdio-rpc` 插件协议与声明式原生 UI，提供 **Confluence Cloud + Jira Cloud** 无缝集成。

## 核心能力

- **Jira Cloud 工单管理**：左侧栏按「指派给我 / 当前迭代 / 最近更新」或 JQL/工单号检索，原生标签页查看完整 ADF 描述、评论、优先级与状态，并支持直接变更状态、发表评论。
- **Confluence Cloud 技术文档阅读**：左侧栏浏览空间与子文档树、CQL 全文搜索，在 Gode 内用原生 `markdown.View` 阅读（支持目录大纲 TOC、鉴权附件图片本地缓存、文档内代码路径 `file:line` 点击直跳源码）。
- **关联文档自动发现**：打开 Jira 工单时自动通过 `remotelink` 与正文链接发现关联的 Confluence 技术方案。
- **一键执行任务 & 自动跑测**：在 Jira 详情页点击 **「一键执行任务」**，自动勾选工单与关联 Confluence 文档，默认在当前工作区新建规范分支（遇到未提交改动自动提示并可一键改用独立 Git Worktree），交给 AI 编码并自动执行 `go vet` + `go test`（测试失败自动交回 AI 修复）。
- **内置 MCP 工具桥接**：向 Gode 全局 MCP 网关与内置 AI 侧栏自动暴露 `jira_search`、`jira_get_issue`、`jira_transition_issue`、`jira_add_comment`、`confluence_search`、`confluence_get_page`、`confluence_list_children` 共 7 个工具。

## 快速登录与配置

### 方式一：OAuth 2.0 浏览器一键登录（默认，推荐）
1. 在左侧栏切换到 **Atlassian** 图标，点击 **「使用 Atlassian 登录」**（或在 **设置 → 插件市场 → 已安装 → Atlassian Cloud → 配置** 中点击 **「使用 Atlassian 账号登录 (OAuth 2.0)」**）。
2. 在系统浏览器中完成 Atlassian Cloud 授权后自动回传至 Gode，令牌加密保存在本机系统钥匙串并自动静默续期，同时自动识别站点（多站点可通过「切换站点」一键切换）。
3. 如需使用团队自托管的 Cloudflare Worker 令牌代理，可在配置页填写自定义的 **OAuth 2.0 令牌代理地址**（部署说明见 `workers/atlassian-oauth-proxy/README.md`）。

### 方式二：API Token 模式
1. 打开 **设置 → 插件市场 → 已安装 → Atlassian Cloud → 配置**，将 **认证方式** 切换为 **API Token**。
2. 填写 **站点地址**（`https://<your-org>.atlassian.net`）、**账号邮箱**与 **API Token**（在 [Atlassian API Tokens](https://id.atlassian.com/manage-profile/security/api-tokens) 创建，安全保存至系统钥匙串，亦支持 `$ATLASSIAN_API_TOKEN`）。
3. 点击 **测试连接** 确认 Jira 与 Confluence 均已连通。
