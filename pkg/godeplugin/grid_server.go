package godeplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"unicode/utf8"
)

// The session gate protects admission and this list. Each reader closes
// done without re-entering the gate, so a waiting writer blocks new readers
// while the admitted queries finish on the same model snapshot.
type gridRead struct {
	viewID string
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *editorSession) query(ctx context.Context, raw json.RawMessage) (RangeResult, error) {
	var req RangeRequest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	fields := gridFields{
		{"sessionId", &req.SessionID}, {"viewId", &req.ViewID}, {"nodeId", &req.NodeID},
		{"revision", &req.Revision}, {"viewVersion", &req.ViewVersion},
		{"row", &req.Row}, {"col", &req.Col}, {"rows", &req.Rows}, {"cols", &req.Cols},
	}
	if !utf8.Valid(raw) || fields.read(d, len(fields)) != nil {
		return RangeResult{}, viewError(CodeInvalidParams, "Invalid or incomplete grid query")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	provider, done, err := s.beginQuery(ctx, req, cancel)
	if err != nil {
		return RangeResult{}, err
	}
	defer close(done)
	res, err := provider.Query(ctx, req)
	if ctx.Err() != nil {
		return RangeResult{}, ctx.Err()
	}
	if err != nil {
		return RangeResult{}, err
	}
	if err := ValidateRangeResult(req, res); err != nil {
		return RangeResult{}, err
	}
	// Response encoding happens after the read finishes. Do not hand the
	// transport slices that the provider may reuse during the next edit.
	res.Columns = slices.Clone(res.Columns)
	res.Rows = slices.Clone(res.Rows)
	for i := range res.Rows {
		res.Rows[i].Cells = slices.Clone(res.Rows[i].Cells)
	}
	if err := ctx.Err(); err != nil {
		return RangeResult{}, err
	}
	return res, nil
}

func (s *editorSession) beginQuery(ctx context.Context, req RangeRequest, cancel context.CancelFunc) (DataProvider, chan struct{}, error) {
	if err := s.enter(ctx); err != nil {
		return nil, nil, err
	}
	defer func() { <-s.gate }()
	if s.closed || s.model == nil {
		return nil, nil, viewError(CodeExpired, "No active document")
	}
	provider, ok := s.model.(DataProvider)
	if !s.grid || !ok {
		return nil, nil, viewError(CodeUnsupported, "Grid data provider not negotiated")
	}
	v, ok := s.views[req.ViewID]
	if !ok {
		return nil, nil, viewError(CodeExpired, "Unknown grid view")
	}
	if v.Root == nil || req.Revision != s.state.Revision || req.Revision != v.Revision || req.ViewVersion != v.ViewVersion {
		return nil, nil, viewError(CodeStale, "Stale grid query")
	}
	if err := ValidateGridQuery(v.Root, req); err != nil {
		return nil, nil, err
	}
	s.queries = slices.DeleteFunc(s.queries, func(q gridRead) bool {
		select {
		case <-q.done:
			return true
		default:
			return false
		}
	})
	active := 0
	for _, q := range s.queries {
		if q.viewID == req.ViewID {
			active++
		}
	}
	if active >= 2 {
		return nil, nil, viewError(CodeBusy, "Too many concurrent queries for this view")
	}
	done := make(chan struct{})
	s.queries = append(s.queries, gridRead{viewID: req.ViewID, cancel: cancel, done: done})
	return provider, done, nil
}

// waitQueries runs with the gate held. Detach, view replacement and close
// cancel obsolete reads. Other callbacks wait for their consistent snapshot.
func (s *editorSession) waitQueries(ctx context.Context, method, viewID string) error {
	for _, q := range s.queries {
		if method == MethodSurfaceClose || (method == MethodSurfaceDetach || method == MethodSurfaceView) && q.viewID == viewID {
			q.cancel()
		}
	}
	for _, q := range s.queries {
		select {
		case <-q.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.queries = nil
	return ctx.Err()
}
