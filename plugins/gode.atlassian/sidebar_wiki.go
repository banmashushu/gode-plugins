package main

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

var wikiID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func validWikiID(id string) bool { return wikiID.MatchString(id) }

func configuredSpaces(text string) []string {
	var keys []string
	for _, key := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '，' || r == '\n' }) {
		if v := strings.TrimSpace(key); v != "" && !slices.Contains(keys, v) {
			keys = append(keys, v)
		}
	}
	return keys
}

func pinnedKeys(config string, pref sidebarPrefs) []string {
	keys := configuredSpaces(config)
	for _, r := range pref.Pins {
		if r.Key != "" && !slices.Contains(keys, r.Key) {
			keys = append(keys, r.Key)
		}
	}
	return keys
}

func (s *sidebarState) wikiControls(config string, pref sidebarPrefs, searching bool) *godeplugin.ViewControls {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &godeplugin.ViewControls{DefaultScope: "all"}
	seen := map[string]bool{}
	add := func(k, name string) {
		if !seen[k] && k != "" {
			c.Scopes = append(c.Scopes, godeplugin.ViewFilter{ID: "space:" + k, Label: cmp.Or(name, k)})
			seen[k] = true
		}
	}
	if len(pinnedKeys(config, pref)) > 0 {
		c.DefaultScope = "pinned"
		c.Scopes = append(c.Scopes, godeplugin.ViewFilter{ID: "pinned", Label: "常用空间"})
	}
	c.Scopes = append(c.Scopes, godeplugin.ViewFilter{ID: "all", Label: "全部空间"})
	for _, r := range pref.Pins {
		add(r.Key, r.Title)
	}
	for _, key := range configuredSpaces(config) {
		add(key, key)
	}
	for _, r := range s.spaces {
		add(r.Key, r.Title)
	}
	s.learn("creator", "$me", "我")
	c.Fields = []godeplugin.ViewField{
		{ID: "creator", Label: "作者", Placeholder: "Atlassian 账号 ID", Options: slices.Clone(s.choices["creator"])},
		{ID: "age", Label: "更新时间", Single: true, Options: []godeplugin.ViewFilter{{ID: "today", Label: "今天"}, {ID: "7", Label: "近 7 天"}, {ID: "30", Label: "近 30 天"}}},
	}
	if searching {
		c.Sorts = []godeplugin.ViewSort{{ID: "relevance", Label: "相关度", Hint: "标题命中优先"}, {ID: "updated", Label: "最近更新", Direction: "desc"}}
	}
	return c
}

func (s *sidebarState) addSpace(space ConfluenceSpace) {
	if space.Key == "" || space.Name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.spaces {
		if r.Key == space.Key {
			s.spaces[i].ID = cmp.Or(space.ID, r.ID)
			s.spaces[i].Title = space.Name
			return
		}
	}
	if len(s.spaces) < 200 {
		s.spaces = append(s.spaces, sidebarRef{ID: space.ID, Key: space.Key, Title: space.Name})
	}
}

func wikiPageItem(cl *CloudClient, pref sidebarPrefs, r sidebarRef, tree bool) godeplugin.ViewItem {
	it := confluencePagesToItems(cl, []ConfluencePage{{ID: r.ID, Title: r.Title}})[0]
	it.Subtitle = ""
	it.HasChildren = tree
	it.QuickAction = refAction(r, hasRef(pref.Favorites, r.ID))
	return it
}

func wikiSpaceItem(r sidebarRef, pinned bool) godeplugin.ViewItem {
	return godeplugin.ViewItem{ID: "space:" + r.ID, Title: r.Title, Badge: r.Key, Icon: "folder", HasChildren: true, QuickAction: refAction(r, pinned)}
}

