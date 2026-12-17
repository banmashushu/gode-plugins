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
}

type wsTransitionOption struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ToName     string `json:"toName,omitempty"`
	StatusTone string `json:"statusTone,omitempty"`
}

type wsComment struct {
	ID        string `json:"id,omitempty"`
	Author    string `json:"author"`
	CreatedAt string `json:"createdAt,omitempty"`
	Body      string `json:"body"`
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
	plugin   *AtlassianPlugin
	id       string
	renderer string

	mu            sync.Mutex
	version       uint64
	filterID      string
	query         string
	me            JiraUser
	sidebar       []wsIssueSummary
	expanded      map[string]bool
	childrenByKey map[string][]wsIssueSummary
	tabMeta       map[string]wsTabItem
	openTabs      []string
	activeKey     string
	activeIssue   *wsIssueDetail
	notice        string
	noticeTone    string
	errMsg        string
}

func (p *AtlassianPlugin) setWorkspaceTarget(ctx context.Context, key string) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if key != "" && !jiraKeyExactRe.MatchString(key) {
		key = ""
	}
	p.workspaceMu.Lock()
	if key != "" {
		p.workspaceTarget = key
	}
	sessions := make([]*jiraWorkspaceSession, 0, len(p.workspaceSessions))
	for _, s := range p.workspaceSessions {
		sessions = append(sessions, s)
	}
	p.workspaceMu.Unlock()

	if key == "" || len(sessions) == 0 {
		return
	}
	p.mu.RLock()
	srv := p.server
	p.mu.RUnlock()
	for _, s := range sessions {
		_ = s.selectIssue(ctx, key)
		if srv != nil {
			_ = srv.Invalidate(godeplugin.Invalidation{SessionID: s.id, Refresh: "view"})
		}
	}
}

// Open implements godeplugin.Provider for the Jira Workspace panel.
func (p *AtlassianPlugin) Open(ctx context.Context, req godeplugin.OpenRequest, source godeplugin.Snapshot) (godeplugin.Session, godeplugin.State, error) {
	if ctx.Err() != nil {
		return nil, godeplugin.State{}, ctx.Err()
	}
	if req.Mode != "panel" || req.ProviderID != jiraWorkspacePanelID || req.Source != nil || source != nil {
		return nil, godeplugin.State{}, &godeplugin.RPCError{Code: godeplugin.CodeUnsupported, Message: "不支持的面板入口"}
	}

	s := &jiraWorkspaceSession{
		plugin:        p,
		id:            req.SessionID,
		renderer:      req.Renderer,
		version:       1,
		filterID:      "my_open",
		expanded:      map[string]bool{},
		childrenByKey: map[string][]wsIssueSummary{},
		tabMeta:       map[string]wsTabItem{},
	}

	p.workspaceMu.Lock()
	if p.workspaceSessions == nil {
		p.workspaceSessions = map[string]*jiraWorkspaceSession{}
	}
	p.workspaceSessions[s.id] = s
	target := p.workspaceTarget
	p.workspaceMu.Unlock()

	s.loadInitial(ctx, target)
	return s, godeplugin.State{StateID: "panel"}, nil
}

func (s *jiraWorkspaceSession) Close(context.Context) error {
	s.plugin.workspaceMu.Lock()
	delete(s.plugin.workspaceSessions, s.id)
	s.plugin.workspaceMu.Unlock()
	return nil
}

func (s *jiraWorkspaceSession) loadInitial(ctx context.Context, targetKey string) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		return
	}
	meCtx, cancelMe := context.WithTimeout(ctx, 3*time.Second)
	if u, err := cl.Myself(meCtx); err == nil {
		s.mu.Lock()
		s.me = u
		s.mu.Unlock()
	}
	cancelMe()

	_ = s.reloadSidebar(ctx)

	key := strings.ToUpper(strings.TrimSpace(targetKey))
	if key == "" {
		s.mu.Lock()
		if len(s.sidebar) > 0 {
			key = s.sidebar[0].Key
		}
		s.mu.Unlock()
	}
	if key != "" {
		_ = s.selectIssue(ctx, key)
	}
}

