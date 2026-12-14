# Gode Atlassian Cloud OAuth 2.0 (3LO) 无状态代理 Worker

该 Cloudflare Worker 为 Gode 官方 `gode.atlassian` 插件提供 **零配置浏览器一键 OAuth 登录** 与 **自动 Refresh Token 续期** 能力。

## 安全与隐私设计
- **完全无状态**：不使用数据库、不使用 KV/D1/R2，不记录、不持久化任何用户的 `code`、`access_token` 或 `refresh_token`。
- **只保管 `ATLASSIAN_CLIENT_SECRET`**：因为 Atlassian Cloud OAuth 2.0 (3LO) 属于 Confidential Client，不能把 `client_secret` 硬编码在桌面端二进制里。
- **严格回环回调校验**：`/token/exchange` 仅允许 `http://127.0.0.1:41923/callback`，杜绝外部网页窃取授权码。
- 所有用户的 OAuth `access_token` 与 `refresh_token` 均加密保存在用户本机操作系统钥匙串（macOS Keychain）中。

---

## 3 分钟部署步骤

### 1. 在 Atlassian Developer Console 创建 OAuth 2.0 (3LO) App
1. 打开 [Atlassian Developer Console](https://developer.atlassian.com/console/myapps/) → **Create → OAuth 2.0 integration**，命名为 `Gode IDE`。
2. 进入 **Permissions**，开启以下两项并勾选对应 Scopes：
   - **Jira API**：
     - `read:jira-user`
     - `read:jira-work`
     - `write:jira-work`
   - **Confluence API**：
     - Classic scopes：`read:confluence-content.all`、`read:confluence-space.summary`、`search:confluence`
     - Granular scopes：`read:page:confluence`、`read:space:confluence`、`read:attachment:confluence`
   - （`offline_access` 由 Atlassian 自动支持，用于 Refresh Token 续期）
3. 进入 **Authorization → OAuth 2.0 (3LO) → Configure**，添加 Callback URL：
   ```text
   http://127.0.0.1:41923/callback
   ```
4. 进入 **Settings** 复制 `Client ID` 和 `Secret`。
5. （可选，如需向外部公开用户开放）进入 **Distribution** 开启 **Sharing**。

### 2. 部署 Cloudflare Worker（免费额度每天 10 万次请求完全够用）

```bash
cd workers/atlassian-oauth-proxy

# 1. 登录 Cloudflare（首次）
npx wrangler login

# 2. 写入 Atlassian OAuth 凭证到 Cloudflare Secrets
npx wrangler secret put ATLASSIAN_CLIENT_ID
npx wrangler secret put ATLASSIAN_CLIENT_SECRET

# 3. 部署上线
npx wrangler deploy
```

部署后会得到类似 `https://gode-atlassian-oauth.<your-subdomain>.workers.dev` 的地址：
- 验证存活：`curl https://gode-atlassian-oauth.<your-subdomain>.workers.dev/health`
- 验证配置：`curl https://gode-atlassian-oauth.<your-subdomain>.workers.dev/config`

### 3. 在 Gode 中使用
- 默认地址已指向 `https://gode-atlassian-oauth.banmashushu.workers.dev`；
- 如果你部署到了自己的 Cloudflare 账号或企业自定义域名，只需在 Gode **设置 → 插件市场 → 已安装 → Atlassian Cloud → 配置** 的 **OAuth 2.0 令牌代理地址** 填入你的 Worker URL（或设置环境变量 `GODE_ATLASSIAN_OAUTH_PROXY_URL`），然后点 **使用 Atlassian 账号登录 (OAuth 2.0)** 即可。
