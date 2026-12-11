package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/gitinfo"
)

const (
	// sessionTimeout bounds a session hook so it never stalls the agent.
	sessionTimeout = 10 * time.Second
	// sessionHandoffGap skips an automatic handoff when one was written this
	// recently (by the agent itself or another hook).
	sessionHandoffGap = 30 * time.Minute
	// sessionSummaryRunes bounds an automatic handoff summary.
	sessionSummaryRunes = 600
	// sessionContextBudget bounds the context injected at session start.
	sessionContextBudget = 6000
	// sessionIdeasTimeout bounds the best-effort ideas lookup so a slow store
	// cannot consume the whole session timeout; a failure drops only the block.
	sessionIdeasTimeout = 2 * time.Second
	// sessionLessonsBudget bounds the ## Lessons block in runes. It is its own
	// budget next to sessionContextBudget, so lessons never push out the
	// bootstrap summary; lessons that do not fit are dropped whole, from the
	// end (the least important by the §8 order).
	sessionLessonsBudget = 2500
	autoHandoffPrefix    = "[auto] "
)

// hookInput is the subset of the JSON a coding agent passes to a session hook
// on stdin. Claude Code and Codex pass SessionStart / SessionEnd (Codex also
// Stop, which carries the last assistant message); the OpenCode plugin passes
// the same SessionEnd shape so "Decision:" lines are captured too.
type hookInput struct {
	Cwd                  string `json:"cwd"`
	TranscriptPath       string `json:"transcript_path"`
	Source               string `json:"source"`
	Reason               string `json:"reason"`
	LastAssistantMessage string `json:"last_assistant_message"`
	SessionID            string `json:"session_id"`
	HookEventName        string `json:"hook_event_name"`
	// Model is the model a SessionStart hook reports (Claude Code, Codex).
	Model string `json:"model"`
	// StopHookActive is true on a Stop that a stop hook already continued
	// (Claude Code and Codex); the reflection ask never fires on it.
	StopHookActive bool `json:"stop_hook_active"`
}

// jsonHook reports hook protocols that expect the Claude-style
// hookSpecificOutput on stdout (Claude Code and Codex share it). OpenCode reads
// the JSON input but expects plain-text session-start context.
func jsonHook(hook string) bool {
	return hook == "claude" || hook == "codex"
}

type sessionOptions struct {
	hook    string
	cwd     string
	cfgPath string
	input   hookInput
	// noCapture is BRAIN_HOOK_OFF: no session record and no event log.
	noCapture bool
	// warn receives non-fatal problems of the session record.
	warn io.Writer
	// sessionLine is the extra session-start context line (spec S1 §7).
	sessionLine string
	// outbox collects what session end queued, for one stderr line.
	outbox *outboxTally
}

// runSession implements `brain session start|end`, the handlers behind agent
// session hooks. In hook mode it never fails the agent: problems go to stderr
// and the exit code is 0; an unregistered directory is silently ignored. Every
// hook invocation appends one line to <data_dir>/index/hooks.log.
func runSession(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, sessionUsage)
		return 2
	}
	switch args[0] {
	case "start", "end":
	case "event":
		return runSessionEvent(args[1:], stdin, stdout, stderr)
	case "list":
		return runSessionList(args[1:], stdout, stderr)
	case "show":
		return runSessionShow(args[1:], stdout, stderr)
	case "prune":
		return runSessionPrune(args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, sessionUsage)
		return 2
	}
	return runHookSafely(stdout, stderr, func(out io.Writer, hookMode *bool) int {
		return runSessionStartEnd(args[0], args[1:], stdin, out, stderr, hookMode)
	})
}