func (s *jiraWorkspaceSession) reloadSidebar(ctx context.Context) error {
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
	req := godeplugin.ViewQueryParams{
		Tab:      "jira",
		FilterID: filterID,
		Query:    query,
		Options:  &godeplugin.ViewOptions{},
	}
	jql, _, smart, err := sidebarJQL(req, defaultJQL, "cf["+start+"]", now)
	if err != nil {
		s.setError(err.Error())
		return err
	}
	payload := map[string]any{
		"jql":        jql,
		"maxResults": 30,
		"fields":     []string{"summary", "status", "priority", "issuetype", "assignee", "updated", "duedate", "timeestimate", "timetracking", "subtasks"},
	}
	var page JiraSearchPage
	if err := cl.doJSON(ctx, http.MethodPost, "/rest/api/3/search/jql", payload, &page); err != nil {
		s.setError(err.Error())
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

	s.mu.Lock()
	s.sidebar = items
	for _, it := range items {
		s.tabMeta[it.Key] = wsTabItem{Key: it.Key, TypeKind: it.TypeKind, Summary: it.Summary}
	}
	s.errMsg = ""
	s.mu.Unlock()
	return nil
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
		s.setError(err.Error())
		return err
	}

	// Fetch children (if parent/Epic), siblings (if subtask), and transitions in parallel.
	type kidsRes struct {
		issues []JiraIssue
		err    error
	}
	type transRes struct {
		list []JiraTransition
		err  error
	}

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
		for _, t := range tr.list {
			if strings.TrimSpace(t.ID) == "" {
				continue
			}
			// Only expose transitions without required screen fields directly in the quick menu;
			// complex required-field transitions can still use the full DocumentView transition dialog.
			if hasRequiredTransitionField(t) {
				continue
			}
			toName := strings.TrimSpace(t.To.Name)
			if toName == "" {
				toName = strings.TrimSpace(t.Name)
			}
			detail.Transitions = append(detail.Transitions, wsTransitionOption{
				ID:         t.ID,
				Name:       cmp.Or(strings.TrimSpace(t.Name), toName),
				ToName:     toName,
				StatusTone: statusTone(t.To.StatusCategory.Key),
			})
		}
	}

	s.mu.Lock()
	s.activeKey = issue.Key
	s.activeIssue = detail
	s.errMsg = ""
	s.tabMeta[issue.Key] = wsTabItem{Key: issue.Key, TypeKind: detail.TypeKind, Summary: detail.Summary}
	if !slices.Contains(s.openTabs, issue.Key) {
		s.openTabs = append(s.openTabs, issue.Key)
		if len(s.openTabs) > 12 {
			s.openTabs = s.openTabs[len(s.openTabs)-12:]
		}
	}
	if len(detail.Children) > 0 {
		s.childrenByKey[issue.Key] = slices.Clone(detail.Children)
		for _, ch := range detail.Children {
			s.tabMeta[ch.Key] = wsTabItem{Key: ch.Key, TypeKind: ch.TypeKind, Summary: ch.Summary}
		}
		s.updateSidebarSubtaskCountsLocked(issue.Key, detail.Children)
	}
	if parentKey != "" && len(siblingList) > 0 {
		s.childrenByKey[parentKey] = slices.Clone(siblingList)
		s.updateSidebarSubtaskCountsLocked(parentKey, siblingList)
		// Auto-expand parent in sidebar if it appears in the root list.
		for _, root := range s.sidebar {
			if strings.EqualFold(root.Key, parentKey) {
				s.expanded[parentKey] = true
				break
			}
		}
	}
	s.version++
	s.mu.Unlock()
	return nil
}

func hasRequiredTransitionField(t JiraTransition) bool {
	for _, f := range t.Fields {
		if f.Required {
			return true
		}
	}
	return false
}

