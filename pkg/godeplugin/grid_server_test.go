package godeplugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type gridProvider struct {
	model Session
}

func (p gridProvider) Open(context.Context, OpenRequest, Snapshot) (Session, State, error) {
	return p.model, State{StateID: "start"}, nil
}

func TestGridRegistration(t *testing.T) {
	for _, offered := range []bool{false, true} {
		s := NewServer(io.Discard, BaseHandler{})
		if err := s.RegisterGridEditor("sheet", gridProvider{}); err != nil {
			t.Fatal(err)
		}
		if s.RegisterEditor("sheet", gridProvider{}) == nil || s.RegisterGridEditor("sheet", gridProvider{}) == nil {
			t.Fatal("duplicate registration")
		}
		p := sdkInit()
		if !offered {
			p.HostCapabilities = []string{CapabilityNative, CapabilitySurface, CapabilityEditor, "ui.grid/2"}
		}
		got := sdkCall[InitResult](t, s, MethodInitialize, p)
		if slices.Contains(got.Capabilities, CapabilityGrid) != offered {
			t.Fatalf("incorrect grid negotiation: %+v", got)
		}
		if s.RegisterGridEditor("late", gridProvider{}) == nil {
			t.Fatal("late grid registration")
		}
	}
}

type gridSession struct {
	*sdkModel
	version uint64
	query   func(context.Context, RangeRequest) (RangeResult, error)
}

func (m *gridSession) View(_ context.Context, req ViewRequest) (ViewResult, error) {
	return ViewResult{Revision: req.Revision, ViewVersion: m.version, Root: gridControl()}, nil
}

func (m *gridSession) Query(ctx context.Context, req RangeRequest) (RangeResult, error) {
	if m.query != nil {
		return m.query(ctx, req)
	}
	return gridPage(req), nil
}

func gridServer(t *testing.T, mode string) (*Server, *gridSession) {
	t.Helper()
	s := NewServer(io.Discard, BaseHandler{})
	m := &gridSession{sdkModel: &sdkModel{}, version: 1}
	if err := s.RegisterGridEditor("form", gridProvider{model: m}); err != nil {
		t.Fatal(err)
	}
	sdkCall[InitResult](t, s, MethodInitialize, sdkInit())
	sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen(mode, sdkText))
	t.Cleanup(func() { sdkDispatch(s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "discard"}) })
	sdkCall[LoadResult](t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true})
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "left"})
	return s, m
}

func gridChange(id string) EventRequest {
	return EventRequest{SessionID: "s", ViewID: "left", ViewVersion: 1, NodeID: "sheet", Type: "grid.edit", OpID: id, Payload: json.RawMessage(`{"edits":[{"rowId":"r1","columnId":"c1","kind":"text","value":"001"}]}`)}
}

type gridWithoutData struct{ *sdkModel }

func (*gridWithoutData) View(context.Context, ViewRequest) (ViewResult, error) {
	return ViewResult{ViewVersion: 1, Root: gridControl()}, nil
}

func TestGridOnlyWhenNegotiatedForThisEditor(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		registered, offered, query bool
	}{
		{"different provider opted in", false, true, true},
		{"not offered", true, false, true},
		{"missing data provider", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer(io.Discard, BaseHandler{})
			var m Session = &gridSession{sdkModel: &sdkModel{}, version: 1}
			if !tc.query {
				m = &gridWithoutData{&sdkModel{}}
			}
			register := s.RegisterEditor
			if tc.registered {
				register = s.RegisterGridEditor
			}
			if err := register("form", gridProvider{m}); err != nil {
				t.Fatal(err)
			}
			if err := s.RegisterGridEditor("other", gridProvider{m}); err != nil {
				t.Fatal(err)
			}
			init := sdkInit()
			if !tc.offered {
				init.HostCapabilities = init.HostCapabilities[:3]
			}
			sdkCall[InitResult](t, s, MethodInitialize, init)
			sdkCall[OpenResult](t, s, MethodSurfaceOpen, sdkOpen("edit", sdkText))
			t.Cleanup(func() { sdkDispatch(s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "discard"}) })
			sdkCall[LoadResult](t, s, MethodSurfaceLoad, LoadRequest{SessionID: "s", Data: []byte(sdkText), Last: true})
			sdkFail(t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "left"}, CodeUnsupported)
			sdkFail(t, s, MethodSurfaceQuery, gridRequest(), CodeUnsupported)
			sdkFail(t, s, MethodSurfaceEvent, gridChange("bad"), CodeExpired)
		})
	}
}