func wikiHome(cl *CloudClient, pref sidebarPrefs, config string) []godeplugin.ViewItem {
	favorites := godeplugin.ViewItem{ID: "favorites", Title: "我的收藏", Icon: "star", Section: &godeplugin.ViewSection{Preview: 4}}
	recent := godeplugin.ViewItem{ID: "recent", Title: "最近阅读", Icon: "history", Section: &godeplugin.ViewSection{Preview: 3}}
	related := godeplugin.ViewItem{ID: "related", Title: "我的工单关联", Icon: "issue", Section: &godeplugin.ViewSection{Preview: 3}}
	spaces := godeplugin.ViewItem{ID: "pinned", Title: "常用空间", Icon: "folder", OpenFilter: "spaces", Section: &godeplugin.ViewSection{Preview: 4}}
	mine := godeplugin.ViewItem{ID: "mine", Title: "我创建的", Icon: "doc", HasChildren: true, Section: &godeplugin.ViewSection{Collapsed: true}}
	seen := map[string]bool{}
	for _, r := range pref.Favorites {
		if !validWikiID(r.ID) {
			continue
		}
		seen[r.ID] = true
		favorites.Section.Items = append(favorites.Section.Items, wikiPageItem(cl, pref, r, true))
	}
	if len(pref.Recent) > 0 {
		recent.ContextActions = []godeplugin.ContextAction{{ID: "sidebar.clearRecent", Label: "清空最近阅读"}}
	}
	for _, r := range pref.Recent {
		if seen[r.ID] || !validWikiID(r.ID) {
			continue
		}
		seen[r.ID] = true
		recent.Section.Items = append(recent.Section.Items, wikiPageItem(cl, pref, r, false))
	}
	for _, issue := range cl.sidebar.issueLinks() {
		for _, r := range issue.Pages {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			page := wikiPageItem(cl, pref, r, false)
			page.Subtitle = issue.Key + " · " + issue.Title
			related.Section.Items = append(related.Section.Items, page)
		}
	}
	related.Section.Items = append(related.Section.Items, godeplugin.ViewItem{ID: "issue-search", Title: "按我的工单号查找", Icon: "search", HasChildren: true})
	for _, r := range pref.Pins {
		if validWikiID(r.ID) {
			spaces.Section.Items = append(spaces.Section.Items, wikiSpaceItem(r, true))
		}
	}
	for _, key := range configuredSpaces(config) {
		if slices.ContainsFunc(pref.Pins, func(r sidebarRef) bool { return strings.EqualFold(key, r.Key) }) {
			continue
		}
		spaces.Section.Items = append(spaces.Section.Items, godeplugin.ViewItem{ID: "key:" + key, Title: key, Icon: "folder", HasChildren: true})
	}
	if len(favorites.Section.Items) == 0 {
		favorites.Subtitle = "在文档或目录旁点星标收藏"
	}
	if len(recent.Section.Items) == 0 {
		recent.Subtitle = "打开文档后显示，已收藏的文档不重复列出"
	}
	if len(spaces.Section.Items) == 0 {
		spaces.Subtitle = "在空间目录中固定常用空间"
	}
	return []godeplugin.ViewItem{favorites, recent, related, spaces, mine}
}

// Follow only the opaque cursor, never a hostname or arbitrary path supplied
// in the next-page URL. Rebuild every request against the active client.
func wikiCursor(next string) string {
	u, err := url.Parse(next)
	if err != nil {
		return ""
	}
	return u.Query().Get("cursor")
}

type wikiPage[T any] struct {
	Results []T `json:"results"`
	Links   struct {
		Next string `json:"next"`
	} `json:"_links"`
}

var wikiNextLink = regexp.MustCompile(`(?i)<([^>]+)>\s*;\s*rel\s*=\s*"?next"?(?:$|[,; ])`)

func (page *wikiPage[T]) readPagination(header http.Header) {
	if page.Links.Next != "" {
		return
	}
	for _, link := range header.Values("Link") {
		if match := wikiNextLink.FindStringSubmatch(link); len(match) > 1 {
			page.Links.Next = match[1]
			return
		}
	}
}

func getWikiPage[T any](ctx context.Context, cl *CloudClient, path string, v url.Values, cursor string) ([]T, string, error) {
	if cursor != "" {
		v.Set("cursor", cursor)
	}
	var out wikiPage[T]
	if err := cl.doJSON(ctx, http.MethodGet, path+"?"+v.Encode(), nil, &out); err != nil {
		return nil, "", err
	}
	next := wikiCursor(out.Links.Next)
	if out.Links.Next != "" && (next == "" || next == cursor) {
		return nil, "", fmt.Errorf("Confluence 分页标记缺失或重复，请刷新重试")
	}
	return out.Results, next, nil
}

