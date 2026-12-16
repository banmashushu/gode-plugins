package godeplugin

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"testing"
	"time"
)

func TestSDKRejectsUnacknowledgedUploadRanges(t *testing.T) {
	s, p := sdkServer(t)
	sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen("edit", sdkText))
	sdkCall[LoadResult](t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText[:5])})
	// Although the bytes match, the host never sent a chunk at offset 1.
	sdkFail(t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Offset: 1, Data: []byte(sdkText[1:5])}, CodeValidation)
	sdkFail(t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true}, CodeExpired)
	if p.opens != 0 {
		t.Fatal("out-of-order source reached provider")
	}
}

func TestSDKInvalidResultRetiresModel(t *testing.T) {
	s, p := sdkReady(t, "edit")
	p.model.onEvent = func(context.Context, EventRequest) (EventResult, error) {
		p.model.text = "unconfirmed"
		return EventResult{State: State{StateID: "new", Revision: 2}, Refresh: "view"}, nil
	}
	sdkFail(t, s, MethodSurfaceEvent, sdkChange("op"), CodeExpired)
	sdkFail(t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: "op"}, CodeExpired)
	sdkFail(t, s, MethodSurfacePrepareSave, PrepareSaveRequest{SessionID: "s", SaveID: "a", Purpose: "save"}, CodeExpired)
	for range 2 {
		sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "error"})
	}
	sdkFail(t, s, MethodSurfaceOpen, sdkOpen("edit", sdkText), CodeExpired)
	if p.model.closes != 1 || p.model.serializations != 0 {
		t.Fatal("unverified model still usable")
	}
}

func TestSDKConcurrentOperationsAndCanceledWait(t *testing.T) {
	s, p := sdkReady(t, "edit")
	started, release := make(chan struct{}), make(chan struct{})
	p.model.onEvent = func(ctx context.Context, req EventRequest) (EventResult, error) {
		close(started)
		select {
		case <-release:
			return EventResult{State: State{StateID: "next", Revision: 1}, Refresh: "view"}, nil
		case <-ctx.Done():
			return EventResult{}, ctx.Err()
		}
	}
	type result struct {
		v any
		e *RPCError
	}
	apply := func(id string) <-chan result {
		out := make(chan result, 1)
		go func() {
			v, e := sdkDispatch(s, MethodSurfaceEvent, sdkChange(id))
			out <- result{v, e}
		}()
		return out
	}
	first := apply("same")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("callback not started")
	}
	retry := apply("same")
	other := apply("different")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	raw, _ := json.Marshal(sdkChange("queued"))
	_, err := s.dispatch(ctx, MethodSurfaceEvent, raw)
	close(release)
	one, two, three := <-first, <-retry, <-other
	if err == nil || err.Code != CodeCanceled || one.e != nil || one != two || three.e == nil || three.e.Code != CodeStale || p.model.events != 1 {
		t.Fatalf("first=%+v retry=%+v other=%+v canceled=%v applied=%d", one, two, three, err, p.model.events)
	}
	if status := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: "queued"}); status.Operation != "rejected" {
		t.Fatalf("lost queued cancellation: %+v", status)
	}
	sdkFail(t, s, MethodSurfaceEvent, sdkChange("queued"), CodeCanceled)
}

func TestSDKCanceledPrepareAndEmptyOutput(t *testing.T) {
	s, p := sdkReady(t, "edit")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.model.onSave = func(_ context.Context, w io.Writer) error {
		_, _ = io.WriteString(w, "partial")
		cancel()
		return nil
	}
	req := PrepareSaveRequest{SessionID: "s", SaveID: "canceled", Purpose: "save"}
	raw, _ := json.Marshal(req)
	if _, err := s.dispatch(ctx, MethodSurfacePrepareSave, raw); err == nil || err.Code != CodeCanceled {
		t.Fatalf("got %v", err)
	}
	sdkFail(t, s, MethodSurfaceReadOutput, ReadOutputRequest{SessionID: "s", SaveID: req.SaveID, Length: 1}, CodeExpired)
	p.model.onSave = func(context.Context, io.Writer) error { return nil }
	req.SaveID = "empty"
	meta := sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req)
	out := sdkCall[ReadOutputResult](t, s, MethodSurfaceReadOutput, ReadOutputRequest{SessionID: "s", SaveID: req.SaveID, Length: 1})
	if meta.Size != 0 || meta.SHA256 != sdkHash("") || out.Data == nil || len(out.Data) != 0 || !out.EOF {
		t.Fatalf("empty output: %+v %+v", meta, out)
	}
	sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "discard"})
	sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "discard"})
	if p.model.closes != 1 {
		t.Fatalf("closed %d times", p.model.closes)
	}
}

