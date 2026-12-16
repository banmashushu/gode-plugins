package godeplugin

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestContractTranscript runs in both repositories without importing either
// project. Keep the exact JSON shape, including omitted legacy fields.
func TestContractTranscript(t *testing.T) {
	raw, err := os.ReadFile("testdata/csv-session.json")
	if err != nil {
		t.Fatal(err)
	}
	var frames []RPCMessage
	if err = json.Unmarshal(raw, &frames); err != nil || len(frames) != 30 {
		t.Fatal("expected fifteen requests and replies", err)
	}
	check := func(raw []byte, v any) {
		t.Helper()
		var want, got any
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(want, got) {
			t.Fatalf("contract changed: %s -> %s", raw, b)
		}
	}
	for i := 0; i < len(frames); i += 2 {
		req, res := frames[i], frames[i+1]
		if req.JSONRPC != "2.0" || res.JSONRPC != "2.0" || len(req.ID) == 0 || !bytes.Equal(req.ID, res.ID) {
			t.Fatal("mismatched frame", i)
		}
		var in, out any
		switch req.Method {
		case MethodInitialize:
			in, out = &InitParams{}, &InitResult{}
		case MethodSurfaceOpen:
			in, out = &OpenRequest{}, &OpenResult{}
		case MethodSurfaceLoad:
			in, out = &LoadRequest{}, &LoadResult{}
		case MethodSurfaceView:
			in, out = &ViewRequest{}, &ViewResult{}
		case MethodSurfaceQuery:
			in, out = &RangeRequest{}, &RangeResult{}
		case MethodSurfaceEvent:
			in, out = &EventRequest{}, &EventResult{}
		case MethodSurfacePrepareSave:
			in, out = &PrepareSaveRequest{}, &PrepareSaveResult{}
		case MethodSurfaceReadOutput:
			in, out = &ReadOutputRequest{}, &ReadOutputResult{}
		case MethodSurfaceFinishSave:
			in, out = &FinishSaveRequest{}, &OKResult{}
		case MethodSurfaceDetach:
			in, out = &DetachRequest{}, &OKResult{}
		case MethodSurfaceClose:
			in, out = &CloseRequest{}, &OKResult{}
		default:
			t.Fatal(req.Method)
		}
		check(req.Params, in)
		if i == 12 {
			if req.Method != MethodSurfaceEvent || res.Error == nil || res.Error.Code != CodeStale || len(res.Result) != 0 {
				t.Fatal("missing stale revision rejection")
			}
			continue
		}
		check(res.Result, out)
	}
	check([]byte(`{"protocolVersion":1,"godeVersion":"dev","locale":"zh-Hans"}`), &InitParams{})
	check([]byte(`{"name":"old","version":"1","protocolVersion":1}`), &InitResult{})
	check([]byte(`{"sessionId":"s","viewId":"v","opId":"op","effectId":"roots","status":"denied"}`), &EffectResult{})
	check([]byte(`{"sessionId":"s","revision":0,"refresh":"view"}`), &Invalidation{})
	check([]byte(`{"code":-32042,"message":"denied"}`), &RPCError{})
}
