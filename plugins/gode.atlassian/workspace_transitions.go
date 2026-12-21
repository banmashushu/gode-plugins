package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/banmashushu/gode-plugins/pkg/godeplugin"
)

// wsTransitionUnselectedID is a non-empty placeholder option ID for inline
// select controls because godeplugin.ValidSurfaceID rejects empty IDs.
const wsTransitionUnselectedID = "__unselected__"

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