func TestSDKAppliedEditSurvivesLateCancellation(t *testing.T) {
	s, p := sdkReady(t, "edit")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	confirmed := State{StateID: "updated", Revision: 1, CanUndo: true}
	p.model.onEvent = func(context.Context, EventRequest) (EventResult, error) {
		p.model.text = "changed"
		cancel() // The model was committed before the host canceled.
		return EventResult{State: confirmed, Refresh: "view"}, nil
	}
	req := sdkChange("late")
	raw, _ := json.Marshal(req)
	if _, err := s.dispatch(ctx, MethodSurfaceEvent, raw); err != nil {
		t.Fatalf("discarded confirmed result: %v", err)
	}
	status := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: req.OpID})
	if status.State != confirmed || status.Operation != "applied" {
		t.Fatalf("lost committed state: %+v", status)
	}
	if got := sdkCall[EventResult](t, s, MethodSurfaceEvent, req); got.State != confirmed || p.model.events != 1 {
		t.Fatal("retry applied a second edit")
	}
}

func TestSDKSavePurposeAndOutcome(t *testing.T) {
	s, _ := sdkReady(t, "edit")
	for _, tc := range []struct{ purpose, outcome string }{
		{"save", "committed"}, {"copy", "exported"}, {"backup", "backedUp"},
	} {
		req := PrepareSaveRequest{SessionID: "s", SaveID: tc.purpose, Purpose: tc.purpose}
		meta := sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req)
		finish := FinishSaveRequest{SessionID: "s", SaveID: req.SaveID, Outcome: "unrecognized"}
		sdkFail(t, s, MethodSurfaceFinishSave, finish, CodeValidation)
		finish.Outcome = tc.outcome
		// An omitted digest is permitted. A retry with the verified digest
		// expresses exactly the same conclusion.
		sdkCall[OKResult](t, s, MethodSurfaceFinishSave, finish)
		finish.SHA256 = meta.SHA256
		sdkCall[OKResult](t, s, MethodSurfaceFinishSave, finish)
		finish.SHA256 = sdkHash("wrong")
		sdkFail(t, s, MethodSurfaceFinishSave, finish, CodeConflict)
		req.SaveID += "-abort"
		sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, req)
		finish = FinishSaveRequest{SessionID: "s", SaveID: req.SaveID, Outcome: "aborted"}
		sdkCall[OKResult](t, s, MethodSurfaceFinishSave, finish)
	}
}

func TestSDKRejectsNonBase64Snapshot(t *testing.T) {
	s, p := sdkServer(t)
	sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen("edit", "ab"))
	if _, err := s.dispatch(t.Context(), MethodSurfaceLoad, json.RawMessage(`{"sessionId":"s","offset":0,"last":true,"data":[97,98]}`)); err == nil || p.opens != 0 {
		t.Fatal("accepted a JSON array instead of base64")
	}
}

func TestSDKCanceledServeClosesSnapshots(t *testing.T) {
	s, p := sdkReady(t, "edit")
	sdkCall[PrepareSaveResult](t, s, MethodSurfacePrepareSave, PrepareSaveRequest{SessionID: "s", SaveID: "save", Purpose: "save"})
	host, plugin := net.Pipe()
	defer host.Close()
	defer plugin.Close()
	s.w = plugin
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, plugin) }()
	// Wait until Serve has actually started reading. No EOF or additional
	// request should be necessary to clean up an idle, canceled connection.
	if _, err := io.WriteString(host, "Content-Length: 20\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		_ = host.Close()
		<-done
		t.Fatal("canceled Serve stuck in ReadMessage")
	}
	if _, err := p.source.ReadAt(make([]byte, 1), 0); err == nil || p.model.closes != 1 {
		t.Fatal("source or model leaked on disconnect")
	}
}