func TestGridQueryAndDataRefresh(t *testing.T) {
	s, m := gridServer(t, "edit")
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "right"})
	req := gridRequest()
	page := gridPage(req)
	m.query = func(_ context.Context, _ RangeRequest) (RangeResult, error) { return page, nil }
	result := sdkCall[RangeResult](t, s, MethodSurfaceQuery, req)
	page.Columns[0].Title = "another"
	page.Rows[0].Cells[0].Value = "mutated"
	if result.Columns[0].Title != "" || result.Rows[0].Cells[0].Value != "0007" {
		t.Fatal("response aliases provider storage")
	}
	m.query = nil
	m.onEvent = func(_ context.Context, r EventRequest) (EventResult, error) {
		return EventResult{State: State{Revision: r.BaseRevision + 1, StateID: r.OpID}, Refresh: "data"}, nil
	}
	change := gridChange("new")
	first := sdkCall[EventResult](t, s, MethodSurfaceEvent, change)
	if sdkCall[EventResult](t, s, MethodSurfaceEvent, change) != first || m.events != 1 {
		t.Fatal("duplicate edit")
	}
	sdkFail(t, s, MethodSurfaceQuery, req, CodeStale)
	req.Revision = 1
	sdkCall[RangeResult](t, s, MethodSurfaceQuery, req)
	req.ViewID = "right"
	sdkFail(t, s, MethodSurfaceQuery, req, CodeStale)
	change.OpID, change.Type, change.BaseRevision, change.NodeID, change.Payload = "undo", "undo", 1, "", nil
	sdkCall[EventResult](t, s, MethodSurfaceEvent, change)
	if status := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: "undo"}); status.Operation != "applied" || status.Revision != 2 {
		t.Fatalf("history state %+v", status)
	}
}

func TestGridRejectsInvalidRequestsAndResponses(t *testing.T) {
	s, m := gridServer(t, "edit")
	m.query = func(context.Context, RangeRequest) (RangeResult, error) {
		t.Fatal("invalid request reached callback")
		return RangeResult{}, nil
	}
	q := gridRequest()
	q.Rows = MaxGridRows + 1
	sdkFail(t, s, MethodSurfaceQuery, q, CodeLimit)
	q = gridRequest()
	q.NodeID = "bad"
	sdkFail(t, s, MethodSurfaceQuery, q, CodeForbidden)
	q = gridRequest()
	q.ViewVersion = 2
	sdkFail(t, s, MethodSurfaceQuery, q, CodeStale)
	q = gridRequest()
	q.ViewID = "bad"
	sdkFail(t, s, MethodSurfaceQuery, q, CodeExpired)
	q = gridRequest()
	raw, _ := json.Marshal(q)
	for _, key := range []string{`"row":0,`, `"col":0,`, `"revision":0,`} {
		sdkFail(t, s, MethodSurfaceQuery, json.RawMessage(strings.Replace(string(raw), key, "", 1)), CodeInvalidParams)
	}
	for _, field := range []string{`"row":1,"row":0`, `"Row":0`, `"row":null`, `"row":0.0`, `"row":"0"`} {
		sdkFail(t, s, MethodSurfaceQuery, json.RawMessage(strings.Replace(string(raw), `"row":0`, field, 1)), CodeInvalidParams)
	}
	bad := gridPage(q)
	m.query = func(context.Context, RangeRequest) (RangeResult, error) { return bad, nil }
	bad.Revision = 1
	sdkFail(t, s, MethodSurfaceQuery, q, CodeStale)
	bad = gridPage(q)
	bad.Rows[0].Cells = nil
	sdkFail(t, s, MethodSurfaceQuery, q, CodeValidation)
	bad = gridPage(q)
	bad.Rows[0].Cells[0].Value = strings.Repeat("!", MaxGridPageBytes)
	sdkFail(t, s, MethodSurfaceQuery, q, CodeLimit)
}

func TestGridSortFilterAreViewOnly(t *testing.T) {
	s, m := gridServer(t, "read")
	sdkFail(t, s, MethodSurfaceEvent, gridChange("edit"), CodeForbidden)
	m.onEvent = func(_ context.Context, r EventRequest) (EventResult, error) {
		m.version++
		return EventResult{State: State{StateID: "start"}, ViewVersion: m.version, Refresh: "view"}, nil
	}
	sort := gridChange("sort")
	sort.Type, sort.Payload = "grid.sort", json.RawMessage(`{"columnId":"c1","direction":"desc"}`)
	sdkCall[EventResult](t, s, MethodSurfaceEvent, sort)
	req := gridRequest()
	sdkFail(t, s, MethodSurfaceQuery, req, CodeStale)
	req.ViewVersion++
	sdkFail(t, s, MethodSurfaceQuery, req, CodeStale)
	sdkCall[ViewResult](t, s, MethodSurfaceView, ViewRequest{SessionID: "s", ViewID: "left"})
	sdkCall[RangeResult](t, s, MethodSurfaceQuery, req)
	s, m = gridServer(t, "edit")
	filter := gridChange("filter")
	filter.Type, filter.Payload = "grid.filter", json.RawMessage(`{"query":"001"}`)
	sdkFail(t, s, MethodSurfaceEvent, filter, CodeExpired)
	if m.closes != 1 {
		t.Fatal("model still usable after a filter mutated the document")
	}
}

