package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// Only identifiers, labels and explicit user choices go into Gode settings.
// No page bodies, attachments, credentials or automatic JQL history.
type sidebarRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Key   string `json:"key,omitempty"`
}

type sidebarPrefs struct {
	Favorites []sidebarRef            `json:"favorites,omitempty"`
	Recent    []sidebarRef            `json:"recent,omitempty"`
	Pins      []sidebarRef            `json:"pins,omitempty"`
	Saved     []godeplugin.ViewPreset `json:"saved,omitempty"`
}

type issuePages struct {
	Key   string
	Title string
	Pages []sidebarRef
}

func profileHash(input string) string {
	sum := sha256.Sum256([]byte(input))
	return fmt.Sprintf("%x", sum[:16])
}

// The caller holds p.mu. Never use a display name (not unique) as identity.
func (p *AtlassianPlugin) restoreSidebarLocked(cfg map[string]string) {
	if p.profiles == nil {
		p.profiles = make(map[string]string)
	}
	for k, v := range cfg {
		if strings.HasPrefix(k, "sidebar.") {
			p.profiles[k] = v
		}
	}
	if id := cfg["oauthProfile"]; id != "" {
		p.oauthProfile = id
	}
	if p.authMode == AuthModeOAuth2 && p.oauthProfile == "" {
		p.oauthProfile = rand.Text()
	}
	p.bindSidebarLocked()
}

func (p *AtlassianPlugin) bindSidebarLocked() {
	cl := p.client
	owner := strings.ToLower(cl.Email)
	if cl.AuthMode == AuthModeOAuth2 {
		owner = p.oauthProfile
	}
	if owner == "" {
		return
	}
	s := &cl.sidebar
	s.key = "sidebar." + profileHash(strings.Join([]string{cl.AuthMode, cl.CloudID, cl.SiteURL, owner}, "\x00"))
	var pref sidebarPrefs
	if json.Unmarshal([]byte(p.profiles[s.key]), &pref) == nil {
		s.prefs = pref
	}
}

func (s *sidebarState) snapshot() sidebarPrefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.prefs
	p.Recent = slices.Clone(p.Recent)
	p.Favorites = slices.Clone(p.Favorites)
	p.Pins = slices.Clone(p.Pins)
	p.Saved = slices.Clone(p.Saved)
	return p
}

// Serialize preference notifications as well as mutations. A slow old client
// is not allowed to write to the profile selected during the request.
func (p *AtlassianPlugin) changePrefs(cl *CloudClient, notify bool, apply func(*sidebarPrefs) error) error {
	p.sidebarWrite.Lock()
	defer p.sidebarWrite.Unlock()
	p.mu.Lock()
	if p.client != cl {
		p.mu.Unlock()
		return fmt.Errorf("登录站点已变化，请刷新后重试")
	}
	s := &cl.sidebar
	s.mu.Lock()
	err := apply(&s.prefs)
	raw, _ := json.Marshal(s.prefs)
	key := s.key
	s.mu.Unlock()
	if err != nil || key == "" || p.profiles[key] == string(raw) {
		p.mu.Unlock()
		return err
	}
	if p.profiles == nil {
		p.profiles = map[string]string{}
	}
	p.profiles[key] = string(raw)
	cfg := map[string]string{key: string(raw)}
	if cl.AuthMode == AuthModeOAuth2 {
		cfg["oauthProfile"] = p.oauthProfile
	}
	p.mu.Unlock()
	state := godeplugin.HostPersistStateParams{Config: cfg}
	if notify {
		state.RefreshLocal = true
	}
	p.persistHostState(state)
	return nil
}

func hasRef(list []sidebarRef, id string) bool {
	return slices.ContainsFunc(list, func(r sidebarRef) bool { return r.ID == id })
}

func omitRef(list []sidebarRef, id string) []sidebarRef {
	return slices.DeleteFunc(list, func(r sidebarRef) bool { return r.ID == id })
}

func refAction(ref sidebarRef, on bool) *godeplugin.ActionButton {
	id, icon, label := "sidebar.star", "star", "收藏"
	if ref.Key != "" {
		id, icon, label = "sidebar.pin", "pin", "固定到常用空间"
	}
	if on {
		label = "取消" + label
	}
	payload, _ := json.Marshal(ref)
	return &godeplugin.ActionButton{ID: id, Icon: icon, Label: label, Primary: on, Payload: string(payload)}
}

