package main

import (
	"encoding/json"
	"testing"
)

func TestParseRelayChannels(t *testing.T) {
	raw := `[{"type":"text","text":"{\"result\":\"## My Channels (showing 3, more results available)\\n\\n### #general\\n- **ID:** C0BHJGF2S\\n- **Type:** Public Channel\\n- **Topic:** Company-wide announcements\\n- **Purpose:** Team communication\\n- **Archived:** No\\n\\n### #engineering-china\\n- **ID:** CV4EXFW6S\\n- **Type:** Private Channel\\n- **Archived:** No\\n\\n### @lin.chen\\n- **ID:** D01928374\\n- **Type:** Direct Message\\n- **Archived:** No\\n\\n---\\nPagination: More results available. Use cursor: \\\"aWQ6OTkwNTA3NTQwMjMw\\\"\\n\"}"}]`

	payload := extractMCPToolPayload(json.RawMessage(raw))
	page := parseRelayChannels(payload)

	if len(page.Channels) != 3 {
		t.Fatalf("expected 3 channels, got %d: %+v", len(page.Channels), page.Channels)
	}
	if page.Channels[0].ID != "C0BHJGF2S" || page.Channels[0].Name != "general" || page.Channels[0].Kind != "public" {
		t.Fatalf("unexpected channel[0]: %+v", page.Channels[0])
	}
	if page.Channels[0].Topic != "Company-wide announcements" {
		t.Fatalf("unexpected topic: %q", page.Channels[0].Topic)
	}
	if page.Channels[1].ID != "CV4EXFW6S" || page.Channels[1].Kind != "private" {
		t.Fatalf("unexpected channel[1]: %+v", page.Channels[1])
	}
	if page.Channels[2].ID != "D01928374" || page.Channels[2].Kind != "im" || page.Channels[2].Name != "lin.chen" {
		t.Fatalf("unexpected channel[2]: %+v", page.Channels[2])
	}
	if !page.HasMore || page.NextCursor != "aWQ6OTkwNTA3NTQwMjMw" {
		t.Fatalf("unexpected pagination: hasMore=%v cursor=%q", page.HasMore, page.NextCursor)
	}
}

func TestParseRelayMessages(t *testing.T) {
	raw := `{"messages":"Channel: #general (C0BHJGF2S)\n\n=== Message from Justus Wang 王智勇 <zhiyong.wang@chowbus.com> (U0CR42Z5FB7) at 2026-12-18 12:25:20 CST === \nMessage TS: 1797567920.772919\nReply count: 3\nReactions: eyes (2), thumbsup (1)\n> <@U0CR42Z5FB7|Justus Wang> 排查 internal/order/sync.go:142 关联 ENG-428\n> 详见 <#CAYJBQ691|engineering-releases>\n\n=== Message from Jianfeng Liu (U0CMJG4QRTN) at 2026-12-18 01:40:35 CST ===\nMessage TS: 1797529235.626349\n> <https://example.com/runbook|查看手册>","pagination_info":"There are more messages available. To view the next page, use cursor: ` + "`bmV4dF90czoxNzk3NTIzMTYxNDkzMTc5`" + `\n"}`

	page := parseRelayMessages(raw, "")
	if page.ChannelID != "C0BHJGF2S" || page.ChannelName != "general" {
		t.Fatalf("unexpected channel metadata: id=%q name=%q", page.ChannelID, page.ChannelName)
	}
	if len(page.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(page.Messages))
	}
	m0 := page.Messages[0]
	if m0.Author != "Justus Wang 王智勇" || m0.AuthorID != "U0CR42Z5FB7" || m0.AuthorEmail != "zhiyong.wang@chowbus.com" {
		t.Fatalf("unexpected author: %+v", m0)
	}
	if m0.TS != "1797567920.772919" || m0.ReplyCount != 3 {
		t.Fatalf("unexpected ts/replies: %+v", m0)
	}
	if len(m0.Reactions) != 2 || m0.Reactions[0].Name != "eyes" || m0.Reactions[0].Count != 2 {
		t.Fatalf("unexpected reactions: %+v", m0.Reactions)
	}
	if keys := extractJiraKeys(m0.Text); len(keys) != 1 || keys[0] != "ENG-428" {
		t.Fatalf("expected ENG-428 in %q, got %v", m0.Text, keys)
	}
	if refs := extractCodeRefs(m0.Text); len(refs) != 1 || refs[0] != "internal/order/sync.go:142" {
		t.Fatalf("expected code ref, got %v", refs)
	}
	if !page.HasMore || page.NextCursor != "bmV4dF90czoxNzk3NTIzMTYxNDkzMTc5" {
		t.Fatalf("unexpected cursor: %+v", page)
	}
	if page.Messages[1].Text != "[查看手册](https://example.com/runbook)" {
		t.Fatalf("unexpected formatted link: %q", page.Messages[1].Text)
	}
}

