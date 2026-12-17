package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Use the actual entry point and server, including both provider bindings.
func TestSpreadsheetProcess(t *testing.T) {
	if os.Getenv("GODE_SPREADSHEET_TEST_PROCESS") != "yes" {
		return
	}
	main()
	os.Exit(0)
}

func TestWorkbookStdioAndManifest(t *testing.T) {
	manifest, err := os.ReadFile("gode-plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	var mf gp.Manifest
	if err = json.Unmarshal(manifest, &mf); err != nil {
		t.Fatal(err)
	}
	editors := mf.Contributes.Editors
	if mf.ID != "gode.spreadsheet" || !slices.Equal(mf.Permissions, []string{"document:read", "document:write"}) ||
		len(editors) != 2 || editors[0].ID != "delimited" || editors[1].ID != "workbook" || editors[1].Source != "bytes" ||
		editors[1].Access != "edit" || !slices.Equal(editors[1].Extensions, []string{".xlsx"}) ||
		len(editors[1].Renderers) != 1 || !slices.Equal(editors[1].Renderers[0].Requires, []string{gp.CapabilityGrid}) {
		t.Fatal("upgrade must preserve CSV, identity, permissions and the grid handshake")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if binary := os.Getenv("GODE_TEST_SPREADSHEET_BINARY"); binary != "" {
		// Exercise the exact executable extracted by the host installer.
		cmd = exec.CommandContext(ctx, binary)
	} else {
		cmd = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSpreadsheetProcess$")
		cmd.Env = append(os.Environ(), "GODE_SPREADSHEET_TEST_PROCESS=yes")
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	reader := bufio.NewReader(stdout)
	n := 0
	call := func(method string, params, out any) {
		t.Helper()
		n++
		req, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		id := json.RawMessage(fmt.Sprint(n))
		if err = gp.WriteMessage(in, gp.RPCMessage{JSONRPC: "2.0", ID: id, Method: method, Params: req}); err != nil {
			t.Fatal(err)
		}
		raw, err := gp.ReadMessage(reader)
		if err != nil {
			t.Fatal(err)
		}
		var resp gp.RPCMessage
		if err = json.Unmarshal(raw, &resp); err != nil || !bytes.Equal(resp.ID, id) || resp.Error != nil {
			t.Fatalf("%s: %v %s", method, err, raw)
		}
		if out != nil {
			if err = json.Unmarshal(resp.Result, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	caps := []string{gp.CapabilitySurface, gp.CapabilityEditor, gp.CapabilityNative, gp.CapabilityGrid}
	var init gp.InitResult
	call(gp.MethodInitialize, gp.InitParams{ProtocolVersion: 1, HostCapabilities: caps}, &init)
	if init.Version != mf.Version || len(gp.NegotiateCapabilities(caps, init.Capabilities)) != 4 {
		t.Fatalf("bad initialization %+v", init)
	}
	input, err := os.ReadFile("sample.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	src := gp.Source{Kind: "bytes", DocumentID: "doc", Name: "sample.xlsx", Size: int64(len(input)), SHA256: fmt.Sprintf("%x", sha256.Sum256(input))}
	call(gp.MethodSurfaceOpen, gp.OpenRequest{ProviderID: "workbook", SessionID: "book", Renderer: "native", Mode: "edit", Source: &src}, nil)
	var loaded gp.LoadResult
	for offset := 0; offset < len(input); offset += 3072 {
		end := min(len(input), offset+3072)
		call(gp.MethodSurfaceLoad, gp.LoadRequest{SessionID: "book", Offset: int64(offset), Data: input[offset:end], Last: end == len(input)}, &loaded)
		if loaded.NextOffset != int64(end) {
			t.Fatal("lost bytes")
		}
	}
	if loaded.Status != "ready" {
		t.Fatal("not ready")
	}
	view := func(rev uint64) gp.ViewResult {
		t.Helper()
		var tree gp.ViewResult
		call(gp.MethodSurfaceView, gp.ViewRequest{SessionID: "book", ViewID: "first", Revision: rev}, &tree)
		if err := gp.ValidateView(tree); err != nil {
			t.Fatal(err)
		}
		return tree
	}
	tree := view(0)
	if len(tree.Root.Children) < 2 || tree.Root.Children[0].Type != "tabs" || len(tree.Root.Children[0].Props.Items) != 3 {
		t.Fatal("expected three visible sheets")
	}
	q := gp.RangeRequest{SessionID: "book", ViewID: "first", NodeID: "cells", Revision: 0, ViewVersion: 1, Rows: 2, Cols: 6}
	var page gp.RangeResult
	call(gp.MethodSurfaceQuery, q, &page)
	if err = gp.ValidateRangeResult(q, page); err != nil {
		t.Fatal(err)
	}
	if f := page.Rows[1].Cells[4]; f.Value != "=C2*D2" || f.Display != "11,820.00" {
		t.Fatalf("formula or cached format lost: %+v", f)
	}
	edit := gp.GridEdit{RowID: page.Rows[1].ID, ColumnID: page.Columns[2].ID, Kind: "number", Value: "126"}
	payload, _ := json.Marshal(gp.GridEditPayload{Edits: []gp.GridEdit{edit}})
	event := gp.EventRequest{SessionID: "book", ViewID: "first", ViewVersion: 1, NodeID: "cells", Type: "grid.edit", OpID: "change", Payload: payload}
	var ack gp.EventResult
	for range 2 {
		call(gp.MethodSurfaceEvent, event, &ack)
		if ack.Revision != 1 || !ack.CanUndo {
			t.Fatal("duplicate edit changed revision twice")
		}
	}
	q.Revision = 1
	call(gp.MethodSurfaceQuery, q, &page)
	if page.Rows[1].Cells[2].Value != "126" || page.Rows[1].Cells[4].Display != "12,411.00" {
		t.Fatalf("stale grid data: c2=%+v e2=%+v", page.Rows[1].Cells[2], page.Rows[1].Cells[4])
	}
	var info gp.PrepareSaveResult
	call(gp.MethodSurfacePrepareSave, gp.PrepareSaveRequest{SessionID: "book", SaveID: "s", Purpose: "save", Revision: 1}, &info)
	var result []byte
	for {
		var part gp.ReadOutputResult
		call(gp.MethodSurfaceReadOutput, gp.ReadOutputRequest{SessionID: "book", SaveID: "s", Offset: int64(len(result)), Length: 2048}, &part)
		result = append(result, part.Data...)
		if part.EOF {
			break
		}
	}
	if int64(len(result)) != info.Size || fmt.Sprintf("%x", sha256.Sum256(result)) != info.SHA256 || bytes.Equal(input, result) {
		t.Fatal("bad frozen image")
	}
	call(gp.MethodSurfaceFinishSave, gp.FinishSaveRequest{SessionID: "book", SaveID: "s", Outcome: "committed", SHA256: info.SHA256}, nil)
	event = gp.EventRequest{SessionID: "book", ViewID: "first", ViewVersion: 1, BaseRevision: 1, Type: "select", NodeID: "sheets", OpID: "switch"}
	event.Payload, _ = json.Marshal(map[string]string{"id": tree.Root.Children[0].Props.Items[1].ID})
	call(gp.MethodSurfaceEvent, event, &ack)
	if ack.Revision != 1 || ack.ViewVersion != 2 || ack.Refresh != "view" {
		t.Fatalf("sheet selection changed document: %+v", ack)
	}
	tree = view(1)
	q.ViewVersion = tree.ViewVersion
	call(gp.MethodSurfaceQuery, q, &page)
	if page.Rows[0].Cells[0].Value != "项目" {
		t.Fatal("wrong worksheet")
	}
	call(gp.MethodSurfaceClose, gp.CloseRequest{SessionID: "book", Reason: "clean"}, nil)
	call(gp.MethodShutdown, nil, nil)
}