func (p *AtlassianPlugin) sidebarAction(cl *CloudClient, params godeplugin.ActionExecuteParams) (godeplugin.ActionExecuteResult, error) {
	var res godeplugin.ActionExecuteResult
	err := p.changePrefs(cl, false, func(pref *sidebarPrefs) error {
		switch params.ActionID {
		case "sidebar.pin", "sidebar.star":
			var r sidebarRef
			if json.Unmarshal([]byte(params.Payload), &r) != nil || !validWikiID(r.ID) || strings.TrimSpace(r.Title) == "" || (r.Key != "") != (params.ActionID == "sidebar.pin") {
				return fmt.Errorf("无效的文档或空间")
			}
			ref := &pref.Favorites
			if r.Key != "" {
				ref = &pref.Pins
			}
			on := !hasRef(*ref, r.ID)
			if on {
				if len(*ref) >= 100 {
					return fmt.Errorf("已达到 100 个收藏或固定项，请先移除不再使用的项目")
				}
				*ref = slices.Insert(*ref, 0, r)
			} else {
				*ref = omitRef(*ref, r.ID)
			}
			res.QuickAction = refAction(r, on)
			res.RefreshTabs = []string{"confluence"}
			res.Toast = "已" + refAction(r, !on).Label + " · " + r.Title
		case "sidebar.save":
			var preset godeplugin.ViewPreset
			if len(params.Payload) > 8192 || json.Unmarshal([]byte(params.Payload), &preset) != nil {
				return fmt.Errorf("无效的视图")
			}
			preset.Name = strings.TrimSpace(preset.Name)
			if preset.Name == "" || len([]rune(preset.Name)) > 40 {
				return fmt.Errorf("请填写 1 到 40 个字符的名称")
			}
			if len(pref.Saved) >= 20 {
				return fmt.Errorf("最多保存 20 个视图，请先删除不再使用的视图")
			}
			if slices.ContainsFunc(pref.Saved, func(x godeplugin.ViewPreset) bool { return x.Name == preset.Name }) {
				return fmt.Errorf("同名视图已存在")
			}
			pref.Saved = slices.Insert(pref.Saved, 0, preset)
			res.Toast = "已保存视图 · " + preset.Name
			res.RefreshTabs = []string{"jira"}
		case "sidebar.delete":
			pref.Saved = slices.DeleteFunc(pref.Saved, func(x godeplugin.ViewPreset) bool { return x.Name == params.Payload })
			res.RefreshTabs = []string{"jira"}
			res.Toast = "已移除视图 · " + params.Payload
		case "sidebar.clearRecent":
			pref.Recent = nil
			res.RefreshTabs = []string{"confluence"}
			res.Toast = "已清空最近阅读"
		default:
			return fmt.Errorf("未知的侧栏操作")
		}
		return nil
	})
	return res, err
}

func (p *AtlassianPlugin) recordReading(cl *CloudClient, doc *godeplugin.DocumentView) {
	id := strings.TrimPrefix(doc.URI, pluginRoot+"confluence/")
	if !validWikiID(id) {
		return
	}
	r := sidebarRef{ID: id, Title: doc.Title}
	if doc.Details == nil {
		doc.Details = &godeplugin.DocumentDetails{}
	}
	_ = p.changePrefs(cl, true, func(pref *sidebarPrefs) error {
		pref.Recent = slices.Insert(omitRef(pref.Recent, id), 0, r)
		pref.Recent = pref.Recent[:min(len(pref.Recent), 20)]
		for i, item := range pref.Favorites {
			if item.ID == id {
				pref.Favorites[i].Title = r.Title
			}
		}
		doc.Details.QuickAction = refAction(r, hasRef(pref.Favorites, id))
		return nil
	})
	for _, issue := range cl.sidebar.issueLinks() {
		if hasRef(issue.Pages, id) {
			doc.Details.Related = append(doc.Details.Related, godeplugin.LinkedItem{
				ID:          issue.Key,
				Title:       issue.Key,
				Subtitle:    issue.Title,
				DocumentURI: pluginRoot + "jira/" + issue.Key,
				ClickAction: &godeplugin.ActionButton{ID: "open_workspace", Label: "在工作台打开", Payload: issue.Key},
				SidebarTab:  "jira",
			})
		}
	}
}

func (s *sidebarState) issueLinks() []issuePages {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.links)
}

func (p *AtlassianPlugin) recordIssue(cl *CloudClient, doc godeplugin.DocumentView) {
	entry := issuePages{Key: doc.TabTitle, Title: trimPrefixKey(doc.Title, doc.TabTitle)}
	if !jiraKeyExactRe.MatchString(entry.Key) {
		return
	}
	for _, li := range doc.LinkedItems {
		if id, ok := strings.CutPrefix(li.DocumentURI, pluginRoot+"confluence/"); ok && validWikiID(id) {
			entry.Pages = append(entry.Pages, sidebarRef{ID: id, Title: li.Title})
		}
	}
	p.recordIssuePages(cl, entry)
}

func (p *AtlassianPlugin) recordWorkspaceIssueLinks(cl *CloudClient, detail *wsIssueDetail) {
	if cl == nil || detail == nil || !jiraKeyExactRe.MatchString(detail.Key) {
		return
	}
	entry := issuePages{Key: detail.Key, Title: detail.Summary}
	for _, doc := range detail.LinkedDocs {
		if validWikiID(doc.PageID) {
			entry.Pages = append(entry.Pages, sidebarRef{ID: doc.PageID, Title: doc.Title})
		}
	}
	p.recordIssuePages(cl, entry)
}

func (p *AtlassianPlugin) recordIssuePages(cl *CloudClient, entry issuePages) {
	s := &cl.sidebar
	s.mu.Lock()
	s.links = slices.DeleteFunc(s.links, func(l issuePages) bool { return l.Key == entry.Key })
	s.links = slices.Insert(s.links, 0, entry)
	s.links = s.links[:min(len(s.links), 30)]
	s.mu.Unlock()
	if current, _, _ := p.getClient(); current == cl {
		p.persistHostState(godeplugin.HostPersistStateParams{RefreshLocal: true})
	}
}
