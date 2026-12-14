# Gode Official Plugin Marketplace (`banmashushu/gode-plugins`)

Official plugins monorepo and static marketplace registry for [Gode IDE](https://github.com/banmashushu/gode).

## Registry Index URL

Gode clients fetch this index automatically by default:

```text
https://raw.githubusercontent.com/banmashushu/gode-plugins/main/index.json
```

All plugin archives are verified with **SHA-256 checksums** and an explicit **permission confirmation modal** before installation or upgrade.

## Published Plugins

| Plugin ID | Name | Latest | Docs & Manifest |
| :--- | :--- | :--- | :--- |
| `gode.atlassian` | Atlassian Cloud (Confluence & Jira) | `v0.1.0` | [README](plugins/gode.atlassian/README.md) · [Shard](registry/gode.atlassian.json) |

## Submitting a New Plugin (Community PRs)

See [CONTRIBUTING.md](CONTRIBUTING.md) for the complete guide. Both modes are supported:
- **External Repo Plugin (Recommended)**: Host source & Releases in your own repo and open a PR adding `registry/<your-github-user>.<slug>.json` (never edit `index.json` directly — zero merge conflicts!). PR CI automatically downloads every archive, verifies SHA-256, checks archive safety, verifies `gode-plugin.json` permission parity, and generates a review summary. On merge to `main`, `Sync Marketplace Index` regenerates `index.json` automatically.
- **Hosted Source Plugin**: Submit Go source under `plugins/<your-github-user>.<slug>/`. PR CI runs `gofmt`, `go vet`, `go test -race`, and 5-platform cross-compilation checks.

## Zero-Secret Automatic Release Flow (Maintainers)

No PAT or external Secret is required — `.github/workflows/release-plugin.yml` uses GitHub Actions' built-in `GITHUB_TOKEN` (`contents: write`):

1. Update `"version"` in `plugins/gode.<slug>/gode-plugin.json` and commit to `main`.
2. Push a tag matching `<slug>-v<X.Y.Z>`:
   ```bash
   git tag -a atlassian-v0.1.1 -m "Release gode.atlassian v0.1.1"
   git push origin main --tags
   ```
3. GitHub Actions automatically runs `go test -race`, cross-compiles all 5 platforms, publishes the GitHub Release with `SHA256SUMS.txt`, updates `registry/<id>.json`, and rebuilds `index.json` on `main`.

## Stateless OAuth 2.0 Proxy (Atlassian Cloud)

See [workers/atlassian-oauth-proxy/README.md](workers/atlassian-oauth-proxy/README.md) for the optional 3-minute free Cloudflare Worker deployment enabling zero-config 1-click browser OAuth login.
