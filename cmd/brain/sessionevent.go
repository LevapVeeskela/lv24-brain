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
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
)

const sessionUsage = "usage: brain session start|end [--hook claude|codex|opencode] [--cwd <dir>]\n" +
	"       brain session event --hook claude|codex|opencode [--event <name>] [--cwd <dir>]\n" +
	"       brain session list [--project <id>] [--harness <name>] [--machine <id>] [--since <when>] [--status <status>] [--limit <n>] [--json]\n" +
	"       brain session show <id> [--project <id>] [--events] [--limit <n>] [--json]\n" +
	"       brain session prune [--json]"

const (
	// sessionEventStdinCap bounds the hook JSON that is decoded. It is the
	// prompt cap plus the 8 KiB redaction slack of app.SessionEvents, so a
	// prompt is either decoded whole (and redacted whole) or, when the input
	// is cut inside it, not stored at all: a secret can never straddle a cut.
	// Fields after the cut (a large tool_response) are lost; fields before it
	// are kept.
	sessionEventStdinCap = domain.MaxSessionPromptBytes + 8<<10
	// sessionEventDrainCap bounds how much of an oversized input is read
	// and discarded, so the harness never sees a broken pipe.
	sessionEventDrainCap = 32 << 20
)

// sessionHarnessAdapter maps the hook event names of one harness to the
// seven internal session events (spec S1 §6.1). A harness without an event
// simply never produces it; an unlisted name is ignored.
type sessionHarnessAdapter struct {
	events map[string]domain.SessionEventKind
}

// sessionAdapters is the per-harness adapter table. Sources, checked
// 2026-12-06:
//
//   - claude: Claude Code hooks reference, https://code.claude.com/docs/en/hooks
//     (common fields session_id, transcript_path, cwd, hook_event_name;
//     SessionStart source and model; UserPromptSubmit prompt; PostToolUse
//     tool_name, tool_input, tool_response, duration_ms; PostToolUseFailure
//     error, is_interrupt, duration_ms; PreCompact trigger; Stop and
//     SubagentStop last_assistant_message; SessionEnd reason).
//   - codex: Codex hooks, https://developers.openai.com/codex/hooks (now
//     served at https://learn.chatgpt.com/docs/hooks): the same common
//     fields plus model; UserPromptSubmit prompt; PostToolUse tool_name,
//     tool_input, tool_response (no success flag, no duration); PreCompact
//     trigger; SubagentStop; Stop last_assistant_message; SessionEnd reason.
//   - opencode: OpenCode has no stdin hook protocol. The brain plugin
//     (integrations/opencode/brain-handoff.js) composes the JSON itself and
//     labels start and end SessionStart and SessionEnd; session.idle,
//     session.deleted and global.disposed are the event types its header
//     documents. The plugin documentation
//     (https://opencode.ai/docs/build/plugins/server/) does not publish the
//     V1 event payloads, so prompt, tool and compaction stay unmapped: the
//     plugin passes --event prompt|tool|compact explicitly.
var sessionAdapters = map[string]sessionHarnessAdapter{
	"claude": {events: map[string]domain.SessionEventKind{
		"SessionStart":       domain.SessionEventStart,
		"UserPromptSubmit":   domain.SessionEventPrompt,
		"PostToolUse":        domain.SessionEventTool,
		"PostToolUseFailure": domain.SessionEventTool,
		"PreCompact":         domain.SessionEventCompact,
		"SubagentStop":       domain.SessionEventSubagentStop,
		"Stop":               domain.SessionEventStop,
		"SessionEnd":         domain.SessionEventEnd,
	}},
	"codex": {events: map[string]domain.SessionEventKind{
		"SessionStart":     domain.SessionEventStart,
		"UserPromptSubmit": domain.SessionEventPrompt,
		"PostToolUse":      domain.SessionEventTool,
		"PreCompact":       domain.SessionEventCompact,
		"SubagentStop":     domain.SessionEventSubagentStop,
		"Stop":             domain.SessionEventStop,
		"SessionEnd":       domain.SessionEventEnd,
	}},
	"opencode": {events: map[string]domain.SessionEventKind{
		"SessionStart":    domain.SessionEventStart,
		"SessionEnd":      domain.SessionEventEnd,
		"session.idle":    domain.SessionEventStop,
		"session.deleted": domain.SessionEventEnd,
		"global.disposed": domain.SessionEventEnd,
	}},
}