func (s *jiraWorkspaceSession) setError(msg string) {
	s.mu.Lock()
	s.errMsg = msg
	s.notice = ""
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) setNotice(msg, tone string) {
	s.mu.Lock()
	s.notice = msg
	s.noticeTone = tone
	s.errMsg = ""
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) snapshotViewModel() wsViewModel {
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

	return wsViewModel{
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
		Notice:        s.notice,
		NoticeTone:    s.noticeTone,
		Error:         s.errMsg,
	}
}

func (s *jiraWorkspaceSession) View(ctx context.Context, _ godeplugin.ViewRequest) (godeplugin.ViewResult, error) {
	if ctx.Err() != nil {
		return godeplugin.ViewResult{}, ctx.Err()
	}
	vm := s.snapshotViewModel()
	s.mu.Lock()
	ver := s.version
	s.mu.Unlock()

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
	return godeplugin.ViewResult{
		ViewVersion: ver,
		Root:        s.nativeView(vm),
	}, nil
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
		s.handleNativeEvent(ctx, req)
	}

	s.mu.Lock()
	s.version++
	ver := s.version
	s.mu.Unlock()
	return godeplugin.EventResult{
		State:       godeplugin.State{StateID: "panel"},
		OpID:        req.OpID,
		Refresh:     "view",
		ViewVersion: ver,
	}, nil
}

func (s *jiraWorkspaceSession) handleNativeEvent(ctx context.Context, req godeplugin.EventRequest) {
	switch {
	case req.NodeID == "refresh" && req.Type == "activate":
		s.handleWebMessage(ctx, wsMessage{Op: "refresh"})
	case req.NodeID == "filter" && req.Type == "change":
		var payload struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(req.Payload, &payload) == nil {
			s.handleWebMessage(ctx, wsMessage{Op: "set_filter", FilterID: payload.Value})
		}
	case req.Type == "activate":
		// open:<KEY>, kid:<idx>:<KEY>, sib:<idx>:<KEY>, sb:<idx>:<KEY>
		parts := strings.Split(req.NodeID, ":")
		key := parts[len(parts)-1]
		if jiraKeyExactRe.MatchString(strings.ToUpper(key)) {
			s.handleWebMessage(ctx, wsMessage{Op: "select_issue", Key: key})
		}
	}
}

