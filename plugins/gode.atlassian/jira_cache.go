package main

import (
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	jiraListFreshTTL     = 45 * time.Second
	jiraListStaleTTL     = 5 * time.Minute
	jiraDetailFreshTTL   = 30 * time.Second
	jiraDetailStaleTTL   = 5 * time.Minute
	jiraSummaryTTL       = 10 * time.Minute
	workloadCacheTTL     = 45 * time.Second
	maxCachedLists       = 32
	maxCachedSummaries   = 500
	maxCachedDetails     = 100
	maxCachedWorkloads   = 12
	maxCachedRemoteLinks = 100
	remoteLinksCacheTTL  = 45 * time.Second
)

type cacheFreshness int

const (
	cacheMiss cacheFreshness = iota
	cacheStale
	cacheFresh
)

type cachedJiraList struct {
	items     []wsIssueSummary
	fetchedAt time.Time
}

type cachedJiraSummary struct {
	summary   wsIssueSummary
	fetchedAt time.Time
}

type cachedJiraDetail struct {
	detail    *wsIssueDetail
	fetchedAt time.Time
}

type cachedWorkload struct {
	data      *workload
	fetchedAt time.Time
}

type cachedRemoteLinks struct {
	links     []JiraRemoteLink
	fetchedAt time.Time
}

// jiraCache provides site-scoped L1/L2/L3 SWR caching shared across the Jira
// sidebar, Workload views, and Jira Workspace panel sessions.
type jiraCache struct {
	mu          sync.RWMutex
	me          JiraUser
	lists       map[string]cachedJiraList
	summaries   map[string]cachedJiraSummary
	details     map[string]cachedJiraDetail
	workloads   map[string]cachedWorkload
	remoteLinks map[string]cachedRemoteLinks
}

func (c *jiraCache) getRemoteLinks(key string, now time.Time) ([]JiraRemoteLink, bool) {
	if c == nil {
		return nil, false
	}
	k := strings.ToUpper(strings.TrimSpace(key))
	if k == "" {
		return nil, false
	}
	c.mu.RLock()
	entry, ok := c.remoteLinks[k]
	c.mu.RUnlock()
	if !ok || now.Sub(entry.fetchedAt) > remoteLinksCacheTTL {
		return nil, false
	}
	return slices.Clone(entry.links), true
}