// resolveSessionEvent picks the internal event: --event wins (a harness
// event name or an internal name), else the hook's hook_event_name through
// the adapter table.
func resolveSessionEvent(harness, flagEvent, hookEvent string) (domain.SessionEventKind, bool) {
	adapter := sessionAdapters[harness]
	if name := strings.TrimSpace(flagEvent); name != "" {
		if kind, ok := adapter.events[name]; ok {
			return kind, true
		}
		kind := domain.SessionEventKind(name)
		return kind, kind.Valid()
	}
	kind, ok := adapter.events[strings.TrimSpace(hookEvent)]
	return kind, ok
}

// sessionEventInput is the union of the hook payload fields the adapters
// read. Unknown fields are ignored.
type sessionEventInput struct {
	hookInput
	Prompt     string
	PromptSeen bool
	ToolName   string
	Target     string
	// OK is the tool result: true for a structured success response,
	// false for a failure event or an error string, nil when unknown.
	OK         *bool
	Output     string
	DurationMS int64
	Trigger    string
}

// readSessionEventInput decodes the hook JSON key by key from at most
// sessionEventStdinCap bytes, keeping every field read before a cut or a
// malformed value, then drains the rest of stdin.
func readSessionEventInput(stdin io.Reader) sessionEventInput {
	var in sessionEventInput
	if stdin == nil || hookInputIsTerminal(stdin) {
		return in
	}
	decoder := json.NewDecoder(io.LimitReader(stdin, sessionEventStdinCap))
	if token, err := decoder.Token(); err == nil && token == json.Delim('{') {
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				break
			}
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				break
			}
			name, _ := key.(string)
			in.set(name, raw)
		}
	}
	_, _ = io.CopyN(io.Discard, stdin, sessionEventDrainCap)
	return in
}

func (in *sessionEventInput) set(name string, raw json.RawMessage) {
	switch name {
	case "session_id":
		in.SessionID = strings.TrimSpace(rawString(raw))
	case "cwd":
		in.Cwd = rawString(raw)
	case "transcript_path":
		in.TranscriptPath = rawString(raw)
	case "source":
		in.Source = rawString(raw)
	case "reason":
		in.Reason = rawString(raw)
	case "last_assistant_message":
		in.LastAssistantMessage = rawString(raw)
	case "hook_event_name":
		in.HookEventName = rawString(raw)
	case "model":
		in.Model = rawString(raw)
	case "prompt":
		in.Prompt, in.PromptSeen = rawString(raw), true
	case "tool_name":
		in.ToolName = rawString(raw)
	case "tool_input":
		in.Target = toolTarget(raw)
	case "tool_response":
		in.setToolResponse(raw)
	case "error":
		if text := rawString(raw); text != "" {
			failed := false
			in.OK, in.Output = &failed, text
		}
	case "duration_ms":
		var ms float64
		if json.Unmarshal(raw, &ms) == nil && ms >= 0 && ms < 1e12 {
			in.DurationMS = int64(ms)
		}
	case "trigger":
		in.Trigger = rawString(raw)
	}
}

// setToolResponse reads the result of a tool: Claude Code passes an object
// on success and the error text as a string on failure.
func (in *sessionEventInput) setToolResponse(raw json.RawMessage) {
	if in.OK != nil {
		return
	}
	switch trimmed := bytes.TrimSpace(raw); {
	case len(trimmed) > 0 && trimmed[0] == '{':
		ok := true
		in.OK = &ok
	case len(trimmed) > 0 && trimmed[0] == '"':
		failed := false
		in.OK, in.Output = &failed, rawString(raw)
	}
}

