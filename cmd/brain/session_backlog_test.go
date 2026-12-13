package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
)

// backlogAdd adds an idea through the CLI and returns its id.
func backlogAdd(t *testing.T, cfgPath, project, title string, flags ...string) string {
	t.Helper()
	args := append([]string{"idea", "add", "--config", cfgPath, "--project", project, title}, flags...)
	code, stdout, stderr := runForTest(t, args...)
	fields := strings.Fields(stdout)
	if code != 0 || len(fields) != 2 || fields[0] != "idea" {
		t.Fatalf("idea add %q: exit %d %q %s", title, code, stdout, stderr)
	}
	return fields[1]
}

func backlogRun(t *testing.T, args ...string) string {
	t.Helper()
	code, stdout, stderr := runForTest(t, args...)
	if code != 0 {
		t.Fatalf("%v: exit %d: %s", args, code, stderr)
	}
	return stdout
}

// backlogSection extracts the `## Backlog` block of a session context.
func backlogSection(text string) string {
	start := strings.Index(text, "## Backlog")
	if start < 0 {
		return ""
	}
	rest := text[start:]
	if end := strings.Index(rest, "\n\n"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// claudeStart runs a Claude Code SessionStart through `session event`.
func claudeStart(t *testing.T, cfgPath, checkout, session string) string {
	t.Helper()
	stdout := sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{
		"hook_event_name": "SessionStart", "source": "startup", "session_id": session, "cwd": checkout,
	}))
	var out claudeStartOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode start %q: %v", stdout, err)
	}
	return out.HookSpecificOutput.AdditionalContext
}

// claudePrompt sends one UserPromptSubmit and returns the additional context
// it printed ("" when nothing).
func claudePrompt(t *testing.T, cfgPath, checkout, session, prompt string) string {
	t.Helper()
	stdout := sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{
		"hook_event_name": "UserPromptSubmit", "session_id": session, "cwd": checkout, "prompt": prompt,
	}))
	if stdout == "" {
		return ""
	}
	var out claudeStartOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("decode prompt output %q: %v", stdout, err)
	}
	if out.HookSpecificOutput.HookEventName != "UserPromptSubmit" {
		t.Fatalf("prompt output event = %q", out.HookSpecificOutput.HookEventName)
	}
	return out.HookSpecificOutput.AdditionalContext
}

// Acceptance 1: a session in project demo never lists an idea of another
// project; other projects contribute only the elsewhere counter.
func TestSessionBacklogBlockIsProjectScoped(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	backlogRun(t, "note", "--create", "--config", cfgPath, "--project", "other", "--title", "Seed", "--body", "x")
	backlogAdd(t, cfgPath, "demo", "Ship the parser")
	backlogAdd(t, cfgPath, "other", "Other overdue work", "--due", "2020-01-02")
	backlogAdd(t, cfgPath, "other", "Other due today", "--due", time.Now().Format("2006-01-02"))
	backlogAdd(t, cfgPath, "other", "Other high work", "--priority", "high")

	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	if block == "" {
		t.Fatal("no backlog block")
	}
	for _, foreign := range []string{"Other overdue work", "Other due today", "Other high work", "(other)"} {
		if strings.Contains(block, foreign) {
			t.Fatalf("block lists another project's idea %q:\n%s", foreign, block)
		}
	}
	if !strings.Contains(block, "\nelsewhere: 1 overdue · 1 due today · brain idea brief --scope all\n") {
		t.Fatalf("elsewhere line missing:\n%s", block)
	}
	if !strings.HasPrefix(block, "## Backlog — demo: 0 in work · 1 next · 0 later · 0 from agents\n- next — Ship the parser idea-") {
		t.Fatalf("block = %q", block)
	}
}

