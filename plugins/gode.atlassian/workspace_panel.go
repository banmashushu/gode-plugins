package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

const jiraWorkspacePanelID = "jira_workspace"

// View-model structs serialized into NodeProps.Data for the offline WebView.
type wsViewModel struct {
	Configured    bool                        `json:"configured"`
	SiteURL       string                      `json:"siteUrl,omitempty"`
	Me            wsUser                      `json:"me,omitempty"`
	FilterID      string                      `json:"filterId"`
	Filters       []godeplugin.ViewFilter     `json:"filters"`
	Query         string                      `json:"query"`
	Sidebar       []wsIssueSummary            `json:"sidebar"`
	Expanded      map[string]bool             `json:"expanded"`
	ChildrenByKey map[string][]wsIssueSummary `json:"childrenByKey"`
	OpenTabs      []wsTabItem                 `json:"openTabs"`
	ActiveKey     string                      `json:"activeKey,omitempty"`
	ActiveIssue   *wsIssueDetail              `json:"activeIssue,omitempty"`
	SidebarOpen   bool                        `json:"sidebarOpen,omitempty"`
	CacheStatus   string                      `json:"cacheStatus,omitempty"`
	Loading       bool                        `json:"loading,omitempty"`
	LoadingLabel  string                      `json:"loadingLabel,omitempty"`
	Mutating      bool                        `json:"mutating,omitempty"`
	Notice        string                      `json:"notice,omitempty"`
	NoticeTone    string                      `json:"noticeTone,omitempty"`
	Error         string                      `json:"error,omitempty"`
}

type wsUser struct {
	AccountID   string `json:"accountId,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

type wsTabItem struct {
	Key      string `json:"key"`
	TypeKind string `json:"typeKind"`
	Summary  string `json:"summary,omitempty"`
}

type wsIssueSummary struct {
	Key          string `json:"key"`
	Summary      string `json:"summary"`
	IssueType    string `json:"issueType"`
	TypeKind     string `json:"typeKind"` // epic, story, task, subtask, bug
	Status       string `json:"status"`
	StatusTone   string `json:"statusTone"` // ok, accent, ""
	Done         bool   `json:"done"`
	Priority     string `json:"priority,omitempty"`
	PriorityTone string `json:"priorityTone,omitempty"`
	Assignee     string `json:"assignee,omitempty"`
	AssigneeID   string `json:"assigneeId,omitempty"`
	DueDate      string `json:"dueDate,omitempty"`
	Deadline     string `json:"deadline,omitempty"`
	DeadlineTone string `json:"deadlineTone,omitempty"`
	Remaining    string `json:"remaining,omitempty"`
	HasChildren  bool   `json:"hasChildren,omitempty"`
	SubtaskDone  int    `json:"subtaskDone,omitempty"`
	SubtaskTotal int    `json:"subtaskTotal,omitempty"`
}

type wsParentRef struct {
	Key       string `json:"key"`
	Summary   string `json:"summary,omitempty"`
	IssueType string `json:"issueType,omitempty"`
	TypeKind  string `json:"typeKind,omitempty"`
	IsStory   bool   `json:"isStory,omitempty"`
}

type wsTransitionOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ToName      string `json:"toName,omitempty"`
	StatusTone  string `json:"statusTone,omitempty"`
	NeedsFields bool   `json:"needsFields,omitempty"`
}

type wsComment struct {
	ID        string `json:"id,omitempty"`
	Author    string `json:"author"`
	CreatedAt string `json:"createdAt,omitempty"`
	Body      string `json:"body"`
}

type wsLinkedDoc struct {
	PageID string `json:"pageId"`
	Title  string `json:"title"`
	URL    string `json:"url,omitempty"`
	Kind   string `json:"kind,omitempty"`   // "design" | "inline" | "remote"
	Source string `json:"source,omitempty"` // "remote" | "parent_remote" | "inline" | "search"
	Rank   int    `json:"rank,omitempty"`
}

type wsIssueDetail struct {
	wsIssueSummary
	Reporter        string               `json:"reporter,omitempty"`
	Sprint          string               `json:"sprint,omitempty"`
	StartDate       string               `json:"startDate,omitempty"`
	Updated         string               `json:"updated,omitempty"`
	Labels          []string             `json:"labels,omitempty"`
	Estimate        string               `json:"estimate,omitempty"`
	Spent           string               `json:"spent,omitempty"`
	TimeProgress    int                  `json:"timeProgress"`
	WorklogDefault  string               `json:"worklogDefault,omitempty"`
	Description     string               `json:"description"`
	ExternalURL     string               `json:"externalUrl,omitempty"`
	Parent          *wsParentRef         `json:"parent,omitempty"`
	IsEpic          bool                 `json:"isEpic,omitempty"`
	IsSubtask       bool                 `json:"isSubtask,omitempty"`
	ChildrenHeading string               `json:"childrenHeading,omitempty"`
	Children        []wsIssueSummary     `json:"children,omitempty"`
	Siblings        []wsIssueSummary     `json:"siblings,omitempty"`
	Transitions     []wsTransitionOption `json:"transitions,omitempty"`
	Comments        []wsComment          `json:"comments,omitempty"`
	LinkedDocs      []wsLinkedDoc        `json:"linkedDocs,omitempty"`
	Partial         bool                 `json:"partial,omitempty"`
}

type wsMessage struct {
	Op           string `json:"op"`
	Key          string `json:"key,omitempty"`
	FilterID     string `json:"filterId,omitempty"`
	Query        string `json:"query,omitempty"`
	TransitionID string `json:"transitionId,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Description  string `json:"description,omitempty"`
	AssignMe     bool   `json:"assignMe,omitempty"`
	Comment      string `json:"comment,omitempty"`
	TimeSpent    string `json:"timeSpent,omitempty"`
}

type jiraWorkspaceSession struct {
	plugin     *AtlassianPlugin
	id         string
	renderer   string
	hasWidgets bool
	openedAt   time.Time

	mu                sync.Mutex
	closed            bool
	sessionCtx        context.Context
	sessionCancel     context.CancelFunc
	stateSeq          uint64
	renderedSeq       uint64
	loading           bool
	loadingLabel      string
	loadingSeq        uint64
	mutating          bool
	selectSeq         uint64
	sidebarSeq        uint64
	retryTimer        *time.Timer
	viewVersions      map[string]uint64
	viewDirty         map[string]bool
	filterID          string
	query             string
	searchDraft       string
	sidebarOpen       bool
	cacheStatus       string // "", "hit", "syncing", "partial"
	detailTab         string // "overview" | "comments" | "worklog"
	childFilter       string // "all" | "open" | "mine"
	showAllDocs       bool
	commentsNewest    bool
	newChildSummary   string
	newChildAssignMe  bool
	commentDraft      string
	worklogTime       string
	worklogComment    string
	moreActionsOpen   bool
	pendingTransition *wsPendingTransition
	delayedTransition *wsDelayedTransition
	delayedSeq        uint64
	rowTransition     *wsRowTransitionMenu
	transitionDelay   time.Duration
	transitionTick    time.Duration
	me                JiraUser
	sidebar           []wsIssueSummary
	expanded          map[string]bool
	childrenByKey     map[string][]wsIssueSummary
	tabMeta           map[string]wsTabItem
	openTabs          []string
	activeKey         string
	activeIssue       *wsIssueDetail
	notice            string
	noticeTone        string
	errMsg            string
}

func (p *AtlassianPlugin) setWorkspaceTarget(ctx context.Context, key string) {
	p.setWorkspaceTargetTab(ctx, key, "")
}

func (p *AtlassianPlugin) setWorkspaceTargetTab(ctx context.Context, key, detailTab string) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if key != "" && !jiraKeyExactRe.MatchString(key) {
		key = ""
	}
	switch detailTab {
	case "overview", "comments", "worklog":
	default:
		detailTab = ""
	}
	p.workspaceMu.Lock()
	if key != "" {
		p.workspaceTarget = key
	}
	sessions := make([]*jiraWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	if len(sessions) == 0 {
		p.workspaceTargetTab = detailTab
	} else {
		p.workspaceTargetTab = ""
	}
	p.workspaceMu.Unlock()

	if key == "" || len(sessions) == 0 {
		return
	}
	for _, s := range sessions {
		sess := s
		if detailTab != "" {
			sess.mu.Lock()
			sess.detailTab = detailTab
			sess.markViewsDirtyLocked()
			sess.mu.Unlock()
		}
		sess.selectIssueWithSWR(ctx, key, false, true)
	}
}

// Open implements godeplugin.Provider for the Jira Workspace and Workload panels.
func (p *AtlassianPlugin) Open(ctx context.Context, req godeplugin.OpenRequest, source godeplugin.Snapshot) (godeplugin.Session, godeplugin.State, error) {
	if ctx.Err() != nil {
		return nil, godeplugin.State{}, ctx.Err()
	}
	if req.Mode == "panel" && req.ProviderID == workloadPanelID && req.Source == nil && source == nil {
		return p.openWorkloadPanel(ctx, req)
	}
	if req.Mode != "panel" || req.ProviderID != jiraWorkspacePanelID || req.Source != nil || source != nil {
		return nil, godeplugin.State{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "不支持的面板入口"}
	}

	p.workspaceMu.Lock()
	target := p.workspaceTarget
	targetTab := p.workspaceTargetTab
	p.workspaceTargetTab = ""
	p.workspaceMu.Unlock()

	initialTab := "overview"
	if targetTab == "overview" || targetTab == "comments" || targetTab == "worklog" {
		initialTab = targetTab
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &jiraWorkspaceSession{
		plugin:           p,
		id:               req.SessionID,
		renderer:         req.Renderer,
		hasWidgets:       slices.Contains(req.EffectiveRenderCapabilities(), godeplugin.CapabilityWidgets),
		openedAt:         time.Now(),
		sessionCtx:       sessCtx,
		sessionCancel:    sessCancel,
		viewVersions:     map[string]uint64{},
		viewDirty:        map[string]bool{},
		filterID:         "my_open",
		sidebarOpen:      false,
		detailTab:        initialTab,
		childFilter:      "all",
		commentsNewest:   true,
		newChildAssignMe: true,
		expanded:         map[string]bool{},
		childrenByKey:    map[string][]wsIssueSummary{},
		tabMeta:          map[string]wsTabItem{},
	}

	// Seed from site-scoped SWR cache BEFORE publishing s to p.workspaceSessions
	// so no concurrent setWorkspaceTargetTab can race or get clobbered.
	needFetch := true
	if cl, _, _ := p.getClient(); cl != nil && cl.Configured() {
		now := time.Now()
		me, meOK := cl.jiraCache.getMe()
		if meOK {
			s.me = me
		}
		listItems, listFresh := cl.jiraCache.getList(s.filterID, s.query, now)
		if listFresh != cacheMiss {
			s.applySidebarItems(listItems, 0)
		}
		effKey := target
		if effKey == "" && len(listItems) > 0 {
			effKey = listItems[0].Key
		}
		if effKey != "" {
			if det, detFresh := cl.jiraCache.getDetail(effKey, now); detFresh != cacheMiss {
				st := "hit"
				if detFresh == cacheStale {
					st = "syncing"
				}
				s.applyIssueDetail(det, 0, st)
				if meOK && listFresh == cacheFresh && detFresh == cacheFresh {
					needFetch = false
				}
			} else if sum, ok := cl.jiraCache.getSummary(effKey, now); ok {
				s.applyIssueDetail(partialDetailFromSummary(sum, cl.SiteURL), 0, "partial")
			}
		}
	}

	var initSBSeq, initSelSeq uint64
	if needFetch {
		initSBSeq = s.nextSidebarSeq()
		initSelSeq = s.nextSelectSeq()
	}

	p.workspaceMu.Lock()
	if p.workspaceSessions == nil {
		p.workspaceSessions = map[string]*jiraWorkspaceSession{}
	}
	p.workspaceSessions[s.id] = s
	p.workspaceMu.Unlock()

	if needFetch {
		s.runAsyncOrSync(ctx, "正在加载 Jira 工单…", true, false, func(runCtx context.Context, _ uint64) {
			s.loadInitialParallelForSeq(runCtx, target, initSBSeq, initSelSeq)
		})
	}
	return s, godeplugin.State{StateID: "panel"}, nil
}

// EffectResult implements godeplugin.EffectReceiver so native buttons can invoke
// host-checked plugin actions (AI, workflow, workload, Confluence, browser).
func (s *jiraWorkspaceSession) EffectResult(_ context.Context, res godeplugin.EffectResult) error {
	if res.Status == "denied" {
		s.setError("该操作已被宿主拒绝或当前权限不足")
	} else if res.Status == "failed" {
		s.setError("执行工作台操作失败，请重试")
	}
	return nil
}

func (s *jiraWorkspaceSession) Close(context.Context) error {
	s.stopAsyncTimers()
	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workspaceSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *jiraWorkspaceSession) Detach(_ context.Context, req godeplugin.DetachRequest) error {
	s.mu.Lock()
	delete(s.viewVersions, req.ViewID)
	delete(s.viewDirty, req.ViewID)
	s.mu.Unlock()
	return nil
}

func (s *jiraWorkspaceSession) markViewsDirtyLocked() {
	s.stateSeq++
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	for vid := range s.viewVersions {
		s.viewDirty[vid] = true
	}
}

func (s *jiraWorkspaceSession) reloadSidebar(ctx context.Context) error {
	return s.reloadSidebarForSeq(ctx, 0, false)
}

func (s *jiraWorkspaceSession) applySidebarItems(items []wsIssueSummary, expectedSeq uint64) {
	s.mu.Lock()
	if s.closed || (expectedSeq != 0 && s.sidebarSeq != expectedSeq) {
		s.mu.Unlock()
		return
	}
	s.sidebar = slices.Clone(items)
	for _, it := range items {
		s.tabMeta[it.Key] = wsTabItem{Key: it.Key, TypeKind: it.TypeKind, Summary: it.Summary}
	}
	// Preserve known child counts (especially for Epics whose JQL subtasks field is empty).
	for parentKey, kids := range s.childrenByKey {
		s.updateSidebarSubtaskCountsLocked(parentKey, kids)
	}
	s.errMsg = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) reloadSidebarForSeq(ctx context.Context, expectedSeq uint64, force bool) error {
	cl, defaultJQL, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return fmt.Errorf("请先登录 Atlassian Cloud")
	}
	s.plugin.mu.RLock()
	start := cmp.Or(s.plugin.workloadConfig.startField, "10015")
	s.plugin.mu.RUnlock()

	s.mu.Lock()
	filterID := s.filterID
	query := s.query
	s.mu.Unlock()

	now := time.Now()
	if !force {
		if cached, freshness := cl.jiraCache.getList(filterID, query, now); freshness == cacheFresh {
			s.applySidebarItems(cached, expectedSeq)
			return nil
		} else if freshness == cacheStale {
			s.applySidebarItems(cached, expectedSeq)
		}
	}

	req := godeplugin.ViewQueryParams{
		Tab:      "jira",
		FilterID: filterID,
		Query:    query,
		Options:  &godeplugin.ViewOptions{},
	}
	jql, _, smart, err := sidebarJQL(req, defaultJQL, "cf["+start+"]", now)
	if err != nil {
		if s.isCurrentSidebarSeq(expectedSeq) {
			s.setError(err.Error())
		}
		return err
	}
	payload := map[string]any{
		"jql":        jql,
		"maxResults": 30,
		"fields":     []string{"summary", "status", "priority", "issuetype", "assignee", "updated", "duedate", "timeestimate", "timetracking", "subtasks"},
	}
	var page JiraSearchPage
	if err := cl.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", payload, &page); err != nil {
		if s.isCurrentSidebarSeq(expectedSeq) {
			s.setError(err.Error())
		}
		return err
	}

	type ranked struct {
		item wsIssueSummary
		rank int
	}
	rows := make([]ranked, 0, len(page.Issues))
	for _, iss := range page.Issues {
		if !jiraKeyExactRe.MatchString(strings.ToUpper(strings.TrimSpace(iss.Key))) {
			continue
		}
		summary, rank := buildWSIssueSummary(iss, now)
		if !smart {
			rank = 0
		}
		rows = append(rows, ranked{item: summary, rank: rank})
	}
	slices.SortStableFunc(rows, func(a, b ranked) int { return cmp.Compare(a.rank, b.rank) })

	items := make([]wsIssueSummary, len(rows))
	for i, r := range rows {
		items[i] = r.item
	}

	cl.jiraCache.putListSummaries(filterID, query, items, time.Now())
	s.applySidebarItems(items, expectedSeq)
	return nil
}