func rawString(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

// toolTargetKeys are the tool_input keys that name what a tool acted on, in
// order of preference.
var toolTargetKeys = []string{"command", "file_path", "notebook_path", "path", "url", "pattern"}

// toolTarget extracts the command line or path from tool_input. A command
// given as an argument list is joined with spaces.
func toolTarget(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range toolTargetKeys {
		value, ok := fields[key]
		if !ok {
			continue
		}
		if text := rawString(value); text != "" {
			return text
		}
		var parts []string
		if json.Unmarshal(value, &parts) == nil && len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return ""
}

// sessionEvent is the domain event of a prompt, tool or sub-agent hook.
func (in sessionEventInput) sessionEvent(kind domain.SessionEventKind) domain.SessionEvent {
	event := domain.SessionEvent{Kind: kind}
	switch kind {
	case domain.SessionEventPrompt:
		event.Text = in.Prompt
	case domain.SessionEventTool:
		event.Tool = strings.TrimSpace(in.ToolName)
		if event.Tool == "" {
			event.Tool = "unknown"
		}
		event.Target, event.OK, event.Output, event.DurationMS = in.Target, in.OK, in.Output, in.DurationMS
	}
	return event
}

// runSessionEvent implements `brain session event`: one entry point for
// every hook event of a harness. Like start and end it never fails the
// agent: past flag parsing it exits 0 and logs failures to the hook log.
// Only start prints (the session context, as `session start` does).
func runSessionEvent(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	rec := &firstLineWriter{w: stderr}
	fs := newFlagSet("session event", rec)
	hook := fs.String("hook", "", "agent hook protocol: claude, codex or opencode (reads the hook JSON on stdin)")
	eventName := fs.String("event", "", "event name (harness or internal: start, prompt, tool, compact, subagent_stop, stop, end); default: hook_event_name")
	cwd := fs.String("cwd", "", "project directory (default: from the hook input, else the working directory)")
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(rec, "brain session event: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if _, ok := sessionAdapters[*hook]; !ok {
		fmt.Fprintf(rec, "brain session event: unknown --hook %q (want claude, codex or opencode)\n", *hook)
		return 2
	}
	if *eventName != "" {
		if _, ok := resolveSessionEvent(*hook, *eventName, ""); !ok {
			fmt.Fprintf(rec, "brain session event: unknown --event %q\n", *eventName)
			return 2
		}
	}
	started := time.Now()
	input := readSessionEventInput(stdin)
	kind, ok := resolveSessionEvent(*hook, *eventName, input.HookEventName)
	opts := sessionOptions{
		hook: *hook, cwd: strings.TrimSpace(*cwd), cfgPath: *cfgPath, input: input.hookInput,
		noCapture: hookLogDisabled(), warn: rec,
	}
	if opts.cwd == "" {
		opts.cwd = strings.TrimSpace(input.Cwd)
	}
	if !ok {
		// An event this harness adapter does not map: nothing to do.
		logSessionEventFailure(opts, "unmapped", started, errors.New("unmapped hook event"))
		return 0
	}
	switch kind {
	case domain.SessionEventPrompt, domain.SessionEventTool, domain.SessionEventSubagentStop:
		if opts.noCapture {
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), sessionTimeout)
		defer cancel()
		if err := recordFastSessionEvent(ctx, opts, input.sessionEvent(kind)); err != nil {
			logSessionEventFailure(opts, string(kind), started, err)
		}
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionTimeout)
	defer cancel()
	if err := runSlowSessionEvent(ctx, kind, opts, input, stdout); err != nil {
		_ = reportError(rec, "session event", err)
	}
	// start and end keep the hook log names of `session start|end`, which
	// `brain hooks status` reads.
	logSessionHookRun(opts, string(kind), started, 0, rec.firstLine())
	return 0
}

func runSlowSessionEvent(ctx context.Context, kind domain.SessionEventKind, opts sessionOptions,
	input sessionEventInput, stdout io.Writer) error {
	switch kind {
	case domain.SessionEventStart:
		if opts.hook == "codex" {
			flushStaleCodexCheckpoints(ctx, opts)
		}
		return sessionStart(ctx, opts, stdout)
	case domain.SessionEventEnd:
		if opts.hook == "codex" {
			return codexSessionEnd(ctx, opts, stdout)
		}
		return sessionEnd(ctx, opts, stdout)
	case domain.SessionEventStop:
		var errs []error
		if opts.hook == "codex" {
			// Codex Stop carries the last message: keep today's checkpoint
			// that its SessionEnd (or the next start) turns into a handoff.
			stop := opts
			stop.input.HookEventName = "Stop"
			errs = append(errs, codexSessionEnd(ctx, stop, io.Discard))
		}
		if !opts.noCapture {
			errs = append(errs, sessionStop(ctx, opts))
		}
		return errors.Join(errs...)
	case domain.SessionEventCompact:
		if opts.noCapture {
			return nil
		}
		return sessionCompact(ctx, opts, input.Trigger)
	}
	return nil
}

// recordFastSessionEvent is the per-prompt and per-tool path (spec S1
// §6.3): it loads the config, reads the session pointer and appends one
// event. It opens no record store, no index and no git, and builds no App.
// A missing pointer (hooks installed mid-session, an unregistered
// directory, capture turned on mid-session) skips the event; the next stop
// or compaction opens the session lazily.
func recordFastSessionEvent(ctx context.Context, opts sessionOptions, event domain.SessionEvent) error {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return err
	}
	capture := cfg.EffectiveCapture()
	if cfg.Mode == config.ModeServer || strings.TrimSpace(cfg.DataDir) == "" || !capture.Level.RecordsSession() {
		return nil
	}
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" {
		return nil
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	pointer, err := log.ReadSessionPointer(ctx, harness, nativeID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return app.NewSessionEvents(log, nil, capture, nil).Record(ctx, pointer.SessionID, event)
}

// logSessionEventFailure writes one hook log line for a failed fast-path
// event. Successful prompt and tool events are not logged: they fire on
// every turn and tool call. The line carries no prompt or tool text.
func logSessionEventFailure(opts sessionOptions, action string, started time.Time, err error) {
	if opts.noCapture {
		return
	}
	cfg, cfgErr := loadRequiredConfig(opts.cfgPath)
	if cfgErr != nil || strings.TrimSpace(cfg.DataDir) == "" {
		return
	}
	appendHookLog(cfg.DataDir, hookLogEntry{
		Time:       time.Now().UTC(),
		Host:       opts.hook,
		Event:      "session." + action,
		Machine:    hookLogMachine(),
		Session:    strings.TrimSpace(opts.input.SessionID),
		DurationMS: time.Since(started).Milliseconds(),
		Exit:       0,
		Error:      err.Error(),
	})
}

// resolveSessionMachine reads (or creates) machine.json in
// sessionMachineDir, the directory `brain session list|show` reads too.
func resolveSessionMachine(configuredName string) (domain.Machine, error) {
	dir, err := sessionMachineDir()
	if err != nil {
		return domain.Machine{}, err
	}
	return machineid.New(dir).Machine(configuredName)
}

// sessionHooksFor wires the session lifecycle use cases with the
// machine-local event log and pointers of cfg (none in server mode).
func sessionHooksFor(a *app.App, cfg config.BrainConfig) *app.SessionHooks {
	deps := app.SessionHookDeps{Machine: resolveSessionMachine}
	if cfg.Mode != config.ModeServer && strings.TrimSpace(cfg.DataDir) != "" {
		log := fsstore.NewSessionLog(cfg.DataDir)
		deps.Events = app.NewSessionEvents(log, nil, cfg.EffectiveCapture(), nil)
		deps.Pointers = log
	}
	return a.SessionHooks(deps)
}

// sessionRef is the session a hook names, or false when the hook carries no
// session (a manual run, BRAIN_HOOK_OFF, or no session id).
func sessionRef(opts sessionOptions, target app.Resolved) (app.SessionRef, bool) {
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if opts.hook == "" || nativeID == "" || opts.noCapture {
		return app.SessionRef{}, false
	}
	return app.SessionRef{
		Harness: opts.hook, NativeID: nativeID, ProjectID: target.Project.ID,
		GitDir: gitDir(target), Model: opts.input.Model,
	}, true
}

// recordSessionStart opens the session record and returns the extra
// context line of spec S1 §7, or "" when no record was written. Problems
// go to the warning writer and never fail the start hook.
func recordSessionStart(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions) string {
	ref, ok := sessionRef(opts, target)
	if !ok {
		return ""
	}
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return ""
	}
	result, err := sessionHooksFor(a, cfg).Start(ctx, ref)
	warnSession(opts, "session record", err)
	if !result.Recorded {
		return ""
	}
	previous := result.PreviousID
	if previous == "" {
		previous = "none"
	}
	return fmt.Sprintf("Session: %s on machine %s; previous session of this project here: %s.",
		result.Session.ID, result.MachineLabel, previous)
}

