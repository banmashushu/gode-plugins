// Command gode.spreadsheet provides native delimited and XLSX editors over stdio.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	gp "github.com/banmashushu/gode-plugins/pkg/godeplugin"
	"github.com/banmashushu/gode-plugins/plugins/gode.spreadsheet/internal/xlsx"
)

type handler struct{ gp.BaseHandler }

func (handler) Initialize(_ context.Context, init gp.InitParams) (gp.InitResult, error) {
	required := []string{gp.CapabilitySurface, gp.CapabilityEditor, gp.CapabilityNative, gp.CapabilityGrid}
	if init.ProtocolVersion != gp.ProtocolVersion || len(gp.NegotiateCapabilities(init.HostCapabilities, required)) != len(required) {
		return gp.InitResult{}, problem(gp.CodeUnsupported, "Spreadsheet requires a Gode build with surface/1, editor/1, ui.native/1 and ui.grid/1")
	}
	return gp.InitResult{Name: "Spreadsheet", Version: "0.2.0", ProtocolVersion: gp.ProtocolVersion}, nil
}

func main() {
	server := gp.NewServer(os.Stdout, handler{})
	if err := server.RegisterGridEditor("delimited", provider{}); err != nil {
		log.Fatal(err)
	}
	if err := server.RegisterGridEditor("workbook", xlsx.Provider{}); err != nil {
		log.Fatal(err)
	}
	if err := server.Serve(context.Background(), os.Stdin); err != nil {
		log.Fatal(err)
	}
}

type provider struct{}

func problem(code int, format string, args ...any) error {
	return &gp.RPCError{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (provider) Open(ctx context.Context, req gp.OpenRequest, src gp.Snapshot) (gp.Session, gp.State, error) {
	if err := ctx.Err(); err != nil {
		return nil, gp.State{}, err
	}
	if src == nil || req.Source == nil || req.Source.Kind != "text" || req.Mode != "read" && req.Mode != "edit" {
		return nil, gp.State{}, problem(gp.CodeUnsupported, "Expected a text snapshot")
	}
	d := &sheet{session: req.SessionID, readOnly: req.Mode == "read", views: make(map[string]*view)}
	switch strings.ToLower(filepath.Ext(req.Source.Name)) {
	case ".csv":
		d.sep = ','
	case ".tsv":
		d.sep = '\t'
	default:
		return nil, gp.State{}, problem(gp.CodeUnsupported, "Expected a .csv or .tsv file")
	}
	if src.Size() < 0 || src.Size() > gp.MaxDocumentBytes {
		return nil, gp.State{}, problem(gp.CodeLimit, "Document too large")
	}
	var data strings.Builder
	data.Grow(int(src.Size()))
	if _, err := io.CopyN(&data, io.NewSectionReader(src, 0, src.Size()), src.Size()); err != nil {
		return nil, gp.State{}, err
	}
	if err := d.parse(ctx, data.String()); err != nil {
		return nil, gp.State{}, err
	}
	return d, d.state(), nil
}
