# Atlassian Cloud (Confluence & Jira)

Gode 官方 0 号插件，基于标准 `stdio-rpc` 插件协议与声明式原生 UI，提供 **Confluence Cloud + Jira Cloud** 无缝集成。

**v0.2.0 兼容说明**　在已发布的 Gode v0.7.2 中，个人排期以表格显示，执行任务和转 AI 时会等待资料加载完成。交互式时间轴和先打开界面再加载资料的功能需要支持这些能力的新版 Gode。管理工时、查看改动历史和查找技术方案可直接使用。

## 核心能力

- **Jira Cloud 工单管理**：左侧栏按「指派给我 / 当前迭代 / 最近更新」或 JQL/工单号检索，原生标签页查看完整 ADF 描述、评论、优先级与状态，并支持直接变更状态、发表评论。
- **Confluence Cloud 技术文档阅读**：左侧栏浏览空间与子文档树、CQL 全文搜索，在 Gode 内用原生 `markdown.View` 阅读（支持目录大纲 TOC、鉴权附件图片本地缓存、文档内代码路径 `file:line` 点击直跳源码）。
- **关联文档自动发现**：打开 Jira 工单时，从已有链接、工单号、父工单号和标题查找 Confluence 技术方案。未找到时生成本地草稿。
- **一键执行任务 & 自动跑测**：在 Jira 详情页点击 **「一键执行任务」**，自动勾选工单与关联 Confluence 文档，默认在当前工作区新建规范分支（遇到未提交改动自动提示并可一键改用独立 Git Worktree），交给 AI 编码并自动执行 `go vet` + `go test`（测试失败自动交回 AI 修复）。
- **内置 MCP 工具桥接**：向 Gode 全局 MCP 网关与内置 AI 侧栏自动暴露 `jira_search`、`jira_get_issue`、`jira_transition_issue`、`jira_add_comment`、`confluence_search`、`confluence_get_page`、`confluence_list_children` 共 7 个工具。

## 我的工时与任务

在 **Atlassian → 工时** 选择今天、本周或本月，点顶部汇总进入排期。点日期可看当天，点任务条可打开 Jira 详情。侧栏默认列出今天的任务与分摊工时，按工单号或关键词搜索可查所选周期。展开「待补全」查看缺失的日期或估时。

- **范围** 默认读取当前账号名下的 Jira 子任务，包括已完成的排期。可在插件配置中将 `workloadIssueTypes` 改为 `all`，使用全部工单。父子工单都填写预估时会分别计入。
- **计划工时** 使用原始预估，在整个起止区间的工作日间均分，再汇总选定日期。缺估时不补零。悬停任务条可核对原始预估和该工单所有人的累计登记工时。
- **日期与容量** 默认以本机日期、Jira 开始日期字段 `customfield_10015` 和截止日期 `duedate` 计算。字段编号和每日可用小时数可配置。默认周一至周五每天 8 小时，元旦休息。不会同步公司休假、调休或项目锁定。可在「工作日历调整」输入 `2027-01-02=8,2027-01-04=4,2027-01-05=0`，分别表示补班、半天和休息。
- **兼容** 支持排期组件的 Gode 显示可点击时间轴，旧版通过 Markdown 表格展示相同日期和工单入口。

## 在 Jira 工单内管理工时

工单正文上方显示原始预估、剩余预估和已用工时。点击 **管理工时** 可修改原始预估、登记新工时，或选中本人已有记录修正时长。使用 `2h 30m` 等带单位的格式。新增记录的开始时间使用本机时区。可选择自动调整剩余预估或保持不变。只有点击表单提交按钮或在输入框内回车才会写入 Jira。点击 **改动历史** 查看 Jira 返回的改动人、时间和前后值，最新改动排在前面。

功能沿用现有 OAuth 读写范围和 Jira 项目权限。若保存失败，请检查项目是否开启时间跟踪以及当前账号是否有编辑工单、登记工时或编辑自己工时的权限。参见 [Jira 工单接口](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issues/) 和 [Jira 工时接口](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issue-worklogs/)。

## 技术方案与 AI

工单的关联文档会保留已链接页面，并按工单号、父工单号和标题搜索技术方案。若配置了优先 Confluence 空间，自动搜索限于这个空间。没有匹配结果或无法读取时，可用工单内容生成本地临时方案。草稿使用本地规则整理，点击 **用 AI 细化** 可在对话框中审阅、发送提示，让 AI 对照仓库细化。插件不创建或更新 Confluence 页面。

在支持后台加载的 Gode 中，**一键执行任务** 和 **发送到 AI 对话** 先显示界面，再并行读取最多四份关联资料。可以在等待时修改分支名或提示词。发送前请核对选中的资料。旧版 Gode 等待资料准备完成后显示。最近读取的文档在当前登录站点的插件进程内最多复用两分钟，手动刷新可重新读取。

## 快速登录与配置

### 方式一：OAuth 2.0 浏览器一键登录（默认，推荐）
1. 在左侧栏切换到 **Atlassian** 图标，点击 **「使用 Atlassian 登录」**（或在 **设置 → 插件市场 → 已安装 → Atlassian Cloud → 配置** 中点击 **「使用 Atlassian 账号登录 (OAuth 2.0)」**）。
2. 在系统浏览器中完成 Atlassian Cloud 授权后自动回传至 Gode，令牌加密保存在本机系统钥匙串并自动静默续期，同时自动识别站点（多站点可通过「切换站点」一键切换）。
3. 如需使用团队自托管的 Cloudflare Worker 令牌代理，可在配置页填写自定义的 **OAuth 2.0 令牌代理地址**（部署说明见 `workers/atlassian-oauth-proxy/README.md`）。

### 方式二：API Token 模式
1. 打开 **设置 → 插件市场 → 已安装 → Atlassian Cloud → 配置**，将 **认证方式** 切换为 **API Token**。
2. 填写 **站点地址**（`https://<your-org>.atlassian.net`）、**账号邮箱**与 **API Token**（在 [Atlassian API Tokens](https://id.atlassian.com/manage-profile/security/api-tokens) 创建，安全保存至系统钥匙串，亦支持 `$ATLASSIAN_API_TOKEN`）。
3. 点击 **测试连接** 确认 Jira 与 Confluence 均已连通。