// closeSessionRecord closes the session record after session end.
func closeSessionRecord(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions, summary string) {
	ref, ok := sessionRef(opts, target)
	if !ok {
		return
	}
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return
	}
	_, _, err = sessionHooksFor(a, cfg).End(ctx, ref, app.SessionEndInput{
		Reason: sessionEndReason(opts.input.Reason), Summary: summary,
	})
	warnSession(opts, "session record", err)
}

func warnSession(opts sessionOptions, what string, err error) {
	if err == nil || opts.warn == nil {
		return
	}
	fmt.Fprintf(opts.warn, "brain session: %s: %v\n", what, err)
}

// sessionEndReason maps the hook's end reason to the record's: Claude Code
// sends clear, resume, logout, prompt_input_exit or other; Codex sends
// other.
func sessionEndReason(reason string) domain.SessionEndReason {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "exit", "prompt_input_exit":
		return domain.SessionEndExit
	case "clear":
		return domain.SessionEndClear
	case "logout":
		return domain.SessionEndLogout
	case "idle":
		return domain.SessionEndIdle
	case "compact":
		return domain.SessionEndCompact
	default:
		return domain.SessionEndUnknown
	}
}

// openSessionRuntime builds the application and resolves the project of the
// hook's directory. Unlike openSessionTarget it keeps the runtime when the
// directory is not a project: stop and compaction can still find their
// session through the pointer.
func openSessionRuntime(ctx context.Context, opts sessionOptions) (*bootstrap.Runtime, config.BrainConfig, app.Resolved, error) {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return nil, cfg, app.Resolved{}, err
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return nil, cfg, app.Resolved{}, err
	}
	dir := opts.cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return runtime, cfg, app.Resolved{}, nil
		}
	}
	target, err := runtime.App.ResolveSelector(ctx, dir)
	if err != nil {
		return runtime, cfg, app.Resolved{}, nil
	}
	return runtime, cfg, target, nil
}