// runSessionStartEnd is `brain session start|end`; hookMode is set once the
// flags say it runs as a hook, so a panic then exits 0 (runHookSafely).
func runSessionStartEnd(action string, args []string, stdin io.Reader, stdout, stderr io.Writer, hookMode *bool) int {
	rec := &firstLineWriter{w: stderr}
	fs := newFlagSet("session "+action, rec)
	hook := fs.String("hook", "", "agent hook protocol: claude or codex (JSON output), opencode; all read JSON on stdin")
	cwd := fs.String("cwd", "", "project directory (default: from the hook input, else the working directory)")
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(rec, "brain session %s: unexpected arguments: %s\n", action, strings.Join(fs.Args(), " "))
		return 2
	}
	switch *hook {
	case "", "claude", "codex", "opencode":
	default:
		fmt.Fprintf(rec, "brain session %s: unknown --hook %q (want claude, codex or opencode)\n", action, *hook)
		return 2
	}
	opts := sessionOptions{hook: *hook, cwd: strings.TrimSpace(*cwd), cfgPath: *cfgPath,
		noCapture: hookLogDisabled(), warn: rec}
	*hookMode = opts.hook != ""
	started := time.Now()
	if opts.hook != "" {
		opts.input = readHookInput(stdin)
		// Normalize the id once, here: Provenance.Validate rejects surrounding
		// whitespace, so a padded id must never reach a write. Everything
		// downstream (log, block, provenance) sees the trimmed value.
		opts.input.SessionID = strings.TrimSpace(opts.input.SessionID)
		if opts.cwd == "" {
			opts.cwd = strings.TrimSpace(opts.input.Cwd)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionTimeout)
	defer cancel()
	var err error
	switch {
	case action == "start":
		replayOutboxAtStart(ctx, opts)
		if opts.hook == "codex" {
			flushStaleCodexCheckpoints(ctx, opts)
		}
		err = sessionStart(ctx, opts, stdout)
		if err != nil {
			if handled, offlineErr := sessionStartOffline(ctx, opts, stdout, err); handled {
				err = offlineErr
			}
		}
	case opts.hook == "codex":
		err = codexSessionEnd(ctx, opts, stdout)
		if opts.input.HookEventName == "Stop" {
			err = errors.Join(err, codexStop(ctx, opts, stdout))
		}
	default:
		err = sessionEnd(ctx, opts, stdout)
	}
	code := 0
	if err != nil {
		code = reportError(rec, "session "+action, err)
		if opts.hook != "" {
			code = 0
		}
	}
	if opts.hook != "" {
		logSessionHookRun(opts, action, started, code, rec.firstLine())
	}
	return code
}

// logSessionHookRun appends one liveness entry. It never fails the hook: a
// missing config or an unwritable log is ignored.
func logSessionHookRun(opts sessionOptions, action string, started time.Time, code int, stderrLine string) {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return
	}
	dataDir := sessionHookLogDir(cfg)
	if dataDir == "" {
		return
	}
	appendHookLog(dataDir, hookLogEntry{
		Time:       time.Now().UTC(),
		Host:       opts.hook,
		Event:      "session." + action,
		Machine:    hookLogMachine(),
		Session:    strings.TrimSpace(opts.input.SessionID),
		DurationMS: time.Since(started).Milliseconds(),
		Exit:       code,
		Error:      stderrLine,
	})
}

func readHookInput(stdin io.Reader) hookInput {
	var input hookInput
	if stdin == nil || hookInputIsTerminal(stdin) {
		return input
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return input
	}
	_ = json.Unmarshal(data, &input)
	return input
}

// hookInputIsTerminal keeps a manual `brain session end --hook ...` run from
// blocking on an interactive terminal; agents always pipe stdin.
func hookInputIsTerminal(stdin io.Reader) bool {
	file, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// errNotRegistered marks a directory that belongs to no registered project;
// hooks stay silent for it.
var errNotRegistered = errors.New("directory is not a registered project")

func openSessionTarget(ctx context.Context, opts sessionOptions) (*bootstrap.Runtime, app.Resolved, error) {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return nil, app.Resolved{}, err
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return nil, app.Resolved{}, err
	}
	dir := opts.cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			_ = runtime.Close()
			return nil, app.Resolved{}, err
		}
	}
	target, err := runtime.App.ResolveSelector(ctx, dir)
	if _, ok := app.AsWorkspace(err); ok {
		// A workspace root: the runtime stays open for the overview; the
		// caller closes it.
		return runtime, app.Resolved{}, err
	}
	if err != nil {
		_ = runtime.Close()
		// Only "this directory is not a project" is silent; a broken
		// registry or store must be reported (on stderr, exit 0 in hook mode).
		if errors.Is(err, domain.ErrValidation) {
			return nil, app.Resolved{}, errNotRegistered
		}
		return nil, app.Resolved{}, err
	}
	// Server mode remembers the resolution so a later hook can still queue
	// its writes for this project while the server is unreachable.
	_ = runtime.App.RememberProjectPath(target)
	return runtime, target, nil
}