// The block order: this session's claims, others' claims, overdue or due
// today, then the brief order; at most three items; someday and unreviewed
// deferred items are counted but not listed.
func TestSessionBacklogBlockOrderAndCaps(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	plain := backlogAdd(t, cfgPath, "demo", "Plain next item")
	backlogAdd(t, cfgPath, "demo", "High next item", "--priority", "high")
	overdue := backlogAdd(t, cfgPath, "demo", "Overdue item", "--due", "2020-01-01")
	theirs := backlogAdd(t, cfgPath, "demo", "Their claimed item")
	mine := backlogAdd(t, cfgPath, "demo", "My claimed item")
	parked := backlogAdd(t, cfgPath, "demo", "Parked item")
	backlogRun(t, "idea", "edit", parked, "--config", cfgPath, "--status", "someday")
	backlogRun(t, "idea", "start", theirs, "--config", cfgPath, "--session", "cx-2", "--harness", "codex")
	backlogRun(t, "idea", "start", mine, "--config", cfgPath, "--session", "cc-1", "--harness", "claude")
	backlogRun(t, "idea", "defer", "Agent noticed work", "--why", "seen in a review", "--project", "demo",
		"--config", cfgPath, "--session", "cc-0", "--harness", "claude")
	_ = plain

	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	lines := strings.Split(block, "\n")
	want := []*regexp.Regexp{
		regexp.MustCompile(`^## Backlog — demo: 2 in work · 3 next · 2 later · 1 from agents$`),
		regexp.MustCompile(`^- ▶ in work — My claimed item \(this session, \d+ min ago\) ` + regexp.QuoteMeta(mine) + `$`),
		regexp.MustCompile(`^- ▶ in work — Their claimed item \(codex, \d+ min ago\) ` + regexp.QuoteMeta(theirs) + `$`),
		regexp.MustCompile(`^- ! overdue — Overdue item ` + regexp.QuoteMeta(overdue) + `$`),
		regexp.MustCompile(`^` + regexp.QuoteMeta(app.IdeaBacklogDataNote) + `$`),
		regexp.MustCompile(`^In scope of your task\? brain idea match "<task>" → brain idea start <id> --session cc-1 --harness claude\. ` +
			`Not urgent, for later\? brain idea defer "<title>" --why "…" --session cc-1 --harness claude$`),
	}
	if len(lines) != len(want) {
		t.Fatalf("block has %d lines, want %d:\n%s", len(lines), len(want), block)
	}
	for i, pattern := range want {
		if !pattern.MatchString(lines[i]) {
			t.Fatalf("line %d = %q, want %s\n%s", i, lines[i], pattern, block)
		}
	}
	if strings.Contains(block, "Parked item") || strings.Contains(block, "Agent noticed work") {
		t.Fatalf("someday or unreviewed deferred item listed:\n%s", block)
	}
}

// The hint goes first when the block is too long, then items from the end;
// the header always stays and the block never passes 700 runes.
func TestSessionBacklogBlockTruncation(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	long := strings.Repeat("Long backlog title words ", 7) // 175 runes
	for _, suffix := range []string{"one", "two", "three"} {
		backlogAdd(t, cfgPath, "demo", long+suffix)
	}
	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	if runes := utf8.RuneCountInString(block); runes > app.IdeaBriefMaxCharacters {
		t.Fatalf("block is %d runes:\n%s", runes, block)
	}
	if strings.Contains(block, "In scope of your task?") {
		t.Fatalf("hint survived a full block:\n%s", block)
	}
	if !strings.HasPrefix(block, "## Backlog — demo: 0 in work · 3 next") || strings.Count(block, "\n- ") < 1 {
		t.Fatalf("header or items lost:\n%s", block)
	}

	for _, suffix := range []string{"four", "five"} {
		backlogAdd(t, cfgPath, "demo", strings.Repeat("Even longer backlog title ", 7)+suffix)
	}
	block = backlogSection(claudeStart(t, cfgPath, checkout, "cc-2"))
	if runes := utf8.RuneCountInString(block); runes > app.IdeaBriefMaxCharacters || !strings.HasPrefix(block, "## Backlog — demo:") {
		t.Fatalf("block = %d runes:\n%s", runes, block)
	}
}

// An empty project with nothing urgent elsewhere prints no block; with
// something urgent elsewhere it prints the empty counter and that line.
func TestSessionBacklogBlockEmpty(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	if text := claudeStart(t, cfgPath, checkout, "cc-1"); strings.Contains(text, "## Backlog") || strings.Contains(text, "## Ideas") {
		t.Fatalf("empty backlog printed a block:\n%s", text)
	}
	backlogRun(t, "note", "--create", "--config", cfgPath, "--project", "other", "--title", "Seed", "--body", "x")
	backlogAdd(t, cfgPath, "other", "Other overdue", "--due", "2020-01-02")
	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-2"))
	if block != "## Backlog — demo: empty\nelsewhere: 1 overdue · brain idea brief --scope all" {
		t.Fatalf("block = %q", block)
	}
}

func TestSessionBacklogBlockMuted(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	backlogAdd(t, cfgPath, "demo", "Ship the parser")
	backlogRun(t, "idea", "mute", "--days", "7", "--config", cfgPath)
	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	if block != "## Backlog — demo: 0 in work · 1 next · 0 later · 0 from agents (greeting muted)" {
		t.Fatalf("muted block = %q", block)
	}
}

