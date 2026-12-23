package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// wsTransitionUnselectedID is a non-empty placeholder option ID for inline
// select controls because godeplugin.ValidSurfaceID rejects empty IDs.
const (
	wsTransitionUnselectedID = "__unselected__"
	wsTransitionCurrentID    = "__current__"

	defaultTransitionDelay = 5 * time.Second
	defaultTransitionTick  = 1 * time.Second
)

type wsDelayedTransition struct {
	ID             uint64
	IssueKey       string
	TransitionID   string
	TransitionName string
	ToName         string
	ToTone         string
	SecondsLeft    int
	timer          *time.Timer
}

func (dt *wsDelayedTransition) clone() *wsDelayedTransition {
	if dt == nil {
		return nil
	}
	cp := *dt
	cp.timer = nil
	return &cp
}

type wsRowTransitionMenu struct {
	IssueKey string
	Loading  bool
	Options  []wsTransitionOption
}

func (rm *wsRowTransitionMenu) clone() *wsRowTransitionMenu {
	if rm == nil {
		return nil
	}
	cp := *rm
	cp.Options = slices.Clone(rm.Options)
	return &cp
}

type wsPendingTransition struct {
	IssueKey       string
	TransitionID   string
	TransitionName string
	ToName         string
	Inputs         []transitionInput
	Values         map[string]string
}

func (pt *wsPendingTransition) clone() *wsPendingTransition {
	if pt == nil {
		return nil
	}
	cp := *pt
	if pt.Inputs != nil {
		cp.Inputs = make([]transitionInput, len(pt.Inputs))
		for i, in := range pt.Inputs {
			inCopy := in
			if in.Options != nil {
				inCopy.Options = slices.Clone(in.Options)
			}
			if in.choices != nil {
				inCopy.choices = make(map[string]transitionChoice, len(in.choices))
				for k, ch := range in.choices {
					if ch.Child != nil {
						childCopy := *ch.Child
						ch.Child = &childCopy
					}
					inCopy.choices[k] = ch
				}
			}
			cp.Inputs[i] = inCopy
		}
	}
	if pt.Values != nil {
		cp.Values = maps.Clone(pt.Values)
	}
	return &cp
}

func transitionNeedsPrompt(tr JiraTransition) bool {
	for id, f := range tr.Fields {
		if f.Required || tr.needsInput(id, f) {
			return true
		}
	}
	return false
}

func (s *jiraWorkspaceSession) beginTransition(ctx context.Context, cl *CloudClient, key, tid string) (openedForm bool, err error) {
	key = strings.ToUpper(strings.TrimSpace(key))
	tid = strings.TrimSpace(tid)
	if !jiraKeyExactRe.MatchString(key) || tid == "" {
		return false, fmt.Errorf("请选择有效的目标状态")
	}
	if cl == nil {
		return false, fmt.Errorf("未配置 Atlassian 连接")
	}

	trs, err := cl.GetJiraTransitions(ctx, key)
	if err != nil {
		return false, err
	}
	idx := slices.IndexFunc(trs, func(t JiraTransition) bool { return t.ID == tid })
	if idx < 0 {
		return false, fmt.Errorf("该状态转换已不可用，请刷新工单后重试")
	}
	tr := trs[idx]

	inputs, err := cl.transitionInputs(ctx, key, tr)
	if err != nil {
		return false, err
	}

	if len(inputs) > 0 {
		values := make(map[string]string, len(inputs))
		for _, in := range inputs {
			values[in.Key] = ""
		}
		pt := &wsPendingTransition{
			IssueKey:       key,
			TransitionID:   tr.ID,
			TransitionName: cmp.Or(strings.TrimSpace(tr.Name), strings.TrimSpace(tr.To.Name)),
			ToName:         strings.TrimSpace(tr.To.Name),
			Inputs:         inputs,
			Values:         values,
		}
		s.mu.Lock()
		s.pendingTransition = pt
		s.errMsg = ""
		s.notice = ""
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return true, nil
	}

	if err := cl.transitionJiraIssue(ctx, key, tid, nil); err != nil {
		return false, err
	}
	s.mu.Lock()
	if s.pendingTransition != nil {
		s.pendingTransition = nil
		s.markViewsDirtyLocked()
	}
	s.mu.Unlock()
	return false, nil
}