func (s *jiraWorkspaceSession) isCurrentSidebarSeq(expectedSeq uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && (expectedSeq == 0 || s.sidebarSeq == expectedSeq)
}

func (s *jiraWorkspaceSession) isCurrentSelectSeq(expectedSeq uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && (expectedSeq == 0 || s.selectSeq == expectedSeq)
}

func (s *jiraWorkspaceSession) loadChildren(ctx context.Context, parentKey string, force bool) ([]wsIssueSummary, error) {
	key := strings.ToUpper(strings.TrimSpace(parentKey))
	if !jiraKeyExactRe.MatchString(key) {
		return nil, fmt.Errorf("无效的父工单号 %q", parentKey)
	}
	if !force {
		s.mu.Lock()
		if cached, ok := s.childrenByKey[key]; ok {
			out := slices.Clone(cached)
			s.mu.Unlock()
			return out, nil
		}
		s.mu.Unlock()
	}
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return nil, fmt.Errorf("请先登录 Atlassian Cloud")
	}
	page, err := cl.SearchJiraChildren(ctx, key, "", 50)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	kids := make([]wsIssueSummary, 0, len(page.Issues))
	for _, iss := range page.Issues {
		sum, _ := buildWSIssueSummary(iss, now)
		kids = append(kids, sum)
	}
	s.mu.Lock()
	s.childrenByKey[key] = kids
	for _, ch := range kids {
		s.tabMeta[ch.Key] = wsTabItem{Key: ch.Key, TypeKind: ch.TypeKind, Summary: ch.Summary}
	}
	s.updateSidebarSubtaskCountsLocked(key, kids)
	s.mu.Unlock()
	return kids, nil
}

func (s *jiraWorkspaceSession) updateSidebarSubtaskCountsLocked(parentKey string, kids []wsIssueSummary) {
	done := 0
	for _, ch := range kids {
		if ch.Done {
			done++
		}
	}
	for i := range s.sidebar {
		if strings.EqualFold(s.sidebar[i].Key, parentKey) {
			s.sidebar[i].SubtaskDone = done
			s.sidebar[i].SubtaskTotal = len(kids)
			if len(kids) > 0 {
				s.sidebar[i].HasChildren = true
			}
			break
		}
	}
}

func (s *jiraWorkspaceSession) selectIssue(ctx context.Context, rawKey string) error {
	return s.selectIssueForSeq(ctx, rawKey, 0)
}

func (s *jiraWorkspaceSession) selectIssueForSeq(ctx context.Context, rawKey string, expectedSeq uint64) error {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	if !jiraKeyExactRe.MatchString(key) {
		return fmt.Errorf("无效的工单号 %q", rawKey)
	}
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return fmt.Errorf("请先登录 Atlassian Cloud")
	}
	s.plugin.mu.RLock()
	startField := cmp.Or(s.plugin.workloadConfig.startField, "10015")
	s.plugin.mu.RUnlock()

	issue, err := cl.jiraDetails(ctx, key, startField)
	if err != nil {
		if s.isCurrentSelectSeq(expectedSeq) {
			s.setError(err.Error())
		}
		return err
	}

	// Fetch children (if parent/Epic), siblings (if subtask), transitions, and
	// remote Confluence links in parallel.
	type kidsRes struct {
		issues []JiraIssue
		err    error
	}
	type transRes struct {
		list []JiraTransition
		err  error
	}
	type remoteRes struct {
		links []JiraRemoteLink
		err   error
	}

	remoteCh := make(chan remoteRes, 1)
	rCtx, rCancel := context.WithTimeout(ctx, 4*time.Second)
	defer rCancel()
	go func() {
		links, e := cl.GetJiraRemoteLinks(rCtx, issue.Key)
		remoteCh <- remoteRes{links: links, err: e}
	}()

	planCh := make(chan []ConfluencePage, 1)
	pCtx, pCancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer pCancel()
	go func() {
		plans, _ := s.plugin.findPlans(pCtx, cl, issue)
		planCh <- plans
	}()

	var childCh chan kidsRes
	if len(issue.Fields.Subtasks) > 0 || isEpicIssueType(issue.Fields.IssueType) {
		childCh = make(chan kidsRes, 1)
		cCtx, cCancel := context.WithTimeout(ctx, 5*time.Second)
		defer cCancel()
		go func() {
			pg, e := cl.SearchJiraChildren(cCtx, issue.Key, "", 50)
			childCh <- kidsRes{issues: pg.Issues, err: e}
		}()
	}

	parentKey := ""
	if issue.Fields.Parent != nil {
		pk := strings.ToUpper(strings.TrimSpace(issue.Fields.Parent.Key))
		if jiraKeyExactRe.MatchString(pk) && !strings.EqualFold(pk, issue.Key) {
			parentKey = pk
		}
	}

	var siblingCh chan kidsRes
	if parentKey != "" && (issue.Fields.IssueType.Subtask || len(issue.Fields.Subtasks) == 0) {
		siblingCh = make(chan kidsRes, 1)
		sCtx, sCancel := context.WithTimeout(ctx, 4*time.Second)
		defer sCancel()
		go func() {
			pg, e := cl.SearchJiraChildren(sCtx, parentKey, "", 50)
			siblingCh <- kidsRes{issues: pg.Issues, err: e}
		}()
	}

	transCh := make(chan transRes, 1)
	tCtx, tCancel := context.WithTimeout(ctx, 4*time.Second)
	defer tCancel()
	go func() {
		tr, e := cl.GetJiraTransitions(tCtx, issue.Key)
		transCh <- transRes{list: tr, err: e}
	}()

	now := time.Now()
	summary, _ := buildWSIssueSummary(issue, now)
	descMD := ADFToMarkdown(issue.Fields.Description, nil)
	if descMD == "" {
		descMD = "（该工单暂无描述）"
	}
	descMD = truncateRunes(descMD, 12000)

	detail := &wsIssueDetail{
		wsIssueSummary: summary,
		Sprint:         issue.Sprint,
		StartDate:      issue.StartDate,
		Updated:        shortTime(issue.Fields.Updated),
		Labels:         slices.Clone(issue.Fields.Labels),
		Estimate:       issue.originalEstimate(),
		Spent:          jiraTimeDuration(issue.Fields.TimeTracking.TimeSpent, cmp.Or(issue.Fields.TimeTracking.TimeSpentSeconds, issue.Fields.TimeSpent)),
		WorklogDefault: issue.worklogDefault(),
		Description:    descMD,
		ExternalURL:    cl.SiteURL + "/browse/" + issue.Key,
		IsEpic:         isEpicIssueType(issue.Fields.IssueType),
		IsSubtask:      issue.Fields.IssueType.Subtask || (parentKey != "" && !isEpicIssueType(issue.Fields.IssueType) && strings.Contains(strings.ToLower(issue.Fields.IssueType.Name), "sub")),
	}
	if issue.Fields.Reporter != nil {
		detail.Reporter = strings.TrimSpace(issue.Fields.Reporter.DisplayName)
	}
	totalSec := cmp.Or(issue.Fields.TimeTracking.OriginalEstimateSeconds, issue.Fields.TimeOriginalEstimate)
	spentSec := cmp.Or(issue.Fields.TimeTracking.TimeSpentSeconds, issue.Fields.TimeSpent)
	if totalSec != nil && *totalSec > 0 && spentSec != nil {
		pct := int(float64(*spentSec) * 100 / float64(*totalSec))
		detail.TimeProgress = max(0, min(100, pct))
	}
	if detail.IsEpic {
		detail.ChildrenHeading = "子工单"
	} else {
		detail.ChildrenHeading = "子任务"
	}
	if parentKey != "" {
		detail.Parent = &wsParentRef{
			Key:       parentKey,
			Summary:   strings.TrimSpace(issue.Fields.Parent.Fields.Summary),
			IssueType: strings.TrimSpace(issue.Fields.Parent.Fields.IssueType.Name),
			TypeKind:  classifyIssueTypeKind(issue.Fields.Parent.Fields.IssueType),
			IsStory:   isStoryIssueType(issue.Fields.Parent.Fields.IssueType),
		}
	}

	if issue.Fields.Comment != nil {
		cms := issue.Fields.Comment.Comments
		if len(cms) > 30 {
			cms = cms[len(cms)-30:]
		}
		for _, cm := range cms {
			body := truncateRunes(ADFToMarkdown(cm.Body, nil), 2500)
			detail.Comments = append(detail.Comments, wsComment{
				ID:        cm.ID,
				Author:    cmp.Or(strings.TrimSpace(cm.Author.DisplayName), "未知用户"),
				CreatedAt: shortTime(cm.Created),
				Body:      body,
			})
		}
	}

	if childCh != nil {
		cr := <-childCh
		var merged []JiraIssue
		if cr.err == nil {
			merged = mergeJiraChildren(cr.issues, issue.Fields.Subtasks, issue.Key)
		} else {
			merged = mergeJiraChildren(nil, issue.Fields.Subtasks, issue.Key)
		}
		kids := make([]wsIssueSummary, 0, len(merged))
		doneCount := 0
		for _, ch := range merged {
			cs, _ := buildWSIssueSummary(ch, now)
			if cs.Done {
				doneCount++
			}
			kids = append(kids, cs)
		}
		detail.Children = kids
		detail.SubtaskDone = doneCount
		detail.SubtaskTotal = len(kids)
		if len(kids) > 0 {
			detail.HasChildren = true
		}
	}

	var siblingList []wsIssueSummary
	if siblingCh != nil {
		sr := <-siblingCh
		if sr.err == nil && len(sr.issues) > 0 {
			for _, sib := range sr.issues {
				ss, _ := buildWSIssueSummary(sib, now)
				siblingList = append(siblingList, ss)
			}
			detail.Siblings = siblingList
		}
	}

	if tr := <-transCh; tr.err == nil {
		detail.Transitions = buildWSTransitionOptions(tr.list)
	}

	// Collect linked Confluence docs from Jira remote links, parent Story remote
	// links, inline URLs, and smart tech-spec discovery (findPlans).
	docsByID := make(map[string]wsLinkedDoc)
	upsertDoc := func(pid, title, linkURL, kind, source string, rank int) {
		pid = strings.TrimSpace(pid)
		if !validWikiID(pid) || !godeplugin.ValidSurfaceID("open_doc:"+pid) {
			return
		}
		cleanTitle := strings.TrimSpace(title)
		if cleanTitle != "" && designTitle.MatchString(cleanTitle) && kind != "design" {
			kind = "design"
			if rank < 80 {
				rank = 80
			}
		}
		cleanURL := strings.TrimSpace(linkURL)
		if existing, ok := docsByID[pid]; ok {
			if cleanTitle != "" && (existing.Title == "" ||
				strings.HasPrefix(existing.Title, "Confluence 文档 #") ||
				rank > existing.Rank ||
				(kind == "design" && !designTitle.MatchString(existing.Title))) {
				existing.Title = cleanTitle
			}
			if rank > existing.Rank {
				existing.Rank = rank
				existing.Kind = kind
				if source != "" {
					existing.Source = source
				}
			}
			if cleanURL != "" && (existing.URL == "" || strings.Contains(existing.URL, "viewpage.action?pageId=")) {
				existing.URL = cleanURL
			}
			docsByID[pid] = existing
			return
		}
		docsByID[pid] = wsLinkedDoc{
			PageID: pid,
			Title:  cmp.Or(cleanTitle, "Confluence 文档 #"+pid),
			URL:    cmp.Or(cleanURL, cl.SiteURL+"/wiki/pages/viewpage.action?pageId="+pid),
			Kind:   kind,
			Source: source,
			Rank:   rank,
		}
	}
	if rl := <-remoteCh; rl.err == nil {
		for _, item := range rl.links {
			for _, pid := range ExtractConfluencePageIDs(item.Object.URL) {
				upsertDoc(pid, item.Object.Title, item.Object.URL, "remote", "remote", 10)
			}
		}
	}
	for _, pid := range ExtractConfluencePageIDs(descMD) {
		upsertDoc(pid, "", "", "inline", "inline", 40)
	}
	for _, cm := range detail.Comments {
		for _, pid := range ExtractConfluencePageIDs(cm.Body) {
			upsertDoc(pid, "", "", "inline", "inline", 30)
		}
	}
	hasDesign := false
	for _, d := range docsByID {
		if d.Kind == "design" || designTitle.MatchString(d.Title) {
			hasDesign = true
			break
		}
	}
	if !hasDesign && parentKey != "" && s.isCurrentSelectSeq(expectedSeq) {
		parentLinks, ok := cl.jiraCache.getRemoteLinks(parentKey, now)
		if !ok {
			prCtx, prCancel := context.WithTimeout(ctx, 3*time.Second)
			if fetched, pErr := cl.GetJiraRemoteLinks(prCtx, parentKey); pErr == nil {
				parentLinks = fetched
				cl.jiraCache.putRemoteLinks(parentKey, fetched, now)
			}
			prCancel()
		}
		for _, item := range parentLinks {
			for _, pid := range ExtractConfluencePageIDs(item.Object.URL) {
				upsertDoc(pid, item.Object.Title, item.Object.URL, "remote", "parent_remote", 20)
			}
		}
		for _, d := range docsByID {
			if d.Kind == "design" || designTitle.MatchString(d.Title) {
				hasDesign = true
				break
			}
		}
	}
	if hasDesign || !s.isCurrentSelectSeq(expectedSeq) {
		pCancel()
	} else {
		for _, pg := range <-planCh {
			ext := cl.SiteURL + "/wiki/pages/viewpage.action?pageId=" + pg.ID
			if pg.Links.WebUI != "" {
				ext = joinWikiURL(cl.SiteURL, pg.Links.WebUI)
			}
			upsertDoc(pg.ID, pg.Title, ext, "design", "search", 100+planRank(pg.Title, issue))
		}
	}
	if len(docsByID) > 0 {
		detail.LinkedDocs = make([]wsLinkedDoc, 0, len(docsByID))
		for _, d := range docsByID {
			detail.LinkedDocs = append(detail.LinkedDocs, d)
		}
		slices.SortStableFunc(detail.LinkedDocs, func(a, b wsLinkedDoc) int {
			if c := cmp.Compare(b.Rank, a.Rank); c != 0 {
				return c
			}
			return cmp.Compare(a.Title, b.Title)
		})
	}

	cl.jiraCache.putDetail(detail, time.Now())
	s.plugin.recordWorkspaceIssueLinks(cl, detail)
	s.applyIssueDetail(detail, expectedSeq, "hit")
	return nil
}

