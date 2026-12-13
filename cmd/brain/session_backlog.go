package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The backlog in the agent loop (S9 §7): the project backlog block at session
// start, the related backlog at the first prompt, the claims named in the
// session-end handoff and the environment the session start exports.

// promptBacklogBudget bounds the related-backlog lookup of the first prompt
// (runtime, mute check and match). On timeout nothing is printed; the prompt
// itself never waits longer than this. A variable only so tests under -race
// can give the real matcher more time; production never changes it.
var promptBacklogBudget = 150 * time.Millisecond

const (
	// promptBacklogMaxMatches is how many related ideas the first prompt shows.
	promptBacklogMaxMatches = 3
	// promptBacklogMinScore is the lowest MatchIdeas score shown at the first
	// prompt. MatchIdeas already drops answers its support gate calls
	// unrelated; the hits it keeps carry the composite relevance in [0, 1].
	// Measured on the fixture of TestPromptBacklogScoreSpread (five ideas,
	// fourteen prompts): the idea a prompt is about scored 0.815, an idea
	// sharing two content words 0.63-0.68, one sharing a single content word
	// 0.36-0.40, and ideas sharing only stop words ("the", "for") 0.265. The
	// threshold keeps the first two and drops the last two.
	promptBacklogMinScore = 0.5
	// promptBacklogTextRunes bounds the prompt text handed to the match; the
	// text stays in memory and is never stored or logged here.
	promptBacklogTextRunes = 2000
	// claudeEnvFileVar names the file Claude Code gives SessionStart hooks to
	// persist environment variables for the session's later shell commands.
	claudeEnvFileVar = "CLAUDE_ENV_FILE"
	// sessionStillInWorkShown bounds the claimed ideas named in the handoff.
	sessionStillInWorkShown = 3
)

// sessionBacklogBlock renders the project backlog block for a session start
// inside a project. It is best-effort: a store failure, server mode, a
// timeout or an oversized block returns "" and only the block disappears.
//
// short is the form of a resumed or compacted session: the counter line plus
// the ideas this session holds (app.IdeaBacklogOptions.Short).
func sessionBacklogBlock(ctx context.Context, a *app.App, projectID string, opts sessionOptions, short bool) string {
	if a == nil {
		return ""
	}
	ideaCtx, cancel := context.WithTimeout(ctx, sessionIdeasTimeout)
	defer cancel()
	block, err := a.IdeaBacklog(ideaCtx, app.IdeaBacklogOptions{
		ProjectID: projectID,
		Session:   opts.input.SessionID,
		Hint:      sessionBacklogHint(opts),
		Short:     short,
	})
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(block.Text)
	if text == "" || len([]rune(text)) > app.IdeaBriefMaxCharacters {
		return ""
	}
	return text
}

// sessionBacklogFlags is " --session <id> --harness <h>" for a hook that
// supplied a plain session id, "" otherwise (a manual run, or an id that is
// not safe to print into a command).
func sessionBacklogFlags(opts sessionOptions) string {
	id := strings.TrimSpace(opts.input.SessionID)
	if opts.hook == "" || !safeSessionID.MatchString(id) {
		return ""
	}
	return " --session " + id + " --harness " + opts.hook
}

// sessionBacklogHint is the last line of the block: how to take an item into
// the task and how to write down work for later, as commands an agent can
// copy. The flags stay even where the environment export is active: a
// PowerShell tool or a sandbox may not see the exported variables.
//
// A hook whose session id is missing or not a plain id gets only the match
// part: start and defer without flags would be attributed to the owner.
func sessionBacklogHint(opts sessionOptions) string {
	flags := sessionBacklogFlags(opts)
	if opts.hook != "" && flags == "" {
		return `In scope of your task? brain idea match "<task>"`
	}
	return `In scope of your task? brain idea match "<task>" → brain idea start <id>` + flags +
		`. Not urgent, for later? brain idea defer "<title>" --why "…"` + flags
}

