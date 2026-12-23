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
	if s.delayedTransition != nil && s.delayedTransition.timer != nil {
		s.delayedTransition.timer.Stop()
		s.delayedTransition = nil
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
	s.loadInitialParallelForSeq(ctx, targetKey, s.nextSidebarSeq(), s.nextSelectSeq())
}

func (s *jiraWorkspaceSession) loadInitialParallelForSeq(ctx context.Context, targetKey string, sbSeq, selSeq uint64) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return
	}

	// Fast path: seed sidebar from L1 shared cache (populated by left Atlassian sidebar)
	// and seed target issue from L3/L2 cache immediately before any network calls.
	now := time.Now()
	s.mu.Lock()
	filterID, query := s.filterID, s.query
	s.mu.Unlock()
	listFresh := false
	if cachedList, freshness := cl.jiraCache.getList(filterID, query, now); freshness != cacheMiss {
		s.applySidebarItems(cachedList, sbSeq)
		listFresh = freshness == cacheFresh
	}

	key := strings.ToUpper(strings.TrimSpace(targetKey))
	if key == "" {
		s.mu.Lock()
		if len(s.sidebar) > 0 {
			key = s.sidebar[0].Key
		}
		s.mu.Unlock()
	}

	detailFresh := false
	if key != "" {
		if cached, freshness := cl.jiraCache.getDetail(key, now); freshness != cacheMiss {
			status := "hit"
			if freshness == cacheStale {
				status = "syncing"
			}
			s.applyIssueDetail(cached, selSeq, status)
			detailFresh = freshness == cacheFresh
		} else if sum, ok := cl.jiraCache.getSummary(key, now); ok {
			s.applyIssueDetail(partialDetailFromSummary(sum, cl.SiteURL), selSeq, "partial")
		}
	}

	var wg sync.WaitGroup
	if me, ok := cl.jiraCache.getMe(); ok {
		s.mu.Lock()
		if !s.closed {
			s.me = me
		}
		s.mu.Unlock()
	} else {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meCtx, cancelMe := context.WithTimeout(ctx, 3*time.Second)
			defer cancelMe()
			if u, err := cl.Myself(meCtx); err == nil {
				cl.jiraCache.putMe(u)
				s.mu.Lock()
				if !s.closed {
					s.me = u
				}
				s.mu.Unlock()
			}
		}()
	}
	if !listFresh {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.reloadSidebarForSeq(ctx, sbSeq, false)
		}()
	}
	if key != "" && !detailFresh {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.selectIssueForSeq(ctx, key, selSeq)
		}()
	}
	wg.Wait()

	// If no targetKey was known until the sidebar loaded, select the first issue now.
	if key == "" {
		s.mu.Lock()
		if len(s.sidebar) > 0 {
			key = s.sidebar[0].Key
		}
		s.mu.Unlock()
		if key != "" {
			if cached, freshness := cl.jiraCache.getDetail(key, time.Now()); freshness == cacheFresh {
				s.applyIssueDetail(cached, selSeq, "hit")
			} else {
				_ = s.selectIssueForSeq(ctx, key, selSeq)
			}
		}
	}
}

func (s *jiraWorkspaceSession) clearPendingLoadOnCacheHit() {
	s.mu.Lock()
	if !s.mutating {
		s.loadingSeq++
		s.loading = false
		s.loadingLabel = ""
	}
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) selectIssueWithSWR(ctx context.Context, rawKey string, force, notifyNow bool) {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	if !jiraKeyExactRe.MatchString(key) {
		s.setError("无效的工单号")
		if notifyNow {
			s.invalidateHost()
		}
		return
	}
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.setError("请先在 Atlassian 侧边栏或插件设置中完成登录")
		if notifyNow {
			s.invalidateHost()
		}
		return
	}
	s.setNotice("", "")
	selSeq := s.nextSelectSeq()
	now := time.Now()

	if !force {
		if cached, freshness := cl.jiraCache.getDetail(key, now); freshness == cacheFresh {
			s.clearPendingLoadOnCacheHit()
			s.applyIssueDetail(cached, selSeq, "hit")
			if notifyNow {
				s.invalidateHost()
			}
			return
		} else if freshness == cacheStale {
			// Stale-While-Revalidate: show cached detail in 0ms, quietly refresh in background.
			s.clearPendingLoadOnCacheHit()
			s.applyIssueDetail(cached, selSeq, "syncing")
			if notifyNow {
				s.invalidateHost()
			}
			s.runSilentRevalidate(ctx, func(runCtx context.Context) {
				_ = s.selectIssueForSeq(runCtx, key, selSeq)
			})
			return
		} else if sum, ok := cl.jiraCache.getSummary(key, now); ok {
			// Cold miss with L2 summary: paint header card immediately while loading body.
			s.applyIssueDetail(partialDetailFromSummary(sum, cl.SiteURL), selSeq, "partial")
		}
	}

	s.runAsyncOrSync(ctx, "正在加载 "+key+"…", notifyNow, false, func(runCtx context.Context, _ uint64) {
		_ = s.selectIssueForSeq(runCtx, key, selSeq)
	})
}

func (s *jiraWorkspaceSession) runSilentRevalidate(ctx context.Context, fn func(context.Context)) {
	if !s.plugin.eventsEnabled() {
		fn(ctx)
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	baseCtx := s.sessionCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	s.mu.Unlock()

	go func() {
		bgCtx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
		defer cancel()
		fn(bgCtx)
		s.invalidateHost()
	}()
}

func (s *jiraWorkspaceSession) refreshAllParallel(ctx context.Context, activeKey string, expandedKeys []string) error {
	if cl, _, _ := s.plugin.getClient(); cl != nil {
		cl.jiraCache.invalidateAll()
	}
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
		recordErr(s.reloadSidebarForSeq(ctx, sbSeq, true))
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

	if cl, _, _ := s.plugin.getClient(); cl != nil {
		cl.jiraCache.invalidateIssue(mutatedKey, parentKey, activeKey)
	}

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
		_ = s.reloadSidebarForSeq(ctx, sbSeq, true)
	}()
	wg.Wait()
}
