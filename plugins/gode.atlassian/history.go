package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Time changes may be returned as seconds or a quoted number of seconds.
type jiraChangeValue string

func (v *jiraChangeValue) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '"' || string(raw) == "null" {
		return json.Unmarshal(raw, (*string)(v))
	}
	*v = jiraChangeValue(raw)
	return nil
}

type jiraChange struct {
	Author  JiraUser `json:"author"`
	Created string   `json:"created"`
	Items   []struct {
		Field      string          `json:"field"`
		FieldID    string          `json:"fieldId"`
		From       jiraChangeValue `json:"from"`
		FromString jiraChangeValue `json:"fromString"`
		To         jiraChangeValue `json:"to"`
		ToString   jiraChangeValue `json:"toString"`
	} `json:"items"`
}

// Changelog values are plain text, including old descriptions and link labels.
var jiraTimeEscaper = strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "`", "\\`", "<", "\\<", ">", "\\>")

func jiraTimeText(s string) string {
	return jiraTimeEscaper.Replace(strings.Join(strings.Fields(s), " "))
}

func jiraHistoryMarkdown(key string, changes []jiraChange) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[返回工单](%s) · [管理工时](%s)\n\n", jiraTimeURI("jira", key), jiraTimeURI("time", key))
	if len(changes) == 0 {
		b.WriteString("暂无改动历史。")
	}
	for i := len(changes) - 1; i >= 0; i-- {
		change := changes[i]
		fmt.Fprintf(&b, "### %s · %s\n\n", jiraTimeLocal(change.Created), jiraTimeText(cmp.Or(change.Author.DisplayName, "未知用户")))
		for _, item := range change.Items {
			field := cmp.Or(item.Field, item.FieldID, "字段")
			id := strings.ReplaceAll(strings.ToLower(cmp.Or(item.FieldID, item.Field)), " ", "")
			timeField := true
			switch id {
			case "timeoriginalestimate", "originalestimate":
				field = "原始预估"
			case "timeestimate", "remainingestimate":
				field = "剩余预估"
			case "timespent":
				field = "已用工时"
			default:
				timeField = false
			}
			value := func(display, raw jiraChangeValue) string {
				text := cmp.Or(strings.TrimSpace(string(display)), strings.TrimSpace(string(raw)), "—")
				if timeField {
					if seconds, err := strconv.ParseInt(text, 10, 64); err == nil && seconds >= 0 {
						return jiraTimeDuration("", &seconds)
					}
				}
				return jiraTimeText(text)
			}
			fmt.Fprintf(&b, "- **%s** %s → %s\n", jiraTimeText(field), value(item.FromString, item.From), value(item.ToString, item.To))
		}
		b.WriteString("\n")
	}
	return b.String()
}
