# 用 Go 写第一个 Gode 插件

做一个名为 `alice.note` 的只读便笺预览器。完成后，在 Gode 中右键 `sample.note`，选择「打开方式 → 便笺预览」，就能看到文件内容。示例只申请读取当前文档的权限，无需修改 Gode 或注册到市场。

## 1. 建立独立项目

先按[开发环境说明](../../README.md#准备开发环境)设置 `GODE` 并确认 `"$GODE" plugin --help` 列出了 `validate`、`test` 和 `dev`。从 `gode-plugins` 根目录开始，以下命令使用同一个终端。把 `alice` 换成你的 GitHub 用户名，插件 ID 使用小写。

```sh
mkdir ../alice.note
cd ../alice.note
go mod init github.com/alice/alice.note
go mod edit -go=1.24.0
go mod edit -replace=github.com/banmashushu/gode-plugins=../gode-plugins
```

示例声明 Go 1.24，并直接使用相邻仓库的 SDK。Go 模块名是 `github.com/banmashushu/gode-plugins`，导入的包路径还要加上 `/pkg/godeplugin`。下文的文件都放在 `alice.note/` 根目录。

## 2. 声明插件和文件关联

创建 `gode-plugin.json`。`alice.note` 是插件在市场上的唯一 ID，`preview` 是这个插件内的编辑器 ID。宿主按平台选择 `runtime.entry` 中的可执行文件，找不到当前平台时使用 `any`。构建脚本会把当前平台的二进制写到对应位置。

```json
{
  "id": "alice.note",
  "name": "Note Preview",
  "version": "0.1.0",
  "publisher": "alice",
  "description": "预览小型 UTF-8 便笺",
  "engines": { "protocol": 1 },
  "runtime": {
    "kind": "stdio-rpc",
    "entry": { "any": "bin/note", "windows-amd64": "bin/note.exe" }
  },
  "permissions": ["document:read"],
  "contributes": {
    "editors": [{
      "id": "preview",
      "title": "便笺预览",
      "extensions": [".note"],
      "source": "text",
      "access": "read",
      "renderers": [{ "kind": "native" }]
    }]
  }
}
```

## 3. 接入 SDK

创建 `main.go`。在 `Serve` 前将 `preview` 绑定到 `provider`。每次打开文档，Gode 把快照交给 `Open`，随后从 `View` 取得原生控件树。标准输出留给协议，日志写到标准错误。

```go
package main

import (
	"context"
	"io"
	"log"
	"os"
	"unicode/utf8"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

type provider struct{}
type note struct{ text string }

func (provider) Open(_ context.Context, req gp.OpenRequest, src gp.Snapshot) (gp.Session, gp.State, error) {
	if req.Mode != "read" || src == nil || src.Size() > 16<<10 {
		return nil, gp.State{}, &gp.RPCError{Code: gp.CodeUnsupported, Message: "请用源码编辑器打开"}
	}
	data, err := io.ReadAll(io.NewSectionReader(src, 0, src.Size()))
	if err != nil {
		return nil, gp.State{}, err
	}
	if !utf8.Valid(data) {
		return nil, gp.State{}, &gp.RPCError{Code: gp.CodeUnsupported, Message: "需要 UTF-8 文本"}
	}
	return &note{text: string(data)}, gp.State{StateID: "initial"}, nil
}

func (n *note) View(context.Context, gp.ViewRequest) (gp.ViewResult, error) {
	return gp.ViewResult{
		ViewVersion: 1,
		Root: &gp.Node{
			ID: "body", Type: "text",
			Props: gp.NodeProps{Text: "便笺\n" + n.text},
		},
	}, nil
}

func (*note) Event(context.Context, gp.EventRequest) (gp.EventResult, error) {
	return gp.EventResult{}, &gp.RPCError{Code: gp.CodeUnsupported, Message: "只读预览"}
}

func (*note) Close(context.Context) error { return nil }

func main() {
	server := gp.NewServer(os.Stdout, gp.BaseHandler{})
	if err := server.RegisterEditor("preview", provider{}); err != nil {
		log.Fatal(err)
	}
	if err := server.Serve(context.Background(), os.Stdin); err != nil {
		log.Fatal(err)
	}
}
```

示例将便笺限制为 16 KiB。只读模型的 `Revision` 始终为 0，初始 `ViewVersion` 为 1。这里只展示文字，不声明修改事件，也无需实现保存接口。

## 4. 添加回放样例并验证

创建 `gode-plugin.test.json`。`providerId`、`contributes.editors[].id` 和 `RegisterEditor` 的第一个参数必须同为 `preview`。`sample` 是要复制到开发包的文件名，后缀须匹配清单。

```json
{
  "cases": [{ "providerId": "preview", "sample": "sample.note" }]
}
```

```sh
printf 'Hello, Gode!\n' > sample.note
go mod tidy
gofmt -w main.go
go vet ./...
python3 -B ../gode-plugins/scripts/build-dev.py . --output dist/dev
"$GODE" plugin validate dist/dev
"$GODE" plugin test dist/dev
```

`validate` 应列出 `editors/preview  native`。`test` 会启动本机进程，请先核对插件 ID、摘要和权限，确认自己的构建后输入 `yes`。成功时会输出以下检查项，`timeout` 表示超时处理测试通过。

```text
preview  handshake · snapshot · view · timeout · read-only
```

## 5. 在开发窗口试用

```sh
"$GODE" plugin dev dist/dev --watch
```

检查权限后点击「信任并加载」。右键 `sample.note` 选择「打开方式 → 便笺预览」。如果样例已经用源码编辑器打开，也可以点击开发面板里的「用开发版打开当前文件」。应能看到标题「便笺」和正文 `Hello, Gode!`。

将 `main.go` 中的标题改为「我的便笺」，在另一个终端进入 `alice.note/`，重新运行 `python3 -B ../gode-plugins/scripts/build-dev.py . --output dist/dev`。确认标题更新。监听器观察的是构建产物，保存 Go 文件后需要重新构建。结束时点击「停止开发」。

## 下一步

- **支持编辑和保存**。在清单中改为 `"access": "edit"` 并追加 `document:write`。调整 `Open` 的模式检查，按 `req.Mode` 区分可编辑与只读会话。用 `input` 替换 `text`，仅在可编辑时声明 `change` 事件。在 `Session.Event` 中验证并应用修改，在 `FileWriter.Serialize` 中按版本输出完整文件，由 Gode 检查冲突并写盘。详见 [SDK 的文件编辑器接口](README.md#注册文件编辑器)。
- **发布到自己的仓库**。相邻目录的 `replace` 只用于本地联调。确认所需 SDK 提交已公开后，执行 `go mod edit -dropreplace=github.com/banmashushu/gode-plugins`，使用 `go get github.com/banmashushu/gode-plugins/pkg/godeplugin@<提交或版本>` 固定依赖，重新执行 `go mod tidy` 和上述检查。补上 README、测试和适用平台说明，再按[上架流程](../../CONTRIBUTING.md)提交市场分片。