func TestParseRelaySearchAndPermalink(t *testing.T) {
	raw := `{"results":"# Search Results for: release\n\n## Messages (1 results)\n### Result 1 of 1\nChannel: #helpdesk (ID: C01JK4HT0UD)\nFrom: Chuan Zhang <chuan.zhang@chowbus.com> (ID: U09AGG12HF1) \nTime: 2026-11-05 19:34:29 CST\nMessage_ts: 1793878469.136629\nReply count: 1\nPermalink: [link](https://chowbus.slack.com/archives/C01JK4HT0UD/p1793878469136629?thread_ts=1793878469.136629&cid=C01JK4HT0UD)\nText: \n> <#CAYJBQ691|engineering-releases> 帮忙开通一下这个频道的发言权限\nContext after: \n- From: dude (ID: U05S9F767SM)\n"}`

	page := parseRelaySearch(raw, "release")
	if len(page.Hits) != 1 {
		t.Fatalf("expected 1 search hit, got %d", len(page.Hits))
	}
	h := page.Hits[0]
	if h.ChannelID != "C01JK4HT0UD" || h.ChannelName != "helpdesk" || h.TS != "1793878469.136629" || h.ThreadTS != "1793878469.136629" {
		t.Fatalf("unexpected hit: %+v", h)
	}
	if h.Author != "Chuan Zhang" || h.ReplyCount != 1 {
		t.Fatalf("unexpected hit author/reply: %+v", h)
	}

	chID, msgTS, threadTS, ok := parseSlackPermalink("https://acme.slack.com/archives/C01JK4HT0UD/p1793878469136629?thread_ts=1793878469.136629")
	if !ok || chID != "C01JK4HT0UD" || msgTS != "1793878469.136629" || threadTS != "1793878469.136629" {
		t.Fatalf("unexpected permalink parse: ok=%v ch=%q msg=%q thread=%q", ok, chID, msgTS, threadTS)
	}
}

func TestParseGroupDMMembersAndTrailingReactions(t *testing.T) {
	rawCh := `{"result":"## My Channels\n\n### Group DM\n- **ID:** C09C8U6RVH9\n- **Type:** Group DM\n- **Members:** Group messaging with: @hongwei.zhang, @chuan.zhang, @wei.li1\n- **Archived:** No\n\n### DM with Edward Tan\n- **ID:** D0CU1NC3U72\n- **Type:** Direct Message\n- **Archived:** No\n"}`
	chPage := parseRelayChannels(rawCh)
	if len(chPage.Channels) != 2 {
		t.Fatalf("expected 2 DM entries, got %d", len(chPage.Channels))
	}
	if chPage.Channels[0].Name != "hongwei.zhang, chuan.zhang, wei.li1" || chPage.Channels[0].Kind != "mpim" {
		t.Fatalf("unexpected Group DM channel: %+v", chPage.Channels[0])
	}
	if chPage.Channels[1].Name != "Edward Tan" || chPage.Channels[1].Kind != "im" {
		t.Fatalf("unexpected 1v1 DM channel: %+v", chPage.Channels[1])
	}

	rawMsg := `{"messages":"=== Message from Hongwei Zhang (U1) at 2025-08-28 11:20:00 ===\nMessage TS: 1756351200.000100\n> 中午我们一块去吃个饭吧\nReactions: ok_hand (1)\n"}`
	msgPage := parseRelayMessages(rawMsg, "C09C8U6RVH9")
	if len(msgPage.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgPage.Messages))
	}
	m := msgPage.Messages[0]
	if m.Text != "中午我们一块去吃个饭吧" {
		t.Fatalf("expected trailing Reactions stripped from text, got %q", m.Text)
	}
	if len(m.Reactions) != 1 || m.Reactions[0].Name != "ok_hand" || m.Reactions[0].Count != 1 {
		t.Fatalf("expected parsed ok_hand reaction, got %+v", m.Reactions)
	}
}

func TestChannelsFromRecentDMSearch(t *testing.T) {
	raw := `{"results":"# Search Results for: is:dm\n\n## Messages (3 results)\n### Result 1 of 3\nChannel: DM (ID: D09BYUXA2AU)\nParticipants: Yu Fu (ID: U0833H8CJJ1), Chuan Zhang (ID: U09AGG12HF1)\nFrom: Chuan Zhang <chuan.zhang@chowbus.com> (ID: U09AGG12HF1)\nTime: 2026-12-18 15:10:02 CST\nMessage_ts: 1797577802.987349\nText: \n> :thankyou:\n\n---\n\n### Result 2 of 3\nChannel: DM (ID: D09BYUXA2AU)\nParticipants: Yu Fu (ID: U0833H8CJJ1), Chuan Zhang (ID: U09AGG12HF1)\nFrom: Yu Fu (ID: U0833H8CJJ1)\nTime: 2026-12-18 15:09:00 CST\nMessage_ts: 1797577740.000001\nText: \n> 搞定了\n\n---\n\n### Result 3 of 3\nChannel: Group DM (ID: C09GROUP1)\nParticipants: Fengfeng Hu (ID: U1), Joe Ding (ID: U2), Chuan Zhang (ID: U09AGG12HF1)\nFrom: Fengfeng Hu (ID: U1)\nTime: 2026-12-18 14:40:00 CST\nMessage_ts: 1797576000.000001\nText: \n> 下午同步一下\n"}`

	sp := parseRelaySearch(raw, "is:dm")
	page := channelsFromRecentDMSearch(sp.Hits)
	if len(page.Channels) != 2 {
		t.Fatalf("expected 2 deduplicated recent DMs, got %d: %+v", len(page.Channels), page.Channels)
	}
	if page.Channels[0].ID != "D09BYUXA2AU" || page.Channels[0].Name != "Yu Fu" || page.Channels[0].Kind != "im" {
		t.Fatalf("unexpected first DM: %+v", page.Channels[0])
	}
	if page.Channels[0].LastTS != "1797577802.987349" {
		t.Fatalf("expected newest LastTS, got %q", page.Channels[0].LastTS)
	}
	if page.Channels[1].ID != "C09GROUP1" || page.Channels[1].Name != "Fengfeng Hu, Joe Ding" || page.Channels[1].Kind != "mpim" {
		t.Fatalf("unexpected group DM: %+v", page.Channels[1])
	}
}
