# Contributing Plugins to Gode Marketplace / 向 Gode 插件市场提交插件

欢迎向 Gode 官方插件市场提交你的插件！本仓库支持 **两种提交方式**，均采用 **按插件独立文件注册（`registry/<plugin-id>.json`）+ PR 自动化供应链校验 + 合入后自动生成 `index.json`**，避免多人 PR 冲突。

---

## 命名与安全规则

1. **禁止在 PR 中直接编辑 `index.json`**：根目录 `index.json` 由 `Sync Marketplace Index` workflow 在 PR 合入 `main` 后自动从 `registry/*.json` 聚合生成。
2. **插件 ID 命名空间**：
   - `gode.*` 保留给官方插件；
   - 社区插件请使用 `<your-github-username>.<slug>`（小写字母、数字、`.`、`-`、`_`，例如 `alice.linear`）。
3. **所有权保护（`owners`）**：每个 `registry/<id>.json` 必须包含 `"owners": ["<github-username>"]`。后续更新版本时，PR CI 会校验提交者是否在原 `owners` 列表中，防止他人篡改你的插件。
4. **权限与 SHA-256 严格一致**：PR CI 会真实下载你声明的每个平台压缩包，校验：
   - 仅允许公网 `https://` 链接，单个归档 ≤ 50 MiB，解压后总大小 ≤ 256 MiB；
   - 压缩包不含 `../` 路径穿越或符号链接；
   - 实际 SHA-256 与声明完全一致；
   - 压缩包内 `gode-plugin.json` 的 `id`、`version`、`permissions` 和 `runtime.entry` 与 `registry/<id>.json` **100% 一致**。

---

## 方式 A：外部仓库托管插件（推荐社区插件）

在你自己的 GitHub 仓库开发插件、构建 5 平台归档并发布 GitHub Release，然后只向本仓库提交一份 `registry/<your-user>.<slug>.json`：

1. 开发插件时可直接引入零依赖协议 SDK：
   ```bash
   go get github.com/banmashushu/gode-plugins/pkg/godeplugin
   ```
2. 打包各平台归档（可参考本仓库 `scripts/package-plugin.sh`）并发布到你自己仓库的 GitHub Release（例如 `v0.1.0`）。
3. Fork 本仓库，新增 `registry/<your-user>.<slug>.json`：
   ```json
   {
     "id": "alice.linear",
     "name": "Linear Issues",
     "publisher": "alice",
     "owners": ["alice"],
     "category": "collaboration",
     "tags": ["linear", "issues", "workflow"],
     "summary": "在 Gode 中浏览 Linear 工单并一键交给 AI 执行。",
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
4. 发起 Pull Request 到 `main` → 等待 **PR Plugin Check** 全绿（自动下载校验 SHA-256 与权限摘要）→ 维护者 Merge 后，`index.json` 自动更新上线！

---

## 方式 B：将源码托管在本仓库 `plugins/<your-user>.<slug>/`

如果你希望由本仓库统一托管源码、自动测试并自动构建 5 平台 Release：

1. Fork 本仓库，新建目录 `plugins/<your-user>.<slug>/`，包含：
   - `gode-plugin.json`（`id` 必须与目录名一致）
   - `README.md`
   - Go 源码及单元测试（建议使用 `github.com/banmashushu/gode-plugins/pkg/godeplugin`）
2. 本地验证通过：
   ```bash
   gofmt -l plugins/<your-user>.<slug>
   go test -race -count=1 ./plugins/<your-user>.<slug>/...
   ```
3. 发起 Pull Request 到 `main` → **PR Plugin Check** 自动跑 `gofmt`、`go vet`、`go test -race` 和 5 平台交叉编译校验 → 维护者合入并发布对应 `<id>-v<version>` Release。