func (s *jiraWorkspaceSession) applyIssueDetail(detail *wsIssueDetail, expectedSeq uint64, cacheStatus string) {
	if detail == nil {
		return
	}
	s.mu.Lock()
	if s.closed || (expectedSeq != 0 && s.selectSeq != expectedSeq) {
		s.mu.Unlock()
		return
	}
	switched := !strings.EqualFold(s.activeKey, detail.Key)
	s.activeKey = detail.Key
	s.activeIssue = detail
	s.cacheStatus = cacheStatus
	s.errMsg = ""
	if cacheStatus == "hit" && !s.mutating {
		s.loading = false
		s.loadingLabel = ""
	}
	if switched {
		// Isolate per-issue input drafts so stale edits cannot leak onto another issue.
		s.newChildSummary = ""
		s.commentDraft = ""
		s.worklogTime = ""
		s.worklogComment = ""
		s.moreActionsOpen = false
		s.pendingTransition = nil
		s.rowTransition = nil
		s.childFilter = "all"
		s.showAllDocs = false
	}
	s.tabMeta[detail.Key] = wsTabItem{Key: detail.Key, TypeKind: detail.TypeKind, Summary: detail.Summary}
	if !slices.Contains(s.openTabs, detail.Key) {
		s.openTabs = append(s.openTabs, detail.Key)
		if len(s.openTabs) > 12 {
			s.openTabs = s.openTabs[len(s.openTabs)-12:]
		}
	}
	if len(detail.Children) > 0 {
		s.childrenByKey[detail.Key] = slices.Clone(detail.Children)
		for _, ch := range detail.Children {
			s.tabMeta[ch.Key] = wsTabItem{Key: ch.Key, TypeKind: ch.TypeKind, Summary: ch.Summary}
		}
		s.updateSidebarSubtaskCountsLocked(detail.Key, detail.Children)
	}
	if detail.Parent != nil && detail.Parent.Key != "" && len(detail.Siblings) > 0 {
		parentKey := detail.Parent.Key
		s.childrenByKey[parentKey] = slices.Clone(detail.Siblings)
		s.updateSidebarSubtaskCountsLocked(parentKey, detail.Siblings)
		for _, root := range s.sidebar {
			if strings.EqualFold(root.Key, parentKey) {
				s.expanded[parentKey] = true
				break
			}
		}
	}
	s.markViewsDirtyLocked()
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) setError(msg string) {
	s.mu.Lock()
	s.errMsg = msg
	s.notice = ""
	s.cacheStatus = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) setNotice(msg, tone string) {
	s.mu.Lock()
	s.notice = msg
	s.noticeTone = tone
	s.errMsg = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) snapshotViewModel() (wsViewModel, uint64, wsNativeDrafts) {
	cl, _, _ := s.plugin.getClient()
	configured := cl != nil && cl.Configured()
	siteURL := ""
	if cl != nil {
		siteURL = cl.SiteURL
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tabs := make([]wsTabItem, 0, len(s.openTabs))
	for _, k := range s.openTabs {
		if meta, ok := s.tabMeta[k]; ok {
			tabs = append(tabs, meta)
		} else {
			tabs = append(tabs, wsTabItem{Key: k, TypeKind: "task"})
		}
	}
	expanded := make(map[string]bool, len(s.expanded))
	for k, v := range s.expanded {
		if v {
			expanded[k] = true
		}
	}
	childrenMap := make(map[string][]wsIssueSummary, len(s.childrenByKey))
	for k, v := range s.childrenByKey {
		childrenMap[k] = slices.Clone(v)
	}

	vm := wsViewModel{
		Configured:    configured,
		SiteURL:       siteURL,
		Me:            wsUser{AccountID: s.me.AccountID, DisplayName: s.me.DisplayName},
		FilterID:      s.filterID,
		Filters:       jiraViews,
		Query:         s.query,
		Sidebar:       slices.Clone(s.sidebar),
		Expanded:      expanded,
		ChildrenByKey: childrenMap,
		OpenTabs:      tabs,
		ActiveKey:     s.activeKey,
		ActiveIssue:   s.activeIssue,
		SidebarOpen:   s.sidebarOpen,
		CacheStatus:   s.cacheStatus,
		Loading:       s.loading,
		LoadingLabel:  s.loadingLabel,
		Mutating:      s.mutating,
		Notice:        s.notice,
		NoticeTone:    s.noticeTone,
		Error:         s.errMsg,
	}
	drafts := wsNativeDrafts{
		searchDraft:       s.searchDraft,
		detailTab:         cmp.Or(s.detailTab, "overview"),
		childFilter:       cmp.Or(s.childFilter, "all"),
		showAllDocs:       s.showAllDocs,
		commentsNewest:    s.commentsNewest,
		newChildSummary:   s.newChildSummary,
		newChildAssignMe:  s.newChildAssignMe,
		commentDraft:      s.commentDraft,
		worklogTime:       s.worklogTime,
		worklogComment:    s.worklogComment,
		moreActionsOpen:   s.moreActionsOpen,
		pendingTransition: s.pendingTransition.clone(),
		delayedTransition: s.delayedTransition.clone(),
		rowTransition:     s.rowTransition.clone(),
	}
	return vm, s.stateSeq, drafts
}

func (s *jiraWorkspaceSession) View(ctx context.Context, req godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	vm, snapSeq, drafts := s.snapshotViewModel()
	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	mutatedConcurrently := s.stateSeq > snapSeq
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		// Protocol requires every new ViewID to start at ViewVersion == 1.
		ver = 1
		if mutatedConcurrently {
			s.viewDirty[req.ViewID] = true
		} else {
			delete(s.viewDirty, req.ViewID)
		}
	} else if s.viewDirty[req.ViewID] {
		ver++
		if !mutatedConcurrently {
			delete(s.viewDirty, req.ViewID)
		}
	}
	s.viewVersions[req.ViewID] = ver
	if snapSeq > s.renderedSeq {
		s.renderedSeq = snapSeq
	}
	s.mu.Unlock()

	if mutatedConcurrently {
		s.invalidateHost()
	}

	if s.renderer == "webview" {
		raw, err := json.Marshal(vm)
		if err != nil {
			return godeplugin.ViewResult{}, err
		}
		return godeplugin.ViewResult{
			ViewVersion: ver,
			Root: &godeplugin.Node{
				ID:     "page",
				Type:   "webview",
				Props:  godeplugin.NodeProps{Data: raw},
				Events: []string{"message"},
			},
		}, nil
	}
	if s.hasWidgets {
		return godeplugin.ViewResult{
			ViewVersion: ver,
			Root:        s.nativeWidgetsView(vm, drafts),
		}, nil
	}
	return godeplugin.ViewResult{
		ViewVersion: ver,
		Root:        s.nativeView(vm),
	}, nil
}

type wsNativeDrafts struct {
	searchDraft       string
	detailTab         string
	childFilter       string
	showAllDocs       bool
	commentsNewest    bool
	newChildSummary   string
	newChildAssignMe  bool
	commentDraft      string
	worklogTime       string
	worklogComment    string
	moreActionsOpen   bool
	pendingTransition *wsPendingTransition
	delayedTransition *wsDelayedTransition
	rowTransition     *wsRowTransitionMenu
}

func jiraNativeTone(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "ok", "success":
		return "success"
	case "warn", "warning":
		return "warning"
	case "error", "danger":
		return "error"
	case "accent":
		return "accent"
	case "muted":
		return "muted"
	default:
		return ""
	}
}

func formatIssueMetaLine(item wsIssueSummary) string {
	parts := make([]string, 0, 4)
	if item.Assignee != "" {
		parts = append(parts, item.Assignee)
	}
	if item.Priority != "" {
		parts = append(parts, item.Priority)
	}
	if item.SubtaskTotal > 0 {
		parts = append(parts, fmt.Sprintf("子任务 %d/%d", item.SubtaskDone, item.SubtaskTotal))
	}
	if item.Deadline != "" {
		parts = append(parts, item.Deadline)
	} else if item.Remaining != "" {
		parts = append(parts, "剩余 "+item.Remaining)
	}
	return strings.Join(parts, " · ")
}