func (s *jiraWorkspaceSession) submitPendingTransition(ctx context.Context, cl *CloudClient) (issueKey string, err error) {
	s.mu.Lock()
	pt := s.pendingTransition.clone()
	s.mu.Unlock()

	if pt == nil {
		return "", fmt.Errorf("当前没有待确认的状态变更")
	}
	if cl == nil {
		return pt.IssueKey, fmt.Errorf("未配置 Atlassian 连接")
	}

	values := maps.Clone(pt.Values)
	for _, in := range pt.Inputs {
		if in.Type == "enum" && values[in.Key] == wsTransitionUnselectedID {
			values[in.Key] = ""
		}
	}

	fields, err := transitionValues(pt.Inputs, values)
	if err != nil {
		return pt.IssueKey, err
	}
	if err := cl.transitionJiraIssue(ctx, pt.IssueKey, pt.TransitionID, fields); err != nil {
		return pt.IssueKey, err
	}

	s.mu.Lock()
	if s.pendingTransition != nil && s.pendingTransition.IssueKey == pt.IssueKey && s.pendingTransition.TransitionID == pt.TransitionID {
		s.pendingTransition = nil
		s.markViewsDirtyLocked()
	}
	s.mu.Unlock()
	return pt.IssueKey, nil
}

func (s *jiraWorkspaceSession) setPendingTransitionField(fieldKey, value string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pendingTransition == nil {
		return false
	}
	isSelect := false
	known := false
	for _, in := range s.pendingTransition.Inputs {
		if in.Key == fieldKey {
			known = true
			isSelect = in.Type == "enum"
			break
		}
	}
	if !known {
		return false
	}
	if isSelect && value == wsTransitionUnselectedID {
		value = ""
	}
	if s.pendingTransition.Values == nil {
		s.pendingTransition.Values = make(map[string]string, len(s.pendingTransition.Inputs))
	}
	s.pendingTransition.Values[fieldKey] = value
	if isSelect {
		s.markViewsDirtyLocked()
	}
	return isSelect
}

func (s *jiraWorkspaceSession) cancelPendingTransition() {
	s.mu.Lock()
	if s.pendingTransition != nil {
		s.pendingTransition = nil
		s.markViewsDirtyLocked()
	}
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) effectiveTransitionTiming() (time.Duration, time.Duration) {
	s.mu.Lock()
	delay := s.transitionDelay
	tick := s.transitionTick
	s.mu.Unlock()
	if delay <= 0 {
		delay = defaultTransitionDelay
	}
	if tick <= 0 {
		tick = defaultTransitionTick
	}
	if tick > delay {
		tick = delay
	}
	return delay, tick
}

// scheduleDelayedTransition queues a no-required-field transition for 5s so the
// user can undo before any POST is sent to Jira. When events/1 is unavailable
// (sync hosts/tests), it executes immediately instead of stalling on a timer.
func (s *jiraWorkspaceSession) scheduleDelayedTransition(ctx context.Context, key string, tr wsTransitionOption) {
	key = strings.ToUpper(strings.TrimSpace(key))
	if !jiraKeyExactRe.MatchString(key) || strings.TrimSpace(tr.ID) == "" {
		s.setError("请选择有效的目标状态")
		return
	}
	if tr.NeedsFields || !s.plugin.eventsEnabled() {
		s.handleWebMessage(ctx, wsMessage{Op: "transition_immediate", Key: key, TransitionID: tr.ID})
		return
	}

	delay, tick := s.effectiveTransitionTiming()
	totalTicks := max(1, int((delay+tick-1)/tick))
	toName := cmp.Or(strings.TrimSpace(tr.ToName), strings.TrimSpace(tr.Name), tr.ID)
	trName := cmp.Or(strings.TrimSpace(tr.Name), toName)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if s.delayedTransition != nil && s.delayedTransition.timer != nil {
		s.delayedTransition.timer.Stop()
	}
	s.delayedSeq++
	id := s.delayedSeq
	dt := &wsDelayedTransition{
		ID:             id,
		IssueKey:       key,
		TransitionID:   tr.ID,
		TransitionName: trName,
		ToName:         toName,
		ToTone:         tr.StatusTone,
		SecondsLeft:    totalTicks,
	}
	dt.timer = time.AfterFunc(tick, func() {
		s.tickDelayedTransition(id, tick)
	})
	s.delayedTransition = dt
	s.rowTransition = nil
	s.errMsg = ""
	s.notice = ""
	s.markViewsDirtyLocked()
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) tickDelayedTransition(id uint64, tick time.Duration) {
	s.mu.Lock()
	if s.closed || s.delayedTransition == nil || s.delayedTransition.ID != id {
		s.mu.Unlock()
		return
	}
	s.delayedTransition.SecondsLeft--
	if s.delayedTransition.SecondsLeft > 0 {
		s.delayedTransition.timer = time.AfterFunc(tick, func() {
			s.tickDelayedTransition(id, tick)
		})
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		s.invalidateHost()
		return
	}
	if s.mutating {
		// Another mutation is still finishing; retry shortly instead of silently dropping.
		s.delayedTransition.SecondsLeft = 1
		s.delayedTransition.timer = time.AfterFunc(min(tick, 120*time.Millisecond), func() {
			s.tickDelayedTransition(id, tick)
		})
		s.mu.Unlock()
		return
	}
	key := s.delayedTransition.IssueKey
	tid := s.delayedTransition.TransitionID
	s.delayedTransition = nil
	baseCtx := s.sessionCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	s.markViewsDirtyLocked()
	s.mu.Unlock()

	s.commitTransitionAsync(baseCtx, key, tid, true)
}

