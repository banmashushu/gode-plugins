package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const claudeRelaySystemPrompt = "Minimal Slack JSON relay. Call only the requested Slack MCP tool with exact arguments and reply OK."

var reNonWordMCP = regexp.MustCompile(`[^A-Za-z0-9]+`)

// ClaudeRelayBackend bridges Slack operations through a single slim persistent
// `claude -p --input-format stream-json --output-format stream-json` process
// with all non-Slack MCP tools disallowed.
type ClaudeRelayBackend struct {
	binPath string
	model   string

	mu        sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *bufio.Scanner
	ready     bool
	slackCnt  int
	closed    bool
	initWait  time.Duration
	extraArgs []string

	statsMu sync.RWMutex
	stats   RelayStats
}

func NewClaudeRelayBackend(binPath, model string) *ClaudeRelayBackend {
	resolved := resolveClaudeBinary(binPath)
	m := strings.TrimSpace(model)
	if m == "" {
		m = "haiku"
	}
	return &ClaudeRelayBackend{
		binPath:  resolved,
		model:    m,
		initWait: 3500 * time.Millisecond,
	}
}

func resolveClaudeBinary(explicit string) string {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		if strings.HasPrefix(explicit, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				explicit = filepath.Join(home, explicit[2:])
			}
		}
		if info, err := os.Stat(explicit); err == nil && !info.IsDir() {
			return explicit
		}
		if p, err := exec.LookPath(explicit); err == nil {
			return p
		}
		return explicit
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates := []string{
			filepath.Join(home, ".local", "bin", "claude"),
			"/opt/homebrew/bin/claude",
			"/usr/local/bin/claude",
		}
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c
			}
		}
	}
	return ""
}

func (b *ClaudeRelayBackend) Mode() string { return BackendModeClaudeRelay }

func (b *ClaudeRelayBackend) Configured() bool {
	return strings.TrimSpace(b.binPath) != ""
}

func (b *ClaudeRelayBackend) StatusLabel() string {
	return "Claude 中转 (" + b.model + ")"
}

func (b *ClaudeRelayBackend) Stats() RelayStats {
	b.statsMu.RLock()
	defer b.statsMu.RUnlock()
	return b.stats
}

func (b *ClaudeRelayBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return b.stopLocked()
}

func (b *ClaudeRelayBackend) stopLocked() error {
	if b.stdin != nil {
		_ = b.stdin.Close()
		b.stdin = nil
	}
	var err error
	if b.cmd != nil && b.cmd.Process != nil {
		done := make(chan error, 1)
		cmd := b.cmd
		go func() { done <- cmd.Wait() }()
		select {
		case err = <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			err = <-done
		}
	}
	b.cmd = nil
	b.stdout = nil
	b.ready = false
	b.slackCnt = 0
	return err
}

func (b *ClaudeRelayBackend) ensureStartedLocked() error {
	if b.closed {
		return errors.New("slack claude relay backend is closed")
	}
	if b.cmd != nil && b.stdin != nil && b.stdout != nil {
		return nil
	}
	if b.binPath == "" {
		return errors.New("未找到本机 claude CLI，请在插件设置中填写 claude 可执行文件路径，或切换为 Slack Token 模式")
	}

	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--model", b.model,
		"--effort", "low",
		"--tools", "",
		"--disable-slash-commands",
		"--no-chrome",
		"--no-session-persistence",
		"--setting-sources", "",
		"--system-prompt", claudeRelaySystemPrompt,
		"--permission-mode", "dontAsk",
		"--allowedTools", "mcp__claude_ai_Slack__*",
	}
	if disallowed := discoverNonSlackMCPDisallows(); len(disallowed) > 0 {
		args = append(args, "--disallowedTools", strings.Join(disallowed, ","))
	}
	if len(b.extraArgs) > 0 {
		args = append(args, b.extraArgs...)
	}

	cmd := exec.Command(b.binPath, args...)
	cmd.Env = buildClaudeEnv(os.Environ())
	cmd.Stderr = io.Discard
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("create claude stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("create claude stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start claude relay: %w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	b.cmd = cmd
	b.stdin = stdin
	b.stdout = scanner
	b.ready = false
	b.slackCnt = 0
	return nil
}