func (s *jiraWorkspaceSession) handleWebMessage(ctx context.Context, msg wsMessage) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.setError("请先在 Atlassian 侧边栏或插件设置中完成登录")
		return
	}

	switch msg.Op {
	case "select_issue":
		s.setNotice("", "")
		_ = s.selectIssue(ctx, msg.Key)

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
		s.mu.Unlock()
		if nextKey != "" {
			_ = s.selectIssue(ctx, nextKey)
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
		s.mu.Unlock()
		if nowExpanded && !hasCached {
			if _, err := s.loadChildren(ctx, key, true); err != nil {
				s.setError("拉取子任务失败：" + err.Error())
			}
		}

	case "set_filter":
		if !slices.ContainsFunc(jiraViews, func(v godeplugin.ViewFilter) bool { return v.ID == msg.FilterID }) {
			return
		}
		s.mu.Lock()
		s.filterID = msg.FilterID
		s.notice = ""
		s.mu.Unlock()
		_ = s.reloadSidebar(ctx)

	case "search":
		s.mu.Lock()
		s.query = strings.TrimSpace(msg.Query)
		s.notice = ""
		s.mu.Unlock()
		_ = s.reloadSidebar(ctx)

	case "refresh":
		s.mu.Lock()
		s.childrenByKey = map[string][]wsIssueSummary{}
		activeKey := s.activeKey
		expandedKeys := make([]string, 0, len(s.expanded))
		for k, v := range s.expanded {
			if v {
				expandedKeys = append(expandedKeys, k)
			}
		}
		s.mu.Unlock()
		_ = s.reloadSidebar(ctx)
		for _, k := range expandedKeys {
			_, _ = s.loadChildren(ctx, k, true)
		}
		if activeKey != "" {
			_ = s.selectIssue(ctx, activeKey)
		}
		s.setNotice("已刷新 Jira 数据", "ok")

	case "transition":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		tid := strings.TrimSpace(msg.TransitionID)
		if !jiraKeyExactRe.MatchString(key) || tid == "" {
			s.setError("请选择有效的目标状态")
			return
		}
		if err := cl.transitionJiraIssue(ctx, key, tid, nil); err != nil {
			s.setError("状态变更失败：" + err.Error())
			return
		}
		s.refreshAfterMutation(ctx, key)
		s.setNotice(key+" 状态已更新", "ok")

	case "create_child":
		parentKey := strings.ToUpper(strings.TrimSpace(msg.Key))
		if !jiraKeyExactRe.MatchString(parentKey) {
			s.setError("无效的父工单号")
			return
		}
		parentIsEpic := false
		assigneeID := ""
		s.mu.Lock()
		if s.activeIssue != nil && strings.EqualFold(s.activeIssue.Key, parentKey) {
			parentIsEpic = s.activeIssue.IsEpic
		}
		if msg.AssignMe {
			assigneeID = s.me.AccountID
		}
		s.mu.Unlock()

		createdKey, err := cl.CreateJiraChildIssue(ctx, parentKey, parentIsEpic, msg.Summary, msg.Description, assigneeID)
		if err != nil {
			s.setError("创建子任务失败：" + err.Error())
			return
		}
		s.mu.Lock()
		delete(s.childrenByKey, parentKey)
		s.expanded[parentKey] = true
		s.mu.Unlock()
		_, _ = s.loadChildren(ctx, parentKey, true)
		_ = s.selectIssue(ctx, parentKey)
		_ = s.reloadSidebar(ctx)
		s.setNotice(fmt.Sprintf("已创建 %s 并关联到 %s", cmp.Or(createdKey, "子任务"), parentKey), "ok")

	case "add_comment":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		body := strings.TrimSpace(msg.Comment)
		if !jiraKeyExactRe.MatchString(key) || body == "" {
			s.setError("请输入评论内容")
			return
		}
		if err := cl.AddJiraComment(ctx, key, body); err != nil {
			s.setError("添加评论失败：" + err.Error())
			return
		}
		_ = s.selectIssue(ctx, key)
		s.setNotice(key+" 已添加评论", "ok")

	case "log_time":
		key := strings.ToUpper(strings.TrimSpace(msg.Key))
		if !jiraKeyExactRe.MatchString(key) {
			s.setError("无效的工单号")
			return
		}
		if err := cl.saveJiraWorklog(ctx, key, map[string]string{
			"timeSpent": strings.TrimSpace(msg.TimeSpent),
			"started":   time.Now().Format(jiraTimeInput),
			"comment":   strings.TrimSpace(msg.Comment),
		}, false); err != nil {
			s.setError("登记工时失败：" + err.Error())
			return
		}
		s.refreshAfterMutation(ctx, key)
		s.setNotice(key+" 已登记工时 "+strings.TrimSpace(msg.TimeSpent), "ok")
	}
}

func (s *jiraWorkspaceSession) refreshAfterMutation(ctx context.Context, mutatedKey string) {
	s.mu.Lock()
	activeKey := s.activeKey
	var parentKey string
	if s.activeIssue != nil && s.activeIssue.Parent != nil {
		parentKey = s.activeIssue.Parent.Key
	}
	delete(s.childrenByKey, mutatedKey)
	if parentKey != "" {
		delete(s.childrenByKey, parentKey)
	}
	if activeKey != "" {
		delete(s.childrenByKey, activeKey)
	}
	s.mu.Unlock()

	if activeKey != "" {
		_ = s.selectIssue(ctx, activeKey)
	} else if mutatedKey != "" {
		_ = s.selectIssue(ctx, mutatedKey)
	}
	_ = s.reloadSidebar(ctx)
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
