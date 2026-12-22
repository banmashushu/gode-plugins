# Gode 官方插件市场与开发指南 / Gode Plugin Marketplace

这里维护 [Gode IDE](https://github.com/banmashushu/gode) 的市场索引、官方插件源码和 Go SDK。插件通过标准输入输出与 Gode 通信。现有扩展点能满足需求时，你可以独立开发、测试和发布插件，无需修改 Gode 主程序。

**第一次写插件？** [准备开发环境](#准备开发环境) → [运行现有示例](#运行现有示例) → [从零写一个便笺预览器](pkg/godeplugin/QUICKSTART.md) → [提交到市场](CONTRIBUTING.md)

[市场与官方插件](#市场与官方插件) · [选择扩展点](#选择扩展点) · [SDK 接口与限制](pkg/godeplugin/README.md) · [调试与排错](#调试与排错)

## 市场与官方插件

Gode 默认从以下地址读取[市场索引](index.json)。

```text
https://raw.githubusercontent.com/banmashushu/gode-plugins/main/index.json
```

| 插件 | 支持的功能 | 获取方式 |
| --- | --- | --- |
| [Atlassian Cloud](plugins/gode.atlassian/README.md) | Jira 原生 `ui.widgets/1` 工作台、Confluence 文档、原生甘特工时排期看板三端联动与 SWR 缓存 | 已上架 · [v0.4.4](https://github.com/banmashushu/gode-plugins/releases/tag/atlassian-v0.4.4) · [注册分片](registry/gode.atlassian.json) |
| [Spreadsheet](plugins/gode.spreadsheet/README.md) | CSV、TSV 和多工作表 XLSX 的原生网格编辑 | 已上架 · [v0.2.1](https://github.com/banmashushu/gode-plugins/releases/tag/spreadsheet-v0.2.1) · [注册分片](registry/gode.spreadsheet.json) |
| [Diagram Canvas](plugins/gode.canvas/README.md) | `.drawing` 原生画布、WebView 备选界面和项目面板 | 已上架 · [v0.1.1](https://github.com/banmashushu/gode-plugins/releases/tag/canvas-v0.1.1) · [注册分片](registry/gode.canvas.json) |
| [Slack](plugins/gode.slack/README.md) | 纯原生 `ui.widgets/1` 聊天工作台、私信排序/隐藏、AI 排查联动与 MCP 工具 | 已上架 · [v0.1.9](https://github.com/banmashushu/gode-plugins/releases/tag/slack-v0.1.9) · [注册分片](registry/gode.slack.json) |

Spreadsheet 和 Diagram Canvas 需要 [Gode v0.7.16](https://github.com/banmashushu/gode/releases/tag/v0.7.16) 或更高版本；Atlassian Cloud 的侧栏/文档/排期直连工作台（`ClickAction`）与原生按钮派发宿主动作（`action/1`）需要 [Gode v0.7.30](https://github.com/banmashushu/gode/releases/tag/v0.7.30) 或更高版本（旧版 Gode 自动兼容回退）。在「设置 → 插件市场 → 发现市场」点击「刷新市场」，搜索插件名并安装。右键文件选择「打开方式」即可使用。

安装时 Gode 校验归档 SHA-256，并在需要授权时列出权限。插件是以当前用户身份运行的本机程序，**没有操作系统级沙箱**。请只运行你信任的构建。

## 选择扩展点

Plugin Platform v2 沿用 **Protocol v1**。清单 `gode-plugin.json` 仍写 `"engines": { "protocol": 1 }`。清单声明插件提供的入口，Gode 与 SDK 在初始化时协商可用能力。传统插件可以保留原来的处理方式。

| 你想做什么 | 清单与 Go 接口 | 可运行的参考实现 |
| --- | --- | --- |
| 侧栏、命令、虚拟文档 | `contributes.sidebarViews`、`contributes.commands`，实现 `Handler` 并调用 `ServeStdio` | [Atlassian 清单](plugins/gode.atlassian/gode-plugin.json) · [进程入口](plugins/gode.atlassian/main.go) · [命令实现](plugins/gode.atlassian/actions.go) |
| 给文件后缀添加原生预览或编辑器 | `contributes.editors` 对应 `RegisterEditor` | [独立项目完整示例](pkg/godeplugin/QUICKSTART.md) |
| 编辑大型表格 | 原生渲染器声明 `ui.grid/1`，使用 `RegisterGridEditor` 和 `DataProvider.Query` | [Spreadsheet 清单](plugins/gode.spreadsheet/gode-plugin.json) · [注册代码](plugins/gode.spreadsheet/main.go) · [分页查询](plugins/gode.spreadsheet/sheet.go) |
| 开发离线 WebView 或工具面板 | `RegisterSurface` 注册渲染方式，`RegisterPanel` 注册 `contributes.panels` 中的面板 | [Canvas 清单](plugins/gode.canvas/gode-plugin.json) · [注册代码](plugins/gode.canvas/main.go) |
| 添加菜单、快捷键、事件通知 | 声明 `menus`、`keybindings`、`subscriptions`，在 `Initialize` 中协商能力 | [命令和能力协商](plugins/gode.canvas/main.go) · [事件接口](pkg/godeplugin/events.go) |
| 浏览工作区或保存偏好 | 从 `Session.Event` 返回请求，在 `EffectResult` 中处理结果 | [工作区服务](pkg/godeplugin/surface_extensions.go) · [SDK 示例](pkg/godeplugin/README.md#面板页面与工作区服务) |
| 侧栏/文档/排期直连面板 & 原生按钮触发宿主动作 | `ViewItem`/`LinkedItem`/`ScheduleTask` 声明 `ClickAction`；协商 `action/1` 并由原生按钮返回 `plugin.action` 效果 | [Atlassian 工作台](plugins/gode.atlassian/workspace_panel.go) · [侧栏联动](plugins/gode.atlassian/sidebar_jira.go) · [SDK 说明](pkg/godeplugin/README.md#面板页面与工作区服务) |

**接入时先对齐三个位置的编辑器 ID。** 以 Spreadsheet 的 CSV 编辑器为例，清单中 `contributes.editors[].id`、Go 代码中 `RegisterGridEditor` 的第一个参数、[回放文件](plugins/gode.spreadsheet/gode-plugin.test.json)中的 `providerId` 都是 `delimited`。插件本身的 ID 是 `gode.spreadsheet`。

## 准备开发环境

使用 Go 1.24 或更高版本开发插件，准备 Python 3 和支持 `gode plugin` 子命令的 Gode。以下示例使用 macOS 或 Linux 的 shell，在 `gode-plugins` 根目录执行。

如果已经安装了支持这些命令的 Gode，把 `GODE` 设为可执行文件的绝对路径。例如 macOS 上可执行 `export GODE=/Applications/Gode.app/Contents/MacOS/Gode`。运行 `"$GODE" plugin --help` 应能看到 `validate`、`test`、`dev`。

若安装版缺少这些命令，将包含 `internal/cli/plugin.go` 的 [Gode 源码](https://github.com/banmashushu/gode) 放在同级目录 `../gode`，使用其 `go.mod` 指定的 Go 工具链构建开发版。下方命令把可执行文件放在本仓库的 `dist/`，已安装的应用不受影响。

```sh
mkdir -p dist
export GODE="$PWD/dist/gode-dev"
(cd ../gode && CGO_ENABLED=0 python3 -B scripts/go-macos.py build -o "$GODE" .)
"$GODE" plugin --help
```

## 运行现有示例

先运行 Spreadsheet，无需市场上架或全局安装。`build-dev.py` 将当前平台的可执行文件、清单和回放样例放到单独的开发包目录。

```sh
python3 -B scripts/build-dev.py plugins/gode.spreadsheet --output dist/development/spreadsheet
"$GODE" plugin validate dist/development/spreadsheet
"$GODE" plugin test dist/development/spreadsheet
```

- `validate` 只检查成品目录。应显示 `Compatibility supported`，并列出 `editors/delimited` 和 `editors/workbook` 两个原生编辑器。
- `test` 会启动插件。核对 ID、构建摘要和权限后输入 `yes`。成功时会看到两条 `delimited` 和一条 `workbook` 结果，覆盖 CSV、TSV、XLSX。`timeout`、`write-failure` 等是故障回放检查项，命令退出码为 0 表示通过。
- 要在桌面试用，运行下方命令。检查开发面板中的权限后点击「信任并加载」，右键 `sample.xlsx` 选择「打开方式 → 工作簿」。默认工作区使用样例副本，当前窗口中的开发版不会替换已安装的市场包。

```sh
"$GODE" plugin dev dist/development/spreadsheet --watch
```

## 调试与排错

| 现象 | 检查方法 |
| --- | --- |
| 找不到插件程序或平台入口 | 把 `validate`、`test`、`dev` 指向构建后的目录。核对 `runtime.entry` 是否包含当前平台或 `any`。 |
| 找不到编辑器或提示缺少能力 | 核对三个 ID、文件后缀、权限和 `validate` 列出的缺失能力。原生网格需要 `ui.grid/1`。 |
| 报告没有回放样例 | 在源码根目录提供 `gode-plugin.test.json` 和它引用的文件，然后重新构建。 |
| 改完代码界面没更新 | `--watch` 只监听构建产物。在另一终端重复 `build-dev.py` 命令，输出到同一目录。新增权限需重新确认。若输出目录出现额外文件，构建脚本会停止覆盖。 |
| 需要断点调试 | 构建和 `plugin dev` 都加 `--debug`，按开发面板里的 PID 附加调试器。日志写到标准错误，标准输出由协议使用。 |

验证 Canvas 时可强制使用原生备选界面。当前离线 WebView 在通过验证且获得授权的 macOS 环境中可用，其他平台请提供原生备选。

```sh
python3 -B scripts/build-dev.py plugins/gode.canvas --output dist/development/canvas
"$GODE" plugin validate dist/development/canvas --native
"$GODE" plugin test dist/development/canvas --native
```

若要对照两端实现，可查看配套 Gode 源码中的 `docs/plugin-extension-protocol.md` 和 `docs/plugin-extension/manifest.schema.json`。信任两边的源码后，可在 `gode-plugins` 根目录用 `python3 -B ../gode/scripts/check-plugin-pair.py "$PWD" --archives` 检查 SDK 一致性、示例回放与安装包。

## 开发完成后如何上架

- **自己的仓库托管**。发布各平台的 HTTPS 归档，向本仓库提交 `registry/<owner>.<slug>.json`。更新已有插件时保留历史版本及维护者信息。
- **本仓库托管源码**。在 `plugins/<owner>.<slug>/` 提交清单、README、源码和测试。合入源码后由维护者发布安装包。

社区插件采用 `<GitHub 用户名>.<插件名>`，`gode.*` 留给官方插件。**不要在 PR 中手改根目录 `index.json`**。详见[打包、校验与 PR 步骤](CONTRIBUTING.md)。

## 维护者与仓库索引

- [PR 检查](.github/workflows/pr-check.yml) 校验插件归属、下载摘要、清单和权限，并对托管源码跑格式、静态检查、竞态测试和五平台编译。[兼容性检查](.github/workflows/plugin-platform.yml) 覆盖协议与界面测试。
- [Release Plugin](.github/workflows/release-plugin.yml) 从已合入的托管源码构建五平台归档、创建 GitHub Release 并更新注册分片。维护者可按清单版本推送 `<slug>-v<版本>` 标签，官方 ID 去掉 `gode.` 前缀，社区 ID 保留完整命名空间。也可以手动选择插件目录。工作流使用内置 `GITHUB_TOKEN`。
- [Sync Marketplace Index](.github/workflows/sync-index.yml) 使用 [build-index.py](scripts/build-index.py) 将 [registry/](registry/) 下的分片聚合为市场索引。
- [Atlassian OAuth 代理](workers/atlassian-oauth-proxy/README.md) 仅用于对应插件的浏览器授权流程。
