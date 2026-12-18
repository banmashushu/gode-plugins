package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSlackTokenBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer xoxp-test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth.test":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "team": "Acme", "team_id": "T1", "user": "alice", "user_id": "U1",
			})
		case "/conversations.list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"channels": []map[string]any{
					{"id": "C1", "name": "eng-platform", "is_private": false, "topic": map[string]string{"value": "Core eng"}},
					{"id": "C2", "name": "arch", "is_private": true},
				},
				"response_metadata": map[string]string{"next_cursor": "cur-2"},
			})
		case "/users.info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"user": map[string]any{
					"real_name": "Alice Chen",
					"profile":   map[string]string{"display_name": "Alice"},
				},
			})
		case "/conversations.history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{"ts": "1700000000.000100", "user": "U1", "text": "Fix ENG-99 in pkg/a.go:10", "reply_count": 2},
				},
			})
		case "/conversations.replies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{"ts": "1700000000.000100", "user": "U1", "text": "Parent"},
					{"ts": "1700000010.000200", "thread_ts": "1700000000.000100", "user": "U1", "text": "Reply 1"},
				},
			})
		case "/search.messages":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": map[string]any{
					"matches": []map[string]any{
						{
							"ts": "1700000000.000100", "user": "U1", "text": "Found ENG-99",
							"channel": map[string]string{"id": "C1", "name": "eng-platform"},
						},
					},
				},
			})
		case "/chat.postMessage":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": "C1", "ts": "1700000099.000300"})
		case "/reactions.add":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	b := NewSlackTokenBackend("xoxp-test-token", srv.URL)
	defer b.Close()

	acc, err := b.TestConnection(ctx)
	if err != nil || acc.Workspace != "Acme" || acc.User != "alice" {
		t.Fatalf("TestConnection failed: acc=%+v err=%v", acc, err)
	}
	chPage, err := b.ListChannels(ctx, "public_channel,private_channel", "", 10)
	if err != nil || len(chPage.Channels) != 2 || chPage.NextCursor != "cur-2" {
		t.Fatalf("ListChannels failed: %+v err=%v", chPage, err)
	}
	msgPage, err := b.ReadChannel(ctx, "C1", "", 10)
	if err != nil || len(msgPage.Messages) != 1 || msgPage.Messages[0].Author != "Alice" {
		t.Fatalf("ReadChannel failed: %+v err=%v", msgPage, err)
	}
	thPage, err := b.ReadThread(ctx, "C1", "1700000000.000100", "", 10)
	if err != nil || len(thPage.Messages) != 2 {
		t.Fatalf("ReadThread failed: %+v err=%v", thPage, err)
	}
	searchPage, err := b.SearchMessages(ctx, "ENG-99", 5)
	if err != nil || len(searchPage.Hits) != 1 {
		t.Fatalf("SearchMessages failed: %+v err=%v", searchPage, err)
	}
	sent, err := b.SendMessage(ctx, "C1", "", "hello")
	if err != nil || sent.TS != "1700000099.000300" {
		t.Fatalf("SendMessage failed: %+v err=%v", sent, err)
	}
	if err := b.AddReaction(ctx, "C1", "1700000000.000100", "thumbsup"); err != nil {
		t.Fatalf("AddReaction failed: %v", err)
	}

	// Bot token should return a clear error for search.messages.
	bot := NewSlackTokenBackend("xoxb-bot-token", srv.URL)
	if _, err := bot.SearchMessages(ctx, "test", 5); err == nil || !strings.Contains(err.Error(), "xoxb-") {
		t.Fatalf("expected bot search restriction error, got %v", err)
	}
}

func TestClaudeRelayBackendStreamJSON(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper test runs on Unix")
	}
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-claude")
	script := `#!/bin/sh
turn=0
while IFS= read -r line; do
  turn=$((turn + 1))
  if [ "$turn" -eq 1 ]; then
    # Simulate cold-start before cloud MCP finishes connecting (slack_tools=0).
    printf '%s\n' '{"type":"system","subtype":"init","tools":[]}'
    printf '%s\n' '{"type":"result","is_error":false,"result":"no tools yet","total_cost_usd":0.0001}'
  else
    printf '%s\n' '{"type":"system","subtype":"init","tools":["mcp__claude_ai_Slack__slack_list_user_channels"]}'
    printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"{\"result\":\"### #general\\n- **ID:** C01\\n- **Type:** Public Channel\\n\"}"}]}]}}'
    printf '%s\n' '{"type":"result","is_error":false,"result":"OK","total_cost_usd":0.003}'
  fi
done
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	b := NewClaudeRelayBackend(fakeBin, "haiku")
	b.initWait = 0
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	page, err := b.ListChannels(ctx, "public_channel", "", 5)
	if err != nil {
		t.Fatalf("ListChannels via fake relay failed: %v", err)
	}
	if len(page.Channels) != 1 || page.Channels[0].ID != "C01" || page.Channels[0].Name != "general" {
		t.Fatalf("unexpected channels from relay: %+v", page.Channels)
	}
	if b.Stats().Requests != 1 || b.Stats().LastCostUSD <= 0 {
		t.Fatalf("unexpected relay stats: %+v", b.Stats())
	}
}

func TestBuildClaudeEnvRestoresUserAndPath(t *testing.T) {
	env := buildClaudeEnv([]string{"HOME=/tmp/home", "LANG=en_US.UTF-8"})
	found := map[string]string{}
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			found[k] = v
		}
	}
	if found["USER"] == "" {
		t.Fatalf("expected USER to be restored, env=%v", env)
	}
	if found["LOGNAME"] == "" {
		t.Fatalf("expected LOGNAME to be restored, env=%v", env)
	}
	if !strings.Contains(found["PATH"], "/usr/bin") {
		t.Fatalf("expected PATH with /usr/bin, got %q", found["PATH"])
	}
}

func TestClaudeRelayStatsDoesNotBlockOnInFlightIO(t *testing.T) {
	b := NewClaudeRelayBackend("/nonexistent", "haiku")
	// Simulate an in-flight relay turn holding b.mu.
	b.mu.Lock()
	defer b.mu.Unlock()

	done := make(chan RelayStats, 1)
	go func() {
		done <- b.Stats()
	}()
	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Stats() blocked on b.mu while an I/O turn was in flight")
	}
}

func TestClaudeRelayAutoRestartsAfterProcessExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell helper test runs on Unix")
	}
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-claude-oneshot")
	// Script serves exactly ONE turn and then exits (simulating idle subprocess exit).
	script := `#!/bin/sh
