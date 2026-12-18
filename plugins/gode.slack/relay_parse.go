package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	reChannelCursor   = regexp.MustCompile(`(?i)cursor:\s*["` + "`" + `]?([A-Za-z0-9_=+/.-]+)["` + "`" + `]?`)
	reChannelHeader   = regexp.MustCompile(`^Channel:\s*#?([^\s(]+)\s*\(([A-Za-z0-9]+)\)`)
	reMessageHeader   = regexp.MustCompile(`^===\s*(?:Message|Reply|Parent Message)\s+from\s+(.+?)\s+at\s+(.+?)\s*===$`)
	reAuthorFull      = regexp.MustCompile(`^(.+?)\s*<([^>]+)>\s*\(([A-Za-z0-9]+)\)$`)
	reAuthorWithID    = regexp.MustCompile(`^(.+?)\s*\(([A-Za-z0-9]+)\)$`)
	reSearchChannel   = regexp.MustCompile(`^Channel:\s*#?(.+?)\s*\(ID:\s*([A-Za-z0-9]+)\)`)
	reSearchPermalink = regexp.MustCompile(`\[[^\]]*\]\((https?://[^)]+)\)`)
	reSlackUserTag    = regexp.MustCompile(`<@([A-Za-z0-9]+)\|([^>]+)>`)
	reSlackUserBare   = regexp.MustCompile(`<@([A-Za-z0-9]+)>`)
	reSlackChanTag    = regexp.MustCompile(`<#([A-Za-z0-9]+)\|([^>]+)>`)
	reSlackLinkLabel  = regexp.MustCompile(`<(https?://[^|>]+)\|([^>]+)>`)
	reSlackLinkBare   = regexp.MustCompile(`<(https?://[^>]+)>`)
	reSlackSpecial    = regexp.MustCompile(`<!([a-z]+)(?:\|([^>]+))?>`)
	reJiraKey         = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-\d+\b`)
	reCodeRef         = regexp.MustCompile(`\b(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|ts|tsx|js|jsx|py|rb|rs|java|kt|sql|yaml|yml|json)(?::\d+)?\b`)
	reSlackArchiveURL = regexp.MustCompile(`^/archives/([A-Za-z0-9]+)(?:/p(\d{10,}))?`)
	// Slack emoji shortcode -> Unicode emoji rendering for native UI readability.
	slackEmojiMap = map[string]string{
		"joy": "😂", "eyes": "👀", "thankyou": "🙏", "pray": "🙏", "thanks": "🙏",
		"+1": "👍", "thumbsup": "👍", "-1": "👎", "thumbsdown": "👎",
		"white_check_mark": "✅", "heavy_check_mark": "✔️", "ok_hand": "👌", "ok": "🆗",
		"fire": "🔥", "rocket": "🚀", "tada": "🎉", "100": "💯", "clap": "👏",
		"heart": "❤️", "blue_heart": "💙", "green_heart": "💚", "sparkles": "✨",
		"smile": "😄", "grin": "😁", "grinning": "😀", "sweat_smile": "😅", "rofl": "🤣",
		"slightly_smiling_face": "🙂", "wink": "😉", "blush": "😊", "sob": "😭", "cry": "😢",
		"thinking_face": "🤔", "facepalm": "🤦", "shrug": "🤷", "wave": "👋", "muscle": "💪",
		"warning": "⚠️", "x": "❌", "bangbang": "‼️", "question": "❓", "bulb": "💡",
		"star": "⭐", "star2": "🌟", "zap": "⚡", "bug": "🐛", "wrench": "🔧", "memo": "📝",
		"hourglass": "⏳", "alarm_clock": "⏰", "check": "✅", "saluting_face": "🫡",
		"raised_hands": "🙌", "partying_face": "🥳", "melting_face": "🫠", "sunglasses": "😎",
		"hugging_face": "🤗", "exploding_head": "🤯", "laughing": "😆", "relaxed": "☺️",
		"bowtie": "🎀", "shipit": "🐿️", "lgtm": "👍", "done": "✅",
	}
	reEmojiShortcode = regexp.MustCompile(`:([a-z0-9_+\-]+):`)
)

// renderSlackEmojis converts common Slack :shortcode: tokens into Unicode emojis.
func renderSlackEmojis(s string) string {
	return reEmojiShortcode.ReplaceAllStringFunc(s, func(m string) string {
		code := strings.ToLower(strings.Trim(m, ":"))
		if em, ok := slackEmojiMap[code]; ok {
			return em
		}
		return m
	})
}

func formatReactionLabel(name string, count int) string {
	key := strings.ToLower(strings.Trim(strings.TrimSpace(name), ":"))
	disp := ":" + key + ":"
	if em, ok := slackEmojiMap[key]; ok {
		disp = em
	}
	if count > 1 {
		return fmt.Sprintf("%s %d", disp, count)
	}
	return disp
}

// formatCompactMsgTime turns verbose timestamps like "2026-12-18 15:09:05 CST"
// into compact "15:09" (today) or "11-23 14:40" (other days).
func formatCompactMsgTime(timeText, ts string) string {
	if ts != "" {
		secStr, _, _ := strings.Cut(strings.TrimSpace(ts), ".")
		if sec, err := strconv.ParseInt(secStr, 10, 64); err == nil && sec > 0 {
			t := time.Unix(sec, 0).Local()
			now := time.Now().Local()
			if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
				return t.Format("15:04")
			}
			if t.Year() == now.Year() {
				return t.Format("01-02 15:04")
			}
			return t.Format("2006-01-02 15:04")
		}
	}
	s := strings.TrimSpace(timeText)
	if s == "" {
		return ""
	}
	fields := strings.Fields(s)
	if len(fields) >= 2 && len(fields[0]) == 10 && len(fields[1]) >= 5 {
		today := time.Now().Local().Format("2006-01-02")
		if fields[0] == today {
			return fields[1][:5]
		}
		return fields[0][5:] + " " + fields[1][:5]
	}
	return truncateRunes(s, 18)
}

// extractMCPToolPayload unwraps standard MCP tool_result content blocks into a single text payload.
func extractMCPToolPayload(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil && len(blocks) > 0 {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return trimmed
}

func unwrapJSONTextField(payload string, keys ...string) (string, map[string]any) {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" {
		return "", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return trimmed, nil
	}
	for _, k := range keys {
		if v, ok := obj[k]; ok {
			if s, ok := v.(string); ok {
				return s, obj
			}
		}
	}
	return trimmed, obj
}

// parseRelayChannels parses the markdown/JSON response emitted by mcp.slack.com slack_list_user_channels.
func parseRelayChannels(payload string) ChannelPage {
	text, obj := unwrapJSONTextField(payload, "result", "results", "channels")
	var page ChannelPage

	// Fallback if structured JSON array of channels was returned directly.
	if obj != nil {
		if arr, ok := obj["channels"].([]any); ok && len(arr) > 0 {
			for _, item := range arr {
				switch v := item.(type) {
				case string:
					page.Channels = append(page.Channels, Channel{ID: v, Name: v, Kind: "public"})
				case map[string]any:
					ch := Channel{
						ID:      strField(v, "id"),
						Name:    strField(v, "name"),
						Kind:    normalizeChannelKind(strField(v, "type")),
						Topic:   strField(v, "topic"),
						Purpose: strField(v, "purpose"),
					}
					if ch.ID != "" || ch.Name != "" {
						if ch.ID == "" {
							ch.ID = ch.Name
						}
						if ch.Name == "" {
							ch.Name = ch.ID
						}
						page.Channels = append(page.Channels, ch)
					}
				}
			}
			if cur := strField(obj, "next_cursor"); cur != "" {
				page.NextCursor = cur
				page.HasMore = true
			}
			if len(page.Channels) > 0 {
				return page
			}
		}
	}

	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var cur *Channel
	flush := func() {
		if cur != nil && (cur.ID != "" || cur.Name != "") {
			if cur.ID == "" {
				cur.ID = cur.Name
			}
			if cur.Name == "" {
				cur.Name = cur.ID
			}
			if cur.Kind == "" {
				cur.Kind = "public"
			}
			page.Channels = append(page.Channels, *cur)
		}
		cur = nil
	}

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "### ") {
			flush()
			heading := strings.TrimSpace(strings.TrimPrefix(line, "### "))
			name := strings.TrimPrefix(strings.TrimPrefix(heading, "#"), "@")
			name = strings.TrimSpace(name)
			if strings.HasPrefix(strings.ToLower(name), "dm with ") {
				name = strings.TrimSpace(name[len("dm with "):])
			}
			cur = &Channel{Name: name}
			continue
		}
		if strings.HasPrefix(line, "---") {
			flush()
			continue
		}
		if cur != nil && strings.HasPrefix(line, "- ") {
			entry := strings.TrimSpace(strings.TrimPrefix(line, "- "))
			entry = strings.ReplaceAll(entry, "**", "")
			k, v, ok := strings.Cut(entry, ":")
			if !ok {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.TrimSpace(v)
			switch key {
			case "id":
				cur.ID = val
			case "type":
				cur.Kind = normalizeChannelKind(val)
			case "topic":
				cur.Topic = val
			case "purpose":
				cur.Purpose = val
			case "archived":
				cur.IsArchived = strings.EqualFold(val, "yes") || strings.EqualFold(val, "true")
			case "members":
				if fields := strings.Fields(val); len(fields) > 0 {
					if n, err := strconv.Atoi(fields[0]); err == nil {
						cur.NumMembers = n
						continue
					}
				}
				members := formatGroupDMMembers(val)
				if members != "" {
					if cur.Topic == "" {
						cur.Topic = members
					}
					if cur.Name == "" || strings.EqualFold(cur.Name, "group dm") || strings.EqualFold(cur.Name, "mpim") {
						cur.Name = members
					}
				}
			}
			continue
		}
		if strings.Contains(strings.ToLower(line), "cursor:") {
			if m := reChannelCursor.FindStringSubmatch(line); len(m) == 2 {
				page.NextCursor = m[1]
				page.HasMore = true
			}
		}
	}
	flush()
	return page
}

func normalizeChannelKind(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "private"):
		return "private"
	case strings.Contains(s, "group") || s == "mpim":
		return "mpim"
	case strings.Contains(s, "direct") || s == "im" || s == "dm":
		return "im"
	default:
		return "public"
	}
}

// parseRelayMessages parses mcp.slack.com slack_read_channel and slack_read_thread payloads.
func parseRelayMessages(payload string, fallbackChannelID string) MessagePage {
	text, obj := unwrapJSONTextField(payload, "messages", "result", "results")
	page := MessagePage{ChannelID: fallbackChannelID}

	if obj != nil {
		if pi, ok := obj["pagination_info"].(string); ok {
			if m := reChannelCursor.FindStringSubmatch(pi); len(m) == 2 {
				page.NextCursor = m[1]
				page.HasMore = true
			}
		}
		if cur := strField(obj, "next_cursor"); cur != "" {
			page.NextCursor = cur
			page.HasMore = true
		}
	}

	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var cur *Message
	var bodyLines []string
	flush := func() {
		if cur != nil {
			cur.Text = strings.TrimSpace(strings.Join(bodyLines, "\n"))
			if cur.ChannelID == "" {
				cur.ChannelID = page.ChannelID
			}
			if cur.ChannelName == "" {
				cur.ChannelName = page.ChannelName
			}
			page.Messages = append(page.Messages, *cur)
		}
		cur = nil
		bodyLines = nil
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if cur == nil && page.ChannelName == "" {
			if m := reChannelHeader.FindStringSubmatch(trimmed); len(m) == 3 {
				page.ChannelName = m[1]
				if page.ChannelID == "" {
					page.ChannelID = m[2]
				}
				continue
			}
		}
		if m := reMessageHeader.FindStringSubmatch(trimmed); len(m) == 3 {
			flush()
			author, email, uid := parseAuthorHeader(m[1])
			cur = &Message{
				ChannelID:   page.ChannelID,
				ChannelName: page.ChannelName,
				Author:      author,
				AuthorEmail: email,
				AuthorID:    uid,
				TimeText:    strings.TrimSpace(m[2]),
			}
			continue
		}
		if cur == nil {
			if strings.Contains(strings.ToLower(trimmed), "cursor:") {
				if m := reChannelCursor.FindStringSubmatch(trimmed); len(m) == 2 {
					page.NextCursor = m[1]
					page.HasMore = true
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			line := strings.TrimPrefix(trimmed, ">")
			line = strings.TrimPrefix(line, " ")
			bodyLines = append(bodyLines, formatSlackMrkdwn(line))
			continue
		}
		if len(bodyLines) == 0 {
			lower := strings.ToLower(trimmed)
			switch {
			case strings.HasPrefix(lower, "message ts:") || strings.HasPrefix(lower, "message_ts:"):
				_, val, _ := strings.Cut(trimmed, ":")
				cur.TS = strings.TrimSpace(val)
				continue
			case strings.HasPrefix(lower, "thread ts:") || strings.HasPrefix(lower, "thread_ts:"):
				_, val, _ := strings.Cut(trimmed, ":")
				cur.ThreadTS = strings.TrimSpace(val)
				continue
			case strings.HasPrefix(lower, "reply count:") || strings.HasPrefix(lower, "replies:"):
				_, val, _ := strings.Cut(trimmed, ":")
				if fields := strings.Fields(strings.TrimSpace(val)); len(fields) > 0 {
					if n, err := strconv.Atoi(fields[0]); err == nil {
						cur.ReplyCount = n
					}
				}
				continue
			case strings.HasPrefix(lower, "permalink:"):
				if m := reSearchPermalink.FindStringSubmatch(trimmed); len(m) == 2 {
					cur.Permalink = m[1]
				} else {
					_, val, _ := strings.Cut(trimmed, ":")
					cur.Permalink = strings.TrimSpace(val)
				}
				continue
			case strings.HasPrefix(lower, "reactions:"):
				_, val, _ := strings.Cut(trimmed, ":")
				cur.Reactions = parseReactionSummary(val)
				continue
			}
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "reactions:") {
			_, val, _ := strings.Cut(trimmed, ":")
			cur.Reactions = append(cur.Reactions, parseReactionSummary(val)...)
			continue
		}
		if trimmed != "" && !strings.HasPrefix(trimmed, "---") {
			if strings.Contains(strings.ToLower(trimmed), "cursor:") {
				if m := reChannelCursor.FindStringSubmatch(trimmed); len(m) == 2 {
					page.NextCursor = m[1]
					page.HasMore = true
					continue
				}
			}
			bodyLines = append(bodyLines, formatSlackMrkdwn(rawLine))
		}
	}
	flush()
	return page
}

// parseRelaySearch parses mcp.slack.com slack_search_public / slack_search_public_and_private payloads.
func parseRelaySearch(payload string, query string) SearchPage {
	text, _ := unwrapJSONTextField(payload, "results", "result", "messages")
	page := SearchPage{Query: query}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")

	var cur *SearchHit
	var bodyLines []string
	inText := false
	flush := func() {
		if cur != nil && (cur.ChannelID != "" || cur.Text != "" || len(bodyLines) > 0) {
			cur.Text = strings.TrimSpace(strings.Join(bodyLines, "\n"))
			page.Hits = append(page.Hits, *cur)
		}
		cur = nil
		bodyLines = nil
		inText = false
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "### Result ") {
			flush()
			cur = &SearchHit{}
			continue
		}
		if trimmed == "---" {
			flush()
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(trimmed, "Context after:") || strings.HasPrefix(trimmed, "Context before:") {
			inText = false
			continue
		}
		if inText && strings.HasPrefix(trimmed, ">") {
			line := strings.TrimPrefix(trimmed, ">")
			line = strings.TrimPrefix(line, " ")
			bodyLines = append(bodyLines, formatSlackMrkdwn(line))
			continue
		}
		if m := reSearchChannel.FindStringSubmatch(trimmed); len(m) == 3 {
			rawName := strings.TrimSpace(m[1])
			cur.ChannelName = rawName
			cur.ChannelID = m[2]
			lowerName := strings.ToLower(rawName)
			switch {
			case lowerName == "dm" || strings.HasPrefix(lowerName, "dm with "):
				cur.ChannelKind = "im"
			case lowerName == "group dm" || strings.HasPrefix(lowerName, "mpdm-"):
				cur.ChannelKind = "mpim"
			default:
				cur.ChannelKind = "public"
			}
			continue
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "participants:"):
			_, val, _ := strings.Cut(trimmed, ":")
			cur.Participants = parseParticipantNames(val)
		case strings.HasPrefix(lower, "from:"):
			_, val, _ := strings.Cut(trimmed, ":")
			val = strings.ReplaceAll(val, "(ID: ", "(")
			author, _, uid := parseAuthorHeader(strings.TrimSpace(val))
			cur.Author = author
			cur.AuthorID = uid
		case strings.HasPrefix(lower, "time:"):
			_, val, _ := strings.Cut(trimmed, ":")
			cur.TimeText = strings.TrimSpace(val)
		case strings.HasPrefix(lower, "message_ts:") || strings.HasPrefix(lower, "message ts:"):
			_, val, _ := strings.Cut(trimmed, ":")
			cur.TS = strings.TrimSpace(val)
		case strings.HasPrefix(lower, "thread_ts:") || strings.HasPrefix(lower, "thread ts:"):
			_, val, _ := strings.Cut(trimmed, ":")
			cur.ThreadTS = strings.TrimSpace(val)
		case strings.HasPrefix(lower, "reply count:"):
			_, val, _ := strings.Cut(trimmed, ":")
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				cur.ReplyCount = n
			}
		case strings.HasPrefix(lower, "permalink:"):
			if m := reSearchPermalink.FindStringSubmatch(trimmed); len(m) == 2 {
				cur.Permalink = m[1]
				if _, _, threadTS, ok := parseSlackPermalink(m[1]); ok && cur.ThreadTS == "" {
					cur.ThreadTS = threadTS
				}
			}
		case strings.HasPrefix(lower, "text:"):
			inText = true
			_, rest, _ := strings.Cut(trimmed, ":")
			rest = strings.TrimSpace(rest)
			if rest != "" {
				bodyLines = append(bodyLines, formatSlackMrkdwn(rest))
			}
		}
	}
	flush()
	return page
}

func parseAuthorHeader(raw string) (name, email, uid string) {
	s := strings.TrimSpace(raw)
	if m := reAuthorFull.FindStringSubmatch(s); len(m) == 4 {
		return strings.TrimSpace(m[1]), strings.TrimSpace(m[2]), strings.TrimSpace(m[3])
	}
	if m := reAuthorWithID.FindStringSubmatch(s); len(m) == 3 {
		return strings.TrimSpace(m[1]), "", strings.TrimSpace(m[2])
	}
	return s, "", ""
}

func parseReactionSummary(raw string) []Reaction {
	parts := strings.Split(raw, ",")
	var out []Reaction
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		name := p
		count := 1
		if idx := strings.LastIndex(p, "("); idx > 0 && strings.HasSuffix(p, ")") {
			if n, err := strconv.Atoi(strings.TrimSpace(p[idx+1 : len(p)-1])); err == nil {
				count = n
				name = strings.TrimSpace(p[:idx])
			}
		}
		name = strings.Trim(name, ":")
		if name != "" {
			out = append(out, Reaction{Name: name, Count: count})
		}
	}
	return out
}

// formatSlackMrkdwn converts Slack wire tokens (<@U|Name>, <#C|chan>, <url|label>) to readable Markdown.
func formatSlackMrkdwn(s string) string {
	s = reSlackUserTag.ReplaceAllString(s, "@$2")
	s = reSlackUserBare.ReplaceAllString(s, "@$1")
	s = reSlackChanTag.ReplaceAllString(s, "#$2")
	s = reSlackLinkLabel.ReplaceAllString(s, "[$2]($1)")
	s = reSlackLinkBare.ReplaceAllString(s, "$1")
	s = reSlackSpecial.ReplaceAllStringFunc(s, func(m string) string {
		sub := reSlackSpecial.FindStringSubmatch(m)
		if len(sub) >= 3 && sub[2] != "" {
			return "@" + sub[2]
		}
		if len(sub) >= 2 {
			return "@" + sub[1]
		}
		return m
	})
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = renderSlackEmojis(s)
	return s
}

// formatSlackTS converts a Slack timestamp like "1797567920.772919" to local human time.
func formatSlackTS(ts string) string {
	secStr, _, _ := strings.Cut(strings.TrimSpace(ts), ".")
	sec, err := strconv.ParseInt(secStr, 10, 64)
	if err != nil || sec <= 0 {
		return ts
	}
	return time.Unix(sec, 0).Local().Format("2006-01-02 15:04")
}

// parseSlackPermalink extracts channelID, messageTS, and optional threadTS from a Slack archive URL.
func parseSlackPermalink(raw string) (channelID, msgTS, threadTS string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.HasSuffix(strings.ToLower(u.Hostname()), "slack.com") {
		return "", "", "", false
	}
	m := reSlackArchiveURL.FindStringSubmatch(u.Path)
	if len(m) < 2 {
		return "", "", "", false
	}
	channelID = m[1]
	if len(m) >= 3 && len(m[2]) > 6 {
		digits := m[2]
		msgTS = digits[:len(digits)-6] + "." + digits[len(digits)-6:]
	}
	threadTS = strings.TrimSpace(u.Query().Get("thread_ts"))
	if cid := strings.TrimSpace(u.Query().Get("cid")); cid != "" && channelID == "" {
		channelID = cid
	}
	return channelID, msgTS, threadTS, true
}

func extractJiraKeys(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, k := range reJiraKey.FindAllString(text, -1) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func extractCodeRefs(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range reCodeRef.FindAllString(text, -1) {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func channelPrefix(kind string) string {
	switch kind {
	case "private":
		return "🔒"
	case "im", "mpim":
		return "@"
	default:
		return "#"
	}
}

func parseParticipantNames(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if idx := strings.LastIndex(p, "("); idx > 0 && strings.HasSuffix(p, ")") {
			p = strings.TrimSpace(p[:idx])
		}
		p = strings.TrimPrefix(p, "@")
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// channelsFromRecentDMSearch converts timestamp-sorted DM search hits into a
// deduplicated ChannelPage ordered by latest message activity (matching Slack desktop).
func channelsFromRecentDMSearch(hits []SearchHit) ChannelPage {
	// Detect the current user's display name by finding the participant that appears
	// across the majority of distinct DM conversations.
	byChan := map[string][]string{}
	for _, h := range hits {
		if h.ChannelID == "" || len(h.Participants) == 0 {
			continue
		}
		if _, exists := byChan[h.ChannelID]; !exists {
			byChan[h.ChannelID] = h.Participants
		}
	}
	selfName := ""
	if len(byChan) >= 2 {
		counts := map[string]int{}
		for _, ps := range byChan {
			seen := map[string]bool{}
			for _, name := range ps {
				k := strings.ToLower(name)
				if !seen[k] {
					seen[k] = true
					counts[name]++
				}
			}
		}
		bestCnt := 0
		for name, cnt := range counts {
			if cnt > bestCnt && cnt*2 >= len(byChan) {
				bestCnt = cnt
				selfName = name
			}
		}
	}

	seen := map[string]bool{}
	var channels []Channel
	for _, h := range hits {
		if h.ChannelID == "" || seen[h.ChannelID] {
			continue
		}
		seen[h.ChannelID] = true

		kind := h.ChannelKind
		if kind == "" || kind == "public" {
			if strings.HasPrefix(strings.ToUpper(h.ChannelID), "D") {
				kind = "im"
			} else if len(h.Participants) > 2 {
				kind = "mpim"
			} else {
				kind = "im"
			}
		}

		name := ""
		if len(h.Participants) > 0 {
			var others []string
			for _, p := range h.Participants {
				if selfName != "" && strings.EqualFold(p, selfName) {
					continue
				}
				others = append(others, p)
			}
			if len(others) == 0 {
				name = h.Participants[0] + " (我)"
			} else {
				name = strings.Join(others, ", ")
			}
			if len(others) >= 2 {
				kind = "mpim"
			}
		}
		if name == "" {
			name = strings.TrimPrefix(strings.TrimPrefix(h.ChannelName, "DM with "), "dm with ")
		}
		if name == "" || strings.EqualFold(name, "dm") || strings.EqualFold(name, "group dm") {
			if h.Author != "" && !strings.EqualFold(h.Author, selfName) {
				name = h.Author
			} else {
				name = h.ChannelID
			}
		}

		preview := truncateRunes(strings.ReplaceAll(h.Text, "\n", " "), 44)
		topic := preview
		if h.TimeText != "" {
			shortTime := h.TimeText
			if parts := strings.Fields(h.TimeText); len(parts) >= 2 {
				shortTime = parts[0] + " " + truncateRunes(parts[1], 5)
				if len(parts[1]) >= 5 {
					shortTime = parts[0] + " " + parts[1][:5]
				}
			}
			if preview != "" {
				topic = shortTime + " · " + preview
			} else {
				topic = shortTime + " · [通知/附件]"
			}
		}
		channels = append(channels, Channel{
			ID:     h.ChannelID,
			Name:   name,
			Kind:   kind,
			Topic:  topic,
			LastTS: h.TS,
		})
	}
	return ChannelPage{Channels: channels, SelfName: selfName}
}

func formatGroupDMMembers(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"Group messaging with:", "group messaging with:", "Members:"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	parts := strings.Split(s, ",")
	names := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "@"))
		if p != "" {
			names = append(names, p)
		}
	}
	return strings.Join(names, ", ")
}

func formatChannelDisplay(ch Channel) string {
	switch ch.Kind {
	case "private":
		return "🔒 #" + ch.Name
	case "mpim":
		return "👥 " + ch.Name
	case "im":
		return "@" + ch.Name
	default:
		return "#" + ch.Name
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(strings.ToValidUTF8(s, "")))
	if len(r) <= max || max <= 0 {
		return string(r)
	}
	return string(r[:max]) + "…"
}

// truncateUTF8Bytes ensures s is valid UTF-8 and fits strictly within maxBytes
// (required by Gode ui.widgets/1 byte-length validators on badge, progress, card).
func truncateUTF8Bytes(s string, maxBytes int) string {
	s = strings.TrimSpace(strings.ToValidUTF8(s, ""))
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const ellipsis = "…"
	limit := maxBytes - len(ellipsis)
	if limit <= 0 {
		limit = maxBytes
	}
	n := 0
	for idx := range s {
		if idx > limit {
			break
		}
		n = idx
	}
	if n == 0 && len(s) > 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= maxBytes {
			return s[:size]
		}
		return ""
	}
	if len(s[:n])+len(ellipsis) <= maxBytes {
		return s[:n] + ellipsis
	}
	return s[:n]
}

// compareSlackTS compares two Slack timestamps (e.g. "1797567920.772919") numerically.
// Returns -1 if a < b, 0 if equal, +1 if a > b. Empty strings sort before non-empty.
func compareSlackTS(a, b string) int {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	aSecStr, aFrac, _ := strings.Cut(a, ".")
	bSecStr, bFrac, _ := strings.Cut(b, ".")
	aSec, aErr := strconv.ParseInt(aSecStr, 10, 64)
	bSec, bErr := strconv.ParseInt(bSecStr, 10, 64)
	if aErr == nil && bErr == nil {
		if aSec < bSec {
			return -1
		}
		if aSec > bSec {
			return 1
		}
		if aFrac < bFrac {
			return -1
		}
		if aFrac > bFrac {
			return 1
		}
		return 0
	}
	if a < b {
		return -1
	}
	return 1
}

// shortChannelTime extracts a compact timestamp (e.g. "15:10" or "12-18") from
// a DM topic preview or Slack TS so narrow 30px native list rows stay clean.
func shortChannelTime(ch Channel) string {
	if ch.LastTS != "" {
		secStr, _, _ := strings.Cut(strings.TrimSpace(ch.LastTS), ".")
		if sec, err := strconv.ParseInt(secStr, 10, 64); err == nil && sec > 0 {
			t := time.Unix(sec, 0).Local()
			now := time.Now().Local()
			if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
				return t.Format("15:04")
			}
			return t.Format("01-02")
		}
	}
	return ""
}

func buildSlackChannelURI(channelID string) string {
	return "slack://channel/" + url.PathEscape(strings.TrimSpace(channelID))
}

func buildSlackThreadURI(channelID, threadTS string) string {
	return fmt.Sprintf("slack://thread/%s/%s", url.PathEscape(strings.TrimSpace(channelID)), url.PathEscape(strings.TrimSpace(threadTS)))
}