func (s *jiraWorkspaceSession) nativeWidgetsView(vm wsViewModel, d wsNativeDrafts) *godeplugin.Node {
	if !vm.Configured {
		return &godeplugin.Node{
			ID:    "workspace",
			Type:  "column",
			Props: godeplugin.NodeProps{Padding: 14, Gap: 10},
			Children: []godeplugin.Node{
				{
					ID:    "unconfigured_card",
					Type:  "card",
					Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "尚未登录 Atlassian Cloud", Subtitle: "登录后即可在原生工作台查看并管理 Jira 父子工单、评论与工时"}},
					Children: []godeplugin.Node{
						{ID: "unconfigured_msg", Type: "text", Props: godeplugin.NodeProps{Text: "请先在左侧 Atlassian 侧边栏或插件设置中完成 OAuth 2.0 / API Token 登录。", Tone: "warning"}},
						{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "重新检查连接"}, Events: []string{"activate"}},
					},
				},
			},
		}
	}

	// Left pane: filter + search + parent-child issue tree
	filterOpts := make([]godeplugin.Option, 0, len(vm.Filters))
	for _, f := range vm.Filters {
		filterOpts = append(filterOpts, godeplugin.Option{ID: f.ID, Title: f.Label})
	}
	searchRowChildren := []godeplugin.Node{
		{ID: "search_input", Type: "input", Props: godeplugin.NodeProps{Value: d.searchDraft, Placeholder: "按工单号或关键词筛选…", Grow: 1}, Events: []string{"change"}},
		{ID: "search_submit", Type: "button", Props: godeplugin.NodeProps{Text: "搜索"}, Events: []string{"activate"}},
	}
	if vm.Query != "" {
		searchRowChildren = append(searchRowChildren, godeplugin.Node{
			ID: "search_clear", Type: "button", Props: godeplugin.NodeProps{Text: "清空"}, Events: []string{"activate"},
		})
	}

	treeNodes := make([]godeplugin.TreeNode, 0, len(vm.Sidebar))
	selectedTreeID := ""
	for _, item := range vm.Sidebar {
		nodeID := "tr_root:" + item.Key
		expanded := vm.Expanded[item.Key]
		children := vm.ChildrenByKey[item.Key]
		childNodes := make([]godeplugin.TreeNode, 0, len(children))
		if expanded && len(children) > 0 {
			for _, ch := range children {
				cid := "tr_child:" + item.Key + ":" + ch.Key
				childNodes = append(childNodes, godeplugin.TreeNode{
					ID:       cid,
					Title:    truncateRunes(ch.Key+" "+ch.Summary, 52),
					Subtitle: truncateRunes(formatIssueMetaLine(ch), 56),
					Badge:    ch.Status,
					Tone:     jiraNativeTone(ch.StatusTone),
				})
				if strings.EqualFold(vm.ActiveKey, ch.Key) {
					selectedTreeID = cid
				}
			}
		}
		if strings.EqualFold(vm.ActiveKey, item.Key) && selectedTreeID == "" {
			selectedTreeID = nodeID
		}
		treeNodes = append(treeNodes, godeplugin.TreeNode{
			ID:         nodeID,
			Title:      truncateRunes(item.Key+" "+item.Summary, 54),
			Subtitle:   truncateRunes(formatIssueMetaLine(item), 56),
			Badge:      item.Status,
			Tone:       jiraNativeTone(item.StatusTone),
			Expandable: item.HasChildren || len(children) > 0,
			Expanded:   expanded,
			Children:   childNodes,
		})
	}

	leftChildren := []godeplugin.Node{
		{
			ID:    "sb_toolbar",
			Type:  "row",
			Props: godeplugin.NodeProps{Gap: 6},
			Children: []godeplugin.Node{
				{ID: "filter", Type: "select", Props: godeplugin.NodeProps{Label: "视图", Value: vm.FilterID, Options: filterOpts, Grow: 1}, Events: []string{"change"}},
				sidebarCountBadge(vm.Query, len(vm.Sidebar)),
			},
		},
		{
			ID:       "search_row",
			Type:     "row",
			Props:    godeplugin.NodeProps{Gap: 6},
			Children: searchRowChildren,
		},
	}
	if len(treeNodes) == 0 {
		leftChildren = append(leftChildren, godeplugin.Node{
			ID: "sb_empty", Type: "text", Props: godeplugin.NodeProps{Text: "当前视图暂无匹配工单。", Tone: "muted"},
		})
	} else {
		leftChildren = append(leftChildren, godeplugin.Node{
			ID:     "issue_tree",
			Type:   "tree",
			Props:  godeplugin.NodeProps{Tree: &godeplugin.TreeProps{Nodes: treeNodes, Selected: selectedTreeID}},
			Events: []string{"tree.select", "tree.activate", "tree.toggle"},
		})
	}
	leftPane := godeplugin.Node{
		ID:       "left_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 10, Gap: 8},
		Children: leftChildren,
	}

	// Right pane: unified top bar + banners + header card + detail tabs (overview / comments / worklog)
	rightChildren := make([]godeplugin.Node, 0, 18)
	toggleLabel := "☰ 列表"
	if vm.SidebarOpen {
		toggleLabel = "✕ 收起列表"
	}
	topBarChildren := []godeplugin.Node{
		{ID: "toggle_sidebar", Type: "button", Props: godeplugin.NodeProps{Text: toggleLabel}, Events: []string{"activate"}},
	}
	if len(vm.OpenTabs) > 0 && s.plugin.tabsCloseEnabled() {
		tabItems := make([]godeplugin.Option, 0, len(vm.OpenTabs))
		seenTab := make(map[string]bool, len(vm.OpenTabs))
		selectedTab := ""
		for _, tb := range vm.OpenTabs {
			key := strings.ToUpper(strings.TrimSpace(tb.Key))
			if key == "" || seenTab[key] || !godeplugin.ValidSurfaceID(key) {
				continue
			}
			seenTab[key] = true
			title := key
			if tb.Summary != "" {
				title = truncateRunes(key+" · "+tb.Summary, 24)
			}
			tabItems = append(tabItems, godeplugin.Option{ID: key, Title: title})
			if strings.EqualFold(key, vm.ActiveKey) {
				selectedTab = key
			}
		}
		if len(tabItems) > 0 {
			if selectedTab == "" {
				selectedTab = tabItems[0].ID
			}
			closable := len(tabItems) > 1
			tabEvents := []string{"select"}
			if closable {
				tabEvents = append(tabEvents, "tabs.close")
			}
			topBarChildren = append(topBarChildren, godeplugin.Node{
				ID:     "open_tabs",
				Type:   "tabs",
				Props:  godeplugin.NodeProps{Selected: selectedTab, Items: tabItems, Closable: closable, Grow: 1},
				Events: tabEvents,
			})
		} else {
			topBarChildren = append(topBarChildren, godeplugin.Node{
				ID:    "ws_topbar_spacer",
				Type:  "text",
				Props: godeplugin.NodeProps{Text: "", Grow: 1},
			})
		}
	} else {
		if len(vm.OpenTabs) > 0 {
			visibleTabs := vm.OpenTabs
			if len(visibleTabs) > 5 {
				start := len(visibleTabs) - 5
				activeIdx := -1
				for i, tb := range visibleTabs {
					if strings.EqualFold(tb.Key, vm.ActiveKey) {
						activeIdx = i
						break
					}
				}
				if activeIdx >= 0 && activeIdx < start {
					start = activeIdx
				}
				visibleTabs = visibleTabs[start : start+5]
			}
			seenTab := make(map[string]bool, len(visibleTabs))
			for _, tb := range visibleTabs {
				key := strings.ToUpper(strings.TrimSpace(tb.Key))
				if key == "" || seenTab[key] || !godeplugin.ValidSurfaceID("tab_open:"+key) {
					continue
				}
				seenTab[key] = true
				title := key
				if tb.Summary != "" {
					title = truncateRunes(key+" · "+tb.Summary, 24)
				}
				tone := ""
				if strings.EqualFold(key, vm.ActiveKey) {
					tone = "accent"
				}
				topBarChildren = append(topBarChildren, godeplugin.Node{
					ID:     "tab_open:" + key,
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: title, Tone: tone},
					Events: []string{"activate"},
				})
			}
			if len(vm.OpenTabs) > 1 {
				topBarChildren = append(topBarChildren, godeplugin.Node{
					ID:     "close_active_tab",
					Type:   "button",
					Props:  godeplugin.NodeProps{Text: "×", Tone: "muted"},
					Events: []string{"activate"},
				})
			}
		}
		topBarChildren = append(topBarChildren, godeplugin.Node{
			ID:    "ws_topbar_spacer",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: "", Grow: 1},
		})
	}
	if swrBadge := cacheStatusBadge(vm.CacheStatus); swrBadge != nil {
		topBarChildren = append(topBarChildren, *swrBadge)
	}
	topBarChildren = append(topBarChildren,
		godeplugin.Node{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "↻ 刷新"}, Events: []string{"activate"}},
	)
	if vm.ActiveIssue != nil && vm.ActiveIssue.ExternalURL != "" {
		topBarChildren = append(topBarChildren,
			godeplugin.Node{ID: "act_open_browser", Type: "button", Props: godeplugin.NodeProps{Text: "↗"}, Events: []string{"activate"}},
		)
	}
	rightChildren = append(rightChildren, godeplugin.Node{
		ID:       "ws_topbar",
		Type:     "row",
		Props:    godeplugin.NodeProps{Gap: 6},
		Children: topBarChildren,
	})
	if loadingNode := buildWorkspaceLoadingNode(vm.Loading, vm.LoadingLabel); loadingNode != nil {
		rightChildren = append(rightChildren, *loadingNode)
	}
	rightChildren = append(rightChildren, buildWorkspaceBannerNodes(vm.Error, vm.Notice, vm.NoticeTone)...)

	if iss := vm.ActiveIssue; iss == nil {
		if vm.Loading {
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "loading_detail_card",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "正在加载 Jira 工单…", Subtitle: "同步完成后将自动展示详情、子任务与评论"}},
			})
		} else {
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "empty_detail_card",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "选择一个 Jira 工单", Subtitle: "点击左侧树中的任意工单查看详情、子任务、评论与工时"}},
				Children: []godeplugin.Node{
					{ID: "empty_detail_hint", Type: "text", Props: godeplugin.NodeProps{Text: "支持展开父任务查看子任务，并在右侧直接流转状态、创建子任务、评论与登记工时。", Tone: "muted"}},
				},
			})
		}
	} else {
		sibDoneCount := 0
		for _, sib := range iss.Siblings {
			if sib.Done {
				sibDoneCount++
			}
		}
		if iss.Parent != nil {
			pLabel := "‹ " + iss.Parent.Key
			if iss.Parent.Summary != "" {
				pLabel += " · " + truncateRunes(iss.Parent.Summary, 48)
			}
			parentRowChildren := []godeplugin.Node{
				{ID: "open:" + iss.Parent.Key, Type: "button", Props: godeplugin.NodeProps{Text: pLabel}, Events: []string{"activate"}},
			}
			if len(iss.Siblings) > 0 {
				progTone := "muted"
				if sibDoneCount == len(iss.Siblings) {
					progTone = "success"
				} else if sibDoneCount > 0 {
					progTone = "accent"
				}
				parentRowChildren = append(parentRowChildren, godeplugin.Node{
					ID:    "parent_progress_badge",
					Type:  "badge",
					Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(fmt.Sprintf("已完成 %d/%d", sibDoneCount, len(iss.Siblings)), 64), Tone: progTone},
				})
			}
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:       "parent_bar",
				Type:     "row",
				Props:    godeplugin.NodeProps{Gap: 8},
				Children: parentRowChildren,
			})
		}

		// Slimmed header: concise subtitle metadata + single action row (status dropdown,
		// dynamic primary/secondary AI action, collapsible more row).
		metaParts := []string{iss.IssueType}
		if iss.Assignee != "" {
			metaParts = append(metaParts, "经办人 "+iss.Assignee)
		}
		if iss.Priority != "" {
			metaParts = append(metaParts, iss.Priority)
		}
		if iss.Remaining != "" {
			metaParts = append(metaParts, "余 "+iss.Remaining)
		}
		urgentDeadline := iss.Deadline != "" && (iss.DeadlineTone == "error" || iss.DeadlineTone == "warn")
		if iss.Deadline != "" && !urgentDeadline {
			metaParts = append(metaParts, iss.Deadline)
		}
		if iss.Sprint != "" {
			metaParts = append(metaParts, iss.Sprint)
		}
		if iss.Updated != "" {
			metaParts = append(metaParts, "更新 "+iss.Updated)
		}

		actionRowChildren := make([]godeplugin.Node, 0, 7)
		currentStatusLabel := cmp.Or(iss.Status, "未知")
		if d.delayedTransition != nil && strings.EqualFold(d.delayedTransition.IssueKey, iss.Key) {
			currentStatusLabel = d.delayedTransition.ToName + " (待提交)"
		}
		if len(iss.Transitions) > 0 {
			statusOpts := make([]godeplugin.Option, 0, len(iss.Transitions)+1)
			statusOpts = append(statusOpts, godeplugin.Option{
				ID:    wsTransitionCurrentID,
				Title: currentStatusLabel,
			})
			for i, tr := range iss.Transitions {
				if i >= 12 {
					break
				}
				statusOpts = append(statusOpts, godeplugin.Option{
					ID:    "tr:" + tr.ID,
					Title: formatTransitionOptionTitle(tr),
				})
			}
			actionRowChildren = append(actionRowChildren, godeplugin.Node{
				ID:   "status_select",
				Type: "select",
				Props: godeplugin.NodeProps{
					Value:    wsTransitionCurrentID,
					Options:  statusOpts,
					Disabled: vm.Mutating,
					Grow:     1,
				},
				Events: []string{"change"},
			})
		} else {
			actionRowChildren = append(actionRowChildren, godeplugin.Node{
				ID:    "badge_status",
				Type:  "badge",
				Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(currentStatusLabel, 64), Tone: cmp.Or(jiraNativeTone(iss.StatusTone), "accent")},
			})
		}

		if hasFormalDesignDoc(iss.LinkedDocs) {
			actionRowChildren = append(actionRowChildren,
				godeplugin.Node{ID: "act_run_task", Type: "button", Props: godeplugin.NodeProps{Text: "▶ 一键执行任务", Tone: "accent"}, Events: []string{"activate"}},
				godeplugin.Node{ID: "act_send_to_ai", Type: "button", Props: godeplugin.NodeProps{Text: "核对方案"}, Events: []string{"activate"}},
			)
		} else {
			actionRowChildren = append(actionRowChildren,
				godeplugin.Node{ID: "act_send_to_ai", Type: "button", Props: godeplugin.NodeProps{Text: "讨论方案", Tone: "accent"}, Events: []string{"activate"}},
				godeplugin.Node{ID: "act_run_task", Type: "button", Props: godeplugin.NodeProps{Text: "▶ 直接执行"}, Events: []string{"activate"}},
			)
		}

		moreLabel := "··· 更多"
		if d.moreActionsOpen {
			moreLabel = "收起更多"
		}
		actionRowChildren = append(actionRowChildren,
			godeplugin.Node{ID: "toggle_more_actions", Type: "button", Props: godeplugin.NodeProps{Text: moreLabel}, Events: []string{"activate"}},
		)
		if urgentDeadline {
			actionRowChildren = append(actionRowChildren, godeplugin.Node{
				ID:    "badge_deadline",
				Type:  "badge",
				Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(iss.Deadline, 64), Tone: jiraNativeTone(iss.DeadlineTone)},
			})
		}
		if len(iss.Transitions) > 0 {
			// Keep status_select compact instead of stretching across the entire card width.
			actionRowChildren = append(actionRowChildren, godeplugin.Node{
				ID:    "header_action_spacer",
				Type:  "text",
				Props: godeplugin.NodeProps{Text: "", Grow: 6},
			})
		}

		headerCardChildren := []godeplugin.Node{
			{ID: "action_row", Type: "row", Props: godeplugin.NodeProps{Gap: 6}, Children: actionRowChildren},
		}
		if d.moreActionsOpen {
			headerCardChildren = append(headerCardChildren, godeplugin.Node{
				ID:    "more_actions_row",
				Type:  "row",
				Props: godeplugin.NodeProps{Gap: 6},
				Children: []godeplugin.Node{
					{ID: "act_workload", Type: "button", Props: godeplugin.NodeProps{Text: "查看排期"}, Events: []string{"activate"}},
					{ID: "act_copy_branch", Type: "button", Props: godeplugin.NodeProps{Text: "复制分支名"}, Events: []string{"activate"}},
					{ID: "act_goto_worklog", Type: "button", Props: godeplugin.NodeProps{Text: "登记工时…"}, Events: []string{"activate"}},
					{ID: "act_goto_comment", Type: "button", Props: godeplugin.NodeProps{Text: "添加评论…"}, Events: []string{"activate"}},
				},
			})
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:       "issue_header",
			Type:     "card",
			Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: truncateUTF8Bytes(iss.Key+" · "+iss.Summary, 512), Subtitle: truncateUTF8Bytes(strings.Join(metaParts, " · "), 512)}},
			Children: headerCardChildren,
		})
		headerInsertIdx := len(rightChildren)
		renderedDelayedInline := false
		renderedPendingInline := false

		// Detail section switcher tabs
		overviewLabel := "详情"
		if iss.SubtaskTotal > 0 {
			overviewLabel = fmt.Sprintf("详情与子任务 (%d/%d)", iss.SubtaskDone, iss.SubtaskTotal)
		} else if len(iss.Siblings) > 0 {
			overviewLabel = fmt.Sprintf("详情与子任务 (%d/%d)", sibDoneCount, len(iss.Siblings))
		} else if !iss.IsSubtask {
			overviewLabel = "详情与子任务"
		}
		commentLabel := fmt.Sprintf("评论 (%d)", len(iss.Comments))
		worklogLabel := "工时"
		if iss.Remaining != "" {
			worklogLabel = "工时 (余 " + iss.Remaining + ")"
		} else if iss.Spent != "" {
			worklogLabel = "工时 (已记 " + iss.Spent + ")"
		}
		activeDetailTab := d.detailTab
		if activeDetailTab != "overview" && activeDetailTab != "comments" && activeDetailTab != "worklog" {
			activeDetailTab = "overview"
		}
		rightChildren = append(rightChildren, godeplugin.Node{
			ID:   "detail_tab",
			Type: "tabs",
			Props: godeplugin.NodeProps{
				Selected: activeDetailTab,
				Items: []godeplugin.Option{
					{ID: "overview", Title: overviewLabel},
					{ID: "comments", Title: commentLabel},
					{ID: "worklog", Title: worklogLabel},
				},
			},
			Events: []string{"select"},
		})

		switch activeDetailTab {
		case "comments":
			orderLabel := "排序：最新在前"
			if !d.commentsNewest {
				orderLabel = "排序：最早在前"
			}
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:    "comment_composer",
				Type:  "card",
				Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "添加评论"}},
				Children: []godeplugin.Node{
					{
						ID:    "comment_row",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 6},
						Children: []godeplugin.Node{
							{ID: "comment_input", Type: "input", Props: godeplugin.NodeProps{Value: d.commentDraft, Placeholder: "输入评论内容…", Grow: 1}, Events: []string{"change"}},
							{ID: "comment_submit", Type: "button", Props: godeplugin.NodeProps{Text: "发表评论", Disabled: vm.Mutating}, Events: []string{"activate"}},
						},
					},
				},
			})
			if len(iss.Comments) == 0 {
				rightChildren = append(rightChildren, godeplugin.Node{
					ID: "no_comments", Type: "text", Props: godeplugin.NodeProps{Text: "暂无评论。", Tone: "muted"},
				})
			} else {
				if len(iss.Comments) > 1 {
					rightChildren = append(rightChildren, godeplugin.Node{
						ID:    "comments_toolbar",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 6},
						Children: []godeplugin.Node{
							{ID: "comments_count", Type: "text", Props: godeplugin.NodeProps{Text: fmt.Sprintf("共 %d 条评论", len(iss.Comments)), Tone: "muted", Grow: 1}},
							{ID: "comments_order_toggle", Type: "button", Props: godeplugin.NodeProps{Text: orderLabel}, Events: []string{"activate"}},
						},
					})
				}
				orderedComments := orderWorkspaceComments(iss.Comments, d.commentsNewest)
				for i, cm := range orderedComments {
					if i >= 20 {
						break
					}
					body := strings.TrimSpace(cm.Body)
					if body == "" {
						body = "（空评论）"
					}
					rightChildren = append(rightChildren, godeplugin.Node{
						ID:    fmt.Sprintf("cm_card_%d", i),
						Type:  "card",
						Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: truncateUTF8Bytes(cmp.Or(cm.Author, "成员"), 512), Subtitle: truncateUTF8Bytes(cm.CreatedAt, 512)}},
						Children: []godeplugin.Node{
							{ID: fmt.Sprintf("cm_md_%d", i), Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: truncateRunes(body, 4000)}}},
						},
					})
				}
			}

		case "worklog":
			wlSummary := make([]godeplugin.Node, 0, 3)
			if iss.Estimate != "" {
				wlSummary = append(wlSummary, godeplugin.Node{ID: "wl_est", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("预估 "+iss.Estimate, 64), Tone: "muted"}})
			}
			if iss.Spent != "" {
				wlSummary = append(wlSummary, godeplugin.Node{ID: "wl_spent", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("已记 "+iss.Spent, 64), Tone: "accent"}})
			}
			if iss.Remaining != "" {
				wlSummary = append(wlSummary, godeplugin.Node{ID: "wl_rem", Type: "badge", Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("剩余 "+iss.Remaining, 64), Tone: "warning"}})
			}
			wlCardChildren := make([]godeplugin.Node, 0, 6)
			if len(wlSummary) > 0 {
				wlCardChildren = append(wlCardChildren, godeplugin.Node{ID: "wl_badges", Type: "row", Props: godeplugin.NodeProps{Gap: 6}, Children: wlSummary})
			}
			if iss.TimeProgress > 0 {
				val := float64(min(iss.TimeProgress, 100)) / 100.0
				wlCardChildren = append(wlCardChildren, godeplugin.Node{
					ID:    "wl_progress",
					Type:  "progress",
					Props: godeplugin.NodeProps{Progress: &godeplugin.ProgressProps{Value: &val, Label: fmt.Sprintf("工时消耗 %d%%", iss.TimeProgress)}},
				})
			}
			wlCardChildren = append(wlCardChildren,
				godeplugin.Node{
					ID:    "wl_presets",
					Type:  "row",
					Props: godeplugin.NodeProps{Gap: 6},
					Children: []godeplugin.Node{
						{ID: "wl_preset_label", Type: "badge", Props: godeplugin.NodeProps{Text: "快捷时长", Tone: "muted"}},
						{ID: "wl_preset:30m", Type: "button", Props: godeplugin.NodeProps{Text: "30m"}, Events: []string{"activate"}},
						{ID: "wl_preset:1h", Type: "button", Props: godeplugin.NodeProps{Text: "1h"}, Events: []string{"activate"}},
						{ID: "wl_preset:2h", Type: "button", Props: godeplugin.NodeProps{Text: "2h"}, Events: []string{"activate"}},
						{ID: "wl_preset:4h", Type: "button", Props: godeplugin.NodeProps{Text: "4h"}, Events: []string{"activate"}},
					},
				},
				godeplugin.Node{
					ID:    "wl_form",
					Type:  "row",
					Props: godeplugin.NodeProps{Gap: 6},
					Children: []godeplugin.Node{
						{ID: "worklog_time", Type: "input", Props: godeplugin.NodeProps{Value: cmp.Or(d.worklogTime, cmp.Or(iss.WorklogDefault, "1h")), Placeholder: "如 1h 30m"}, Events: []string{"change"}},
						{ID: "worklog_comment", Type: "input", Props: godeplugin.NodeProps{Value: d.worklogComment, Placeholder: "工作说明（可选）", Grow: 1}, Events: []string{"change"}},
						{ID: "worklog_submit", Type: "button", Props: godeplugin.NodeProps{Text: "登记工时", Disabled: vm.Mutating}, Events: []string{"activate"}},
					},
				},
			)
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:       "worklog_card",
				Type:     "card",
				Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "工时登记", Subtitle: iss.Key + " · 记录实际投入时间"}},
				Children: wlCardChildren,
			})

		default: // "overview"
			descText := strings.TrimSpace(iss.Description)
			if descText == "" {
				descText = "*暂无工单描述*"
			}
			descChildren := []godeplugin.Node{
				{ID: "issue_desc_md", Type: "markdown", Props: godeplugin.NodeProps{Markdown: &godeplugin.MarkdownProps{Text: truncateRunes(descText, 12000)}}},
			}
			if len(iss.Labels) > 0 {
				labelNodes := make([]godeplugin.Node, 0, min(len(iss.Labels), 6))
				for _, lbl := range iss.Labels {
					lbl = strings.TrimSpace(lbl)
					if lbl == "" {
						continue
					}
					if len(labelNodes) >= 6 {
						break
					}
					labelNodes = append(labelNodes, godeplugin.Node{
						ID:    fmt.Sprintf("issue_lbl_%d", len(labelNodes)),
						Type:  "badge",
						Props: godeplugin.NodeProps{Text: truncateUTF8Bytes("#"+lbl, 64), Tone: "muted"},
					})
				}
				if len(labelNodes) > 0 {
					descChildren = append(descChildren, godeplugin.Node{
						ID:       "labels_row",
						Type:     "row",
						Props:    godeplugin.NodeProps{Gap: 6},
						Children: labelNodes,
					})
				}
			}
			if len(iss.LinkedDocs) > 0 {
				descChildren = append(descChildren, godeplugin.Node{
					ID:    "linked_docs_div",
					Type:  "divider",
					Props: godeplugin.NodeProps{Divider: &godeplugin.DividerProps{Direction: "horizontal"}},
				})
				visibleLimit := len(iss.LinkedDocs)
				if !d.showAllDocs && visibleLimit > 2 {
					visibleLimit = 2
				}
				if visibleLimit > 8 {
					visibleLimit = 8
				}
				for i, doc := range iss.LinkedDocs[:visibleLimit] {
					tagText := "关联 Confluence"
					tagTone := "muted"
					switch {
					case doc.Kind == "design" && doc.Source == "search":
						tagText = "技术方案 · 自动匹配"
						tagTone = "accent"
					case doc.Kind == "design" && doc.Source == "parent_remote":
						tagText = "技术方案 · 父单"
						tagTone = "accent"
					case doc.Kind == "design":
						tagText = "技术方案"
						tagTone = "accent"
					case doc.Source == "parent_remote":
						tagText = "父单 Confluence"
						tagTone = "muted"
					}
					descChildren = append(descChildren, godeplugin.Node{
						ID:    fmt.Sprintf("linked_doc_row_%d", i),
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 8},
						Children: []godeplugin.Node{
							{ID: fmt.Sprintf("linked_doc_tag_%d", i), Type: "badge", Props: godeplugin.NodeProps{Text: tagText, Tone: tagTone}},
							{ID: fmt.Sprintf("linked_doc_title_%d", i), Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(doc.Title, 90), Grow: 1}},
							{ID: "open_doc:" + doc.PageID, Type: "button", Props: godeplugin.NodeProps{Text: "打开文档 ↗", Tone: "accent"}, Events: []string{"activate"}},
						},
					})
				}
				maxDocs := min(len(iss.LinkedDocs), 8)
				if maxDocs > 2 {
					toggleText := fmt.Sprintf("展开其余 %d 篇关联文档", maxDocs-2)
					if len(iss.LinkedDocs) > maxDocs {
						toggleText = fmt.Sprintf("展开其余 %d 篇关联文档（共 %d 篇）", maxDocs-2, len(iss.LinkedDocs))
					}
					if d.showAllDocs {
						toggleText = "收起关联文档"
					}
					descChildren = append(descChildren, godeplugin.Node{
						ID:     "toggle_all_docs",
						Type:   "button",
						Props:  godeplugin.NodeProps{Text: toggleText},
						Events: []string{"activate"},
					})
				}
			}
			rightChildren = append(rightChildren, godeplugin.Node{
				ID:       "desc_card",
				Type:     "card",
				Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "描述"}},
				Children: descChildren,
			})

			hasChildrenCard := len(iss.Children) > 0 || !iss.IsSubtask
			if hasChildrenCard {
				heading := cmp.Or(iss.ChildrenHeading, "子任务")
				subCardChildren := make([]godeplugin.Node, 0, 5)
				if iss.SubtaskTotal > 0 {
					ratio := float64(iss.SubtaskDone) / float64(iss.SubtaskTotal)
					subCardChildren = append(subCardChildren, godeplugin.Node{
						ID:    "subtask_progress",
						Type:  "progress",
						Props: godeplugin.NodeProps{Progress: &godeplugin.ProgressProps{Value: &ratio, Label: fmt.Sprintf("%s完成进度 %d/%d", heading, iss.SubtaskDone, iss.SubtaskTotal)}},
					})
				}
				if len(iss.Children) > 0 {
					filteredKids, totalKids, openKids, mineKids := filterWorkspaceChildren(iss.Children, d.childFilter, vm.Me.AccountID)
					subCardChildren = append(subCardChildren, buildChildrenFilterTabs(d.childFilter, totalKids, openKids, mineKids))
					if len(filteredKids) == 0 {
						subCardChildren = append(subCardChildren, godeplugin.Node{
							ID: "children_filter_empty", Type: "text", Props: godeplugin.NodeProps{Text: "当前筛选条件下暂无子任务。", Tone: "muted"},
						})
					} else {
						var childDelayed *wsDelayedTransition
						if !renderedDelayedInline {
							childDelayed = d.delayedTransition
						}
						var childPending *wsPendingTransition
						if !renderedPendingInline {
							childPending = d.pendingTransition
						}
						kidNodes, didDelayed, didPending := buildSubIssueActionRows("kid", filteredKids, iss.Key, childDelayed, childPending, d.rowTransition, vm.Mutating)
						renderedDelayedInline = renderedDelayedInline || didDelayed
						renderedPendingInline = renderedPendingInline || didPending
						subCardChildren = append(subCardChildren, kidNodes...)
					}
				} else {
					subCardChildren = append(subCardChildren, godeplugin.Node{
						ID: "children_empty", Type: "text", Props: godeplugin.NodeProps{Text: "暂无子任务，可在下方快速创建。", Tone: "muted"},
					})
				}
				createBtnLabel := "创建子任务"
				if iss.IsEpic {
					createBtnLabel = "创建子工单"
				}
				subCardChildren = append(subCardChildren,
					godeplugin.Node{ID: "sub_div", Type: "divider", Props: godeplugin.NodeProps{Divider: &godeplugin.DividerProps{Direction: "horizontal"}}},
					godeplugin.Node{
						ID:    "create_child_row",
						Type:  "row",
						Props: godeplugin.NodeProps{Gap: 6},
						Children: []godeplugin.Node{
							{ID: "new_child_summary", Type: "input", Props: godeplugin.NodeProps{Value: d.newChildSummary, Placeholder: "输入新子任务标题…", Grow: 1}, Events: []string{"change"}},
							{ID: "new_child_assign_me", Type: "toggle", Props: godeplugin.NodeProps{Label: "指派给我", Value: d.newChildAssignMe}, Events: []string{"change"}},
							{ID: "create_child_submit", Type: "button", Props: godeplugin.NodeProps{Text: createBtnLabel, Disabled: vm.Mutating}, Events: []string{"activate"}},
						},
					},
				)
				rightChildren = append(rightChildren, godeplugin.Node{
					ID:       "children_card",
					Type:     "card",
					Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: heading}},
					Children: subCardChildren,
				})
			}

			if len(iss.Siblings) > 1 || (!hasChildrenCard && iss.Parent != nil && iss.Parent.Key != "") {
				sibCardChildren := make([]godeplugin.Node, 0, 5)
				displaySibs := iss.Siblings
				if !hasChildrenCard {
					filteredSibs, totalSibs, openSibs, mineSibs := filterWorkspaceChildren(iss.Siblings, d.childFilter, vm.Me.AccountID)
					displaySibs = filteredSibs
					sibCardChildren = append(sibCardChildren, buildChildrenFilterTabs(d.childFilter, totalSibs, openSibs, mineSibs))
				}
				if len(displaySibs) == 0 {
					sibCardChildren = append(sibCardChildren, godeplugin.Node{
						ID: "siblings_filter_empty", Type: "text", Props: godeplugin.NodeProps{Text: "当前筛选条件下暂无同级子任务。", Tone: "muted"},
					})
				} else {
					var sibDelayed *wsDelayedTransition
					if !renderedDelayedInline {
						sibDelayed = d.delayedTransition
					}
					var sibPending *wsPendingTransition
					if !renderedPendingInline {
						sibPending = d.pendingTransition
					}
					sibNodes, didDelayed, didPending := buildSubIssueActionRows("sib", displaySibs, iss.Key, sibDelayed, sibPending, d.rowTransition, vm.Mutating)
					renderedDelayedInline = renderedDelayedInline || didDelayed
					renderedPendingInline = renderedPendingInline || didPending
					sibCardChildren = append(sibCardChildren, sibNodes...)
				}
				if !hasChildrenCard && iss.Parent != nil && iss.Parent.Key != "" {
					sibCardChildren = append(sibCardChildren,
						godeplugin.Node{ID: "sub_div", Type: "divider", Props: godeplugin.NodeProps{Divider: &godeplugin.DividerProps{Direction: "horizontal"}}},
						godeplugin.Node{
							ID:    "create_child_row",
							Type:  "row",
							Props: godeplugin.NodeProps{Gap: 6},
							Children: []godeplugin.Node{
								{ID: "new_child_summary", Type: "input", Props: godeplugin.NodeProps{Value: d.newChildSummary, Placeholder: "输入新子任务标题…", Grow: 1}, Events: []string{"change"}},
								{ID: "new_child_assign_me", Type: "toggle", Props: godeplugin.NodeProps{Label: "指派给我", Value: d.newChildAssignMe}, Events: []string{"change"}},
								{ID: "create_child_submit", Type: "button", Props: godeplugin.NodeProps{Text: "+ 新建子任务", Disabled: vm.Mutating}, Events: []string{"activate"}},
							},
						},
					)
				}
				rightChildren = append(rightChildren, godeplugin.Node{
					ID:       "siblings_card",
					Type:     "card",
					Props:    godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: fmt.Sprintf("同级子任务 (%d)", len(iss.Siblings))}},
					Children: sibCardChildren,
				})
			}
		}

		// Render active-issue (or fallback) delayed undo bar and required-field form right below issue_header.
		var headerOverlays []godeplugin.Node
		if d.delayedTransition != nil && !renderedDelayedInline {
			headerOverlays = append(headerOverlays, renderDelayedTransitionBar(d.delayedTransition, vm.Mutating))
		}
		if d.pendingTransition != nil && !renderedPendingInline {
			headerOverlays = append(headerOverlays, renderInlineTransitionCardBusy(d.pendingTransition, vm.Mutating))
		}
		if len(headerOverlays) > 0 {
			rightChildren = slices.Insert(rightChildren, headerInsertIdx, headerOverlays...)
		}
	}

	if !vm.SidebarOpen {
		return &godeplugin.Node{
			ID:       "workspace",
			Type:     "column",
			Props:    godeplugin.NodeProps{Padding: 14, Gap: 10},
			Children: rightChildren,
		}
	}

	rightPane := godeplugin.Node{
		ID:       "right_pane",
		Type:     "column",
		Props:    godeplugin.NodeProps{Padding: 12, Gap: 10},
		Children: rightChildren,
	}

	return &godeplugin.Node{
		ID:       "workspace",
		Type:     "split",
		Props:    godeplugin.NodeProps{Split: &godeplugin.SplitProps{Direction: "horizontal", Ratio: 0.30, MinFirst: 240, MinSecond: 360}},
		Children: []godeplugin.Node{leftPane, rightPane},
	}
}