// sessionStop records a stop and refreshes the session counters.
func sessionStop(ctx context.Context, opts sessionOptions) error {
	if _, ok := sessionRef(opts, app.Resolved{}); !ok {
		return nil
	}
	runtime, cfg, target, err := openSessionRuntime(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()
	ref, _ := sessionRef(opts, target)
	_, _, err = sessionHooksFor(runtime.App, cfg).Stop(ctx, ref)
	return err
}

// sessionCompact records a compaction and writes the [checkpoint] handoff.
func sessionCompact(ctx context.Context, opts sessionOptions, trigger string) error {
	if _, ok := sessionRef(opts, app.Resolved{}); !ok {
		return nil
	}
	runtime, cfg, target, err := openSessionRuntime(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()
	ref, _ := sessionRef(opts, target)
	input := app.SessionCompactInput{Trigger: trigger, LastAssistantText: opts.input.LastAssistantMessage}
	if opts.input.TranscriptPath != "" {
		last, decisions := transcriptDigest(opts.input.TranscriptPath)
		if strings.TrimSpace(input.LastAssistantText) == "" {
			input.LastAssistantText = last
		}
		input.Decisions = decisions
	}
	_, err = sessionHooksFor(runtime.App, cfg).Compact(ctx, ref, input)
	return err
}

// transcriptDigest reads a Claude Code JSONL transcript once and returns the
// last assistant text and every Decision: line the assistant wrote so far.
// Unreadable input yields nothing.
func transcriptDigest(path string) (string, []string) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReader(file)
	last := ""
	var decisions []string
	seen := map[string]bool{}
	for {
		line, err := reader.ReadBytes('\n')
		if text := assistantText(line); text != "" {
			last = text
			for _, match := range capturedDecisionLine.FindAllStringSubmatch(text, -1) {
				title := strings.TrimSpace(strings.Trim(match[1], "*` "))
				if len([]rune(title)) >= 8 && !seen[title] {
					seen[title] = true
					decisions = append(decisions, title)
				}
			}
		}
		if err != nil {
			return last, decisions
		}
	}
}