func (c *jiraCache) putRemoteLinks(key string, links []JiraRemoteLink, now time.Time) {
	if c == nil {
		return
	}
	k := strings.ToUpper(strings.TrimSpace(key))
	if k == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.remoteLinks == nil {
		c.remoteLinks = make(map[string]cachedRemoteLinks)
	}
	c.remoteLinks[k] = cachedRemoteLinks{
		links:     slices.Clone(links),
		fetchedAt: now,
	}
	if len(c.remoteLinks) > maxCachedRemoteLinks {
		var oldestKey string
		var oldestTime time.Time
		for rk, rv := range c.remoteLinks {
			if oldestKey == "" || rv.fetchedAt.Before(oldestTime) {
				oldestKey = rk
				oldestTime = rv.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(c.remoteLinks, oldestKey)
		}
	}
}

func (c *jiraCache) getMe() (JiraUser, bool) {
	if c == nil {
		return JiraUser{}, false
	}
	c.mu.RLock()
	u := c.me
	c.mu.RUnlock()
	if strings.TrimSpace(u.AccountID) == "" {
		return JiraUser{}, false
	}
	return u, true
}

func (c *jiraCache) putMe(u JiraUser) {
	if c == nil || strings.TrimSpace(u.AccountID) == "" {
		return
	}
	c.mu.Lock()
	c.me = u
	c.mu.Unlock()
}

func jiraListCacheKey(filterID, query string) string {
	return strings.ToLower(strings.TrimSpace(filterID)) + "\x00" + strings.TrimSpace(query)
}

func (c *jiraCache) getList(filterID, query string, now time.Time) ([]wsIssueSummary, cacheFreshness) {
	if c == nil {
		return nil, cacheMiss
	}
	c.mu.RLock()
	entry, ok := c.lists[jiraListCacheKey(filterID, query)]
	c.mu.RUnlock()
	if !ok {
		return nil, cacheMiss
	}
	age := now.Sub(entry.fetchedAt)
	if age > jiraListStaleTTL {
		return nil, cacheMiss
	}
	items := slices.Clone(entry.items)
	if age <= jiraListFreshTTL {
		return items, cacheFresh
	}
	return items, cacheStale
}

func (c *jiraCache) putListSummaries(filterID, query string, items []wsIssueSummary, now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lists == nil {
		c.lists = make(map[string]cachedJiraList)
	}
	cloned := slices.Clone(items)
	c.lists[jiraListCacheKey(filterID, query)] = cachedJiraList{
		items:     cloned,
		fetchedAt: now,
	}
	if len(c.lists) > maxCachedLists {
		var oldestKey string
		var oldestTime time.Time
		for lk, lv := range c.lists {
			if oldestKey == "" || lv.fetchedAt.Before(oldestTime) {
				oldestKey = lk
				oldestTime = lv.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(c.lists, oldestKey)
		}
	}
	c.putSummariesLocked(cloned, now)
}

func (c *jiraCache) putRawList(filterID, query string, issues []JiraIssue, smart bool, now time.Time) {
	if c == nil {
		return
	}
	type ranked struct {
		item wsIssueSummary
		rank int
	}
	rows := make([]ranked, 0, len(issues))
	for _, iss := range issues {
		key := strings.ToUpper(strings.TrimSpace(iss.Key))
		if !jiraKeyExactRe.MatchString(key) {
			continue
		}
		sum, rank := buildWSIssueSummary(iss, now)
		if !smart {
			rank = 0
		}
		rows = append(rows, ranked{item: sum, rank: rank})
	}
	if smart {
		slices.SortStableFunc(rows, func(a, b ranked) int {
			switch {
			case a.rank < b.rank:
				return -1
			case a.rank > b.rank:
				return 1
			default:
				return 0
			}
		})
	}
	items := make([]wsIssueSummary, len(rows))
	for i, r := range rows {
		items[i] = r.item
	}
	c.putListSummaries(filterID, query, items, now)
}

func (c *jiraCache) putRawSummaries(issues []JiraIssue, now time.Time) {
	if c == nil || len(issues) == 0 {
		return
	}
	items := make([]wsIssueSummary, 0, len(issues))
	for _, iss := range issues {
		key := strings.ToUpper(strings.TrimSpace(iss.Key))
		if !jiraKeyExactRe.MatchString(key) {
			continue
		}
		sum, _ := buildWSIssueSummary(iss, now)
		items = append(items, sum)
	}
	if len(items) == 0 {
		return
	}
	c.mu.Lock()
	c.putSummariesLocked(items, now)
	c.mu.Unlock()
}

func (c *jiraCache) putSummariesLocked(items []wsIssueSummary, now time.Time) {
	if c.summaries == nil {
		c.summaries = make(map[string]cachedJiraSummary, len(items))
	}
	for _, item := range items {
		key := strings.ToUpper(strings.TrimSpace(item.Key))
		if key == "" {
			continue
		}
		c.summaries[key] = cachedJiraSummary{summary: item, fetchedAt: now}
	}
	if len(c.summaries) > maxCachedSummaries {
		c.evictOldestSummariesLocked(len(c.summaries) - maxCachedSummaries)
	}
}

func (c *jiraCache) evictOldestSummariesLocked(remove int) {
	for range remove {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range c.summaries {
			if oldestKey == "" || v.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.fetchedAt
			}
		}
		if oldestKey == "" {
			return
		}
		delete(c.summaries, oldestKey)
	}
}

func (c *jiraCache) getSummary(key string, now time.Time) (wsIssueSummary, bool) {
	if c == nil {
		return wsIssueSummary{}, false
	}
	k := strings.ToUpper(strings.TrimSpace(key))
	c.mu.RLock()
	entry, ok := c.summaries[k]
	c.mu.RUnlock()
	if !ok || now.Sub(entry.fetchedAt) > jiraSummaryTTL {
		return wsIssueSummary{}, false
	}
	return entry.summary, true
}

func (c *jiraCache) getDetail(key string, now time.Time) (*wsIssueDetail, cacheFreshness) {
	if c == nil {
		return nil, cacheMiss
	}
	k := strings.ToUpper(strings.TrimSpace(key))
	c.mu.RLock()
	entry, ok := c.details[k]
	c.mu.RUnlock()
	if !ok || entry.detail == nil {
		return nil, cacheMiss
	}
	age := now.Sub(entry.fetchedAt)
	if age > jiraDetailStaleTTL {
		return nil, cacheMiss
	}
	cloned := cloneWSIssueDetail(entry.detail)
	if age <= jiraDetailFreshTTL {
		return cloned, cacheFresh
	}
	return cloned, cacheStale
}

func (c *jiraCache) putDetail(detail *wsIssueDetail, now time.Time) {
	if c == nil || detail == nil {
		return
	}
	k := strings.ToUpper(strings.TrimSpace(detail.Key))
	if k == "" {
		return
	}
	cloned := cloneWSIssueDetail(detail)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.details == nil {
		c.details = make(map[string]cachedJiraDetail)
	}
	c.details[k] = cachedJiraDetail{detail: cloned, fetchedAt: now}
	c.putSummariesLocked([]wsIssueSummary{cloned.wsIssueSummary}, now)
	if len(cloned.Children) > 0 {
		c.putSummariesLocked(cloned.Children, now)
	}
	if len(cloned.Siblings) > 0 {
		c.putSummariesLocked(cloned.Siblings, now)
	}
	if len(c.details) > maxCachedDetails {
		var oldestKey string
		var oldestTime time.Time
		for dk, dv := range c.details {
			if oldestKey == "" || dv.fetchedAt.Before(oldestTime) {
				oldestKey = dk
				oldestTime = dv.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(c.details, oldestKey)
		}
	}
}

func workloadCacheKey(period, date string) string {
	p := strings.ToLower(strings.TrimSpace(period))
	dStr := strings.TrimSpace(date)
	if d, err := time.Parse(time.DateOnly, dStr); err == nil {
		switch p {
		case "week":
			daysSinceMonday := (int(d.Weekday()) + 6) % 7
			dStr = d.AddDate(0, 0, -daysSinceMonday).Format(time.DateOnly)
		case "month":
			dStr = time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
		}
	}
	return p + "\x00" + dStr
}

func (c *jiraCache) getWorkload(period, date string, now time.Time) (*workload, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	entry, ok := c.workloads[workloadCacheKey(period, date)]
	c.mu.RUnlock()
	if !ok || entry.data == nil || now.Sub(entry.fetchedAt) > workloadCacheTTL {
		return nil, false
	}
	return entry.data, true
}

func (c *jiraCache) putWorkload(period, date string, w *workload, now time.Time) {
	if c == nil || w == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workloads == nil {
		c.workloads = make(map[string]cachedWorkload)
	}
	c.workloads[workloadCacheKey(period, date)] = cachedWorkload{
		data:      w,
		fetchedAt: now,
	}
	if len(c.workloads) > maxCachedWorkloads {
		var oldestKey string
		var oldestTime time.Time
		for wk, wv := range c.workloads {
			if oldestKey == "" || wv.fetchedAt.Before(oldestTime) {
				oldestKey = wk
				oldestTime = wv.fetchedAt
			}
		}
		if oldestKey != "" {
			delete(c.workloads, oldestKey)
		}
	}
}

func (c *jiraCache) invalidateWorkloads() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.workloads)
	c.mu.Unlock()
}