// exportSessionEnv appends BRAIN_SESSION_ID and BRAIN_HARNESS to the file
// Claude Code names in CLAUDE_ENV_FILE for SessionStart hooks, so later
// `brain idea` commands of the session are attributed without flags (S9 D8).
// Only Claude Code documents such a file; Codex documents none, and the
// OpenCode plugin is not changed here. Values are single-quoted plain
// assignments (the form Claude Code also copies into PowerShell commands).
// Nothing is written outside that file, a line pair already present is not
// repeated, and every failure is silent.
func exportSessionEnv(opts sessionOptions) {
	if opts.hook != "claude" {
		return
	}
	path := strings.TrimSpace(os.Getenv(claudeEnvFileVar))
	id := strings.TrimSpace(opts.input.SessionID)
	if path == "" || !safeSessionID.MatchString(id) {
		return
	}
	lines := "export " + envBrainSessionID + "=" + shellSingleQuote(id) + "\n" +
		"export " + envBrainHarness + "=" + shellSingleQuote(opts.hook) + "\n"
	if existing, err := os.ReadFile(path); err == nil {
		if strings.Contains(string(existing), lines) {
			return
		}
		if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
			lines = "\n" + lines
		}
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	_, _ = file.WriteString(lines)
	_ = file.Close()
}

// shellSingleQuote quotes a value for a POSIX shell.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// sessionStillInWork is the handoff line naming the ideas this session still
// holds, "" when none (or the lookup failed). Claims are not released.
func sessionStillInWork(ctx context.Context, a *app.App, projectID string, opts sessionOptions) string {
	if a == nil || strings.TrimSpace(opts.input.SessionID) == "" {
		return ""
	}
	ideaCtx, cancel := context.WithTimeout(ctx, sessionIdeasTimeout)
	defer cancel()
	held, err := a.IdeasClaimedBy(ideaCtx, projectID, opts.input.SessionID)
	if err != nil || len(held) == 0 {
		return ""
	}
	return formatStillInWork(held)
}

// formatStillInWork renders "still in work: <title> (<id>); …; +N more".
func formatStillInWork(held []domain.Idea) string {
	parts := make([]string, 0, sessionStillInWorkShown+1)
	for i, idea := range held {
		if i == sessionStillInWorkShown {
			parts = append(parts, fmt.Sprintf("+%d more", len(held)-i))
			break
		}
		parts = append(parts, app.SummarizeLine(idea.Title, 80)+" ("+idea.ID+")")
	}
	return "still in work: " + strings.Join(parts, "; ")
}

// promptBacklogGate decides, without a runtime, whether this prompt gets the
// related backlog: a Claude Code or Codex prompt (the harnesses that add
// prompt-hook output to the model context), local or git mode, a capture
// level that records sessions, a session opened at start inside a project,
// no prompt recorded for it yet, and the session's once-only marker created
// now (claimPromptBacklogMarker). The prompt counter is a cheap first check
// that keeps later prompts at two small reads; the marker is what makes the
// match run once even when the counter cannot be written or two prompts
// arrive together. It must run before the prompt event is recorded, with the
// config the recording path uses. It returns the session's project.
func promptBacklogGate(ctx context.Context, cfg config.BrainConfig, opts sessionOptions) (string, bool) {
	if !jsonHook(opts.hook) || opts.noCapture || cfg.Mode == config.ModeServer ||
		strings.TrimSpace(cfg.DataDir) == "" || !cfg.EffectiveCapture().Level.RecordsSession() {
		return "", false
	}
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" {
		return "", false
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	pointer, err := log.ReadSessionPointer(ctx, harness, nativeID)
	if err != nil || strings.TrimSpace(pointer.ProjectID) == "" {
		return "", false
	}
	counters, err := log.SessionEventCounters(ctx, pointer.SessionID)
	if err != nil || counters.Prompts > 0 {
		return "", false
	}
	if !claimPromptBacklogMarker(cfg, pointer.SessionID) {
		return "", false
	}
	return pointer.ProjectID, true
}

// promptBacklogMarkerDir holds one empty file per session whose first prompt
// was matched: <data_dir>/index/sessions/backlog-prompt/<session-id>. It is
// machine-local and git-ignored like the event logs.
func promptBacklogMarkerDir(dataDir string) string {
	return filepath.Join(dataDir, filepath.FromSlash(fsstore.SessionLogDir), "backlog-prompt")
}