func (s *jiraWorkspaceSession) cancelDelayedTransition() {
	s.mu.Lock()
	dt := s.delayedTransition
	if dt != nil && dt.timer != nil {
		dt.timer.Stop()
	}
	s.delayedTransition = nil
	if dt != nil {
		s.notice = fmt.Sprintf("已撤销：未向 Jira 提交 %s 的状态变更", dt.IssueKey)
		s.noticeTone = "muted"
		s.errMsg = ""
		s.markViewsDirtyLocked()
	}
	s.mu.Unlock()
}

func (s *jiraWorkspaceSession) commitDelayedTransitionNow(ctx context.Context) {
	s.mu.Lock()
	if s.mutating {
		s.notice = "上一个操作正在提交中，请稍候…"
		s.noticeTone = "muted"
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return
	}
	dt := s.delayedTransition
	if dt != nil && dt.timer != nil {
		dt.timer.Stop()
	}
	s.delayedTransition = nil
	s.markViewsDirtyLocked()
	s.mu.Unlock()
	if dt == nil {
		return
	}
	s.commitTransitionAsync(ctx, dt.IssueKey, dt.TransitionID, false)
}

func (s *jiraWorkspaceSession) commitTransitionAsync(ctx context.Context, key, tid string, notifyNow bool) {
	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.setError("请先在 Atlassian 侧边栏或插件设置中完成登录")
		if notifyNow {
			s.invalidateHost()
		}
		return
	}
	s.runAsyncOrSync(ctx, "正在变更 "+key+" 状态…", notifyNow, true, func(runCtx context.Context, _ uint64) {
		openedForm, err := s.beginTransition(runCtx, cl, key, tid)
		if err != nil {
			s.setError("状态变更失败：" + err.Error())
			return
		}
		if openedForm {
			if s.renderer == "webview" {
				s.cancelPendingTransition()
				s.setError("该状态变更需补充必填项，请切换至原生工作台或在工单详情页点击「变更状态」完成")
			}
			return
		}
		s.refreshAfterMutationParallel(runCtx, key)
		s.setNotice(key+" 状态已更新", "ok")
	})
}