func (c *jiraCache) invalidateIssue(keys ...string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, raw := range keys {
		k := strings.ToUpper(strings.TrimSpace(raw))
		if k != "" {
			delete(c.details, k)
			delete(c.summaries, k)
			delete(c.remoteLinks, k)
		}
	}
	// Lists and workload schedules reflect statuses, estimates, and subtask counts.
	clear(c.lists)
	clear(c.workloads)
}

func (c *jiraCache) invalidateAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.lists)
	clear(c.details)
	clear(c.summaries)
	clear(c.workloads)
	clear(c.remoteLinks)
}

func cloneWSIssueDetail(src *wsIssueDetail) *wsIssueDetail {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Parent != nil {
		p := *src.Parent
		cp.Parent = &p
	}
	cp.Labels = slices.Clone(src.Labels)
	cp.Children = slices.Clone(src.Children)
	cp.Siblings = slices.Clone(src.Siblings)
	cp.Transitions = slices.Clone(src.Transitions)
	cp.Comments = slices.Clone(src.Comments)
	cp.LinkedDocs = slices.Clone(src.LinkedDocs)
	return &cp
}

func partialDetailFromSummary(sum wsIssueSummary, siteURL string) *wsIssueDetail {
	extURL := ""
	if siteURL != "" && sum.Key != "" {
		extURL = strings.TrimRight(siteURL, "/") + "/browse/" + sum.Key
	}
	heading := "子任务"
	if sum.TypeKind == "epic" {
		heading = "子工单"
	}
	return &wsIssueDetail{
		wsIssueSummary:  sum,
		Description:     "正在加载完整工单描述、流转选项与子任务…",
		ExternalURL:     extURL,
		IsEpic:          sum.TypeKind == "epic",
		IsSubtask:       sum.TypeKind == "subtask",
		ChildrenHeading: heading,
		Partial:         true,
	}
}
