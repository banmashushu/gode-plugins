package main

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

func (s *jiraWorkspaceSession) sendHostInvalidate() {
	s.plugin.mu.RLock()
	srv := s.plugin.server
	hasEv := s.plugin.hasEvents
	s.plugin.mu.RUnlock()
	if srv != nil && hasEv {
		_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Revision: 0, Refresh: "view"})
	}
}

// invalidateHost notifies the Gode host that the panel view needs a fresh render.
// During the initial Open -> View -> hints.attach window, a background fetch may
// complete right before the host attaches invalidation hints; schedule a single
// coalesced retry check so an early invalidation is never silently dropped.
func (s *jiraWorkspaceSession) invalidateHost() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	nearStartup := !s.openedAt.IsZero() && time.Since(s.openedAt) < 800*time.Millisecond
	needRetry := !hasRendered || nearStartup
	if needRetry && s.retryTimer == nil && s.plugin.eventsEnabled() {
		s.retryTimer = time.AfterFunc(160*time.Millisecond, s.retryInvalidateIfPending)
	}
	s.mu.Unlock()

	if hasRendered {
		s.sendHostInvalidate()
	}
}

func (s *jiraWorkspaceSession) retryInvalidateIfPending() {
	s.mu.Lock()
	s.retryTimer = nil
	if s.closed {
		s.mu.Unlock()
		return
	}
	hasRendered := len(s.viewVersions) > 0
	pending := s.renderedSeq < s.stateSeq
	if !hasRendered && pending && !s.openedAt.IsZero() && time.Since(s.openedAt) < 3*time.Second {
		s.retryTimer = time.AfterFunc(180*time.Millisecond, s.retryInvalidateIfPending)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if hasRendered && pending {
		s.sendHostInvalidate()
	}
}

func (s *jiraWorkspaceSession) stopAsyncTimers() {
	s.mu.Lock()
	s.closed = true
	cancel := s.sessionCancel
	s.sessionCancel = nil
	if s.retryTimer != nil {
		s.retryTimer.Stop()
		s.retryTimer = nil
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *jiraWorkspaceSession) isCurrentSeq(seq uint64) bool {
	if seq == 0 || !s.plugin.eventsEnabled() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.loadingSeq == seq
}

func (s *jiraWorkspaceSession) finishLoading(seq uint64, isMutation bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if isMutation {
		s.mutating = false
	}
	if seq == 0 || s.loadingSeq == seq {
		s.loading = false
		s.loadingLabel = ""
	}
	s.markViewsDirtyLocked()
	s.mu.Unlock()
	s.invalidateHost()
}

// runAsyncOrSync executes a backend operation asynchronously (showing an instant
// loading indicator and invalidating the host view on completion) when events/1
// is negotiated, or synchronously when no event stream is active.
// Set notifyNow=true when called outside Event() (e.g. Open or setWorkspaceTarget);
// Event() already returns Refresh:"view", avoiding a duplicate View() round-trip.
func (s *jiraWorkspaceSession) runAsyncOrSync(ctx context.Context, label string, notifyNow, isMutation bool, fn func(context.Context, uint64)) {
	if !s.plugin.eventsEnabled() {
		if isMutation {
			s.mu.Lock()
			if s.mutating {
				s.mu.Unlock()
				return
			}
			s.mutating = true
			s.mu.Unlock()
			defer func() {
				s.mu.Lock()
				s.mutating = false
				s.mu.Unlock()
			}()
		}
		fn(ctx, 0)
		return
	}
	s.mu.Lock()
	if s.closed || (isMutation && s.mutating) {
		s.mu.Unlock()
		return
	}
	if isMutation {
		s.mutating = true
	}
	s.loading = true
	s.loadingLabel = label
	s.loadingSeq++
	seq := s.loadingSeq
	s.errMsg = ""
	baseCtx := s.sessionCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	s.markViewsDirtyLocked()
	s.mu.Unlock()

	if notifyNow {
		s.invalidateHost()
	}

	go func() {
		bgCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		defer s.finishLoading(seq, isMutation)
		fn(bgCtx, seq)
	}()
}

func (s *jiraWorkspaceSession) nextSelectSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selectSeq++
	return s.selectSeq
}

func (s *jiraWorkspaceSession) nextSidebarSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sidebarSeq++
	return s.sidebarSeq
}

func (s *jiraWorkspaceSession) loadInitialParallel(ctx context.Context, targetKey string) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return
	}
	sbSeq := s.nextSidebarSeq()
	selSeq := s.nextSelectSeq()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		meCtx, cancelMe := context.WithTimeout(ctx, 3*time.Second)
		defer cancelMe()
		if u, err := cl.Myself(meCtx); err == nil {
			s.mu.Lock()
			if !s.closed {
				s.me = u
			}
			s.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		_ = s.reloadSidebarForSeq(ctx, sbSeq)
	}()
	wg.Wait()

	key := strings.ToUpper(strings.TrimSpace(targetKey))
	if key == "" {
		s.mu.Lock()
		if len(s.sidebar) > 0 {
			key = s.sidebar[0].Key
		}
		s.mu.Unlock()
	}
	if key != "" {
		_ = s.selectIssueForSeq(ctx, key, selSeq)
	}
}

func (s *jiraWorkspaceSession) refreshAllParallel(ctx context.Context, activeKey string, expandedKeys []string) error {
	sbSeq := s.nextSidebarSeq()
	selSeq := uint64(0)
	if strings.TrimSpace(activeKey) != "" {
		selSeq = s.nextSelectSeq()
	}

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		recordErr(s.reloadSidebarForSeq(ctx, sbSeq))
	}()

	if key := strings.TrimSpace(activeKey); key != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			recordErr(s.selectIssueForSeq(ctx, key, selSeq))
		}()
	}

	if len(expandedKeys) > 0 {
		sem := make(chan struct{}, 4)
		for _, k := range expandedKeys {
			key := strings.TrimSpace(k)
			if key == "" {
				continue
			}
			wg.Add(1)
			go func(parentKey string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				if _, err := s.loadChildren(ctx, parentKey, true); err != nil {
					recordErr(err)
				}
			}(key)
		}
	}

	wg.Wait()
	return firstErr
}

func (s *jiraWorkspaceSession) refreshAfterMutationParallel(ctx context.Context, mutatedKey string) {
	mutatedKey = strings.ToUpper(strings.TrimSpace(mutatedKey))
	s.mu.Lock()
	activeKey := s.activeKey
	var parentKey string
	if s.activeIssue != nil && s.activeIssue.Parent != nil {
		parentKey = s.activeIssue.Parent.Key
	}
	if mutatedKey != "" {
		delete(s.childrenByKey, mutatedKey)
	}
	if parentKey != "" {
		delete(s.childrenByKey, parentKey)
	}
	if activeKey != "" {
		delete(s.childrenByKey, activeKey)
	}
	s.sidebarSeq++
	sbSeq := s.sidebarSeq
	targetKey := activeKey
	if targetKey == "" {
		targetKey = mutatedKey
	}
	var selSeq uint64
	if targetKey != "" {
		s.selectSeq++
		selSeq = s.selectSeq
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	if targetKey != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.selectIssueForSeq(ctx, targetKey, selSeq)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = s.reloadSidebarForSeq(ctx, sbSeq)
	}()
	wg.Wait()
}
