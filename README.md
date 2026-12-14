# Gode Official Plugin Marketplace (`banmashushu/gode-plugins`)

Official plugins monorepo and static marketplace registry for [Gode IDE](https://github.com/banmashushu/gode).

## Registry Index URL

Gode clients fetch this index automatically by default:

```text
https://raw.githubusercontent.com/banmashushu/gode-plugins/main/index.json
```

All plugin archives are built in GitHub Actions, hosted under this repository's GitHub Releases, and verified with **SHA-256 checksums** and an explicit **permission confirmation modal** before installation or upgrade.

## Published Plugins

| Plugin ID | Name | Latest | Source & Docs |
| :--- | :--- | :--- | :--- |
| `gode.atlassian` | Atlassian Cloud (Confluence & Jira) | `v0.1.0` | [plugins/gode.atlassian](plugins/gode.atlassian/README.md) |

## Zero-Secret Automatic Release Flow

No PAT or external Secret is required — `.github/workflows/release-plugin.yml` uses GitHub Actions' built-in `GITHUB_TOKEN` (`contents: write`):

1. Update `"version"` in `plugins/gode.<slug>/gode-plugin.json` and commit to `main`.
2. Push a tag matching `<slug>-v<X.Y.Z>`:
   ```bash
   git tag -a atlassian-v0.1.1 -m "Release gode.atlassian v0.1.1"
   git push origin main --tags
   ```
3. GitHub Actions automatically runs `go test -race`, cross-compiles all 5 platforms (`darwin-arm64`, `darwin-amd64`, `linux-amd64`, `linux-arm64`, `windows-amd64`), publishes the GitHub Release with `SHA256SUMS.txt`, and merges the new version & SHA-256 checksums into `index.json` on `main`.
4. You can also trigger a release anytime from the **Actions → Release Plugin → Run workflow** button.

## Stateless OAuth 2.0 Proxy (Atlassian Cloud)

See [workers/atlassian-oauth-proxy/README.md](workers/atlassian-oauth-proxy/README.md) for the optional 3-minute free Cloudflare Worker deployment enabling zero-config 1-click browser OAuth login.