// The commands of the hint parse with the real flag sets and work.
func TestSessionBacklogHintCommandsRun(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	id := backlogAdd(t, cfgPath, "demo", "Ship the parser")
	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	hint := block[strings.LastIndex(block, "\n")+1:]
	match := regexp.MustCompile(`→ (brain idea start <id>[^.]*)\. Not urgent, for later\? (brain idea defer .*)$`).FindStringSubmatch(hint)
	if match == nil {
		t.Fatalf("hint = %q", hint)
	}
	start := shellWords(strings.ReplaceAll(match[1], "<id>", id))
	start = append(start[1:], "--config", cfgPath)
	if out := backlogRun(t, start...); !strings.Contains(out, "started idea "+id) {
		t.Fatalf("start = %q", out)
	}
	deferArgs := shellWords(strings.ReplaceAll(match[2], "<title>", "Later work"))
	deferArgs = append(deferArgs[1:], "--project", "demo", "--config", cfgPath)
	backlogRun(t, deferArgs...)
	rows := backlogRun(t, "idea", "list", "--project", "demo", "--status", "someday", "--config", cfgPath)
	if !strings.Contains(rows, "Later work") {
		t.Fatalf("deferred idea missing:\n%s", rows)
	}
}

// shellWords splits a command line on spaces outside double quotes.
func shellWords(line string) []string {
	var words []string
	var cur strings.Builder
	quoted, inWord := false, false
	for _, r := range line {
		switch {
		case r == '"':
			quoted, inWord = !quoted, true
		case r == ' ' && !quoted:
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// D8: Claude Code SessionStart appends the attribution pair to
// CLAUDE_ENV_FILE once; other harnesses and unsafe ids write nothing.
func TestSessionStartExportsTheSessionEnvironment(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	envFile := filepath.Join(t.TempDir(), "claude-env.sh")
	if err := os.WriteFile(envFile, []byte("export OTHER=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(claudeEnvFileVar, envFile)
	claudeStart(t, cfgPath, checkout, "cc-1")
	claudeStart(t, cfgPath, checkout, "cc-1")
	want := "export OTHER=1\nexport BRAIN_SESSION_ID='cc-1'\nexport BRAIN_HARNESS='claude'\n"
	if raw, _ := os.ReadFile(envFile); string(raw) != want {
		t.Fatalf("env file = %q, want %q", raw, want)
	}

	codexEnv := filepath.Join(t.TempDir(), "codex-env.sh")
	t.Setenv(claudeEnvFileVar, codexEnv)
	sendEvent(t, cfgPath, "codex", hookPayload(t, map[string]any{
		"hook_event_name": "SessionStart", "source": "startup", "session_id": "cx-1", "cwd": checkout,
	}))
	unsafe := hookPayload(t, map[string]any{
		"hook_event_name": "SessionStart", "source": "startup", "session_id": "bad id; rm -rf", "cwd": checkout,
	})
	sendEvent(t, cfgPath, "claude", unsafe)
	if _, err := os.Stat(codexEnv); !os.IsNotExist(err) {
		t.Fatalf("codex or an unsafe id wrote the env file: %v", err)
	}
}

// withPromptBacklogBudget sets the first-prompt budget for one test: the
// real matcher needs more than the production budget under -race.
func withPromptBacklogBudget(t *testing.T, budget time.Duration) {
	t.Helper()
	previous := promptBacklogBudget
	promptBacklogBudget = budget
	t.Cleanup(func() { promptBacklogBudget = previous })
}

// testPromptBacklogBudget is generous: tests that expect a match must not
// depend on machine load.
const testPromptBacklogBudget = 30 * time.Second

func backlogPromptFixture(t *testing.T, level string) (cfgPath, dataDir, checkout, id string) {
	t.Helper()
	withPromptBacklogBudget(t, testPromptBacklogBudget)
	cfgPath, dataDir, checkout = sessionEventFixture(t, level)
	id = backlogAdd(t, cfgPath, "demo", "Rework the export filter for CSV files")
	backlogAdd(t, cfgPath, "demo", "Rotate the signing key")
	backlogAdd(t, cfgPath, "demo", "Add retry to the sync client")
	return cfgPath, dataDir, checkout, id
}

// Acceptance 8: the first prompt prints matching ideas once.
func TestPromptBacklogFirstPromptOnly(t *testing.T) {
	cfgPath, _, checkout, id := backlogPromptFixture(t, "")
	claudeStart(t, cfgPath, checkout, "cc-1")
	prompt := "please rework the export filter so CSV files keep their columns"
	first := claudePrompt(t, cfgPath, checkout, "cc-1", prompt)
	want := "## Related backlog\n- open — Rework the export filter for CSV files " + id +
		"\n" + app.IdeaBacklogDataNote +
		"\nIn scope of your task? brain idea start <id> --session cc-1 --harness claude. Out of scope: leave it."
	if first != want {
		t.Fatalf("first prompt = %q, want %q", first, want)
	}
	if second := claudePrompt(t, cfgPath, checkout, "cc-1", prompt); second != "" {
		t.Fatalf("second prompt printed %q", second)
	}
}

func TestPromptBacklogSilentCases(t *testing.T) {
	t.Run("no match", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		claudeStart(t, cfgPath, checkout, "cc-1")
		if out := claudePrompt(t, cfgPath, checkout, "cc-1", "add a new button to the settings page"); out != "" {
			t.Fatalf("unrelated prompt printed %q", out)
		}
	})
	t.Run("capture off", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "off")
		claudeStart(t, cfgPath, checkout, "cc-1")
		if out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter"); out != "" {
			t.Fatalf("capture off printed %q", out)
		}
	})
	t.Run("hooks off", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		claudeStart(t, cfgPath, checkout, "cc-1")
		t.Setenv("BRAIN_HOOK_OFF", "1")
		if out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter"); out != "" {
			t.Fatalf("BRAIN_HOOK_OFF printed %q", out)
		}
	})
	t.Run("muted", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		backlogRun(t, "idea", "mute", "--days", "7", "--config", cfgPath)
		claudeStart(t, cfgPath, checkout, "cc-1")
		if out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter"); out != "" {
			t.Fatalf("muted printed %q", out)
		}
	})
	t.Run("opencode", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		sendEvent(t, cfgPath, "opencode", hookPayload(t, map[string]any{"session_id": "oc-1", "cwd": checkout}), "--event", "start")
		out := sendEvent(t, cfgPath, "opencode", hookPayload(t, map[string]any{
			"session_id": "oc-1", "cwd": checkout, "prompt": "rework the export filter",
		}), "--event", "prompt")
		if out != "" {
			t.Fatalf("opencode prompt printed %q", out)
		}
	})
	t.Run("no session start", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		if out := claudePrompt(t, cfgPath, checkout, "cc-unknown", "rework the export filter"); out != "" {
			t.Fatalf("a prompt without a session printed %q", out)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
		withPromptBacklogBudget(t, 150*time.Millisecond)
		claudeStart(t, cfgPath, checkout, "cc-1")
		previous := promptBacklogMatcher
		promptBacklogMatcher = func(ctx context.Context, _ config.BrainConfig, _ sessionOptions, _, _ string) (string, error) {
			<-ctx.Done()
			return "## Related backlog\n- open — late", nil
		}
		t.Cleanup(func() { promptBacklogMatcher = previous })
		started := time.Now()
		out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter")
		if out != "" || time.Since(started) > 2*time.Second {
			t.Fatalf("timeout printed %q after %s", out, time.Since(started))
		}
	})
}