func startGridQuery(t *testing.T, s *Server, ctx context.Context, started <-chan struct{}) <-chan *RPCError {
	t.Helper()
	result := make(chan *RPCError, 1)
	go func() {
		raw, _ := json.Marshal(gridRequest())
		_, err := s.dispatch(ctx, MethodSurfaceQuery, raw)
		result <- err
	}()
	select {
	case <-started:
	case e := <-result:
		t.Fatalf("query did not start: %v", e)
	case <-time.After(time.Second):
		t.Fatal("query blocked by another read")
	}
	return result
}

func TestGridConcurrentReadsAndWriteBarrier(t *testing.T) {
	s, m := gridServer(t, "edit")
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var running atomic.Int32
	m.query = func(ctx context.Context, q RangeRequest) (RangeResult, error) {
		running.Add(1)
		defer running.Add(-1)
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return RangeResult{}, ctx.Err()
		case <-release:
			return gridPage(q), nil
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	one := startGridQuery(t, s, ctx, started)
	two := startGridQuery(t, s, t.Context(), started)
	sdkFail(t, s, MethodSurfaceQuery, gridRequest(), CodeBusy)
	cancel()
	if e := <-one; e == nil || e.Code != CodeCanceled {
		t.Fatalf("first query not canceled: %v", e)
	}
	m.onEvent = func(context.Context, EventRequest) (EventResult, error) {
		if running.Load() != 0 {
			t.Error("write overlapped an active query")
		}
		return EventResult{State: State{Revision: 1, StateID: "next"}, Refresh: "data"}, nil
	}
	op := gridChange("queued")
	writeCtx, cancelWrite := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelWrite()
	raw, _ := json.Marshal(op)
	if _, e := s.dispatch(writeCtx, MethodSurfaceEvent, raw); e == nil || e.Code != CodeCanceled {
		t.Fatalf("writer entered while a read was active: %v", e)
	}
	if st := sdkCall[StatusResult](t, s, MethodSurfaceStatus, StatusRequest{SessionID: "s", OpID: op.OpID}); st.Operation != "rejected" || st.Revision != 0 {
		t.Fatalf("canceled operation %+v", st)
	}
	close(release)
	if e := <-two; e != nil {
		t.Fatal(e)
	}
	sdkCall[EventResult](t, s, MethodSurfaceEvent, gridChange("apply"))
}

func TestGridDetachAndCloseCancelQueries(t *testing.T) {
	for _, closeModel := range []bool{false, true} {
		s, m := gridServer(t, "edit")
		started := make(chan struct{})
		m.query = func(ctx context.Context, q RangeRequest) (RangeResult, error) {
			close(started)
			<-ctx.Done()
			return gridPage(q), nil // even a late successful page must be dropped
		}
		result := startGridQuery(t, s, t.Context(), started)
		begin := time.Now()
		if closeModel {
			sdkCall[OKResult](t, s, MethodSurfaceClose, CloseRequest{SessionID: "s", Reason: "clean"})
		} else {
			sdkCall[OKResult](t, s, MethodSurfaceDetach, DetachRequest{SessionID: "s", ViewID: "left"})
		}
		if e := <-result; e == nil || e.Code != CodeCanceled || time.Since(begin) > time.Second {
			t.Fatalf("query cancellation %v", e)
		}
		sdkFail(t, s, MethodSurfaceQuery, gridRequest(), CodeExpired)
	}
}

func TestGridQueryCancellationOverRPC(t *testing.T) {
	s, m := gridServer(t, "edit")
	host, plugin := net.Pipe()
	defer host.Close()
	defer plugin.Close()
	_ = host.SetDeadline(time.Now().Add(5 * time.Second))
	s.w = plugin
	entered := make(chan struct{})
	m.query = func(ctx context.Context, q RangeRequest) (RangeResult, error) {
		if q.Row == 0 {
			close(entered)
			<-ctx.Done()
			return gridPage(q), nil
		}
		page := gridPage(q)
		page.Rows = []GridRow{}
		return page, nil
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(t.Context(), plugin) }()
	br := bufio.NewReader(host)
	send := func(id string, method string, p any) {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if err = WriteMessage(host, RPCMessage{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: raw}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) RPCMessage {
		t.Helper()
		data, err := ReadMessage(br)
		if err != nil {
			t.Fatal(err)
		}
		var m RPCMessage
		if err = json.Unmarshal(data, &m); err != nil || string(m.ID) != id {
			t.Fatalf("unexpected response %s, %v", data, err)
		}
		return m
	}
	req := gridRequest()
	send("1", MethodSurfaceQuery, req)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first page not dispatched")
	}
	req.Row = 1
	send("2", MethodSurfaceQuery, req)
	if page, err := DecodeRangeResult(req, read("2").Result); err != nil || len(page.Rows) != 0 {
		t.Fatalf("second query %+v, %v", page, err)
	}
	send("", MethodCancelRequest, map[string]int{"id": 1})
	if e := read("1").Error; e == nil || e.Code != CodeCanceled {
		t.Fatalf("canceled query: %v", e)
	}
	send("3", MethodShutdown, nil)
	if e := read("3").Error; e != nil {
		t.Fatal(e)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type busyGridHandler struct{ BaseHandler }

func (busyGridHandler) TestConnection(ctx context.Context) (TestConnectionResult, error) {
	<-ctx.Done()
	return TestConnectionResult{}, ctx.Err()
}

func TestGridBackpressureIsNotAPageSizeLimit(t *testing.T) {
	var in, out bytes.Buffer
	send := func(id int, method string) {
		t.Helper()
		if err := WriteMessage(&in, RPCMessage{JSONRPC: "2.0", ID: json.RawMessage(strconv.Itoa(id)), Method: method}); err != nil {
			t.Fatal(err)
		}
	}
	// Hold all normal server slots until shutdown cancels the callbacks.
	for id := 1; id <= 64; id++ {
		send(id, MethodTestConn)
	}
	send(65, MethodSurfaceQuery)
	send(66, MethodSurfaceView)
	send(67, MethodShutdown)
	if err := NewServer(&out, busyGridHandler{}).Serve(t.Context(), &in); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(&out)
	for i, code := range []int{CodeBusy, CodeLimit} {
		raw, err := ReadMessage(br)
		if err != nil {
			t.Fatal(err)
		}
		var msg RPCMessage
		if err = json.Unmarshal(raw, &msg); err != nil || string(msg.ID) != strconv.Itoa(i+65) || msg.Error == nil || msg.Error.Code != code {
			t.Fatalf("queue reply %s, want code %d", raw, code)
		}
	}
}

func TestGridMappingRefreshRequiresNewerView(t *testing.T) {
	for _, tc := range []struct {
		name, typ, refresh string
		ack, minimum       uint64
		invalid            bool
	}{
		{"no change", "grid.filter", "none", 0, 1, false},
		{"omitted version", "grid.sort", "view", 0, 2, false},
		{"same version", "grid.filter", "view", 1, 2, false},
		{"announced higher version", "grid.sort", "view", 4, 4, false},
		{"mapping without refresh", "grid.sort", "none", 2, 0, true},
		{"data instead of view", "grid.filter", "data", 0, 0, true},
		{"remapped edit without view", "grid.edit", "data", 2, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := gridServer(t, "edit")
			change := gridChange("op")
			change.Type = tc.typ
			switch tc.typ {
			case "grid.sort":
				change.Payload = json.RawMessage(`{"columnId":"c1","direction":"desc"}`)
			case "grid.filter":
				change.Payload = json.RawMessage(`{"query":"abc"}`)
			}
			m.onEvent = func(context.Context, EventRequest) (EventResult, error) {
				return EventResult{State: State{StateID: "start"}, Refresh: tc.refresh, ViewVersion: tc.ack}, nil
			}
			if tc.invalid {
				sdkFail(t, s, MethodSurfaceEvent, change, CodeExpired)
				return
			}
			sdkCall[EventResult](t, s, MethodSurfaceEvent, change)
			req := gridRequest()
			if tc.minimum > 1 {
				sdkFail(t, s, MethodSurfaceQuery, req, CodeStale)
				view := ViewRequest{SessionID: req.SessionID, ViewID: req.ViewID}
				m.version = tc.minimum - 1
				sdkFail(t, s, MethodSurfaceView, view, CodeStale)
				m.version, req.ViewVersion = tc.minimum, tc.minimum
				sdkCall[ViewResult](t, s, MethodSurfaceView, view)
			}
			sdkCall[RangeResult](t, s, MethodSurfaceQuery, req)
		})
	}
}
