# Gode 插件 SDK

这个 Go 1.24 包只使用标准库。`Handler`、`BaseHandler` 和 `ServeStdio` 继续使用 Protocol v1。扩展文件编辑器需要双方在初始化时协商能力，旧版宿主和旧插件可以保持原来的侧栏、命令及虚拟文档入口。

首次接入可先按[独立项目教程](QUICKSTART.md)写一个只读的 `.note` 预览器。需要选择扩展点或构建开发宿主时，参考[开发指南](../../README.md#选择扩展点)。

插件代码导入 `github.com/banmashushu/gode-plugins/pkg/godeplugin`。在本仓库的 `plugins/` 下开发时直接使用根模块。在独立项目中，联调用本地 `replace`，发布时固定已公开且包含所需接口的 SDK 版本或提交。

## 注册文件编辑器

双方协商 `surface.providers/1` 后，SDK 会在初始化结果的 `surfaceProviders` 中列出实际注册的本地 ID，以及各自的 `panel`、`native`、`grid` 和 `webview` 标志。按清单原样注册 ID 即可，无需手写这张表。Gode 会在热加载时逐个核对当前平台可用的入口，即使尚未打开文件也能发现拼写错误。旧 SDK 未协商此能力时，宿主在 `surface/open` 检查实际入口。

[Spreadsheet 插件](../../plugins/gode.spreadsheet/README.md) 展示了从清单到保存的完整流程。普通表单用 `RegisterEditor`，使用网格时改用 `RegisterGridEditor`，并在清单的原生渲染器上声明 `"requires": ["ui.grid/1"]`。本地 ID 必须与 `contributes.editors[].id` 一致。

```go
server := godeplugin.NewServer(os.Stdout, godeplugin.BaseHandler{})
if err := server.RegisterGridEditor("delimited", provider{}); err != nil {
    log.Fatal(err)
}
if err := server.Serve(context.Background(), os.Stdin); err != nil {
    log.Fatal(err)
}
```

1. 在 [Provider.Open](surface_server.go) 里读取 `Snapshot`。它实现了 `io.ReaderAt`，支持随机读取，直到会话关闭才失效。SDK 先比对快照大小与 SHA-256。初始文档版本为 0，每个视图版本从 1 开始。只读打开时不声明修改事件。
2. [Session.View](surface_server.go) 返回使用稳定 ID 的原生树。`column`、`row`、`text`、`input`、`button`、`toggle`、`select`、`tabs` 和 `grid` 可组合。单树最多 2,000 个节点、32 层、编码后 1 MiB。表格数据放在查询结果中。
3. 网格会话实现 [DataProvider.Query](grid.go)。按从 0 开始的视图位置返回经过边界裁剪的完整矩形，回显会话、视图、控件和两个版本。行和列必须各自有唯一稳定 ID，空集合编码为 `[]`。每格有 `columnId`、`kind` 和字符串 `value`，可选 `display`、`readOnly`、`tone`、`tip`。同一视图至多两次并发读取，读取可能被取消，需要及时检查 `ctx.Err()`。SDK 不会同时修改正在查询的模型。
4. [Session.Event](surface_server.go) 在当前文档和视图版本上处理操作。`grid.edit` 按稳定行列 ID 校验整批编辑，任一位置有误则保持原模型，一次粘贴只入一次历史。`grid.sort`、`grid.filter` 只改变当前视图，映射变化后递增 `ViewVersion` 并返回 `refresh: "view"`。普通数据改动可以返回 `refresh: "data"`。增删行列与重命名事件见 [GridStructure](grid.go)。撤销与重做也递增 `Revision`，回到历史位置时重用其 `StateID`。
5. 每个修改原子成功或失败。返回错误时不能留下部分修改。已应用的操作即使收到取消也应返回成功。SDK 负责操作去重与状态查询。可选 `ViewDetacher.Detach` 清理分栏的投影，`Session.Close` 清理整个模型。
6. 可写会话实现 [`FileWriter.Serialize`](surface_server.go)，按指定文档版本输出完整文件。SDK 冻结输出，宿主校验、检测冲突并写入文件。不要将调用 `Serialize` 当成保存成功，它也用于恢复副本与另存。不得向标准输出写日志。

宿主只发送选中的文件快照及文件名。`document:read` 和 `document:write` 决定文件访问模式。扩展作为当前用户的本机进程运行，未提供操作系统级沙箱。不要依赖宿主 shell 中的凭据或任意环境变量。

## 限额和验证

每个文档最多 64 MiB，单个传输块最多 512 KiB。每次查询最多 200 行、64 列、2 MiB。单次编辑最多 10,000 格和 2 MiB。页面太大时宿主会缩小范围。队列繁忙时返回 `CodeBusy`，应稍后重试同一范围。

```sh
go test -race -count=1 ./pkg/godeplugin/... ./plugins/gode.spreadsheet/...
go vet ./...
```

## 面板、页面与工作区服务

[注册 API](surface_server.go) · [服务数据类型](surface_extensions.go) · [通知接口](events.go)

```go
if err := server.RegisterSurface("canvas", provider, godeplugin.SurfaceOptions{
    Native: true, WebView: true,
}); err != nil {
    log.Fatal(err)
}
if err := server.RegisterPanel("library", provider); err != nil {
    log.Fatal(err)
}
```

两个 ID 与清单一一对应，注册必须在 `Serve` 之前完成。面板的 `Open` 收到 `Mode == "panel"` 和空快照，直接返回初始状态。面板不请求保存，状态变化通过视图版本表达。编辑器根据 `OpenRequest.Renderer` 选择展示方式，文件模型、版本、撤销和完整序列化共用同一套实现。

```json
[
  { "kind": "webview", "entry": "ui/index.html", "resources": ["ui/view.js", "ui/style.css"] },
  { "kind": "native" }
]
```

将这组候选填入 `renderers` 并声明 `ui:webview`。只有已通过隔离测试且获授权的桌面环境会选择首项。当前为 macOS，其他平台需要原生备选。页面上的脚本和样式必须是独立的本地文件。页面主节点为 `type: "webview"`，对象数据放在 `NodeProps.Data`，可编辑时只声明 `message`。在插件脚本之前加载宿主的 `/_gode/bridge.js`。

```js
window.gode.subscribe(({data, dark, readOnly, busy}) => {
  document.documentElement.classList.toggle("dark", dark);
  document.querySelector("h1").textContent = data.title;
  document.querySelector("button").disabled = readOnly || busy;
});
document.querySelector("button").onclick = () => {
  window.gode.postMessage({op: "add"});
};
```

插件在 `Session.Event` 验证业务负载、权限和当前状态后才更新模型。页面消息最多 64 KiB。只将 `postMessage` 的结果视为入队状态，收到新的视图状态后再确认操作。未提交的页面本地草稿可能随页面销毁，重要修改应尽快提交给插件。

- 菜单和快捷键需在 `Initialize` 中协商 `menus/1`、`keybindings/1`。`ExecuteAction` 使用 `params.Context` 检查提供者，可返回 `OpenSurface: &godeplugin.SurfaceTarget{ProviderID: "library"}`。文件树命令可以请求为本次选择打开同一插件的匹配编辑器，其他场景只能打开本插件的面板。
- 侧栏条目（`ViewItem`）、关联文档条目（`LinkedItem`）与排期任务条（`ScheduleTask`）支持可选的 `ClickAction` 字段（保留 `DocumentURI` 作为旧版宿主的兼容回退）。支持该字段的宿主在点击时优先通过 `action/execute` 派发 `ClickAction`（例如返回 `OpenSurface` 直连已有工作台面板并高亮侧栏选中项），实现侧栏、文档与面板的双向联动。
- 原生按钮可在 `EventResult` 中返回 `Effects: &godeplugin.EffectList{{ID: "roots", Type: "workspace.list"}}`。必须先协商对应能力并实现 `EffectReceiver.EffectResult` 接收异步结果，不在回调内继续请求服务或变更文档：
  - `workspace.list/1` 要求 `workspace:read`；`workspace.pick/1` 要求 `document:read`，只允许明确选择文件并另开只读会话；`storage/1` 要求 `storage:read-write`，每个插件的每个工作区限 64 KiB 非敏感偏好。
  - `action/1` 支持 `Type: "plugin.action"`（字段 `ActionID`、可选 `Payload` 与 `DocumentURI`），仅限原生 `button` 的 `activate` 触发；`ActionID` 非空且不超过 128 字节（不含首尾空白与控制字符），`Payload` 不超过 4 KiB，`DocumentURI` 不超过 1 KiB。宿主将其路由至标准 `action/execute` 权限链路（复用 `ai:invoke`、`workflow:run`、外部链接仅允许 `http`/`https` 等校验）。
- 声明 `subscriptions` 并实现 `EventHandler` 后，SDK 按顺序交付订阅快照与提示。回调与会话可能并发，访问共享状态时应同步。用 `Server.Invalidate` 请求刷新本插件仍存活的视图。通知不能作为写盘回执，序号不连续时重新读取状态。

[画布示例](../../plugins/gode.canvas/README.md) 展示原生备选、页面通信、面板和服务回执的完整流程。

## 开发工具与热加载

[准备好开发环境](../../README.md#准备开发环境)后，可用 `gode plugin validate <dir>` 查看当前平台的渲染选择和缺失能力。`<dir>` 应包含清单、当前平台的可执行文件和声明的页面资源。`gode plugin test <dir>` 只在用户确认后启动插件，回放包内样例。`--native` 可单独验证无 WebView 时的回退。`--json` 提供机器可读报告，`--approve SHA256` 只接受校验过的开发构建摘要。

在 `gode-plugin.test.json` 中给出 `cases` 数组。单个样例可写为以下形式。

```json
{
  "cases": [{
    "providerId": "properties",
    "sample": "app.properties",
    "event": {"type": "change", "nodeId": "field-0", "payload": {"value": "replay.invalid"}}
  }]
}
```

- 每次运行至多 32 个样例，文件必须直接位于开发包根目录，后缀与编辑器匹配。选择一项能实际改变内容的操作。页面与原生提交不同消息时可增加 `webEvent`。表格可改用 `"cell": {"row": 0, "column": 1, "kind": "text", "value": "Matcha"}`，行列从 0 开始。
- `gode plugin dev <dir> --watch` 观察已完成的构建产物，不执行目录中的脚本。同一目录和标识、没有新增权限的构建可在授权后自动载入。`--debug` 仅为此开发进程设置 `GODE_DEBUG_ATTACH=1`，在面板显示 PID。附加调试器受操作系统权限限制。本机进程没有操作系统级沙箱。
- 需要保留未保存文档时，请使 `Serialize` 的备份可以重新打开并逐字节重现。版本、文档基线、提供者、文件模式和输入状态必须匹配。不兼容时保留旧进程，保存并关闭相关文档后再试。完整切换会重置撤销历史，仅更新页面资源时保留历史。
- 页面可调用 `window.gode.setViewState?.({zoom, selection})`，首次订阅从 `state.viewState` 恢复。每个分栏独立，单次请求含信封最多 8 KiB，不写入磁盘。仅传视口和选区等非敏感信息。宿主桥接会标记文本输入和输入法组合。自绘拖动等操作用 `window.gode.setDraft?.(true)` 标记，取消或恢复原值后显式传 `false`。提交成功后由桥接清理对应标志。在页面确认输入安全之前不会热替换。页面内存状态不能替代模型备份。
- [能力矩阵](testdata/compatibility.json) 与 [CSV 会话](testdata/csv-session.json) 在两端回放。`Manifest.CapabilityProfile()` 生成可选市场摘要，宿主逐入口选择首个可用候选，握手时复核。旧插件无需声明此字段。

可直接参考[表格样例](../../plugins/gode.spreadsheet/gode-plugin.test.json)和[画布样例](../../plugins/gode.canvas/gode-plugin.test.json)。