// Server mode: the prompt hook stays silent (no ideas there).
func TestPromptBacklogSilentInServerMode(t *testing.T) {
	server := newOutboxServer(t)
	cli := enrollOutboxCLI(t, server)
	start, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "SessionStart", "source": "startup", "cwd": cli.checkout,
	})
	if code, _, stderr := runWithInputForTest(t, string(start), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 {
		t.Fatalf("start: %d %s", code, stderr)
	}
	prompt, _ := json.Marshal(map[string]any{
		"session_id": "s-1", "hook_event_name": "UserPromptSubmit", "prompt": "rework the export filter", "cwd": cli.checkout,
	})
	if code, stdout, stderr := runWithInputForTest(t, string(prompt), "session", "event", "--hook", "claude", "--config", cli.cfgPath); code != 0 || stdout != "" {
		t.Fatalf("server prompt: %d %q %s", code, stdout, stderr)
	}
}

// The prompt text reaches no file beyond what the capture level stores: at
// metadata the event log keeps only its size and hash.
func TestPromptBacklogDoesNotStoreThePrompt(t *testing.T) {
	cfgPath, dataDir, checkout, _ := backlogPromptFixture(t, "")
	claudeStart(t, cfgPath, checkout, "cc-1")
	sentinel := "zebrasentinel"
	if out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter "+sentinel); out == "" {
		t.Fatal("the prompt did not match")
	}
	machineDir, _ := sessionMachineDir()
	for _, root := range []string{dataDir, machineDir, filepath.Dir(cfgPath)} {
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || info.Size() > 8<<20 {
				return nil
			}
			if raw, readErr := os.ReadFile(path); readErr == nil && strings.Contains(string(raw), sentinel) {
				t.Errorf("prompt text written to %s", path)
			}
			return nil
		})
	}
}