func (s *jiraWorkspaceSession) openRowTransitionPicker(ctx context.Context, rawKey string) {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	if !jiraKeyExactRe.MatchString(key) {
		return
	}
	s.mu.Lock()
	if s.rowTransition != nil && strings.EqualFold(s.rowTransition.IssueKey, key) {
		s.rowTransition = nil
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return
	}
	// Fast path: if picking for active issue, reuse already loaded transitions.
	if s.activeIssue != nil && strings.EqualFold(s.activeIssue.Key, key) && len(s.activeIssue.Transitions) > 0 {
		s.rowTransition = &wsRowTransitionMenu{
			IssueKey: key,
			Loading:  false,
			Options:  slices.Clone(s.activeIssue.Transitions),
		}
		s.markViewsDirtyLocked()
		s.mu.Unlock()
		return
	}
	s.rowTransition = &wsRowTransitionMenu{IssueKey: key, Loading: true}
	s.markViewsDirtyLocked()
	s.mu.Unlock()

	cl, _, _ := s.plugin.getClient()
	if cl == nil || !cl.Configured() {
		s.mu.Lock()
		s.rowTransition = nil
		s.mu.Unlock()
		s.setError("请先在 Atlassian 侧边栏或插件设置中完成登录")
		return
	}
	s.runAsyncOrSync(ctx, "正在读取 "+key+" 可用流转…", false, false, func(runCtx context.Context, _ uint64) {
		trs, err := cl.GetJiraTransitions(runCtx, key)
		if err != nil {
			s.mu.Lock()
			if s.rowTransition != nil && strings.EqualFold(s.rowTransition.IssueKey, key) {
				s.rowTransition = nil
			}
			s.mu.Unlock()
			s.setError("读取流转状态失败：" + err.Error())
			return
		}
		opts := buildWSTransitionOptions(trs)
		s.mu.Lock()
		if s.rowTransition != nil && strings.EqualFold(s.rowTransition.IssueKey, key) {
			s.rowTransition = &wsRowTransitionMenu{
				IssueKey: key,
				Loading:  false,
				Options:  opts,
			}
			s.markViewsDirtyLocked()
		}
		s.mu.Unlock()
	})
}

func buildWSTransitionOptions(trs []JiraTransition) []wsTransitionOption {
	seen := make(map[string]bool, len(trs))
	out := make([]wsTransitionOption, 0, len(trs))
	for _, t := range trs {
		tid := strings.TrimSpace(t.ID)
		if tid == "" || seen[tid] || !godeplugin.ValidSurfaceID("tr:"+tid) {
			continue
		}
		seen[tid] = true
		toName := strings.TrimSpace(t.To.Name)
		name := strings.TrimSpace(t.Name)
		if toName == "" {
			toName = name
		}
		out = append(out, wsTransitionOption{
			ID:          tid,
			Name:        cmp.Or(name, toName, tid),
			ToName:      toName,
			StatusTone:  statusTone(t.To.StatusCategory.Key),
			NeedsFields: transitionNeedsPrompt(t),
		})
	}
	return out
}

func formatTransitionOptionTitle(tr wsTransitionOption) string {
	toName := cmp.Or(strings.TrimSpace(tr.ToName), strings.TrimSpace(tr.Name), tr.ID)
	name := strings.TrimSpace(tr.Name)
	lbl := "→ " + toName
	if name != "" && !strings.EqualFold(name, toName) {
		lbl += " · " + name
	}
	if tr.NeedsFields {
		lbl += "（需填项）"
	}
	return lbl
}

func hasFormalDesignDoc(docs []wsLinkedDoc) bool {
	for _, d := range docs {
		if d.Kind == "design" {
			return true
		}
	}
	return false
}

func renderDelayedTransitionBar(dt *wsDelayedTransition, busy bool) godeplugin.Node {
	msg := fmt.Sprintf("%d 秒后将 %s 流转到「%s」（%s），期间可随时撤销", dt.SecondsLeft, dt.IssueKey, dt.ToName, dt.TransitionName)
	return godeplugin.Node{
		ID:   "pending_commit_card",
		Type: "card",
		Props: godeplugin.NodeProps{
			Padding: 10,
			Card:    &godeplugin.CardProps{},
		},
		Children: []godeplugin.Node{
			{
				ID:    "pending_commit_bar",
				Type:  "row",
				Props: godeplugin.NodeProps{Gap: 8},
				Children: []godeplugin.Node{
					{ID: "pending_commit_badge", Type: "badge", Props: godeplugin.NodeProps{Text: "待提交", Tone: "warning"}},
					{ID: "pending_commit_text", Type: "text", Props: godeplugin.NodeProps{Text: msg, Tone: "warning", Grow: 1}},
					{ID: "tr_undo", Type: "button", Props: godeplugin.NodeProps{Text: "撤销", Tone: "accent", Disabled: busy}, Events: []string{"activate"}},
					{ID: "tr_commit_now", Type: "button", Props: godeplugin.NodeProps{Text: "立即提交", Disabled: busy}, Events: []string{"activate"}},
				},
			},
		},
	}
}

