# Gode IDE · Atlassian Cloud plugin privacy notice

**Developer**  Chuan Zhang (banmashushu)  
**Scope**  Gode IDE, Atlassian Cloud (Confluence & Jira) plugin v0.1.0–v0.3.3 and its default OAuth service<br>
**Last updated**  December 14, 2026

[中文说明](#中文说明)

## What the plugin does

When you connect an Atlassian site, Gode uses your permissions to show Jira issues and Confluence pages in the editor. It can search your site, load linked documents and display attachments. When you or an authorized tool request it, the plugin can also post Jira comments and change issue status. Those actions are recorded in Jira under your account.

Version 0.2.0 reads Jira scheduling fields, worklogs and change history. Saving an estimate or worklog sends the selected changes to Jira. The plugin searches Confluence for designs using issue keys and summaries. It prepares fallback drafts in memory, without writing to Confluence. Drafts included in a workflow or chat may go to your selected AI provider and remain in chat history.

## Information used and where it goes

- **Atlassian.** Gode requests information about your account and authorized sites. Responses may include account IDs, display names, email addresses, site URLs and site IDs. Search queries, page and issue identifiers, comments and status changes go to Atlassian. Results can include other people's names, messages and files.
- **OAuth sign-in.** Your browser sends a temporary authorization code to a local callback on your computer. The default Cloudflare Worker at `gode-atlassian-oauth.banmashushu.workers.dev` exchanges this code with Atlassian and handles token refresh. It processes codes and tokens in transit. The Worker code does not write them to a database or application logs. Cloudflare processes network metadata such as IP addresses to provide the service. If you configure a different token proxy, its operator handles these exchanges.
- **Content.** The plugin requests Jira and Confluence content directly from Atlassian. The default token proxy does not receive these content requests.
- **Optional AI and tools.** If you start an AI workflow or authorize a connected tool, relevant issue text, pages, attachments or project context may be sent to the model provider or tool you use. Review the selected material and your organization's rules before sharing it. Providers may retain data under their own policies.

## Data on your device

The workbench stores favorite pages, pinned spaces, the IDs and titles of up to 20 recently read pages, and explicitly saved searches, filters and sort choices in local Gode settings. These preferences are scoped by site and account. Reading history excludes document bodies, comments and attachments. The sidebar lets you remove favorites, unpin spaces, clear reading history or delete saved views. Signing out separates this data from other accounts. Local records remain until removed.

Gode saves the account display name or site name, site address, cloud ID and token expiry in local settings so it can restore the connection. On macOS, Gode uses Keychain for OAuth tokens. If you use API-token sign-in, Gode also saves the email and site you enter and uses the configured credential store or environment variable for the token.

Local settings persist until changed or removed. Downloaded media can remain on disk for more than 24 hours. Gode keeps up to 200 cached media files per plugin and removes older files as the cache fills. AI conversation history may retain content separately until you delete it.

## Your choices

1. Sign out in the Atlassian plugin settings to clear the saved OAuth tokens and account display name. Revoke Gode IDE in [Atlassian connected apps](https://id.atlassian.com/manage-profile/apps) to withdraw permission. If you used an API token, revoke it separately in Atlassian.
2. To clear downloaded media, close Gode and remove the plugin cache at `~/.config/gode/cache/plugins/gode.atlassian/`. Sign-out does not clear this cache. Remove any remaining site or email settings and delete relevant AI sessions separately.
3. To correct content, update it in Atlassian or contact your site administrator. For questions, corrections or deletion requests about the plugin, contact the developer via [Gode Plugins support](https://github.com/banmashushu/gode-plugins/issues). Issues are public. Request a private contact channel before sending personal details. Never post tokens, authorization codes or private work content.

## 中文说明

**开发者**  Chuan Zhang（banmashushu）  
**适用范围**  Gode IDE、Atlassian Cloud 插件 v0.1.0–v0.3.3 及默认 OAuth 服务<br>
**更新日期**  2026 年 12 月 14 日

### 插件用途与数据流向

授权后，Gode 根据你在所选站点的权限，搜索和展示 Jira 工单、Confluence 页面、关联文档及附件。你或获授权的工具还可以通过插件发表评论、更改 Jira 工单状态。这些操作会记录在你的 Jira 账号下。

- **个人工时与方案（v0.2.0）**  插件读取 Jira 排期、工时记录和改动历史，保存时将提交的预估或工时变更写入 Jira。插件会用工单号和标题搜索 Confluence，临时草稿在内存中生成，不写入 Confluence。若随工作流或对话发送，草稿可能交给所选 AI 服务商并保留在对话历史中。
- **Atlassian**  插件会获取账号和已授权站点的信息，可能包括账号 ID、显示名、邮箱、站点网址及站点 ID。搜索词、文档和工单标识、评论及状态变更会发送给 Atlassian。搜索结果及附件可能包含他人的姓名、消息或文件。
- **OAuth 登录**  浏览器将临时授权码回传到本机。默认代理 `gode-atlassian-oauth.banmashushu.workers.dev` 运行于 Cloudflare Workers，负责向 Atlassian 换取和刷新令牌。代理在传输过程中处理授权码和令牌，代理代码不会将其写入数据库或应用日志。Cloudflare 为提供网络服务会处理 IP 地址等网络信息。如果使用自定义令牌代理，相关交换由该代理的运营方处理。
- **内容访问**  插件直接向 Atlassian 请求工单、页面和附件。默认令牌代理不会收到这些内容请求。
- **可选的 AI 和工具**  启动 AI 工作流或授权工具访问时，相关工单、文档、附件或项目上下文可能会发给你选择的模型服务商或工具。分享前请核对所选内容及组织规定。服务商可能按各自政策保留数据。

### 本机存储及保留时间

工作台会按站点和账号在 Gode 本机设置中保留已收藏的页面、常用空间、最多 20 条最近阅读的页面编号和标题，以及明确保存的视图（包括搜索词、筛选条件和排序）。阅读记录不保存正文、评论或附件。可在侧栏取消收藏、取消固定、清空最近阅读或移除保存的视图。退出登录会隔离这些数据，本机记录保留至删除。

Gode 将账号显示名或站点名称、站点地址、云端站点 ID 和令牌到期时间写入本机设置，以便恢复连接。在 macOS 上，Gode 使用系统钥匙串保存 OAuth 令牌。使用 API Token 登录时，本机设置还会保存填写的邮箱和站点，凭证由配置的凭证存储或环境变量提供。

本机设置会保留到修改或删除为止。下载的媒体可能在磁盘上保留超过 24 小时。每个插件最多缓存 200 个媒体文件，超出后按时间清理旧文件。AI 会话记录可能另行保留相关内容，直到你删除会话。

### 撤销授权与清理数据

1. 在 Atlassian 插件设置中退出登录，清除保存的 OAuth 令牌和账号显示名。在 [Atlassian 已连接应用](https://id.atlassian.com/manage-profile/apps) 中撤销 Gode IDE 的授权。使用 API Token 的用户还需在 Atlassian 单独撤销该令牌。
2. 退出登录不会清除媒体缓存。要清理媒体，请先关闭 Gode，再删除插件缓存目录 `~/.config/gode/cache/plugins/gode.atlassian/`。如有需要，请另行清除剩余的站点或邮箱设置以及相关 AI 会话。
3. 要更正源内容，请在 Atlassian 中更新或联系站点管理员。有关插件的隐私问题、更正或删除请求，可通过 [Gode 插件支持页面](https://github.com/banmashushu/gode-plugins/issues) 联系开发者。该页面公开可见，请先索取私下联系渠道，再提供个人信息。请勿在公开页面粘贴令牌、授权码或工作资料。