// claimPromptBacklogMarker creates the session's marker with O_EXCL. Only the
// call that creates it may match; an existing marker or any error (an
// unwritable directory) means no match, so a failure can never repeat the
// output. The first claim also removes markers older than the capture
// retention, the age at which the event logs they belong to are pruned.
func claimPromptBacklogMarker(cfg config.BrainConfig, sessionID string) bool {
	if !domain.IsSessionID(sessionID) {
		return false
	}
	dir := promptBacklogMarkerDir(cfg.DataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	file, err := os.OpenFile(filepath.Join(dir, sessionID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	if file.Close() != nil {
		return false
	}
	prunePromptBacklogMarkers(dir, time.Now().Add(-time.Duration(cfg.EffectiveCapture().RetentionDays)*24*time.Hour))
	return true
}

// prunePromptBacklogMarkers removes regular marker files older than cutoff;
// failures are ignored.
func prunePromptBacklogMarkers(dir string, cutoff time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !domain.IsSessionID(entry.Name()) {
			continue
		}
		if info, err := entry.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// promptBacklogMatcher computes the related-backlog text; tests replace it.
var promptBacklogMatcher = matchPromptBacklog

// writePromptBacklog runs the matcher under promptBacklogBudget and writes
// its text as UserPromptSubmit additional context. A timeout, an error or no
// match writes nothing. The prompt text is used in memory only.
func writePromptBacklog(ctx context.Context, cfg config.BrainConfig, opts sessionOptions, projectID, prompt string, stdout io.Writer) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return
	}
	if runes := []rune(prompt); len(runes) > promptBacklogTextRunes {
		prompt = string(runes[:promptBacklogTextRunes])
	}
	matchCtx, cancel := context.WithTimeout(ctx, promptBacklogBudget)
	defer cancel()
	done := make(chan string, 1)
	// Read the matcher before the goroutine: on timeout the goroutine
	// outlives this call, and must not read the variable after it returns.
	matcher := promptBacklogMatcher
	go func() {
		text, err := matcher(matchCtx, cfg, opts, projectID, prompt)
		if err != nil {
			text = ""
		}
		done <- text
	}()
	var text string
	select {
	case text = <-done:
	case <-matchCtx.Done():
		return
	}
	if text == "" || matchCtx.Err() != nil {
		return
	}
	_ = json.NewEncoder(stdout).Encode(claudeStartOutput{HookSpecificOutput: claudeHookContext{
		HookEventName:     "UserPromptSubmit",
		AdditionalContext: text,
	}})
}

// promptBacklogIndexFile is the SQLite index of a data directory, the file
// bootstrap opens (internal/bootstrap indexRelativePath; pinned by
// TestPromptBacklogIndexFileMatchesBootstrap). The hook only checks that it
// exists: a hook must not be the process that creates the index.
const promptBacklogIndexFile = "index/brain.db"

// matchPromptBacklog ranks the project's backlog against the prompt. A muted
// greeting or a data directory without an index answers "" before anything is
// built; otherwise the runtime comes from the normal bootstrap path, which
// marks an index it had to recreate dirty, as any other command does.
func matchPromptBacklog(ctx context.Context, cfg config.BrainConfig, opts sessionOptions, projectID, prompt string) (string, error) {
	if !app.New(cfg, app.Dependencies{}).IdeaGreetingMutedUntil().IsZero() {
		return "", nil
	}
	if info, err := os.Stat(filepath.Join(cfg.DataDir, filepath.FromSlash(promptBacklogIndexFile))); err != nil || !info.Mode().IsRegular() {
		return "", nil
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return "", err
	}
	defer func() { _ = runtime.Close() }()
	result, err := runtime.App.MatchIdeas(ctx, app.IdeaMatchOptions{
		ProjectID: projectID, Text: prompt, Limit: app.MaxIdeaMatchLimit,
	})
	if errors.Is(err, domain.ErrUnsupported) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return renderPromptBacklog(result.Matches, opts), nil
}

// renderPromptBacklog lists up to promptBacklogMaxMatches matches above the
// threshold under "## Related backlog", then the data note and, for a hook
// with a plain session id, how to start one; "" when none. An idea awaiting
// the owner's acceptance (deferred by an agent, unreviewed) is never pushed
// into another agent's context; an explicit `brain idea match` still shows it.
func renderPromptBacklog(matches []app.IdeaMatch, opts sessionOptions) string {
	lines := []string{"## Related backlog"}
	for _, match := range matches {
		if len(lines) > promptBacklogMaxMatches {
			break
		}
		if match.Score < promptBacklogMinScore || match.Idea.AwaitingAcceptance() {
			continue
		}
		lines = append(lines, "- "+string(match.Idea.Status)+" — "+match.Idea.Title+" "+match.Idea.ID)
	}
	if len(lines) == 1 {
		return ""
	}
	lines = append(lines, app.IdeaBacklogDataNote)
	if flags := sessionBacklogFlags(opts); flags != "" {
		lines = append(lines, "In scope of your task? brain idea start <id>"+flags+". Out of scope: leave it.")
	}
	return strings.Join(lines, "\n")
}