// TestPromptBacklogScoreSpread pins the measurement behind
// promptBacklogMinScore: the idea a prompt is about clears the threshold;
// ideas sharing one content word or only stop words do not.
func TestPromptBacklogScoreSpread(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "")
	titles := []string{"Rework the export filter for CSV files", "Rotate the signing key",
		"Add retry to the sync client", "Write the docs for the parser", "Speed up the session start hook"}
	for _, title := range titles {
		backlogAdd(t, cfgPath, "demo", title)
	}
	_, a, closeApp, code := newIdeaApp(cfgPath, io.Discard, "test")
	if code != 0 {
		t.Fatalf("newIdeaApp exit %d", code)
	}
	defer closeApp()
	related := map[string]string{
		"please rework the export filter so CSV files keep their columns": titles[0],
		"the sync client fails on network errors, add a retry":            titles[1+1],
		"rotate the signing key before release":                           titles[1],
		"the session start is slow":                                       titles[4],
	}
	for prompt, title := range related {
		result, err := a.MatchIdeas(context.Background(), app.IdeaMatchOptions{ProjectID: "demo", Text: prompt, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var above []string
		for _, match := range result.Matches {
			if match.Score >= promptBacklogMinScore {
				above = append(above, match.Idea.Title)
			}
		}
		sort.Strings(above)
		if len(above) != 1 || above[0] != title {
			t.Errorf("%q: above the threshold %v, want only %q (matches %+v)", prompt, above, title, scoresOf(result))
		}
	}
	for _, prompt := range []string{"fix the typo in the README", "add a new button to the settings page", "why does the export break"} {
		result, _ := a.MatchIdeas(context.Background(), app.IdeaMatchOptions{ProjectID: "demo", Text: prompt, Limit: 10})
		for _, match := range result.Matches {
			if match.Score >= promptBacklogMinScore {
				t.Errorf("%q: unrelated %q scored %.3f", prompt, match.Idea.Title, match.Score)
			}
		}
	}
}

func scoresOf(result app.IdeaMatchResult) []string {
	out := make([]string, 0, len(result.Matches))
	for _, match := range result.Matches {
		out = append(out, match.Idea.Title+"="+strconvFloat(match.Score))
	}
	return out
}

func strconvFloat(value float64) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

// Session end names the ideas this session still holds; claims stay.
func TestSessionEndHandoffNamesClaimedIdeas(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	var ids []string
	for _, title := range []string{"First claimed", "Second claimed", "Third claimed", "Fourth claimed", "Fifth claimed"} {
		id := backlogAdd(t, cfgPath, "demo", title)
		ids = append(ids, id)
		backlogRun(t, "idea", "start", id, "--config", cfgPath, "--session", "cc-1", "--harness", "claude")
	}
	other := backlogAdd(t, cfgPath, "demo", "Claimed by another session")
	backlogRun(t, "idea", "start", other, "--config", cfgPath, "--session", "cc-2", "--harness", "claude")
	claudeStart(t, cfgPath, checkout, "cc-1")
	sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{
		"hook_event_name": "SessionEnd", "session_id": "cc-1", "cwd": checkout, "reason": "exit",
		"last_assistant_message": "Reworked the parser.",
	}))
	_, a, closeApp, code := newIdeaApp(cfgPath, io.Discard, "test")
	if code != 0 {
		t.Fatalf("newIdeaApp exit %d", code)
	}
	defer closeApp()
	_, _, handoffs, err := a.RecentRecords(context.Background(), "demo", 5)
	if err != nil || len(handoffs) == 0 {
		t.Fatalf("handoffs = %v, %v", handoffs, err)
	}
	got := strings.ReplaceAll(handoffs[0].Summary, "\r\n", "\n")
	line := regexp.MustCompile(`^\[auto\] Reworked the parser\.\nstill in work: ([^;]+) \((idea-[^)]+)\); ([^;]+) \((idea-[^)]+)\); ([^;]+) \((idea-[^)]+)\); \+2 more$`)
	match := line.FindStringSubmatch(got)
	if match == nil {
		t.Fatalf("handoff = %q", got)
	}
	for _, id := range []string{match[2], match[4], match[6]} {
		if id == other || !strings.Contains(strings.Join(ids, " "), id) {
			t.Fatalf("handoff names %s, not a claim of this session: %q", id, got)
		}
	}
	if rows := backlogRun(t, "idea", "show", ids[0], "--config", cfgPath); !strings.Contains(rows, "doing") {
		t.Fatalf("claim released at session end:\n%s", rows)
	}
}