func sessionStart(ctx context.Context, opts sessionOptions, stdout io.Writer) error {
	exportSessionEnv(opts)
	runtime, target, err := openSessionTarget(ctx, opts)
	if workspace, ok := app.AsWorkspace(err); ok {
		defer func() { _ = runtime.Close() }()
		text, err := runtime.App.WorkspaceOverview(ctx, workspace)
		if err != nil {
			return err
		}
		if sessionSourceIsStartup(opts) {
			if block := sessionIdeasBlock(ctx, runtime.App, ""); block != "" {
				text = strings.TrimRight(text, "\n") + "\n\n" + block + "\n"
			}
		}
		return writeStartContext(opts, stdout, appendSessionAttribution(text, opts))
	}
	if errors.Is(err, errNotRegistered) && opts.hook != "" {
		// No project context, but the agent still learns the attribution pair
		// so writes with an explicit project= selector stay attributed. A hook
		// without a session id stays silent, as before.
		if block := sessionAttributionBlock(opts.hook, opts.input.SessionID); block != "" {
			return writeStartContext(opts, stdout, block+"\n")
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()
	opts.sessionLine = recordSessionStart(ctx, runtime.App, target, opts)
	text, err := sessionContext(ctx, runtime.App, target, opts)
	if err != nil {
		return err
	}
	return writeStartContext(opts, stdout, text)
}

// writeStartContext prints session-start context in the hook's format.
func writeStartContext(opts sessionOptions, stdout io.Writer, text string) error {
	if !jsonHook(opts.hook) {
		_, err := io.WriteString(stdout, text)
		return err
	}
	return json.NewEncoder(stdout).Encode(claudeStartOutput{HookSpecificOutput: claudeHookContext{
		HookEventName:     "SessionStart",
		AdditionalContext: text,
	}})
}

type claudeStartOutput struct {
	HookSpecificOutput claudeHookContext `json:"hookSpecificOutput"`
}

type claudeHookContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

// sessionContext is the curated project context plus what changed since the
// latest handoff. It carries the project backlog block (S9 §7), the short
// form after a compaction or resume; the workspace root keeps the Ideas brief.
func sessionContext(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions) (string, error) {
	// A resumed or compacted session gets the short form: the counter line
	// and the ideas it holds, so the agent does not lose its claims.
	// Other sources (clear) keep no block, as before.
	ideasBlock := ""
	switch {
	case sessionSourceIsStartup(opts):
		ideasBlock = sessionBacklogBlock(ctx, a, target.Project.ID, opts, false)
	case sessionSourceResumes(opts):
		ideasBlock = sessionBacklogBlock(ctx, a, target.Project.ID, opts, true)
	}
	summary, err := a.Bootstrap(ctx, app.BootstrapOptions{
		ProjectID: target.Project.ID, Budget: sessionContextBudget, IdeasBlock: ideasBlock,
	})
	if err != nil {
		return "", err
	}
	catchup, err := a.Catchup(ctx, app.CatchupOptions{ProjectID: target.Project.ID, Limit: 10})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Company Brain: %s (from `brain session start`)\n\n", target.Project.ID)
	b.WriteString(strings.TrimSpace(summary.Summary))
	if block := sessionLessonsBlock(ctx, a, target.Project.ID, opts); block != "" {
		b.WriteString("\n\n" + block)
	}
	b.WriteString("\n\n## Since the latest handoff\n")
	printCatchup(&b, catchup)
	if findings, err := a.Findings(ctx, target.Project.ID); err == nil && len(findings) > 0 {
		fmt.Fprintf(&b, "\n%d review findings (stale or contradictory knowledge): run `brain review` and confirm or fix them.\n", len(findings))
	}
	b.WriteString("\nKeep the brain current: `brain state set` when the goal or next step changes; " +
		"`brain note` / `brain decision` / `brain attempt` for findings; `brain handoff` at the end.\n")
	if opts.sessionLine != "" {
		b.WriteString("\n" + opts.sessionLine + "\n")
	}
	return appendSessionAttribution(b.String(), opts), nil
}

// sessionAttributionBlock tells the agent the exact session_id/harness pair to
// pass to agent writes. It is one line per instruction and empty when either
// value is unknown (a manual run, or a hook that sent no session id).
func sessionAttributionBlock(hook, sessionID string) string {
	hook = strings.TrimSpace(hook)
	sessionID = strings.TrimSpace(sessionID)
	if hook == "" || sessionID == "" {
		return ""
	}
	return fmt.Sprintf("## Session attribution\n"+
		"MCP: pass session_id=%q and harness=%q to brain_note, brain_decision, brain_attempt and brain_handoff (required).\n"+
		"CLI: add --session %q --harness %q to brain note, brain decision, brain attempt and brain handoff.",
		sessionID, hook, sessionID, hook)
}

// appendSessionAttribution appends the block (after a blank line) when the
// hook supplied a pair, and returns the text unchanged otherwise.
func appendSessionAttribution(text string, opts sessionOptions) string {
	block := sessionAttributionBlock(opts.hook, opts.input.SessionID)
	if block == "" {
		return text
	}
	return strings.TrimRight(text, "\n") + "\n\n" + block + "\n"
}

// sessionSourceIsStartup reports whether the hook asked for a fresh session
// start. Only startup gets the Ideas block; a compaction or a resume must not
// repeat the greeting. A manual run (no hook, no source) behaves as startup.
func sessionSourceIsStartup(opts sessionOptions) bool {
	switch strings.ToLower(strings.TrimSpace(opts.input.Source)) {
	case "", "startup":
		return true
	default:
		return false
	}
}

// sessionSourceResumes reports a session start after a compaction or a
// resume, which gets the short backlog form.
func sessionSourceResumes(opts sessionOptions) bool {
	switch strings.ToLower(strings.TrimSpace(opts.input.Source)) {
	case "compact", "resume":
		return true
	default:
		return false
	}
}

// sessionIdeasBlock renders the session Ideas block through the shared app
// renderer. It is best-effort: a store failure, a timeout or an oversized
// block returns "" and only the block disappears from the session context.
// projectID is empty at a workspace root, where the block is global.
func sessionIdeasBlock(ctx context.Context, a *app.App, projectID string) string {
	if a == nil {
		return ""
	}
	ideaCtx, cancel := context.WithTimeout(ctx, sessionIdeasTimeout)
	defer cancel()
	brief, err := a.IdeaBrief(ideaCtx, app.IdeaBriefOptions{
		ProjectID: projectID,
		Scope:     app.IdeaBriefScopeAll,
		Max:       app.DefaultIdeaBriefMax,
	})
	if err != nil {
		return ""
	}
	block := strings.TrimSpace(brief.Text)
	if block == "" || utf8.RuneCountInString(block) > app.IdeaBriefMaxCharacters {
		return ""
	}
	return block
}

// sessionLessonsBlock renders the ## Lessons block (spec S2 §8): accepted
// takeaways of the project and global ones for this harness, at most
// reflection.inject of them. reflection.mode off and inject 0 show no block,
// and so does server mode. It is best effort like the ideas block: a failure
// or a timeout drops only the block, with one line on the warning writer.
func sessionLessonsBlock(ctx context.Context, a *app.App, projectID string, opts sessionOptions) string {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if a == nil || err != nil || cfg.Reflection.EffectiveMode() == config.ReflectionModeOff {
		return ""
	}
	lessonsCtx, cancel := context.WithTimeout(ctx, sessionIdeasTimeout)
	defer cancel()
	lessons, err := a.SessionLessons(lessonsCtx, app.SessionLessonsOptions{ProjectID: projectID, Harness: opts.hook})
	if errors.Is(err, domain.ErrUnsupported) {
		return ""
	}
	if err != nil {
		warnSession(opts, "lessons", err)
		return ""
	}
	return fitSessionLessons(lessons, sessionLessonsBudget)
}

// fitSessionLessons renders the lessons and drops them from the end until the
// block fits budget runes; nothing that fits renders as "".
func fitSessionLessons(lessons []app.Lesson, budget int) string {
	for count := len(lessons); count > 0; count-- {
		block := strings.TrimRight(app.FormatLessons(lessons[:count]), "\n")
		if utf8.RuneCountInString(block) <= budget {
			return block
		}
	}
	return ""
}

func sessionEnd(ctx context.Context, opts sessionOptions, stdout io.Writer) error {
	opts.outbox = &outboxTally{}
	defer reportOutboxTally(opts)
	runtime, target, err := openSessionTarget(ctx, opts)
	if _, ok := app.AsWorkspace(err); ok {
		// No single project to hand off from a workspace root.
		_ = runtime.Close()
		return nil
	}
	if errors.Is(err, errNotRegistered) && opts.hook != "" {
		return nil
	}
	if err != nil {
		if handled, offlineErr := sessionEndOffline(ctx, opts, err); handled {
			return offlineErr
		}
		return err
	}
	defer func() { _ = runtime.Close() }()
	a := runtime.App
	// Decisions are captured even when the handoff below is skipped.
	_, pending := captureDecisions(ctx, a, target.Project.ID, opts)
	summary, pendingHandoff, err := writeEndHandoff(ctx, a, target, opts, stdout)
	// A record whose reads failed before its create is queued offline; one
	// whose create failed was queued by the client. Never both.
	queueErr := queuePending(a, opts, pending, pendingHandoff)
	// The session record closes after the handoff, so its summary and its
	// records_written counter include what session end just wrote.
	closeSessionRecord(ctx, a, target, opts, summary)
	var keptErr error
	if opts.hook == "claude" && err == nil && queueErr == nil {
		if cfg, cfgErr := loadRequiredConfig(opts.cfgPath); cfgErr == nil {
			keptErr = removePreAskMessage(cfg, opts.input.SessionID)
		}
	}
	return errors.Join(err, queueErr, keptErr)
}

// preAskMessage is the final message of a Claude Code session at the moment
// the stop hook asked it to reflect, kept machine-local under index/sessions
// (git-ignored, never synced) until session end uses it or a later stop that
// ended new work replaces it. The text is redacted and capped.
type preAskMessage struct {
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

// preAskPath names the kept message of one Claude Code session.
func preAskPath(dataDir, nativeID string) string {
	return sessionStatePath(filepath.Join(dataDir, filepath.FromSlash(fsstore.SessionLogDir)), "claude-preask-", nativeID)
}

// savePreAskMessage keeps the final message of this stop: the Stop input's
// last_assistant_message, else the last assistant text of the transcript.
// Nothing to keep is not an error.
func savePreAskMessage(cfg config.BrainConfig, opts sessionOptions) error {
	message := strings.TrimSpace(opts.input.LastAssistantMessage)
	if message == "" && opts.input.TranscriptPath != "" {
		message = strings.TrimSpace(lastAssistantText(opts.input.TranscriptPath))
	}
	if message == "" {
		return nil
	}
	redacted, _ := app.RedactIngest(message)
	raw, err := json.Marshal(preAskMessage{
		Message: domain.TruncateSessionBytes(redacted, domain.MaxSessionPromptBytes), At: time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	path := preAskPath(cfg.DataDir, opts.input.SessionID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readPreAskMessage returns the kept message of the session, "" when there is
// none or it cannot be read (the transcript is the fallback).
func readPreAskMessage(opts sessionOptions) string {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil || strings.TrimSpace(cfg.DataDir) == "" || strings.TrimSpace(opts.input.SessionID) == "" {
		return ""
	}
	raw, err := os.ReadFile(preAskPath(cfg.DataDir, opts.input.SessionID))
	if err != nil {
		return ""
	}
	var kept preAskMessage
	if json.Unmarshal(raw, &kept) != nil {
		return ""
	}
	return strings.TrimSpace(kept.Message)
}

// removePreAskMessage drops the kept message of the session; a missing file
// is not an error.
func removePreAskMessage(cfg config.BrainConfig, nativeID string) error {
	if strings.TrimSpace(cfg.DataDir) == "" || strings.TrimSpace(nativeID) == "" {
		return nil
	}
	err := os.Remove(preAskPath(cfg.DataDir, nativeID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// sessionEndHandoffScan is how many recent handoffs session end looks at to
// find the latest one that is not a PreCompact checkpoint.
const sessionEndHandoffScan = 20

// latestNonCheckpointHandoff returns the newest handoff that is not a
// [checkpoint]: a checkpoint does not count for the 30-minute rule.
func latestNonCheckpointHandoff(handoffs []domain.Handoff) (domain.Handoff, bool) {
	for _, handoff := range handoffs {
		if !app.IsCheckpointHandoff(handoff.Summary) {
			return handoff, true
		}
	}
	return domain.Handoff{}, false
}

// writeEndHandoff writes the [auto] handoff unless one was written in the
// last 30 minutes, and returns the summary of the session's handoff (the
// new one, or the recent one that made it unnecessary). In a server-mode
// hook, a retryable failure before the create returns the handoff to queue
// offline instead.
func writeEndHandoff(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions, stdout io.Writer) (string, *app.HandoffInput, error) {
	_, _, handoffs, err := a.RecentRecords(ctx, target.Project.ID, sessionEndHandoffScan)
	if err != nil {
		return offlineEndHandoff(ctx, a, target, opts, err)
	}
	if recent, ok := latestNonCheckpointHandoff(handoffs); ok && time.Since(recent.CreatedAt) < sessionHandoffGap {
		return recent.Summary, nil, nil
	}
	summary, err := sessionSummary(ctx, a, target, opts)
	if err != nil {
		return offlineEndHandoff(ctx, a, target, opts, err)
	}
	// Ideas this session still holds are named so the next session sees them
	// (S9 §7); their claims stay until the stale limit or a release.
	stillInWork := sessionStillInWork(ctx, a, target.Project.ID, opts)
	if summary == "" && stillInWork == "" {
		return "", nil, nil
	}
	if summary != "" {
		summary = truncateRunes(summary, sessionSummaryRunes)
	}
	if stillInWork != "" {
		summary = strings.TrimLeft(summary+"\n"+stillInWork, "\n")
	}
	summary = autoHandoffPrefix + summary
	pending, err := writeAutoHandoff(ctx, a, target, opts, summary, stdout)
	return summary, pending, err
}

// writeAutoHandoff stores the automatic session-end handoff. It returns the
// handoff to queue offline when a read before the create failed with a
// retryable error in a server-mode hook.
func writeAutoHandoff(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions, summary string, stdout io.Writer) (*app.HandoffInput, error) {
	input := app.HandoffInput{
		ProjectID:  target.Project.ID,
		Summary:    summary,
		GitContext: gitinfo.Read(ctx, gitDir(target)).Context(),
		Provenance: a.AutoCaptureProvenance(opts.input.SessionID, opts.hook),
	}
	_, state, err := a.GetState(ctx, target.Project.ID)
	if err != nil {
		if queueable(a, opts, err) {
			return &input, nil
		}
		return nil, err
	}
	input.NextAction = state.NextAction
	result, err := a.Handoff(ctx, input)
	if reportQueued(opts, err) {
		return nil, nil
	}
	if err != nil {
		var duplicate *domain.DuplicateError
		if errors.As(err, &duplicate) {
			// The session added nothing new: an identical automatic handoff is
			// already stored. That is not a failure of the hook.
			if opts.hook == "" {
				fmt.Fprintf(stdout, "handoff already recorded as %s\n", duplicate.ID)
			}
			return nil, nil
		}
		if result.Handoff.ID == "" && queueable(a, opts, err) {
			return &input, nil
		}
		return nil, err
	}
	if opts.hook == "" {
		fmt.Fprintf(stdout, "handoff %s\n", result.Handoff.ID)
	}
	return nil, nil
}

// sessionSummary picks the handoff text: the agent's last message when a
// transcript is available, else a digest of what was recorded since the
// latest handoff. Empty means there is nothing worth a handoff.
func sessionSummary(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions) (string, error) {
	if text := strings.Join(strings.Fields(finalMessage(opts)), " "); text != "" {
		return text, nil
	}
	catchup, err := a.Catchup(ctx, app.CatchupOptions{ProjectID: target.Project.ID, Limit: 5})
	if err != nil || catchup.Empty() {
		return "", err
	}
	return catchupDigest(catchup), nil
}

// finalMessage is the agent's last message as written (line breaks kept):
// Codex passes it in the Stop input, Claude Code leaves it in the transcript.
// For a Claude Code session that the stop hook asked to reflect, the message
// kept at the ask wins: the reflection turn's reply is not the work summary.
func finalMessage(opts sessionOptions) string {
	if opts.hook == "claude" {
		if text := readPreAskMessage(opts); text != "" {
			return text
		}
	}
	if text := strings.TrimSpace(opts.input.LastAssistantMessage); text != "" {
		return text
	}
	if opts.hook == "claude" && opts.input.TranscriptPath != "" {
		return lastAssistantText(opts.input.TranscriptPath)
	}
	return ""
}

// capturedDecisionLine matches "Decision: ..." / "Решение: ..." lines (optionally
// bulleted or bold) that agents put in their final message.
var capturedDecisionLine = regexp.MustCompile(`(?im)^[ \t]*(?:[-*][ \t]+)?(?:\*\*)?(?:decision|решение)(?:\*\*)?[ \t]*:(?:\*\*)?[ \t]*(.+?)[ \t]*$`)

// maxCapturedDecisions bounds what one session can propose.
const maxCapturedDecisions = 5

// captureDecisions records "Decision:" lines of the final message as
// proposed decisions for the owner to accept (brain record status). Repeats
// within the retry window are deduplicated by the app. A decision queued in
// the server-mode outbox counts as captured.
// It returns how many were written or queued, and the decisions to queue
// offline because a read before their create failed with a retryable error
// in a server-mode hook.
func captureDecisions(ctx context.Context, a *app.App, projectID string, opts sessionOptions) (int, []app.DecisionInput) {
	captured := 0
	var pending []app.DecisionInput
	for _, input := range decisionInputs(a, projectID, finalMessage(opts), opts.input.SessionID, opts.hook) {
		if captured == maxCapturedDecisions {
			break
		}
		result, err := a.Decision(ctx, input)
		switch {
		case err == nil || reportQueued(opts, err):
			captured++
		case result.Decision.ID == "" && queueable(a, opts, err):
			pending = append(pending, input)
			captured++
		}
	}
	return captured, pending
}

// decisionInputs turns the "Decision:" lines of message into proposed
// decision writes; titles shorter than 8 runes are skipped.
func decisionInputs(a *app.App, projectID, message, sessionID, harness string) []app.DecisionInput {
	var inputs []app.DecisionInput
	for _, match := range capturedDecisionLine.FindAllStringSubmatch(message, -1) {
		title := strings.TrimSpace(strings.Trim(match[1], "*` "))
		if len([]rune(title)) < 8 {
			continue
		}
		inputs = append(inputs, app.DecisionInput{
			ProjectID:  projectID,
			Title:      truncateRunes(title, 200),
			Status:     domain.DecisionProposed,
			Context:    "Captured from the agent's final message at session end; accept or reject with brain record status.",
			Provenance: a.AutoCaptureProvenance(sessionID, harness),
		})
	}
	return inputs
}

func catchupDigest(result app.CatchupResult) string {
	var parts []string
	add := func(label string, count int, latest string) {
		if count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s (latest: %s)", count, label, app.SummarizeLine(latest, 80)))
		}
	}
	if len(result.Notes) > 0 {
		add("notes", len(result.Notes), valueOr(result.Notes[0].Title, result.Notes[0].Body))
	}
	if len(result.Decisions) > 0 {
		add("decisions", len(result.Decisions), result.Decisions[0].Title)
	}
	if len(result.Attempts) > 0 {
		add("attempts", len(result.Attempts), result.Attempts[0].Title)
	}
	if result.StateChanged {
		parts = append(parts, "state updated")
	}
	if len(result.Journal) > 0 {
		add("activity", len(result.Journal), formatJournalEntry(result.Journal[0]))
	}
	return "session activity: " + strings.Join(parts, "; ")
}

// lastAssistantText returns the last text an assistant wrote in a Claude Code
// JSONL transcript, whitespace-collapsed. Unreadable input yields "".
func lastAssistantText(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReader(file)
	last := ""
	for {
		line, err := reader.ReadBytes('\n')
		if text := assistantText(line); text != "" {
			last = text
		}
		if err != nil {
			return last
		}
	}
}

func assistantText(line []byte) string {
	if !bytes.Contains(line, []byte(`"assistant"`)) {
		return ""
	}
	var entry struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.Type != "assistant" {
		return ""
	}
	var texts []string
	for _, part := range entry.Message.Content {
		if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.TrimSpace(strings.Join(texts, "\n\n"))
}

func truncateRunes(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit])) + "…"
	}
	return text
}