// buildClaudeEnv restores USER, LOGNAME, HOME, and standard PATH entries when
// the plugin host runs with a minimized environment (e.g. Gode extensionEnvironment),
// so macOS Claude Code can locate its Keychain OAuth credentials.
func buildClaudeEnv(base []string) []string {
	env := make([]string, 0, len(base)+4)
	hasKey := map[string]bool{}
	for _, entry := range base {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if upper == "PATH" && !strings.Contains(v, "/usr/bin") {
			if v == "" {
				v = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
			} else {
				v = v + ":/usr/local/bin:/usr/bin:/bin"
			}
			entry = k + "=" + v
		}
		if strings.TrimSpace(v) != "" {
			hasKey[upper] = true
		}
		env = append(env, entry)
	}
	if u, err := user.Current(); err == nil && u != nil {
		if !hasKey["USER"] && u.Username != "" {
			env = append(env, "USER="+u.Username)
		}
		if !hasKey["LOGNAME"] && u.Username != "" {
			env = append(env, "LOGNAME="+u.Username)
		}
		if !hasKey["HOME"] && u.HomeDir != "" {
			env = append(env, "HOME="+u.HomeDir)
		}
	}
	if !hasKey["PATH"] {
		env = append(env, "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	}
	return env
}

// discoverNonSlackMCPDisallows inspects ~/.claude.json (read-only) to build
// --disallowedTools patterns for all non-Slack MCP servers so prompt cache size
// stays minimal (~40k instead of ~900k tokens).
func discoverNonSlackMCPDisallows() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		return nil
	}
	var cfg struct {
		ClaudeAIMCPs []string                   `json:"claudeAiMcpEverConnected"`
		MCPServers   map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(pattern string) {
		if pattern != "" && !seen[pattern] {
			seen[pattern] = true
		}
	}
	for _, name := range cfg.ClaudeAIMCPs {
		if strings.Contains(strings.ToLower(name), "slack") {
			continue
		}
		trimmed := strings.TrimSpace(strings.TrimPrefix(name, "claude.ai "))
		norm := strings.Trim(reNonWordMCP.ReplaceAllString(trimmed, "_"), "_")
		if norm != "" {
			add("mcp__claude_ai_" + norm + "__*")
		}
	}
	for name := range cfg.MCPServers {
		if strings.Contains(strings.ToLower(name), "slack") {
			continue
		}
		norm := strings.Trim(reNonWordMCP.ReplaceAllString(name, "_"), "_")
		if norm != "" {
			add("mcp__" + norm + "__*")
		}
	}
	// Also exclude common claude.ai workspace connectors that may be connected
	// even if not yet recorded in claudeAiMcpEverConnected.
	for _, extra := range []string{
		"Google_Slides", "Google_Sheets", "Google_Docs", "Google_Calendar",
		"Gmail", "Google_Drive", "Figma", "Atlassian", "Datadog", "Context7",
		"Cloudflare_Developer_Platform", "Meetings", "Claude_Data", "Claude_Docs",
		"Zoom_for_Claude", "Ramp_Data", "AccuWeather",
	} {
		add("mcp__claude_ai_" + extra + "__*")
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type claudeTurnOutput struct {
	ToolResults []string
	ResultText  string
	SlackTools  int
	CostUSD     float64
	IsError     bool
}

func (b *ClaudeRelayBackend) runToolPrompt(ctx context.Context, prompt string) (claudeTurnOutput, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return claudeTurnOutput{}, err
	}

	firstStart := b.cmd == nil
	if err := b.ensureStartedLocked(); err != nil {
		return claudeTurnOutput{}, err
	}
	if firstStart && b.initWait > 0 {
		// Allow async cloud MCP (claude.ai Slack) to finish connecting before Turn 1.
		select {
		case <-time.After(b.initWait):
		case <-ctx.Done():
			return claudeTurnOutput{}, ctx.Err()
		}
	}

	t0 := time.Now()
	out, err := b.executeTurnLocked(ctx, prompt)
	if err != nil {
		_ = b.stopLocked()
		// If a previously warm claude subprocess died/idled out between turns
		// (not due to caller cancellation or an explicit claude error result),
		// transparently restart once and retry so the user never sees a transient pipe error.
		if !firstStart && ctx.Err() == nil && !out.IsError {
			if startErr := b.ensureStartedLocked(); startErr == nil {
				if b.initWait > 0 {
					select {
					case <-time.After(b.initWait):
					case <-ctx.Done():
						_ = b.stopLocked()
						return claudeTurnOutput{}, ctx.Err()
					}
				}
				out, err = b.executeTurnLocked(ctx, prompt)
				if err != nil {
					_ = b.stopLocked()
					return claudeTurnOutput{}, err
				}
			} else {
				return claudeTurnOutput{}, err
			}
		} else {
			return claudeTurnOutput{}, err
		}
	}

	// If cold-start beat cloud MCP registration (slackTools == 0 and no tool results),
	// wait briefly and retry once on the same warm process.
	if len(out.ToolResults) == 0 && out.SlackTools == 0 {
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return claudeTurnOutput{}, ctx.Err()
		}
		out, err = b.executeTurnLocked(ctx, prompt)
		if err != nil {
			_ = b.stopLocked()
			return claudeTurnOutput{}, err
		}
	}

	b.statsMu.Lock()
	b.stats.Requests++
	b.stats.LastLatency = time.Since(t0)
	b.stats.LastCostUSD = out.CostUSD
	b.statsMu.Unlock()
	if out.SlackTools > 0 {
		b.ready = true
		b.slackCnt = out.SlackTools
	}
	return out, nil
}

func (b *ClaudeRelayBackend) executeTurnLocked(ctx context.Context, prompt string) (claudeTurnOutput, error) {
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{"type": "text", "text": prompt},
			},
		},
	}
	wire, err := json.Marshal(msg)
	if err != nil {
		return claudeTurnOutput{}, err
	}
	if _, err := b.stdin.Write(append(wire, '\n')); err != nil {
		return claudeTurnOutput{}, fmt.Errorf("write to claude relay: %w", err)
	}

	type readResult struct {
		out claudeTurnOutput
		err error
	}
	scanner := b.stdout
	ch := make(chan readResult, 1)
	go func() {
		ch <- readTurnFromScanner(scanner)
	}()

	select {
	case res := <-ch:
		return res.out, res.err
	case <-ctx.Done():
		_ = b.stopLocked()
		return claudeTurnOutput{}, ctx.Err()
	}
}