// `brain open`: the pointer is the counter line plus in-work items with
// their holders; the JSON summary carries the same text.
func TestBrainOpenBacklogPointer(t *testing.T) {
	cfgPath, _, _ := sessionEventFixture(t, "")
	backlogAdd(t, cfgPath, "demo", "Write the docs")
	started := backlogAdd(t, cfgPath, "demo", "Ship the parser")
	backlogRun(t, "idea", "start", started, "--config", cfgPath, "--session", "cc-1", "--harness", "claude")
	stdout := backlogRun(t, "open", "--config", cfgPath, "--project", "demo")
	pointer := regexp.MustCompile(`## Backlog — demo: 1 in work · 1 next · 0 later · 0 from agents\n- ▶ in work — Ship the parser \(claude, \d+ min ago\) ` + regexp.QuoteMeta(started))
	if !pointer.MatchString(stdout) {
		t.Fatalf("open pointer missing:\n%s", stdout)
	}
	if strings.Contains(stdout, "Write the docs") {
		t.Fatalf("open lists a next item, only in-work items belong in the pointer:\n%s", stdout)
	}
	_, data := runJSONForTest(t, "open", "--json", "--project", "demo", "--config", cfgPath)
	if summary, _ := data["summary"].(string); !pointer.MatchString(strings.ReplaceAll(summary, "\r\n", "\n")) {
		t.Fatalf("open --json summary has no pointer:\n%s", summary)
	}
}

// A hook whose session id is not a plain id gets only the match part of the
// hint: start or defer without flags would be attributed to the owner.
func TestSessionBacklogHintForUnsafeSessionID(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	backlogAdd(t, cfgPath, "demo", "Ship the parser")
	block := backlogSection(claudeStart(t, cfgPath, checkout, "bad id; x"))
	hint := block[strings.LastIndex(block, "\n")+1:]
	if hint != `In scope of your task? brain idea match "<task>"` {
		t.Fatalf("hint = %q\n%s", hint, block)
	}
	if strings.Contains(block, "brain idea start") || strings.Contains(block, "brain idea defer") {
		t.Fatalf("unsafe id offered start or defer:\n%s", block)
	}
}

