# 向 Gode 插件市场提交插件 / Contributing plugins

第一次接入请先看[插件开发入口](README.md#选择扩展点)和[独立 Go 项目教程](pkg/godeplugin/QUICKSTART.md)。本地开发无需注册。准备让其他人从市场安装时，选择一种提交方式。

| 代码托管位置 | PR 要提交的内容 | 谁发布安装包 |
| --- | --- | --- |
| 你的仓库 | `registry/<owner>.<slug>.json` | 你先发布 HTTPS 归档，再提市场 PR |
| 本仓库 | `plugins/<owner>.<slug>/` 下的源码、清单、README 和测试 | 合入源码后，由维护者触发发布工作流 |

社区插件使用小写 `<GitHub 用户名>.<插件名>`，例如 `alice.note`。`gode.*` 保留给官方插件。**不要手动提交根目录的 `index.json`**，市场会从各插件的注册分片自动生成索引。

## 方式 A：外部仓库托管

下面沿用教程中的 `alice.note`，命令在独立插件项目根目录运行。项目与 `gode-plugins` 位于同一父目录。替换示例用户名、仓库名和版本号。

### 1. 检查可复现性

- 确认其他开发者能从干净检出构建你的插件。若使用了教程中的本地 `replace`，等包含所需 API 的 SDK 提交已可公开访问后，移除本地替换并固定该提交或模块版本。提交 `go.mod`，如有生成 `go.sum` 也一并提交。
- 在 `gode-plugin.json` 中填写 `id`、`name`、`publisher`、`description`、`version`、`engines.protocol`、`runtime` 和所需权限。版本用 `0.1.0` 这样的语义化版本。`description` 将成为市场摘要。
- 检查 `README.md`、测试及示例文件。回放样例用于开发包，默认不会随发布包分发。

### 2. 构建并上传安装包

下面的打包脚本要求插件根目录是可编译的 Go `main` 包。使用 Bash、Python 3、Go、`tar` 和 `zip`。将第三个参数设为这次 Release 的实际下载目录，第四个参数设为可公开读取的 README。

```sh
../gode-plugins/scripts/package-plugin.sh . dist/release \
  "https://github.com/alice/alice.note/releases/download/v0.1.0" \
  "https://raw.githubusercontent.com/alice/alice.note/main/README.md"
```

脚本为 macOS 和 Linux 的 arm64、amd64，以及 Windows amd64 生成安装包。在 `dist/release/` 核对 `SHA256SUMS.txt`，将相同的 `.tar.gz`、`.zip` 和校验清单上传到对应 Release。脚本只在本地构建。若省略下载地址，生成的 `file://` 链接仅适合本地试用。

### 3. 生成并提交注册分片

`dist/release/index.json` 中的 `plugins[0]` 包含市场条目，包括每个平台的地址、SHA-256、字节数以及可选的 `capabilityProfile`。可以在临时目录用仓库自带的合并脚本生成完整分片，避免手抄摘要。更新已有插件时先复制原分片，保留历史版本和维护者。以下示例要求相邻的 `gode-plugins` 目录包含最新注册分片。

```sh
MARKET="$(cd ../gode-plugins && pwd)"
ID=alice.note
mkdir -p dist/market-preview/registry
if [ -f "$MARKET/registry/$ID.json" ]; then
  cp "$MARKET/registry/$ID.json" dist/market-preview/registry/
fi
(cd dist/market-preview && python3 -B "$MARKET/scripts/merge-index.py" ../release/index.json registry)
```

检查 `dist/market-preview/registry/alice.note.json`，然后将这一个文件放入你的市场 Fork 的 `registry/` 目录。`merge-index.py` 也会重建当前目录的索引，因此上面的命令在临时目录内运行。

- 文件名、分片的 `id` 和归档清单的 `id` 必须一致。新分片的 `owners` 由脚本按 `publisher` 初始化，请核对其中是 GitHub 用户名，例如 `["alice"]`。首次投稿需包含 PR 作者，已有分片由原 `owners` 或仓库维护者更新。
- 只列出实际发布且可用的平台。`artifacts` 的每个地址必须指向公开 HTTPS 文件。`readmeUrl` 如有提供，也要能直接下载。
- `versions[]` 的 `protocolVersion` 仍为 `1`。保留打包脚本从清单生成的 `capabilityProfile`。如果插件需要最低 Gode 版本，在清单的 `engines.gode` 中声明经过验证的版本要求。

在市场 Fork 根目录检查分片，输出到 `dist/`，然后向本仓库的 `main` 提交 PR。

```sh
mkdir -p dist
python3 -B scripts/build-index.py --out dist/index-preview.json
```

## 方式 B：源码托管在本仓库

在 Fork 的 `plugins/alice.note/` 目录放置 `gode-plugin.json`、`README.md`、Go 入口和测试文件。目录名须与清单 ID 一致，目录本身应能直接构建为可执行文件。使用本仓库的 Go 模块，导入 `github.com/banmashushu/gode-plugins/pkg/godeplugin`。若从独立教程迁移，无需复制它的 `go.mod`、`go.sum` 或 `dist/`。

先按[开发环境说明](README.md#准备开发环境)设置 `GODE`，再从市场仓库根目录执行以下命令。

```sh
gofmt -l plugins/alice.note
go vet ./plugins/alice.note/...
go test -race -count=1 ./plugins/alice.note/...
python3 -B scripts/build-dev.py plugins/alice.note --output dist/development/note
"$GODE" plugin validate dist/development/note
"$GODE" plugin test dist/development/note
```

确认 `gofmt -l` 没有输出，再提交插件目录。需要离线页面时，随源码提交清单中列出的本地资源。合入后由维护者运行 [Release Plugin](.github/workflows/release-plugin.yml)，生成归档、注册分片和市场索引。

## PR 检查

[PR Plugin Check](.github/workflows/pr-check.yml) 使用[校验脚本](scripts/validate-pr.py)检查提交范围和命名空间。源码 PR 还会运行格式检查、`go vet`、竞态测试和五平台交叉编译。

对于新增或变更的注册版本，CI 实际下载归档，检查压缩大小不超过 50 MiB，解压总量不超过 256 MiB，拒绝路径穿越、符号链接和不支持的文件类型。归档根目录须有 `gode-plugin.json`，每个平台都要包含清单声明的入口和所需 UI 资源。CI 会核对 SHA-256、声明的字节数、ID、版本、权限以及提供的能力摘要。本地生成索引只检查分片结构，远程归档仍需通过上述校验。