func wikiTree(ctx context.Context, cl *CloudClient, req godeplugin.ViewQueryParams, pref sidebarPrefs) ([]godeplugin.ViewItem, string, error) {
	v := url.Values{"limit": {"40"}, "status": {"current"}}
	const spaceAPI = "/wiki/api/v2/spaces"
	kind, id, _ := strings.Cut(req.ParentID, ":")
	if req.ParentID == "" || kind == "key" {
		if kind == "key" {
			v.Set("keys", id)
		}
		spaces, next, err := getWikiPage[ConfluenceSpace](ctx, cl, spaceAPI, v, req.Cursor)
		if err != nil {
			return nil, "", err
		}
		var items []godeplugin.ViewItem
		for _, sp := range spaces {
			if !validWikiID(sp.ID) || sp.Key == "" {
				continue
			}
			cl.sidebar.addSpace(sp)
			if kind == "key" {
				if !strings.EqualFold(sp.Key, id) {
					continue
				}
				req.ParentID = "space:" + sp.ID
				return wikiTree(ctx, cl, req, pref)
			}
			pinned := hasRef(pref.Pins, sp.ID)
			it := wikiSpaceItem(sidebarRef{ID: sp.ID, Key: sp.Key, Title: sp.Name}, pinned)
			if !pinned {
				it.Rank = 1
			}
			items = append(items, it)
		}
		slices.SortStableFunc(items, func(a, b godeplugin.ViewItem) int { return cmp.Compare(a.Rank, b.Rank) })
		return items, next, nil
	}
	if !validWikiID(id) {
		return nil, "", fmt.Errorf("无效的目录编号")
	}
	var path string
	switch kind {
	case "space":
		path = spaceAPI + "/" + id + "/pages"
		v.Set("depth", "root")
	case "page":
		v.Del("status")
		path = "/wiki/api/v2/pages/" + id + "/children"
	default:
		return nil, "", fmt.Errorf("无效的目录")
	}
	pages, next, err := getWikiPage[ConfluencePage](ctx, cl, path, v, req.Cursor)
	var items []godeplugin.ViewItem
	for _, page := range pages {
		if validWikiID(page.ID) {
			items = append(items, wikiPageItem(cl, pref, sidebarRef{ID: page.ID, Title: page.Title}, true))
		}
	}
	return items, next, err
}

type wikiHit struct {
	Content struct {
		ID, Title string
		Space     ConfluenceSpace
		History   struct{ CreatedBy JiraUser }
	}
	Title, LastModified                          string
	Breadcrumbs                                  []struct{ Label string }
	ResultGlobalContainer, ResultParentContainer struct{ Title string }
}

func wikiSearch(ctx context.Context, cl *CloudClient, req godeplugin.ViewQueryParams, pref sidebarPrefs, config string) ([]godeplugin.ViewItem, string, error) {
	opt := req.Options
	parts := []string{`type = "page"`}
	keys := pinnedKeys(config, pref)
	if key, ok := strings.CutPrefix(opt.Scope, "space:"); ok {
		keys = []string{key}
	}
	if opt.Scope != "all" && len(keys) > 0 {
		parts = append(parts, "space in "+quotedList(keys))
	}
	if req.ParentID == "mine" {
		parts = append(parts, "creator = currentUser()")
	}
	var creators, choices []string
	for _, id := range opt.Facets["creator"] {
		if id == "$me" {
			creators = append(creators, "creator = currentUser()")
		} else {
			choices = append(choices, id)
		}
	}
	if len(choices) > 0 {
		creators = append(creators, "creator in "+quotedList(choices))
	}
	if len(creators) > 0 {
		parts = append(parts, "("+strings.Join(creators, " OR ")+")")
	}
	if ages := opt.Facets["age"]; len(ages) > 0 {
		switch ages[0] {
		case "today":
			parts = append(parts, "lastmodified >= startOfDay()")
		case "7", "30":
			parts = append(parts, `lastmodified >= startOfDay("-`+ages[0]+`d")`)
		default:
			return nil, "", fmt.Errorf("无效的更新时间条件")
		}
	}
	q := strings.TrimSpace(req.Query)
	if req.ParentID == "issue-search" {
		cl.sidebar.mu.Lock()
		issueKeys := slices.Clone(cl.sidebar.myKeys)
		cl.sidebar.mu.Unlock()
		if len(issueKeys) == 0 {
			assigned, err := cl.SearchJira(ctx, defaultJiraJQL, 12)
			if err != nil {
				return nil, "", err
			}
			for _, t := range assigned {
				if jiraKeyExactRe.MatchString(t.Key) {
					issueKeys = append(issueKeys, t.Key)
				}
			}
		}
		var finds []string
		for _, id := range issueKeys[:min(len(issueKeys), 12)] {
			finds = append(finds, "text ~ "+quoteQuery(`"`+id+`"`))
		}
		if len(finds) == 0 {
			return nil, "", nil
		}
		parts = append(parts, "("+strings.Join(finds, " OR ")+")")
	} else if q != "" {
		clause := "text ~ " + quoteQuery(q)
		if jiraKeyExactRe.MatchString(strings.ToUpper(q)) {
			clause = "text ~ " + quoteQuery(`"`+strings.ToUpper(q)+`"`)
			for _, ref := range cl.sidebar.issueLinks() {
				if !strings.EqualFold(q, ref.Key) {
					continue
				}
				var ids []string
				for _, page := range ref.Pages {
					ids = append(ids, page.ID)
				}
				if len(ids) > 0 {
					clause = "(" + clause + " OR id in " + quotedList(ids) + ")"
				}
			}
		}
		parts = append(parts, clause)
	}
	cql := strings.Join(parts, " AND ")
	relevance := q != "" && opt.Sort != "updated"
	if !relevance {
		dir := "DESC"
		if opt.Direction == "asc" {
			dir = "ASC"
		}
		cql += " ORDER BY lastmodified " + dir
	}
	params := url.Values{"limit": {"25"}, "cql": {cql}, "expand": {"content.space,content.history"}}
	hits, next, err := getWikiPage[wikiHit](ctx, cl, "/wiki/rest/api/search", params, req.Cursor)
	if err != nil {
		return nil, "", err
	}
	var items []godeplugin.ViewItem
	for _, hit := range hits {
		c := hit.Content
		if !validWikiID(c.ID) {
			continue
		}
		title := cmp.Or(c.Title, hit.Title)
		page := wikiPageItem(cl, pref, sidebarRef{ID: c.ID, Title: title}, false)
		author := c.History.CreatedBy
		cl.sidebar.addSpace(c.Space)
		cl.sidebar.mu.Lock()
		cl.sidebar.learn("creator", author.AccountID, author.DisplayName)
		cl.sidebar.mu.Unlock()
		space := cmp.Or(c.Space.Name, hit.ResultGlobalContainer.Title, c.Space.Key)
		parent := hit.ResultParentContainer.Title
		if parent == "" && len(hit.Breadcrumbs) > 0 {
			parent = hit.Breadcrumbs[len(hit.Breadcrumbs)-1].Label
		}
		if parent != "" && parent != space {
			space = strings.TrimPrefix(space+" / "+parent, " / ")
		}
		var parts []string
		for _, text := range []string{space, author.DisplayName, hit.LastModified[:min(len(hit.LastModified), 10)]} {
			if text != "" {
				parts = append(parts, text)
			}
		}
		page.Subtitle = strings.Join(parts, " · ")
		if relevance && !strings.Contains(strings.ToLower(title), strings.ToLower(q)) {
			page.Rank = 1
		}
		items = append(items, page)
	}
	slices.SortStableFunc(items, func(a, b godeplugin.ViewItem) int { return cmp.Compare(a.Rank, b.Rank) })
	return items, next, nil
}