func (s *jiraWorkspaceSession) nativeView(vm wsViewModel) *godeplugin.Node {
	var children []godeplugin.Node
	if !vm.Configured {
		children = append(children, godeplugin.Node{
			ID: "unconfigured", Type: "text",
			Props: godeplugin.NodeProps{Text: "尚未登录 Atlassian Cloud，请先在 Atlassian 侧边栏或插件设置完成登录。", Tone: "warning"},
		})
		return &godeplugin.Node{ID: "workspace", Type: "column", Props: godeplugin.NodeProps{Padding: 12, Gap: 10}, Children: children}
	}

	opts := make([]godeplugin.Option, 0, len(vm.Filters))
	for _, f := range vm.Filters {
		opts = append(opts, godeplugin.Option{ID: f.ID, Title: f.Label})
	}
	children = append(children, godeplugin.Node{
		ID: "toolbar", Type: "row", Props: godeplugin.NodeProps{Gap: 8},
		Children: []godeplugin.Node{
			{ID: "filter", Type: "select", Props: godeplugin.NodeProps{Label: "视图", Value: vm.FilterID, Options: opts}, Events: []string{"change"}},
			{ID: "refresh", Type: "button", Props: godeplugin.NodeProps{Text: "刷新"}, Events: []string{"activate"}},
		},
	})
	if vm.Error != "" {
		children = append(children, godeplugin.Node{ID: "err", Type: "text", Props: godeplugin.NodeProps{Text: vm.Error, Tone: "error"}})
	}
	if vm.Notice != "" {
		children = append(children, godeplugin.Node{ID: "notice", Type: "text", Props: godeplugin.NodeProps{Text: vm.Notice, Tone: "accent"}})
	}

	if iss := vm.ActiveIssue; iss != nil {
		if iss.Parent != nil {
			pLabel := "↑ 返回父任务：" + iss.Parent.Key
			if iss.Parent.Summary != "" {
				pLabel += " " + iss.Parent.Summary
			}
			children = append(children, godeplugin.Node{
				ID: "open:" + iss.Parent.Key, Type: "button",
				Props: godeplugin.NodeProps{Text: pLabel}, Events: []string{"activate"},
			})
		}
		children = append(children,
			godeplugin.Node{ID: "title", Type: "text", Props: godeplugin.NodeProps{Text: fmt.Sprintf("%s %s [%s]", iss.Key, iss.Summary, iss.Status), Tone: "accent"}},
			godeplugin.Node{ID: "desc", Type: "text", Props: godeplugin.NodeProps{Text: truncateRunes(iss.Description, 1200)}},
		)
		if len(iss.Children) > 0 {
			heading := cmp.Or(iss.ChildrenHeading, "子任务")
			children = append(children, godeplugin.Node{
				ID: "kids_heading", Type: "text",
				Props: godeplugin.NodeProps{Text: fmt.Sprintf("%s（%d/%d 已完成）", heading, iss.SubtaskDone, iss.SubtaskTotal), Tone: "accent"},
			})
			for i, ch := range iss.Children {
				label := fmt.Sprintf("%s %s [%s]", ch.Key, ch.Summary, ch.Status)
				if ch.Assignee != "" {
					label += " · " + ch.Assignee
				}
				children = append(children, godeplugin.Node{
					ID: fmt.Sprintf("kid:%d:%s", i, ch.Key), Type: "button",
					Props: godeplugin.NodeProps{Text: label}, Events: []string{"activate"},
				})
			}
		}
		if len(iss.Siblings) > 0 {
			children = append(children, godeplugin.Node{
				ID: "sibs_heading", Type: "text",
				Props: godeplugin.NodeProps{Text: fmt.Sprintf("同级子任务（%d）", len(iss.Siblings)), Tone: "muted"},
			})
			for i, sib := range iss.Siblings {
				if strings.EqualFold(sib.Key, iss.Key) {
					continue
				}
				children = append(children, godeplugin.Node{
					ID: fmt.Sprintf("sib:%d:%s", i, sib.Key), Type: "button",
					Props: godeplugin.NodeProps{Text: fmt.Sprintf("%s %s [%s]", sib.Key, sib.Summary, sib.Status)}, Events: []string{"activate"},
				})
			}
		}
	}

	if len(vm.Sidebar) > 0 {
		children = append(children, godeplugin.Node{
			ID: "list_heading", Type: "text",
			Props: godeplugin.NodeProps{Text: fmt.Sprintf("工单列表（%d）", len(vm.Sidebar)), Tone: "muted"},
		})
		for i, item := range vm.Sidebar {
			if i >= 20 {
				break
			}
			label := fmt.Sprintf("%s %s [%s]", item.Key, item.Summary, item.Status)
			if item.SubtaskTotal > 0 {
				label += fmt.Sprintf(" · %d/%d", item.SubtaskDone, item.SubtaskTotal)
			}
			children = append(children, godeplugin.Node{
				ID: fmt.Sprintf("sb:%d:%s", i, item.Key), Type: "button",
				Props: godeplugin.NodeProps{Text: label}, Events: []string{"activate"},
			})
		}
	}

	return &godeplugin.Node{ID: "workspace", Type: "column", Props: godeplugin.NodeProps{Padding: 12, Gap: 10}, Children: children}
}

