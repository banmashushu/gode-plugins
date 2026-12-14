## Plugin Submission / 插件提交说明

- **Submission Type / 提交类型**：
  - [ ] External Repository Plugin（仅新增/更新 `registry/<owner>.<slug>.json`，推荐社区插件）
  - [ ] Hosted Source Plugin（提交 Go 插件源码至 `plugins/<owner>.<slug>/`）
- **Plugin ID**：`<your-github-username>.<slug>`
- **Version**：`v0.1.0`
- **Source Repository / 源码仓库**：`https://github.com/...`

## Summary / 功能简介
<!-- 简述插件功能与适用场景 -->

## Permissions Explanation / 权限说明
<!-- 列出 gode-plugin.json 申请的权限及用途，尤其是 network:*、secrets:read-write、workspace:write、workflow:run、mcp:register -->
-

## Pre-Submit Checklist / 自检清单
- [ ] **没有手动修改根目录 `index.json`**（合入 `main` 后由 CI 自动从 `registry/*.json` 生成）
- [ ] 插件 ID 遵循 `<your-github-username>.<slug>` 命名规范（未使用保留的 `gode.*` 前缀）
- [ ] `owners` 字段包含本 PR 作者的 GitHub 用户名
- [ ] 所有 Release 归档包均为 HTTPS 链接，且 SHA-256、体积及包内 `gode-plugin.json` 权限与注册清单完全一致
- [ ] 已在本地 Gode 客户端实际加载测试通过