func (p *AtlassianPlugin) wikiSidebar(ctx context.Context, cl *CloudClient, config string, tabs []godeplugin.ViewTab, req godeplugin.ViewQueryParams) (godeplugin.ViewQueryResult, error) {
	res := godeplugin.ViewQueryResult{
		ActiveTab: "confluence", ActiveFilt: cmp.Or(req.FilterID, "home"), Tabs: tabs, SearchPlaceholder: "搜索文档、正文或工单号", CacheSeconds: 300,
		Filters: []godeplugin.ViewFilter{{ID: "home", Label: "常用"}, {ID: "spaces", Label: "空间"}, {ID: "recent", Label: "最近更新"}},
	}
	pref := cl.sidebar.snapshot()
	var err error
	q := strings.TrimSpace(req.Query)
	switch {
	case req.ParentID == "mine" || req.ParentID == "issue-search" || req.ParentID == "" && (q != "" || res.ActiveFilt == "recent"):
		res.Items, res.NextCursor, err = wikiSearch(ctx, cl, req, pref, config)
		res.Controls = cl.sidebar.wikiControls(config, pref, q != "")
	case req.ParentID != "" || res.ActiveFilt == "spaces":
		res.Items, res.NextCursor, err = wikiTree(ctx, cl, req, pref)
		if req.ParentID == "" {
			res.CacheSeconds = 1800
		}
	default:
		res.ActiveFilt = "home"
		res.Local = true
		res.Items = wikiHome(cl, pref, config)
		res.StatusText = "Confluence · 常用"
		return res, nil
	}
	if err != nil {
		if req.ParentID != "" {
			return res, err
		}
		res.Problem = err.Error()
		res.EmptyState = &godeplugin.EmptyState{Title: "无法获取 Confluence 内容", Description: res.Problem}
		return res, nil
	}
	res.StatusText = fmt.Sprintf("Confluence (%d)", len(res.Items))
	if len(res.Items) == 0 {
		res.EmptyState = &godeplugin.EmptyState{Title: "没有匹配的内容", Description: "试试其他关键词或扩大搜索范围。"}
	}
	return res, nil
}