func buildSubIssueActionRows(prefix string, items []wsIssueSummary, activeKey string, delayed *wsDelayedTransition, pending *wsPendingTransition, rowTr *wsRowTransitionMenu, mutating bool) (nodes []godeplugin.Node, renderedDelayed bool, renderedPending bool) {
	const maxRows = 40
	limit := len(items)
	if limit > maxRows {
		limit = maxRows
	}
	nodes = make([]godeplugin.Node, 0, limit+2)
	seen := make(map[string]bool, limit)
	for _, item := range items[:limit] {
		key := strings.ToUpper(strings.TrimSpace(item.Key))
		if key == "" || seen[key] || !godeplugin.ValidSurfaceID(prefix+"_row:"+key) {
			continue
		}
		seen[key] = true
		titleTone := ""
		if strings.EqualFold(key, activeKey) {
			titleTone = "accent"
		}
		statusText := cmp.Or(strings.TrimSpace(item.Status), "未知")
		statusTone := jiraNativeTone(item.StatusTone)
		if delayed != nil && strings.EqualFold(delayed.IssueKey, key) {
			statusText = delayed.ToName + " (待提交)"
			statusTone = "warning"
		}
		rowChildren := make([]godeplugin.Node, 0, 4)
		rowChildren = append(rowChildren,
			godeplugin.Node{
				ID:     prefix + "_open:" + key,
				Type:   "button",
				Props:  godeplugin.NodeProps{Text: truncateRunes(key+" · "+item.Summary, 38), Tone: titleTone},
				Events: []string{"activate"},
			},
			godeplugin.Node{
				ID:    prefix + "_spacer:" + key,
				Type:  "text",
				Props: godeplugin.NodeProps{Text: "", Grow: 1},
			},
		)
		if metaText := strings.TrimSpace(item.Assignee); metaText != "" {
			rowChildren = append(rowChildren, godeplugin.Node{
				ID:    prefix + "_meta:" + key,
				Type:  "badge",
				Props: godeplugin.NodeProps{Text: truncateUTF8Bytes(metaText, 48), Tone: "muted"},
			})
		}
		rowChildren = append(rowChildren, godeplugin.Node{
			ID:     prefix + "_tr_pick:" + key,
			Type:   "button",
			Props:  godeplugin.NodeProps{Text: statusText + " ▾", Tone: statusTone, Disabled: mutating},
			Events: []string{"activate"},
		})
		nodes = append(nodes, godeplugin.Node{
			ID:       prefix + "_row:" + key,
			Type:     "row",
			Props:    godeplugin.NodeProps{Gap: 6},
			Children: rowChildren,
		})
		if rowTr != nil && strings.EqualFold(rowTr.IssueKey, key) {
			barChildren := make([]godeplugin.Node, 0, len(rowTr.Options)+3)
			if rowTr.Loading {
				barChildren = append(barChildren,
					godeplugin.Node{ID: prefix + "_tr_loading:" + key, Type: "text", Props: godeplugin.NodeProps{Text: "正在加载 " + key + " 的可用流转…", Tone: "muted", Grow: 1}},
					godeplugin.Node{ID: prefix + "_tr_close", Type: "button", Props: godeplugin.NodeProps{Text: "取消"}, Events: []string{"activate"}},
				)
			} else if len(rowTr.Options) == 0 {
				barChildren = append(barChildren,
					godeplugin.Node{ID: prefix + "_tr_empty:" + key, Type: "text", Props: godeplugin.NodeProps{Text: key + " 当前无可用状态流转", Tone: "muted", Grow: 1}},
					godeplugin.Node{ID: prefix + "_tr_close", Type: "button", Props: godeplugin.NodeProps{Text: "收起"}, Events: []string{"activate"}},
				)
			} else {
				barChildren = append(barChildren, godeplugin.Node{
					ID: prefix + "_tr_lbl:" + key, Type: "badge", Props: godeplugin.NodeProps{Text: "流转 " + key, Tone: "muted"},
				})
				for i, opt := range rowTr.Options {
					if i >= 5 {
						break
					}
					btnID := prefix + "_tr:" + key + ":" + opt.ID
					if !godeplugin.ValidSurfaceID(btnID) {
						continue
					}
					barChildren = append(barChildren, godeplugin.Node{
						ID:     btnID,
						Type:   "button",
						Props:  godeplugin.NodeProps{Text: formatTransitionOptionTitle(opt), Disabled: mutating},
						Events: []string{"activate"},
					})
				}
				barChildren = append(barChildren,
					godeplugin.Node{ID: prefix + "_tr_close", Type: "button", Props: godeplugin.NodeProps{Text: "取消"}, Events: []string{"activate"}},
				)
			}
			nodes = append(nodes, godeplugin.Node{
				ID:       prefix + "_tr_bar:" + key,
				Type:     "row",
				Props:    godeplugin.NodeProps{Gap: 6},
				Children: barChildren,
			})
		}
		if delayed != nil && !renderedDelayed && !strings.EqualFold(delayed.IssueKey, activeKey) && strings.EqualFold(delayed.IssueKey, key) {
			nodes = append(nodes, renderDelayedTransitionBar(delayed, mutating))
			renderedDelayed = true
		}
		if pending != nil && !renderedPending && !strings.EqualFold(pending.IssueKey, activeKey) && strings.EqualFold(pending.IssueKey, key) {
			nodes = append(nodes, renderInlineTransitionCardBusy(pending, mutating))
			renderedPending = true
		}
	}
	if len(items) > maxRows {
		nodes = append(nodes, godeplugin.Node{
			ID:    prefix + "_overflow_hint",
			Type:  "text",
			Props: godeplugin.NodeProps{Text: fmt.Sprintf("已展示前 %d 项（共 %d 项），可使用上方筛选缩小范围。", maxRows, len(items)), Tone: "muted"},
		})
	}
	return nodes, renderedDelayed, renderedPending
}

