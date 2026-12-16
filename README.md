# Gode Official Plugin Marketplace (`banmashushu/gode-plugins`)

[Gode IDE](https://github.com/banmashushu/gode) 官方插件市场索引与官方插件源码仓库（Official plugin registry & monorepo for Gode IDE）。

## 官方市场源地址 / Registry Index URL

Gode 客户端默认内置并自动拉取以下静态索引：

```text
https://raw.githubusercontent.com/banmashushu/gode-plugins/main/index.json
```

所有插件安装包在下载与升级时均经过 **SHA-256 摘要校验** 与 **显式权限确认弹窗** 保护。

---

## 已上架插件 / Published Plugins

| Plugin ID | Name | Latest | Docs & Registry Shard |
| :--- | :--- | :--- | :--- |
| `gode.atlassian` | Atlassian Cloud (Confluence & Jira) | [`v0.3.2`](https://github.com/banmashushu/gode-plugins/releases/tag/atlassian-v0.3.2) | [README](plugins/gode.atlassian/README.md) · [registry/gode.atlassian.json](registry/gode.atlassian.json) |

## 本地试用 / Local Preview

[Spreadsheet](plugins/gode.spreadsheet/README.md) 是独立的 CSV、TSV 和 XLSX 编辑器，支持原生分页、矩形粘贴、撤销、筛选及保真保存。当前分支可在本地构建五个平台的安装包，尚未上架。需要 Gode Plugin Platform v2 阶段 C 宿主。插件作者可参考 [Go SDK](pkg/godeplugin/README.md)。

[Diagram Canvas](plugins/gode.canvas/README.md) 是阶段 E 的独立画布插件，演示离线页面、原生节点编辑器、文件菜单、工具面板、只读文件选择和工作区事件。仅提供本地试用包。

---

## 本地开发与验证

在本仓库根目录运行。将 `GODE` 指向支持阶段 F 的宿主可执行文件。只对白名单内自己构建并审阅过的程序确认运行。

```sh
python3 -B scripts/build-dev.py plugins/gode.spreadsheet --output dist/development/spreadsheet
"$GODE" plugin validate dist/development/spreadsheet
"$GODE" plugin test dist/development/spreadsheet
"$GODE" plugin dev dist/development/spreadsheet --watch
```

修改源码后再次执行第一行。构建脚本只替换由本工具创建且标识匹配的输出目录，检测到额外文件时会停止。监听只读取构建产物。编辑测试文件时请使用开发窗口提供的样例副本，避免在构建输出目录中修改文件。需要调试时，构建和 `plugin dev` 分别加 `--debug`，再按面板中的 PID 附加调试器。退出开发窗口不会改变同 ID 市场包的安装记录。

[插件协议和样例](pkg/godeplugin/README.md) 说明了本地回放格式、输入保护及能力协商。若本地已有配套的 Gode 工作树，可执行 `python3 -B "$HOST_TREE/scripts/check-plugin-pair.py" "$PWD" --archives`。此操作会编译并运行两棵工作树的示例，须先信任两端源码。[兼容工作流](.github/workflows/plugin-platform.yml) 在合并请求中独立验证本仓库，跨仓作业只在主分支推送或手动选择可信引用时运行。

## 仓库目录规范 / Repository Layout

```text
banmashushu/gode-plugins/
├── index.json                       # 自动聚合产物（禁止 PR 手改！合入 main 后由 CI 自动生成）
├── registry/
│   ├── gode.atlassian.json          # 每个插件独占一份注册分片，消灭多人 PR 合并冲突
│   └── <owner>.<slug>.json          # 社区外链插件只需新增/更新自己的分片文件
├── plugins/
│   ├── gode.atlassian/              # Atlassian Cloud
│   ├── gode.spreadsheet/            # 分隔文本与工作簿编辑器
│   └── gode.canvas/                 # 离线画布与项目工具面板
├── pkg/godeplugin/                  # Protocol v1 与可选的编辑器、面板和工作区能力
├── workers/atlassian-oauth-proxy/   # Atlassian Cloud 无状态 OAuth 2.0 Cloudflare Worker 代理
├── scripts/
│   ├── build-index.py               # 将 registry/*.json 聚合为 index.json
│   ├── validate-pr.py               # PR 安全、SHA-256、解压安全与权限一致性校验脚本
│   └── package-plugin.sh            # 5 平台交叉编译与打包脚本
└── .github/workflows/
    ├── pr-check.yml                 # PR 自动校验（只读 token，安全支持 Fork PR）
    ├── sync-index.yml               # 合入 main 后自动聚合更新 index.json
    └── release-plugin.yml           # 托管插件零 Secret 自动构建与发布 Release
```

---

## 社区开发者如何提交新插件 / Submitting a Plugin via PR

详细说明见 [CONTRIBUTING.md](CONTRIBUTING.md)。支持两种方式，均采用 **`registry/<owner>.<slug>.json` 分片注册**，零合并冲突：

### 方式 A：外部仓库托管插件（推荐社区插件 / External Repo）
1. 在你自己的仓库开发插件（可直接 `go get github.com/banmashushu/gode-plugins/pkg/godeplugin`），构建平台压缩包并发布到自己的 GitHub Release（HTTPS）。
2. Fork 本仓库，**仅新增或更新 `registry/<your-github-username>.<slug>.json`**（不要修改根 `index.json`）：
   ```json
   {
     "id": "alice.linear",
     "name": "Linear Issues",
     "publisher": "alice",
     "owners": ["alice"],
     "category": "collaboration",
     "tags": ["linear", "issues", "workflow"],
     "summary": "在 Gode 内浏览 Linear 工单并一键交给 AI 执行。",
     "homepage": "https://github.com/alice/gode-plugin-linear",
     "readmeUrl": "https://raw.githubusercontent.com/alice/gode-plugin-linear/main/README.md",
     "latest": "0.1.0",
     "versions": [
       {
         "version": "0.1.0",
         "minGodeVersion": ">=0.6.13",
         "protocolVersion": 1,
         "permissions": [
           "network:https://api.linear.app",
           "secrets:read-write"
         ],
         "artifacts": {
           "darwin-arm64": {
             "url": "https://github.com/alice/gode-plugin-linear/releases/download/v0.1.0/gode-plugin-linear_0.1.0_darwin-arm64.tar.gz",
             "sha256": "<64-hex-sha256>",
             "size": 2500000
           }
         }
       }
     ]
   }
   ```
3. 本地可先运行 `python3 scripts/build-index.py --out /tmp/index.json` 检查 JSON 格式，然后向 `main` 提 PR。

### 方式 B：源码托管在本仓库（Hosted Source Plugin）
Fork 本仓库，在 `plugins/<your-github-username>.<slug>/` 下提交 `gode-plugin.json`、`README.md` 与 Go 源码/单元测试，向 `main` 提 PR。

### PR 自动校验规则（`PR Plugin Check`）
每个 PR 会由 CI 自动执行以下安全与质量检查，并在 GitHub Step Summary 输出权限审查表：
- **禁止手改 `index.json`**：合并到 `main` 后由 `Sync Marketplace Index` 自动重新生成。
- **命名空间与所有权保护**：`gode.*` 保留给官方；社区插件必须为 `<owner>.<slug>`，且更新已有插件时 PR 作者必须在原 `owners` 列表中。
- **实网下载 & 供应链强校验**：真实下载 PR 中新增/变更的每个平台 HTTPS 归档包（≤ 50 MiB，解压 ≤ 256 MiB），拦截路径穿越与符号链接，校验真实 SHA-256、入口二进制存在性，以及包内 `gode-plugin.json` 的 `id`/`version`/`permissions` 与 `registry/<id>.json` **100% 一致**。
- **源码插件全量试编**：对变更的 `plugins/<id>/` 自动执行 `gofmt`、`go vet`、`go test -race` 及 5 平台 `CGO_ENABLED=0` 交叉编译。

---

## 维护者零 Secret 自动发版 / Maintainer Auto-Release

无需任何 PAT 或外部 Secret，`.github/workflows/release-plugin.yml` 使用内置 `GITHUB_TOKEN`（`contents: write`）：

1. 更新 `plugins/gode.<slug>/gode-plugin.json` 中的 `"version"` 并提交到 `main`。
2. 推送 `<slug>-v<X.Y.Z>` 格式 Tag（或在 **Actions → Release Plugin** 手动点击 **Run workflow**）：
   ```bash
   git tag -a atlassian-v0.1.1 -m "Release gode.atlassian v0.1.1"
   git push origin main --tags
   ```
3. CI 自动跑测、编译 5 平台归档、创建/更新正式 GitHub Release，并同步更新 `registry/<id>.json` 与 `index.json`。

## 无状态 OAuth 2.0 代理（Atlassian Cloud）

零配置浏览器一键登录对应的免费 Cloudflare Worker 部署说明见 [workers/atlassian-oauth-proxy/README.md](workers/atlassian-oauth-proxy/README.md)。