func (s *jiraWorkspaceSession) Event(ctx context.Context, req godeplugin.EventRequest) (godeplugin.EventResult, error) {
	needsRefresh := true
	var effects []godeplugin.Effect
	if s.renderer == "webview" {
		if req.Type != "message" {
			return godeplugin.EventResult{}, &godeplugin.RPCError{Code: godeplugin.CodeValidation, Message: "不支持的页面事件"}
		}
		var msg wsMessage
		if err := json.Unmarshal(req.Payload, &msg); err != nil {
			return godeplugin.EventResult{}, &godeplugin.RPCError{Code: godeplugin.CodeValidation, Message: "无效的页面消息"}
		}
		s.handleWebMessage(ctx, msg)
	} else {
		needsRefresh, effects = s.handleNativeEvent(ctx, req)
	}

	var effList *godeplugin.EffectList
	if len(effects) > 0 {
		el := godeplugin.EffectList(effects)
		effList = &el
	}

	s.mu.Lock()
	if s.viewVersions == nil {
		s.viewVersions = map[string]uint64{}
	}
	if s.viewDirty == nil {
		s.viewDirty = map[string]bool{}
	}
	ver := s.viewVersions[req.ViewID]
	if ver == 0 {
		ver = 1
	}
	if !needsRefresh {
		s.mu.Unlock()
		return godeplugin.EventResult{
			State:       godeplugin.State{StateID: "panel"},
			Effects:     effList,
			OpID:        req.OpID,
			Refresh:     "none",
			ViewVersion: ver,
		}, nil
	}
	ver++
	s.viewVersions[req.ViewID] = ver
	delete(s.viewDirty, req.ViewID)
	for vid := range s.viewVersions {
		if vid != req.ViewID {
			s.viewDirty[vid] = true
		}
	}
	s.mu.Unlock()
	return godeplugin.EventResult{
		State:       godeplugin.State{StateID: "panel"},
		Effects:     effList,
		OpID:        req.OpID,
		Refresh:     "view",
		ViewVersion: ver,
	}, nil
}