func renderInlineTransitionCard(pt *wsPendingTransition) godeplugin.Node {
	return renderInlineTransitionCardBusy(pt, false)
}

func renderInlineTransitionCardBusy(pt *wsPendingTransition, busy bool) godeplugin.Node {
	if pt == nil {
		return godeplugin.Node{
			ID:    "tr_form_card",
			Type:  "card",
			Props: godeplugin.NodeProps{Card: &godeplugin.CardProps{Title: "补充必填项"}},
		}
	}

	title := truncateUTF8Bytes(fmt.Sprintf("补充必填项：%s → %s", pt.TransitionName, cmp.Or(pt.ToName, pt.TransitionName)), 512)
	subtitle := truncateUTF8Bytes(pt.IssueKey+" · 填写后点击确认变更", 512)

	children := make([]godeplugin.Node, 0, len(pt.Inputs)+1)
	for _, in := range pt.Inputs {
		label := cmp.Or(strings.TrimSpace(in.Label), in.Key)
		fieldID := "tr_field:" + in.Key
		if in.Type == "enum" {
			options := make([]godeplugin.Option, 0, len(in.Options)+1)
			options = append(options, godeplugin.Option{
				ID:    wsTransitionUnselectedID,
				Title: "请选择 " + label + "…",
			})
			validIDs := make(map[string]bool, len(in.Options)+1)
			validIDs[wsTransitionUnselectedID] = true
			for _, o := range in.Options {
				if !godeplugin.ValidSurfaceID(o) || validIDs[o] {
					continue
				}
				validIDs[o] = true
				options = append(options, godeplugin.Option{ID: o, Title: o})
			}
			val := pt.Values[in.Key]
			if !validIDs[val] {
				val = wsTransitionUnselectedID
			}
			children = append(children, godeplugin.Node{
				ID:   fieldID,
				Type: "select",
				Props: godeplugin.NodeProps{
					Label:   label,
					Value:   val,
					Options: options,
				},
				Events: []string{"change"},
			})
		} else {
			children = append(children, godeplugin.Node{
				ID:   fieldID,
				Type: "input",
				Props: godeplugin.NodeProps{
					Label:       label,
					Value:       pt.Values[in.Key],
					Placeholder: cmp.Or(in.Placeholder, "请输入 "+label+"…"),
				},
				Events: []string{"change"},
			})
		}
	}

	children = append(children, godeplugin.Node{
		ID:    "tr_form_actions",
		Type:  "row",
		Props: godeplugin.NodeProps{Gap: 6},
		Children: []godeplugin.Node{
			{ID: "tr_confirm", Type: "button", Props: godeplugin.NodeProps{Text: "确认变更", Disabled: busy}, Events: []string{"activate"}},
			{ID: "tr_cancel", Type: "button", Props: godeplugin.NodeProps{Text: "取消", Disabled: busy}, Events: []string{"activate"}},
		},
	})

	return godeplugin.Node{
		ID:   "tr_form_card",
		Type: "card",
		Props: godeplugin.NodeProps{
			Card: &godeplugin.CardProps{
				Title:    title,
				Subtitle: subtitle,
			},
		},
		Children: children,
	}
}