// A resumed or compacted session gets the counter line and its own claims
// only; nothing when it holds no claim and the backlog is empty.
func TestSessionBacklogShortFormOnCompactAndResume(t *testing.T) {
	for _, source := range []string{"compact", "resume"} {
		t.Run(source, func(t *testing.T) {
			cfgPath, _, checkout := sessionEventFixture(t, "")
			restart := func(session string) string {
				t.Helper()
				stdout := sendEvent(t, cfgPath, "claude", hookPayload(t, map[string]any{
					"hook_event_name": "SessionStart", "source": source, "session_id": session, "cwd": checkout,
				}))
				var out claudeStartOutput
				if err := json.Unmarshal([]byte(stdout), &out); err != nil {
					t.Fatalf("decode %q: %v", stdout, err)
				}
				return backlogSection(out.HookSpecificOutput.AdditionalContext)
			}
			if block := restart("cc-1"); block != "" {
				t.Fatalf("empty backlog printed %q", block)
			}
			backlogRun(t, "note", "--create", "--config", cfgPath, "--project", "other", "--title", "Seed", "--body", "x")
			backlogAdd(t, cfgPath, "other", "Other overdue", "--due", "2020-01-02")
			if block := restart("cc-1"); block != "" {
				t.Fatalf("elsewhere-only backlog printed %q", block)
			}
			ids := []string{}
			for _, title := range []string{"First held", "Second held", "Third held", "Fourth held"} {
				id := backlogAdd(t, cfgPath, "demo", title)
				backlogRun(t, "idea", "start", id, "--config", cfgPath, "--session", "cc-1", "--harness", "claude")
				ids = append(ids, id)
			}
			theirs := backlogAdd(t, cfgPath, "demo", "Their item")
			backlogRun(t, "idea", "start", theirs, "--config", cfgPath, "--session", "cx-2", "--harness", "codex")
			backlogAdd(t, cfgPath, "demo", "Open item", "--due", "2020-01-01")

			got := restart("cc-1")
			lines := strings.Split(got, "\n")
			if len(lines) != 5 || lines[4] != app.IdeaBacklogDataNote || lines[0] != "## Backlog — demo: 5 in work · 1 next · 0 later · 0 from agents" {
				t.Fatalf("short block = %q", got)
			}
			// Equal claim instants leave the order to the brief order; any
			// three of the four held ideas, each once.
			seen := map[string]bool{}
			for i, line := range lines[1:4] {
				id := line[strings.LastIndex(line, " ")+1:]
				if !strings.HasPrefix(line, "- ▶ in work — ") || !slices.Contains(ids, id) || seen[id] {
					t.Fatalf("line %d = %q\n%s", i+1, line, got)
				}
				seen[id] = true
			}
			for _, absent := range []string{"Their item", "Open item", "elsewhere", "In scope"} {
				if strings.Contains(got, absent) {
					t.Fatalf("short block has %q:\n%s", absent, got)
				}
			}
			if other := restart("cc-9"); other != "## Backlog — demo: 5 in work · 1 next · 0 later · 0 from agents" {
				t.Fatalf("a session without a claim = %q", other)
			}
			backlogRun(t, "idea", "mute", "--days", "7", "--config", cfgPath)
			if muted := restart("cc-1"); muted != "## Backlog — demo: 5 in work · 1 next · 0 later · 0 from agents (greeting muted)" {
				t.Fatalf("muted short block = %q", muted)
			}
		})
	}
}

// An idea an agent deferred and the owner has not accepted is not pushed into
// another agent's prompt context; after accept it is.
func TestPromptBacklogSkipsUnacceptedIdeas(t *testing.T) {
	withPromptBacklogBudget(t, testPromptBacklogBudget)
	cfgPath, _, checkout := sessionEventFixture(t, "")
	out := backlogRun(t, "idea", "defer", "Rework the export filter for CSV files", "--why", "seen in a review",
		"--project", "demo", "--config", cfgPath, "--session", "cc-0", "--harness", "claude")
	id := strings.TrimSpace(strings.TrimPrefix(out, "deferred idea "))
	prompt := "please rework the export filter so CSV files keep their columns"
	claudeStart(t, cfgPath, checkout, "cc-1")
	if got := claudePrompt(t, cfgPath, checkout, "cc-1", prompt); got != "" {
		t.Fatalf("unaccepted idea printed %q", got)
	}
	if match := backlogRun(t, "idea", "match", prompt, "--project", "demo", "--config", cfgPath); !strings.Contains(match, id) {
		t.Fatalf("explicit match lost the idea:\n%s", match)
	}
	backlogRun(t, "idea", "accept", id, "--config", cfgPath)
	claudeStart(t, cfgPath, checkout, "cc-2")
	if got := claudePrompt(t, cfgPath, checkout, "cc-2", prompt); !strings.Contains(got, id) {
		t.Fatalf("accepted idea not printed: %q", got)
	}
}

// The once-per-session marker, not the event counter, decides: with the event
// log read-only the first prompt prints and later ones stay silent.
func TestPromptBacklogOnceWithReadOnlyLog(t *testing.T) {
	cfgPath, dataDir, checkout, _ := backlogPromptFixture(t, "")
	claudeStart(t, cfgPath, checkout, "cc-1")
	files, _ := filepath.Glob(filepath.Join(dataDir, "index", "sessions", "*.*"))
	if len(files) == 0 {
		t.Fatal("no session log files")
	}
	for _, file := range files {
		if err := os.Chmod(file, 0o444); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(file, 0o600) })
	}
	printed := 0
	for range 3 {
		if claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter for CSV files") != "" {
			printed++
		}
	}
	if printed > 1 {
		t.Fatalf("printed %d times", printed)
	}
}

