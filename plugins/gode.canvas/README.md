# Diagram Canvas · 离线流程画布

需要 [Gode v0.7.16](https://github.com/banmashushu/gode/releases/tag/v0.7.16) 或更高版本。进入「设置 → 插件市场 → 发现市场」，点击「刷新市场」并搜索 `Diagram Canvas`。核对插件 ID `gode.canvas` 与下方权限后安装。

将 [sample.drawing](sample.drawing) 复制到工作区，右键选「打开方式 → 矢量画布」。也可以新建一个空白 `.drawing` 文件。macOS 可使用离线 WebView，其他平台可使用原生节点编辑器。

- 拖动节点调整位置，单击节点修改名称和类型。选择一个节点，点「连线」，再选目标节点。删除节点时同时移除其连接。
- 拖动空白区域平移，用右下角的按钮缩放或适应全图。用 Gode 工具栏撤销、重做、保存。一个拖动手势产生一次修改。分栏共享画布，各自保留视口。
- 当宿主无法提供已验证的离线 WebView，或没有页面授权时，原生节点编辑器可修改名称、类型、坐标和增删节点。节点间的连线保留，绘制新连线需要图形模式。
- 工具栏的「项目画布」打开侧栏。点「工作区根目录」浏览目录元信息。点「只读打开画布…」后，由 Gode 显示文件选择器，仅允许打开工作区内的普通画布文件。「仅显示画布」会保存当前插件在此工作区的筛选偏好。
- 「查看画布事件」在底部显示最近收到的通知摘要。「画布指南」使用独立标签。在原生界面聚焦后可用 Alt+Shift+K 打开指南，侧栏聚焦后用 Alt+Shift+L 打开事件记录。

## 权限和文件格式

`document:read` 与 `document:write` 用于打开和保存用户指定的画布。`ui:webview` 用于隔离的本地页面。`workspace:read` 用于目录元信息和工作区变动提示。`storage:read-write` 用于本工作区的偏好。插件以当前用户身份启动本机进程，未启用操作系统级沙箱。请只安装可信构建。

文件使用 UTF-8 JSON，版本号为 1，最多 256 KiB、200 个节点、500 条有向连线。节点 ID 在画布内唯一，坐标为 0 至 8000 的整数。未修改或撤销回初始状态时可输出原始字节。经过编辑后输出缩进后的完整 JSON。版本不符、未知字段或无效引用会拒绝打开，不自动修复原件。编辑历史保留最近 64 个状态。

## 构建与测试

在插件仓库根目录运行以下命令。运行时无需浏览器服务器、Node.js、网络连接或额外的 Go 模块。

```sh
go test -race -count=1 ./plugins/gode.canvas/...
python3 -B scripts/test_plugin_ui.py
./scripts/package-plugin.sh plugins/gode.canvas dist/canvas
(cd dist/canvas && shasum -a 256 -c SHA256SUMS.txt)
```

在 Gode「设置 → 插件市场 → 插件源与本地加载」中填写当前平台的归档绝对路径和对应 SHA-256，核对来源和授权后安装。示例文件在源码目录中。

## 开发窗口

从仓库根目录执行 `python3 -B scripts/build-dev.py plugins/gode.canvas --output dist/development/canvas`。用 `gode plugin validate dist/development/canvas` 核对清单和权限，使用 `gode plugin test dist/development/canvas` 运行[示例回放](gode-plugin.test.json)，另加 `--native` 验证无 WebView 时的原生路径。用 `gode plugin dev dist/development/canvas --watch` 打开独立开发窗口。

修改 `ui/` 中已声明的资源后重新运行构建命令。仅页面变化时保留进程与历史，页面从当前分栏的内存恢复缩放、平移和节点选择。输入中或拖动中会暂停热更新，请完成操作后重试。完整进程切换会重置历史。
