## Plugin Submission / 插件提交信息

- **Submission Mode / 提交方式**：
  - [ ] **External Repo Plugin**（推荐社区插件：仅新增/更新 `registry/<owner>.<slug>.json`）
  - [ ] **Hosted Source Plugin**（提交 Go 源码至 `plugins/<owner>.<slug>/`）
- **Change Type / 变更类型**：
  - [ ] New Plugin / 新增插件
  - [ ] Version Release / 发布新版本
  - [ ] Metadata or Docs Fix / 元信息或文档更新
- **Plugin ID**：`<your-github-username>.<slug>`
- **Version**：`v0.1.0`
- **Owners（GitHub 用户名列表）**：`@<your-github-username>`
- **Source Repository / 源码仓库 URL**：`https://github.com/...`

---

## Summary / 功能与变更简介
<!-- 简述插件功能，或本次版本更新内容 -->

---

## Permissions Declaration / 权限清单与用途说明
<!-- 请如实填写 gode-plugin.json 与 registry/<id>.json 中声明的每一项权限及用途，尤其是 network:*、secrets:read-write、workspace:write、workflow:run、mcp:register -->

| Permission / 权限 | Purpose / 用途说明 |
| :--- | :--- |
| `network:https://...` | |
| `secrets:read-write` | |

---

## Pre-Submit Checklist / 提交前自检（与 `PR Plugin Check` 对应）

- [ ] **未手动修改根目录 `index.json`**（合入 `main` 后由 `Sync Marketplace Index` 自动从 `registry/*.json` 生成）
- [ ] 插件 ID 遵循 `<your-github-username>.<slug>` 小写命名规范（未使用官方保留的 `gode.*` 前缀）
- [ ] `registry/<id>.json` 中的 `id` 与文件名一致，且 `owners` 包含本 PR 作者的 GitHub 用户名
- [ ] 所有下载链接与 `readmeUrl` 均为公网 `https://` 地址，归档内无 `../` 路径穿越或符号链接
- [ ] 各平台压缩包的真实 SHA-256、体积、入口二进制及包内 `gode-plugin.json` 的 `permissions` 与 `registry/<id>.json` **完全一致**
- [ ] 已本地校验分片格式（`python3 scripts/build-index.py --out /tmp/index.json`）并在 Gode 中实测加载通过
- [ ] *(仅源码托管插件)* 已通过 `gofmt`、`go vet`、`go test -race` 及 5 平台交叉编译检查