// Two first prompts of one session at the same moment: one prints.
func TestPromptBacklogConcurrentFirstPrompts(t *testing.T) {
	cfgPath, _, checkout, _ := backlogPromptFixture(t, "")
	claudeStart(t, cfgPath, checkout, "cc-1")
	payload := hookPayload(t, map[string]any{
		"hook_event_name": "UserPromptSubmit", "session_id": "cc-1", "cwd": checkout,
		"prompt": "rework the export filter for CSV files",
	})
	const runs = 4
	outputs := make(chan string, runs)
	start := make(chan struct{})
	for range runs {
		go func() {
			<-start
			var stdout, stderr strings.Builder
			_ = runWithInput([]string{"session", "event", "--hook", "claude", "--config", cfgPath}, strings.NewReader(payload), &stdout, &stderr)
			outputs <- stdout.String()
		}()
	}
	close(start)
	printed := 0
	for range runs {
		if strings.Contains(<-outputs, "Related backlog") {
			printed++
		}
	}
	if printed != 1 {
		t.Fatalf("%d of %d concurrent first prompts printed", printed, runs)
	}
}

// removeIndex deletes the SQLite index and its WAL files.
func removeIndex(t *testing.T, dataDir string) string {
	t.Helper()
	index := filepath.Join(dataDir, filepath.FromSlash(promptBacklogIndexFile))
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(index + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return index
}

// A hook is never the process that creates the index: without an index file
// the first prompt prints nothing and creates none.
func TestPromptBacklogSkipsWithoutIndex(t *testing.T) {
	cfgPath, dataDir, checkout, _ := backlogPromptFixture(t, "")
	claudeStart(t, cfgPath, checkout, "cc-1")
	index := removeIndex(t, dataDir)
	if out := claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter for CSV files"); out != "" {
		t.Fatalf("printed without an index: %q", out)
	}
	if _, err := os.Stat(index); !os.IsNotExist(err) {
		t.Fatalf("the prompt hook created the index: %v", err)
	}
}

// An index that must be recreated (here an empty file, schema version 0) is
// marked dirty by the first prompt as by any command that builds the runtime,
// and the next search refills it. The index is where bootstrap keeps it.
func TestPromptBacklogMarksARecreatedIndexDirty(t *testing.T) {
	dirtyAfter := func(t *testing.T, run func(cfgPath, checkout string)) bool {
		cfgPath, dataDir, checkout, _ := backlogPromptFixture(t, "")
		claudeStart(t, cfgPath, checkout, "cc-1")
		index := removeIndex(t, dataDir)
		if err := os.WriteFile(index, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		run(cfgPath, checkout)
		_, err := os.Stat(filepath.Join(dataDir, "index", "dirty"))
		backlogRun(t, "search", "export filter", "--config", cfgPath)
		if out := backlogRun(t, "idea", "match", "rework the export filter for CSV files", "--project", "demo", "--config", cfgPath); !strings.Contains(out, "Rework the export filter for CSV files") {
			t.Fatalf("the index was not repaired:\n%s", out)
		}
		return err == nil
	}
	control := dirtyAfter(t, func(cfgPath, _ string) {
		backlogRun(t, "idea", "list", "--project", "demo", "--config", cfgPath)
	})
	hook := dirtyAfter(t, func(cfgPath, checkout string) {
		claudePrompt(t, cfgPath, checkout, "cc-1", "rework the export filter for CSV files")
	})
	if !control || hook != control {
		t.Fatalf("dirty marker after a command = %v, after the first prompt = %v", control, hook)
	}
}

// An idea awaiting acceptance is never listed, even overdue; it is counted
// under "from agents". Once a session claims it, it is listed as in work.
func TestSessionBacklogBlockSkipsUnacceptedEvenWithDue(t *testing.T) {
	cfgPath, _, checkout := sessionEventFixture(t, "")
	backlogAdd(t, cfgPath, "demo", "Plain next item")
	out := backlogRun(t, "idea", "defer", "Agent overdue work", "--why", "seen in a review", "--due", "2020-01-01",
		"--project", "demo", "--config", cfgPath, "--session", "cc-0", "--harness", "claude")
	id := strings.TrimSpace(strings.TrimPrefix(out, "deferred idea "))

	block := backlogSection(claudeStart(t, cfgPath, checkout, "cc-1"))
	if strings.Contains(block, "Agent overdue work") || !strings.Contains(block, " · 1 from agents") {
		t.Fatalf("unaccepted overdue idea listed or not counted:\n%s", block)
	}
	backlogRun(t, "idea", "start", id, "--config", cfgPath, "--session", "cc-2", "--harness", "claude")
	block = backlogSection(claudeStart(t, cfgPath, checkout, "cc-3"))
	if !strings.Contains(block, "- ▶ in work — Agent overdue work (claude, ") {
		t.Fatalf("claimed unaccepted idea not listed as in work:\n%s", block)
	}
}