func (s *jiraWorkspaceSession) dispatchHostAction(id, actionID, payload, docURI string) (bool, []godeplugin.Effect) {
	if !s.plugin.actionEnabled() {
		s.setNotice("请升级 Gode 至最新版以在工作台直接执行此操作（当前可在左侧栏右键菜单触发）", "accent")
		return true, nil
	}
	return false, []godeplugin.Effect{{
		ID:          id,
		Type:        "plugin.action",
		ActionID:    actionID,
		Payload:     payload,
		DocumentURI: docURI,
	}}
}

// handleNativeEvent handles a native surface event and returns true when the
// host should rebuild the view tree, or false for pure local draft edits so
// typing never triggers redundant view round-trips or interrupts IME input.
func (s *jiraWorkspaceSession) handleNativeEvent(ctx context.Context, req godeplugin.EventRequest) (bool, []godeplugin.Effect) {
	var strVal struct {
		Value string `json:"value"`
	}
	var idVal struct {
		ID string `json:"id"`
	}
	var boolVal struct {
		Value bool `json:"value"`
	}

	switch {
	case req.NodeID == "toggle_sidebar" && req.Type == "activate":
		s.mu.Lock()
		s.sidebarOpen = !s.sidebarOpen
		needSidebar := s.sidebarOpen && len(s.sidebar) == 0
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if needSidebar {
			sbSeq := s.nextSidebarSeq()
			s.runAsyncOrSync(ctx, "正在加载工单列表…", false, false, func(runCtx context.Context, _ uint64) {
				_ = s.reloadSidebarForSeq(runCtx, sbSeq, false)
			})
		}
		return true, nil

	case req.NodeID == "toggle_more_actions" && req.Type == "activate":
		s.mu.Lock()
		s.moreActionsOpen = !s.moreActionsOpen
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "act_goto_worklog" && req.Type == "activate":
		s.mu.Lock()
		s.detailTab = "worklog"
		s.moreActionsOpen = false
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "act_goto_comment" && req.Type == "activate":
		s.mu.Lock()
		s.detailTab = "comments"
		s.moreActionsOpen = false
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "status_select" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			val := strings.TrimSpace(strVal.Value)
			if val == "" || val == wsTransitionCurrentID {
				return false, nil
			}
			tid := strings.TrimPrefix(val, "tr:")
			s.mu.Lock()
			key := s.activeKey
			var matched wsTransitionOption
			found := false
			if s.activeIssue != nil {
				for _, opt := range s.activeIssue.Transitions {
					if opt.ID == tid {
						matched = opt
						found = true
						break
					}
				}
			}
			s.mu.Unlock()
			if key == "" || tid == "" {
				return false, nil
			}
			if !found {
				matched = wsTransitionOption{ID: tid, Name: tid, ToName: tid}
			}
			s.scheduleDelayedTransition(ctx, key, matched)
			return true, nil
		}
		return false, nil

	case req.NodeID == "tr_undo" && req.Type == "activate":
		s.cancelDelayedTransition()
		return true, nil

	case req.NodeID == "tr_commit_now" && req.Type == "activate":
		s.commitDelayedTransitionNow(ctx)
		return true, nil

	case (req.NodeID == "row_tr_close" || req.NodeID == "kid_tr_close" || req.NodeID == "sib_tr_close") && req.Type == "activate":
		s.mu.Lock()
		s.rowTransition = nil
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case (strings.HasPrefix(req.NodeID, "kid_tr_pick:") || strings.HasPrefix(req.NodeID, "sib_tr_pick:")) && req.Type == "activate":
		_, key, _ := strings.Cut(req.NodeID, ":")
		s.openRowTransitionPicker(ctx, key)
		return true, nil

	case (strings.HasPrefix(req.NodeID, "kid_tr:") || strings.HasPrefix(req.NodeID, "sib_tr:")) && req.Type == "activate":
		parts := strings.SplitN(req.NodeID, ":", 3)
		if len(parts) == 3 {
			key := strings.ToUpper(strings.TrimSpace(parts[1]))
			tid := strings.TrimSpace(parts[2])
			var matched wsTransitionOption
			found := false
			s.mu.Lock()
			if s.rowTransition != nil && strings.EqualFold(s.rowTransition.IssueKey, key) {
				for _, opt := range s.rowTransition.Options {
					if opt.ID == tid {
						matched = opt
						found = true
						break
					}
				}
			}
			s.rowTransition = nil
			s.markViewsDirtyLocked()
			s.mu.Unlock()
			if !found {
				matched = wsTransitionOption{ID: tid, Name: tid, ToName: tid}
			}
			s.scheduleDelayedTransition(ctx, key, matched)
			return true, nil
		}
		return false, nil

	case req.NodeID == "act_run_task" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		s.mu.Unlock()
		if key == "" {
			return false, nil
		}
		return s.dispatchHostAction("act_run_task", "run_task", key, pluginRoot+"jira/"+key)

	case req.NodeID == "act_send_to_ai" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		s.mu.Unlock()
		if key == "" {
			return false, nil
		}
		return s.dispatchHostAction("act_send_to_ai", "send_to_ai", key, pluginRoot+"jira/"+key)

	case req.NodeID == "act_workload" && req.Type == "activate":
		return s.dispatchHostAction("act_workload", "atlassian.workload", "", "")

	case req.NodeID == "act_copy_branch" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		summary := ""
		if s.activeIssue != nil {
			summary = s.activeIssue.Summary
		}
		s.mu.Unlock()
		if key == "" {
			return false, nil
		}
		return s.dispatchHostAction("act_copy_branch", "copy_branch", key+"|"+summary, pluginRoot+"jira/"+key)

	case req.NodeID == "act_open_browser" && req.Type == "activate":
		s.mu.Lock()
		extURL := ""
		if s.activeIssue != nil {
			extURL = s.activeIssue.ExternalURL
		}
		s.mu.Unlock()
		if extURL == "" {
			return false, nil
		}
		return s.dispatchHostAction("act_open_browser", "open_browser", extURL, "")

	case strings.HasPrefix(req.NodeID, "open_doc:") && req.Type == "activate":
		pageID := strings.TrimSpace(strings.TrimPrefix(req.NodeID, "open_doc:"))
		if !validWikiID(pageID) {
			return false, nil
		}
		return s.dispatchHostAction("open_doc", "open_confluence_doc", pageID, pluginRoot+"confluence/"+pageID)

	case req.NodeID == "toggle_all_docs" && req.Type == "activate":
		s.mu.Lock()
		s.showAllDocs = !s.showAllDocs
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "refresh" && req.Type == "activate":
		s.handleWebMessage(ctx, wsMessage{Op: "refresh"})
		return true, nil

	case req.NodeID == "dismiss_err" && req.Type == "activate":
		s.mu.Lock()
		s.errMsg = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "dismiss_notice" && req.Type == "activate":
		s.mu.Lock()
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "filter" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.handleWebMessage(ctx, wsMessage{Op: "set_filter", FilterID: strVal.Value})
			return true, nil
		}
		return false, nil

	case req.NodeID == "search_input" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.mu.Lock()
			s.searchDraft = strVal.Value
			s.mu.Unlock()
		}
		return false, nil

	case req.NodeID == "search_submit" && req.Type == "activate":
		s.mu.Lock()
		q := s.searchDraft
		s.mu.Unlock()
		s.handleWebMessage(ctx, wsMessage{Op: "search", Query: q})
		return true, nil

	case req.NodeID == "search_clear" && req.Type == "activate":
		s.mu.Lock()
		s.searchDraft = ""
		s.mu.Unlock()
		s.handleWebMessage(ctx, wsMessage{Op: "search", Query: ""})
		return true, nil

	case req.NodeID == "issue_tree" && (req.Type == "tree.select" || req.Type == "tree.activate" || req.Type == "tree.toggle"):
		if json.Unmarshal(req.Payload, &idVal) == nil {
			parts := strings.Split(idVal.ID, ":")
			key := strings.ToUpper(parts[len(parts)-1])
			if jiraKeyExactRe.MatchString(key) {
				if req.Type == "tree.toggle" {
					s.handleWebMessage(ctx, wsMessage{Op: "toggle_expand", Key: key})
					return true, nil
				}
				if s.isAlreadyActive(key) {
					return false, nil
				}
				s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
				return true, nil
			}
		}
		return false, nil

	case (req.NodeID == "children_list" || req.NodeID == "siblings_list") && (req.Type == "list.select" || req.Type == "list.activate"):
		if json.Unmarshal(req.Payload, &idVal) == nil {
			parts := strings.Split(idVal.ID, ":")
			key := strings.ToUpper(parts[len(parts)-1])
			if jiraKeyExactRe.MatchString(key) {
				if s.isAlreadyActive(key) {
					return false, nil
				}
				s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "children_filter" && req.Type == "select":
		if json.Unmarshal(req.Payload, &idVal) == nil {
			switch idVal.ID {
			case "all", "open", "mine":
				s.mu.Lock()
				s.childFilter = idVal.ID
				s.notice = ""
				s.markViewsDirtyLocked()
				s.mu.Unlock()
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "comments_order_toggle" && req.Type == "activate":
		s.mu.Lock()
		s.commentsNewest = !s.commentsNewest
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case strings.HasPrefix(req.NodeID, "tab_open:") && req.Type == "activate":
		if rawKey, ok := strings.CutPrefix(req.NodeID, "tab_open:"); ok {
			key := strings.ToUpper(strings.TrimSpace(rawKey))
			if jiraKeyExactRe.MatchString(key) {
				if s.isAlreadyActive(key) {
					return false, nil
				}
				s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
				return true, nil
			}
		}
		return false, nil

	case strings.HasPrefix(req.NodeID, "tab_close:") && req.Type == "activate":
		if rawKey, ok := strings.CutPrefix(req.NodeID, "tab_close:"); ok {
			key := strings.ToUpper(strings.TrimSpace(rawKey))
			if jiraKeyExactRe.MatchString(key) {
				s.handleWebMessage(ctx, wsMessage{Op: "close_tab", Key: key})
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "open_tabs" && req.Type == "select":
		if json.Unmarshal(req.Payload, &idVal) == nil {
			key := strings.ToUpper(strings.TrimSpace(idVal.ID))
			if jiraKeyExactRe.MatchString(key) {
				if s.isAlreadyActive(key) {
					return false, nil
				}
				s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "open_tabs" && req.Type == "tabs.close":
		if json.Unmarshal(req.Payload, &idVal) == nil {
			key := strings.ToUpper(strings.TrimSpace(idVal.ID))
			if jiraKeyExactRe.MatchString(key) {
				s.handleWebMessage(ctx, wsMessage{Op: "close_tab", Key: key})
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "close_active_tab" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		s.mu.Unlock()
		if key != "" {
			s.handleWebMessage(ctx, wsMessage{Op: "close_tab", Key: key})
			return true, nil
		}
		return false, nil

	case req.NodeID == "detail_tab" && req.Type == "select":
		if json.Unmarshal(req.Payload, &idVal) == nil {
			switch idVal.ID {
			case "overview", "comments", "worklog":
				s.mu.Lock()
				s.detailTab = idVal.ID
				s.notice = ""
				s.markViewsDirtyLocked()
				s.mu.Unlock()
				return true, nil
			}
		}
		return false, nil

	case req.NodeID == "new_child_summary" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.mu.Lock()
			s.newChildSummary = strVal.Value
			s.mu.Unlock()
		}
		return false, nil

	case req.NodeID == "new_child_assign_me" && req.Type == "change":
		if json.Unmarshal(req.Payload, &boolVal) == nil {
			s.mu.Lock()
			s.newChildAssignMe = boolVal.Value
			s.mu.Unlock()
			return true, nil
		}
		return false, nil

	case req.NodeID == "create_child_submit" && req.Type == "activate":
		s.mu.Lock()
		parentKey := s.activeKey
		if s.activeIssue != nil && s.activeIssue.IsSubtask && len(s.activeIssue.Children) == 0 && s.activeIssue.Parent != nil && s.activeIssue.Parent.Key != "" {
			parentKey = s.activeIssue.Parent.Key
		}
		summary := strings.TrimSpace(s.newChildSummary)
		assignMe := s.newChildAssignMe
		s.mu.Unlock()
		if summary == "" {
			s.setError("请输入子任务标题")
			return true, nil
		}
		s.handleWebMessage(ctx, wsMessage{Op: "create_child", Key: parentKey, Summary: summary, AssignMe: assignMe})
		return true, nil

	case req.NodeID == "comment_input" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.mu.Lock()
			s.commentDraft = strVal.Value
			s.mu.Unlock()
		}
		return false, nil

	case req.NodeID == "comment_submit" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		body := strings.TrimSpace(s.commentDraft)
		s.mu.Unlock()
		s.handleWebMessage(ctx, wsMessage{Op: "add_comment", Key: key, Comment: body})
		return true, nil

	case req.NodeID == "worklog_time" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.mu.Lock()
			s.worklogTime = strVal.Value
			s.mu.Unlock()
		}
		return false, nil

	case req.NodeID == "worklog_comment" && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			s.mu.Lock()
			s.worklogComment = strVal.Value
			s.mu.Unlock()
		}
		return false, nil

	case strings.HasPrefix(req.NodeID, "wl_preset:") && req.Type == "activate":
		s.mu.Lock()
		s.worklogTime = strings.TrimPrefix(req.NodeID, "wl_preset:")
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil

	case req.NodeID == "worklog_submit" && req.Type == "activate":
		s.mu.Lock()
		key := s.activeKey
		spent := strings.TrimSpace(s.worklogTime)
		if spent == "" && s.activeIssue != nil {
			spent = cmp.Or(s.activeIssue.WorklogDefault, "1h")
		}
		comment := strings.TrimSpace(s.worklogComment)
		s.mu.Unlock()
		s.handleWebMessage(ctx, wsMessage{Op: "log_time", Key: key, TimeSpent: spent, Comment: comment})
		return true, nil

	case strings.HasPrefix(req.NodeID, "tr_field:") && req.Type == "change":
		if json.Unmarshal(req.Payload, &strVal) == nil {
			fieldKey := strings.TrimPrefix(req.NodeID, "tr_field:")
			return s.setPendingTransitionField(fieldKey, strVal.Value), nil
		}
		return false, nil

	case req.NodeID == "tr_confirm" && req.Type == "activate":
		s.handleWebMessage(ctx, wsMessage{Op: "transition_confirm"})
		return true, nil

	case req.NodeID == "tr_cancel" && req.Type == "activate":
		s.cancelPendingTransition()
		return true, nil

	case strings.HasPrefix(req.NodeID, "tr:") && req.Type == "activate":
		tid := strings.TrimPrefix(req.NodeID, "tr:")
		s.mu.Lock()
		key := s.activeKey
		s.mu.Unlock()
		s.handleWebMessage(ctx, wsMessage{Op: "transition", Key: key, TransitionID: tid})
		return true, nil

	case req.Type == "activate":
		// open:<KEY>, kid:<idx>:<KEY>, sib:<idx>:<KEY>, sb:<idx>:<KEY>
		parts := strings.Split(req.NodeID, ":")
		key := strings.ToUpper(parts[len(parts)-1])
		if jiraKeyExactRe.MatchString(key) {
			if s.isAlreadyActive(key) {
				return false, nil
			}
			s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
			return true, nil
		}
	}
	return false, nil
}

func (s *jiraWorkspaceSession) isAlreadyActive(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.loading && s.activeIssue != nil && !s.activeIssue.Partial && strings.EqualFold(s.activeKey, key)
}

func (s *jiraWorkspaceSession) handleWebMessage(ctx context.Context, msg wsMessage) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.setError("请先在 Atlassian 侧边栏或插件设置中完成登录")
		return
	}

	switch msg.Op {
	case "select_issue":
		s.selectIssueWithSWR(ctx, msg.Key, false, false)

	case "close_tab":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		var nextKey string
		s.mu.Lock()
		if len(s.openTabs) > 1 {
			idx := slices.Index(s.openTabs, key)
			if idx >= 0 {
				s.openTabs = slices.Delete(s.openTabs, idx, idx+1)
				if s.activeKey == key {
					nextIdx := min(idx, len(s.openTabs)-1)
					nextKey = s.openTabs[nextIdx]
				}
			}
		}
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if nextKey != "" {
			s.selectIssueWithSWR(ctx, nextKey, false, false)
		}

	case "toggle_expand":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		if !jiraKeyExactRe.MatchString(key) {
			return
		}
		s.mu.Lock()
		nowExpanded := !s.expanded[key]
		s.expanded[key] = nowExpanded
		_, hasCached := s.childrenByKey[key]
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		if nowExpanded && !hasCached {
			s.runAsyncOrSync(ctx, "正在展开 "+key+" 子任务…", false, false, func(runCtx context.Context, _ uint64) {
				if _, err := s.loadChildren(runCtx, key, true); err != nil {
					s.setError("拉取子任务失败：" + err.Error())
				}
			})
		}

	case "set_filter":
		if !slices.ContainsFunc(jiraViews, func(v godeplugin.ViewFilter) bool { return v.ID == msg.FilterID }) {
			return
		}
		s.mu.Lock()
		s.filterID = msg.FilterID
		s.notice = ""
		s.sidebarSeq++
		sbSeq := s.sidebarSeq
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.runAsyncOrSync(ctx, "正在切换视图…", false, false, func(runCtx context.Context, _ uint64) {
			_ = s.reloadSidebarForSeq(runCtx, sbSeq, false)
		})

	case "search":
		s.mu.Lock()
		s.query = strings.TrimSpace(msg.Query)
		s.notice = ""
		s.sidebarSeq++
		sbSeq := s.sidebarSeq
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.runAsyncOrSync(ctx, "正在搜索 Jira 工单…", false, false, func(runCtx context.Context, _ uint64) {
			_ = s.reloadSidebarForSeq(runCtx, sbSeq, false)
		})

	case "refresh":
		s.mu.Lock()
		activeKey := s.activeKey
		expandedKeys := make([]string, 0, len(s.expanded))
		for k, v := range s.expanded {
			if v {
				expandedKeys = append(expandedKeys, k)
			}
		}
		s.mu.Unlock()
		s.runAsyncOrSync(ctx, "正在刷新 Jira 数据…", false, false, func(runCtx context.Context, _ uint64) {
			if err := s.refreshAllParallel(runCtx, activeKey, expandedKeys); err != nil {
				s.setError("刷新失败：" + err.Error())
				return
			}
			s.setNotice("已刷新 Jira 数据", "ok")
		})

	case "transition":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		tid := strings.TrimSpace(msg.TransitionID)
		if !jiraKeyExactRe.MatchString(key) || tid == "" {
			s.setError("请选择有效的目标状态")
			return
		}
		s.commitTransitionAsync(ctx, key, tid, false)

	case "transition_immediate":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		tid := strings.TrimSpace(msg.TransitionID)
		if !jiraKeyExactRe.MatchString(key) || tid == "" {
			s.setError("请选择有效的目标状态")
			return
		}
		s.commitTransitionAsync(ctx, key, tid, false)

	case "transition_confirm":
		s.runAsyncOrSync(ctx, "正在提交状态变更…", false, true, func(runCtx context.Context, _ uint64) {
			key, err := s.submitPendingTransition(runCtx, cl)
			if err != nil {
				s.setError("状态变更失败：" + err.Error())
				return
			}
			s.refreshAfterMutationParallel(runCtx, key)
			s.setNotice(key+" 状态已更新", "ok")
		})

	case "create_child":
		parentKey := strings.ToUpper(strings.TrimSpace(msg.Key))
		if !jiraKeyExactRe.MatchString(parentKey) {
			s.setError("无效的父工单号")
			return
		}
		submittedSummary := strings.TrimSpace(msg.Summary)
		parentIsEpic := false
		assigneeID := ""
		s.mu.Lock()
		if s.activeIssue != nil && strings.EqualFold(s.activeIssue.Key, parentKey) {
			parentIsEpic = s.activeIssue.IsEpic
		} else if s.activeIssue != nil && s.activeIssue.Parent != nil && strings.EqualFold(s.activeIssue.Parent.Key, parentKey) {
			parentIsEpic = s.activeIssue.Parent.TypeKind == "epic"
		}
		if msg.AssignMe {
			assigneeID = s.me.AccountID
		}
		s.mu.Unlock()

		s.runAsyncOrSync(ctx, "正在创建子任务…", false, true, func(runCtx context.Context, _ uint64) {
			createdKey, err := cl.CreateJiraChildIssue(runCtx, parentKey, parentIsEpic, submittedSummary, msg.Description, assigneeID)
			if err != nil {
				s.setError("创建子任务失败：" + err.Error())
				return
			}
			s.mu.Lock()
			if strings.TrimSpace(s.newChildSummary) == submittedSummary {
				s.newChildSummary = ""
			}
			delete(s.childrenByKey, parentKey)
			s.expanded[parentKey] = true
			s.mu.Unlock()
			s.refreshAfterMutationParallel(runCtx, parentKey)
			s.setNotice(fmt.Sprintf("已创建 %s 并关联到 %s", cmp.Or(createdKey, "子任务"), parentKey), "ok")
		})

	case "add_comment":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		body := strings.TrimSpace(msg.Comment)
		if !jiraKeyExactRe.MatchString(key) || body == "" {
			s.setError("请输入评论内容")
			return
		}
		s.runAsyncOrSync(ctx, "正在发表评论…", false, true, func(runCtx context.Context, _ uint64) {
			if err := cl.AddJiraComment(runCtx, key, body); err != nil {
				s.setError("添加评论失败：" + err.Error())
				return
			}
			s.mu.Lock()
			if strings.TrimSpace(s.commentDraft) == body {
				s.commentDraft = ""
			}
			s.selectSeq++
			selSeq := s.selectSeq
			s.mu.Unlock()
			cl.jiraCache.invalidateIssue(key)
			_ = s.selectIssueForSeq(runCtx, key, selSeq)
			s.setNotice(key+" 已添加评论", "ok")
		})

	case "log_time":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		spent := strings.TrimSpace(msg.TimeSpent)
		comment := strings.TrimSpace(msg.Comment)
		if !jiraKeyExactRe.MatchString(key) {
			s.setError("无效的工单号")
			return
		}
		s.runAsyncOrSync(ctx, "正在登记工时…", false, true, func(runCtx context.Context, _ uint64) {
			if err := cl.saveJiraWorklog(runCtx, key, map[string]string{
				"timeSpent": spent,
				"started":   time.Now().Format(jiraTimeInput),
				"comment":   comment,
			}, false); err != nil {
				s.setError("登记工时失败：" + err.Error())
				return
			}
			s.mu.Lock()
			if strings.TrimSpace(s.worklogComment) == comment {
				s.worklogComment = ""
			}
			s.mu.Unlock()
			s.refreshAfterMutationParallel(runCtx, key)
			s.setNotice(key+" 已登记工时 "+spent, "ok")
		})
	}
}

func classifyIssueTypeKind(t JiraIssueType) string {
	if isEpicIssueType(t) {
		return "epic"
	}
	if t.Subtask {
		return "subtask"
	}
	name := strings.ToLower(strings.TrimSpace(t.Name))
	switch {
	case strings.Contains(name, "bug") || strings.Contains(name, "缺陷"):
		return "bug"
	case strings.Contains(name, "story") || strings.Contains(name, "故事") || strings.Contains(name, "需求"):
		return "story"
	case strings.Contains(name, "sub") || strings.Contains(name, "子任务") || strings.Contains(name, "子任務"):
		return "subtask"
	default:
		return "task"
	}
}

func buildWSIssueSummary(iss JiraIssue, now time.Time) (wsIssueSummary, int) {
	f := iss.Fields
	key := strings.ToUpper(strings.TrimSpace(iss.Key))
	done := isJiraStatusDone(f.Status)
	sum := wsIssueSummary{
		Key:        key,
		Summary:    strings.TrimSpace(f.Summary),
		IssueType:  cmp.Or(strings.TrimSpace(f.IssueType.Name), "Task"),
		TypeKind:   classifyIssueTypeKind(f.IssueType),
		Status:     cmp.Or(strings.TrimSpace(f.Status.Name), "待办"),
		StatusTone: statusTone(f.Status.StatusCategory.Key),
		Done:       done,
		DueDate:    strings.TrimSpace(f.DueDate),
	}
	if f.Priority != nil {
		sum.Priority = strings.TrimSpace(f.Priority.Name)
		switch strings.ToLower(sum.Priority) {
		case "highest", "p0", "critical", "blocker":
			sum.PriorityTone = "error"
		case "high", "p1":
			sum.PriorityTone = "warn"
		case "medium", "p2":
			sum.PriorityTone = "accent"
		}
	}
	if f.Assignee != nil {
		sum.Assignee = strings.TrimSpace(f.Assignee.DisplayName)
		sum.AssigneeID = strings.TrimSpace(f.Assignee.AccountID)
	}
	if !done {
		if left := jiraTimeDuration(f.TimeTracking.RemainingEstimate, cmp.Or(f.TimeTracking.RemainingEstimateSeconds, f.TimeEstimate)); left != "" {
			sum.Remaining = left
		}
	}
	rank := 2
	if done {
		rank = 3
	} else if f.Status.StatusCategory.Key == "indeterminate" {
		rank = 1
	}
	if date, e := time.Parse(time.DateOnly, f.DueDate); e == nil {
		today, _ := time.Parse(time.DateOnly, now.Format(time.DateOnly))
		days := int(date.Sub(today).Hours() / 24)
		switch {
		case !done && days < 0:
			rank = 0
			sum.Deadline = fmt.Sprintf("逾期 %d 天", -days)
			sum.DeadlineTone = "error"
		case !done && days == 0:
			sum.Deadline = "今天截止"
			sum.DeadlineTone = "warn"
		case !done && days == 1:
			sum.Deadline = "明天截止"
		default:
			sum.Deadline = date.Format("01/02") + " 截止"
		}
	}
	if total := len(f.Subtasks); total > 0 {
		sum.HasChildren = true
		sum.SubtaskDone = countDoneSubtasks(f.Subtasks)
		sum.SubtaskTotal = total
	} else if isEpicIssueType(f.IssueType) {
		sum.HasChildren = true
	}
	return sum, rank
}