func readTurnFromScanner(scanner *bufio.Scanner) (res struct {
	out claudeTurnOutput
	err error
}) {
	var out claudeTurnOutput
	if scanner == nil {
		res.err = errors.New("claude relay stdout not initialized")
		return res
	}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev struct {
			Type    string   `json:"type"`
			Subtype string   `json:"subtype"`
			Tools   []string `json:"tools"`
			Message struct {
				Content []struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
				} `json:"content"`
			} `json:"message"`
			Result       string  `json:"result"`
			TotalCostUSD float64 `json:"total_cost_usd"`
			IsError      bool    `json:"is_error"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "system":
			if ev.Subtype == "init" {
				cnt := 0
				for _, t := range ev.Tools {
					if strings.Contains(strings.ToLower(t), "slack") {
						cnt++
					}
				}
				if cnt > out.SlackTools {
					out.SlackTools = cnt
				}
			}
		case "user":
			for _, blk := range ev.Message.Content {
				if blk.Type == "tool_result" {
					if text := extractMCPToolPayload(blk.Content); text != "" {
						out.ToolResults = append(out.ToolResults, text)
					}
				}
			}
		case "result":
			out.ResultText = ev.Result
			out.CostUSD = ev.TotalCostUSD
			out.IsError = ev.IsError
			res.out = out
			if ev.IsError {
				res.err = fmt.Errorf("claude relay error: %s", truncateRunes(ev.Result, 240))
			}
			return res
		}
	}
	if err := scanner.Err(); err != nil {
		res.err = fmt.Errorf("claude relay stream error: %w", err)
		return res
	}
	res.err = errors.New("claude relay process exited unexpectedly")
	return res
}

func (b *ClaudeRelayBackend) TestConnection(ctx context.Context) (AccountInfo, error) {
	page, err := b.ListChannels(ctx, "public_channel,private_channel", "", 3)
	if err != nil {
		return AccountInfo{}, err
	}
	detail := fmt.Sprintf("已通过本机 Claude 中转连接 Slack（读取到 %d 个频道）", len(page.Channels))
	if len(page.Channels) > 0 {
		names := make([]string, 0, len(page.Channels))
		for _, c := range page.Channels {
			names = append(names, "#"+c.Name)
		}
		detail = fmt.Sprintf("已连通 claude.ai Slack（示例频道：%s）", strings.Join(names, ", "))
	}
	return AccountInfo{
		Workspace: "claude.ai Slack",
		User:      "Claude 中转账号",
		Mode:      BackendModeClaudeRelay,
		Detail:    detail,
	}, nil
}

func (b *ClaudeRelayBackend) ListChannels(ctx context.Context, types string, cursor string, limit int) (ChannelPage, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	// For the DMs tab first page, fetch pages 1..7 (up to 140 latest messages) of
	// channel_types="im,mpim" with after=<6 months ago> and include_bots=false in
	// parallel alongside slack_list_user_channels. Passing `after` satisfies Slack
	// MCP's required-filter check without Haiku inventing `keywords: ["*"]`, so
	// both 1v1 DMs and Group DMs match exact Slack desktop recency order.
	if cursor == "" && strings.Contains(types, "im") {
		afterDate := time.Now().AddDate(0, -6, 0).Format("2006-01-02")
		pageCursor := func(p int) string {
			return base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf("CURRENT_PAGE:%d", p)))
		}
		var sb strings.Builder
		sb.WriteString("Call these 8 tools in parallel (do NOT pass keywords):\n")
		sb.WriteString(fmt.Sprintf("1) mcp__claude_ai_Slack__slack_search_public_and_private(after=%q, channel_types=\"im,mpim\", content_types=\"messages\", sort=\"timestamp\", sort_dir=\"desc\", limit=20, include_bots=false, include_context=false)\n", afterDate))
		for p := 2; p <= 7; p++ {
			sb.WriteString(fmt.Sprintf("%d) mcp__claude_ai_Slack__slack_search_public_and_private(after=%q, channel_types=\"im,mpim\", content_types=\"messages\", sort=\"timestamp\", sort_dir=\"desc\", limit=20, include_bots=false, include_context=false, cursor=%q)\n", p, afterDate, pageCursor(p)))
		}
		sb.WriteString(fmt.Sprintf("8) mcp__claude_ai_Slack__slack_list_user_channels(types=%q, limit=%d)\nReply OK.", types, limit))

		out, err := b.runToolPrompt(ctx, sb.String())
		if err != nil {
			return ChannelPage{}, err
		}
		if len(out.ToolResults) == 0 {
			return ChannelPage{}, errors.New("未收到 Slack 私信结果，请确认本机 Claude 中 claude.ai Slack 已连接")
		}
		merged, gotSearch := mergeDMToolResultsWithFlag(out.ToolResults)
		// Safety net: if Haiku skipped search in the combined turn, run a dedicated
		// 3-page recent DM search turn so DMs never silently fall back to unsorted ID order.
		if !gotSearch && ctx.Err() == nil {
			fallbackPrompt := fmt.Sprintf(
				"Call these 3 tools in parallel (do NOT pass keywords):\n"+
					"1) mcp__claude_ai_Slack__slack_search_public_and_private(after=%q, channel_types=\"im,mpim\", content_types=\"messages\", sort=\"timestamp\", sort_dir=\"desc\", limit=20, include_bots=false, include_context=false)\n"+
					"2) mcp__claude_ai_Slack__slack_search_public_and_private(after=%q, channel_types=\"im,mpim\", content_types=\"messages\", sort=\"timestamp\", sort_dir=\"desc\", limit=20, include_bots=false, include_context=false, cursor=%q)\n"+
					"3) mcp__claude_ai_Slack__slack_search_public_and_private(after=%q, channel_types=\"im,mpim\", content_types=\"messages\", sort=\"timestamp\", sort_dir=\"desc\", limit=20, include_bots=false, include_context=false, cursor=%q)\n"+
					"Reply OK.",
				afterDate, afterDate, pageCursor(2), afterDate, pageCursor(3),
			)
			if out2, err2 := b.runToolPrompt(ctx, fallbackPrompt); err2 == nil && len(out2.ToolResults) > 0 {
				combined := append(append([]string(nil), out.ToolResults...), out2.ToolResults...)
				merged, _ = mergeDMToolResultsWithFlag(combined)
			}
		}
		return merged, nil
	}

	var argParts []string
	argParts = append(argParts, fmt.Sprintf("limit=%d", limit))
	if strings.TrimSpace(types) != "" {
		argParts = append(argParts, fmt.Sprintf("types=%q", types))
	}
	if strings.TrimSpace(cursor) != "" {
		argParts = append(argParts, fmt.Sprintf("cursor=%q", cursor))
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_list_user_channels with %s (use default detailed format, NOT names_only). Reply OK.", strings.Join(argParts, ", "))
	out, err := b.runToolPrompt(ctx, prompt)
	if err != nil {
		return ChannelPage{}, err
	}
	if len(out.ToolResults) == 0 {
		return ChannelPage{}, errors.New("未收到 Slack 频道结果，请确认本机 Claude 中 claude.ai Slack 已连接")
	}
	return parseRelayChannels(out.ToolResults[len(out.ToolResults)-1]), nil
}

func mergeDMToolResults(results []string) ChannelPage {
	page, _ := mergeDMToolResultsWithFlag(results)
	return page
}

func mergeDMToolResultsWithFlag(results []string) (ChannelPage, bool) {
	var allHits []SearchHit
	var listPage ChannelPage
	gotSearch := false
	for _, raw := range results {
		lower := strings.ToLower(raw)
		if strings.Contains(raw, "Search Results") || strings.Contains(raw, "### Result ") ||
			strings.Contains(lower, "no messages found") || strings.Contains(lower, "no results found") {
			gotSearch = true
			searchPage := parseRelaySearch(raw, "im,mpim")
			if len(searchPage.Hits) > 0 {
				allHits = append(allHits, searchPage.Hits...)
			}
		} else {
			parsed := parseRelayChannels(raw)
			if len(parsed.Channels) > 0 || len(listPage.Channels) == 0 {
				listPage = parsed
			}
		}
	}
	if len(allHits) == 0 {
		return listPage, gotSearch
	}
	// Sort all hits across parallel pages newest-first so channelsFromRecentDMSearch
	// keeps the exact latest message timestamp & preview per conversation.
	sort.SliceStable(allHits, func(i, j int) bool {
		return compareSlackTS(allHits[i].TS, allHits[j].TS) > 0
	})
	recentPage := channelsFromRecentDMSearch(allHits)
	if len(recentPage.Channels) == 0 {
		return listPage, gotSearch
	}
	merged := make([]Channel, 0, len(recentPage.Channels)+len(listPage.Channels))
	byIdx := map[string]int{}
	for _, ch := range recentPage.Channels {
		byIdx[strings.ToLower(ch.ID)] = len(merged)
		merged = append(merged, ch)
	}
	for _, ch := range listPage.Channels {
		if idx, ok := byIdx[strings.ToLower(ch.ID)]; ok {
			// Preserve richer display name (e.g. localized full name like "Jimmy Fei 费天翔"
			// from slack_list_user_channels) while keeping recent LastTS and preview Topic!
			if (merged[idx].Name == "" || merged[idx].Name == merged[idx].ID) && ch.Name != "" {
				merged[idx].Name = ch.Name
			} else if merged[idx].Kind == "im" && ch.Kind == "im" && len(ch.Name) > len(merged[idx].Name) &&
				strings.HasPrefix(strings.ToLower(ch.Name), strings.ToLower(merged[idx].Name)) {
				merged[idx].Name = ch.Name
			} else if merged[idx].Kind == "mpim" && ch.Kind == "mpim" && len(ch.Name) > len(merged[idx].Name) && !strings.Contains(merged[idx].Name, ",") {
				merged[idx].Name = ch.Name
			}
			continue
		}
		merged = append(merged, ch)
	}
	return ChannelPage{
		Channels:   merged,
		NextCursor: listPage.NextCursor,
		HasMore:    listPage.HasMore,
		SelfName:   recentPage.SelfName,
	}, true
}

func (b *ClaudeRelayBackend) ReadChannel(ctx context.Context, channelID string, cursor string, limit int) (MessagePage, error) {
	channelID = strings.TrimSpace(channelID)
	if channelID == "" {
		return MessagePage{}, errors.New("channelID is required")
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	var argParts []string
	argParts = append(argParts, fmt.Sprintf("channel_id=%q", channelID))
	argParts = append(argParts, fmt.Sprintf("limit=%d", limit))
	if strings.TrimSpace(cursor) != "" {
		argParts = append(argParts, fmt.Sprintf("cursor=%q", cursor))
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_read_channel with %s. Reply OK.", strings.Join(argParts, ", "))
	out, err := b.runToolPrompt(ctx, prompt)
	if err != nil {
		return MessagePage{}, err
	}
	if len(out.ToolResults) == 0 {
		return MessagePage{}, errors.New("未收到频道消息结果")
	}
	return parseRelayMessages(out.ToolResults[len(out.ToolResults)-1], channelID), nil
}

func (b *ClaudeRelayBackend) ReadThread(ctx context.Context, channelID string, threadTS string, cursor string, limit int) (MessagePage, error) {
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	if channelID == "" || threadTS == "" {
		return MessagePage{}, errors.New("channelID and threadTS are required")
	}
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	var argParts []string
	argParts = append(argParts, fmt.Sprintf("channel_id=%q", channelID))
	argParts = append(argParts, fmt.Sprintf("message_ts=%q", threadTS))
	argParts = append(argParts, fmt.Sprintf("limit=%d", limit))
	if strings.TrimSpace(cursor) != "" {
		argParts = append(argParts, fmt.Sprintf("cursor=%q", cursor))
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_read_thread with %s. Reply OK.", strings.Join(argParts, ", "))
	out, err := b.runToolPrompt(ctx, prompt)
	if err != nil {
		return MessagePage{}, err
	}
	if len(out.ToolResults) == 0 {
		return MessagePage{}, errors.New("未收到 Thread 回复结果")
	}
	page := parseRelayMessages(out.ToolResults[len(out.ToolResults)-1], channelID)
	for i := range page.Messages {
		if page.Messages[i].ThreadTS == "" {
			page.Messages[i].ThreadTS = threadTS
		}
	}
	return page, nil
}

func (b *ClaudeRelayBackend) SearchMessages(ctx context.Context, query string, limit int) (SearchPage, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return SearchPage{}, errors.New("搜索关键词不能为空")
	}
	if limit <= 0 || limit > 20 {
		limit = 15
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_search_public_and_private with natural_language_query=%q, content_types=\"messages\", limit=%d. Reply OK.", query, limit)
	out, err := b.runToolPrompt(ctx, prompt)
	if err != nil {
		return SearchPage{}, err
	}
	if len(out.ToolResults) == 0 {
		return SearchPage{Query: query}, nil
	}
	return parseRelaySearch(out.ToolResults[len(out.ToolResults)-1], query), nil
}

func (b *ClaudeRelayBackend) SendMessage(ctx context.Context, channelID string, threadTS string, text string) (Message, error) {
	channelID = strings.TrimSpace(channelID)
	text = strings.TrimSpace(text)
	if channelID == "" || text == "" {
		return Message{}, errors.New("channelID 和消息内容不能为空")
	}
	var argParts []string
	argParts = append(argParts, fmt.Sprintf("channel_id=%q", channelID))
	argParts = append(argParts, fmt.Sprintf("message=%q", text))
	if strings.TrimSpace(threadTS) != "" {
		argParts = append(argParts, fmt.Sprintf("thread_ts=%q", strings.TrimSpace(threadTS)))
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_send_message with %s. Reply OK.", strings.Join(argParts, ", "))
	out, err := b.runToolPrompt(ctx, prompt)
	if err != nil {
		return Message{}, err
	}
	msg := Message{
		TS:        fmt.Sprintf("%d.000000", time.Now().Unix()),
		ThreadTS:  strings.TrimSpace(threadTS),
		ChannelID: channelID,
		Author:    "我",
		TimeText:  time.Now().Format("2006-01-02 15:04:05"),
		Text:      text,
	}
	if len(out.ToolResults) > 0 {
		_, obj := unwrapJSONTextField(out.ToolResults[len(out.ToolResults)-1], "result")
		if ts := strField(obj, "ts"); ts != "" {
			msg.TS = ts
		}
		if ts := strField(obj, "message_ts"); ts != "" {
			msg.TS = ts
		}
	}
	return msg, nil
}

func (b *ClaudeRelayBackend) AddReaction(ctx context.Context, channelID string, timestamp string, emoji string) error {
	channelID = strings.TrimSpace(channelID)
	timestamp = strings.TrimSpace(timestamp)
	emoji = strings.Trim(strings.TrimSpace(emoji), ":")
	if channelID == "" || timestamp == "" || emoji == "" {
		return errors.New("channelID、timestamp 和 emoji 不能为空")
	}
	prompt := fmt.Sprintf("Call mcp__claude_ai_Slack__slack_add_reaction with channel_id=%q, timestamp=%q, emoji=%q. Reply OK.", channelID, timestamp, emoji)
	_, err := b.runToolPrompt(ctx, prompt)
	return err
}