if IFS= read -r line; then
  printf '%s\n' '{"type":"system","subtype":"init","tools":["mcp__claude_ai_Slack__slack_list_user_channels"]}'
  printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"{\"result\":\"### #general\\n- **ID:** C01\\n- **Type:** Public Channel\\n\"}"}]}]}}'
  printf '%s\n' '{"type":"result","is_error":false,"result":"OK","total_cost_usd":0.002}'
fi
exit 0
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake claude: %v", err)
	}

	b := NewClaudeRelayBackend(fakeBin, "haiku")
	b.initWait = 0
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Turn 1 succeeds and process exits right after.
	p1, err := b.ListChannels(ctx, "public_channel", "", 5)
	if err != nil || len(p1.Channels) != 1 {
		t.Fatalf("turn 1 failed: %+v err=%v", p1, err)
	}
	time.Sleep(50 * time.Millisecond)

	// Turn 2 hits dead process -> must transparently restart and succeed!
	p2, err := b.ListChannels(ctx, "public_channel", "", 5)
	if err != nil || len(p2.Channels) != 1 {
		t.Fatalf("turn 2 failed to auto-restart after process exit: %+v err=%v", p2, err)
	}
}

func TestMergeDMToolResultsMultiPageAndRichNames(t *testing.T) {
	page1 := `{"results":"# Search Results\n### Result 1 of 2\nChannel: DM (ID: D01)\nParticipants: Shuai Peng (ID: U1), Chuan Zhang (ID: U0)\nFrom: Shuai Peng (ID: U1)\nTime: 2026-12-18 17:45:30 CST\nMessage_TS: 1797587130.000001\nText:\n> latest msg\n---\n### Result 2 of 2\nChannel: DM (ID: D02)\nParticipants: Chuan Zhang (ID: U0), Jimmy Fei (ID: U2)\nFrom: Jimmy Fei (ID: U2)\nTime: 2026-12-18 17:42:55 CST\nMessage_TS: 1797586975.000001\nText:\n> hi\n---\n"}`
	page2 := `{"results":"# Search Results\n### Result 1 of 1\nChannel: Group DM (ID: C99)\nParticipants: Fengfeng Hu (ID: U3), Joe Ding (ID: U4), Chuan Zhang (ID: U0)\nFrom: Joe Ding (ID: U4)\nTime: 2026-12-18 11:56:51 CST\nMessage_TS: 1797566211.000001\nText:\n> group update\n---\n"}`
	listRes := `{"result":"### @Edward Tan\n- **ID:** D88\n- **Type:** Direct Message\n\n### @DM with Jimmy Fei 费天翔\n- **ID:** D02\n- **Type:** Direct Message\n"}`

	merged, gotSearch := mergeDMToolResultsWithFlag([]string{page2, listRes, page1})
	if !gotSearch {
		t.Fatalf("expected gotSearch=true")
	}
	if len(merged.Channels) != 4 {
		t.Fatalf("expected 4 merged channels, got %d: %+v", len(merged.Channels), merged.Channels)
	}
	if merged.Channels[0].ID != "D01" || merged.Channels[1].ID != "D02" || merged.Channels[2].ID != "C99" || merged.Channels[3].ID != "D88" {
		t.Fatalf("expected newest-first order [D01, D02, C99, D88], got: %+v", merged.Channels)
	}
	if merged.Channels[1].Name != "Jimmy Fei 费天翔" {
		t.Fatalf("expected richer localized name preserved from list, got %q", merged.Channels[1].Name)
	}
	if merged.Channels[2].Kind != "mpim" {
		t.Fatalf("expected C99 kind=mpim, got %q", merged.Channels[2].Kind)
	}
}
