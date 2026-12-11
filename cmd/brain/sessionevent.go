package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/machineid"
	"github.com/levapveeskela/lv24-brain/internal/ports"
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
		// Only hook kinds: the marker kinds are written by brain itself and a
		// hook must never be able to forge one.
		kind := domain.SessionEventKind(name)
		return kind, kind.IsHookEvent()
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
	case "stop_hook_active":
		var active bool
		in.StopHookActive = json.Unmarshal(raw, &active) == nil && active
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
	return runHookSafely(stdout, stderr, func(out io.Writer, hookMode *bool) int {
		*hookMode = true
		return runSessionEventHook(args, stdin, out, stderr)
	})
}

// hookPanicRunes bounds the one-line panic diagnostic.
const hookPanicRunes = 200

// runHookSafely runs one hook invocation with its stdout buffered. A panic in
// hook mode writes one diagnostic line to stderr and exits 0 with nothing on
// stdout: Go's own exit code 2 on a panic would read as "block" to a Claude
// Code or Codex Stop hook, which keeps the agent going forever. Outside hook
// mode a panic exits 1. Without a panic the buffered output is written as is.
func runHookSafely(stdout, stderr io.Writer, run func(out io.Writer, hookMode *bool) int) (code int) {
	var out bytes.Buffer
	hookMode := false
	defer func() {
		recovered := recover()
		if recovered == nil {
			_, _ = out.WriteTo(stdout)
			return
		}
		line := truncateRunes(strings.Join(strings.Fields(fmt.Sprint(recovered)), " "), hookPanicRunes)
		fmt.Fprintf(stderr, "brain session: internal error: %s\n", line)
		code = 1
		if hookMode {
			code = 0
		}
	}()
	return run(&out, &hookMode)
}

func runSessionEventHook(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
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
		// The config is loaded once for the gate and the recording.
		cfg, err := loadRequiredConfig(opts.cfgPath)
		if err != nil {
			logSessionEventFailure(opts, string(kind), started, err)
			return 0
		}
		// The first prompt of a session gets the related backlog (S9 §7); the
		// gate reads the prompt counter, so it runs before the event is recorded.
		backlogProject, firstPrompt := "", false
		if kind == domain.SessionEventPrompt {
			backlogProject, firstPrompt = promptBacklogGate(ctx, cfg, opts)
		}
		if err := recordFastSessionEvent(ctx, cfg, opts, input.sessionEvent(kind)); err != nil {
			logSessionEventFailure(opts, string(kind), started, err)
		}
		if firstPrompt {
			writePromptBacklog(ctx, cfg, opts, backlogProject, input.Prompt, stdout)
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
		err := sessionStart(ctx, opts, stdout)
		if err != nil {
			if handled, offlineErr := sessionStartOffline(ctx, opts, stdout, err); handled {
				return offlineErr
			}
		}
		return err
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
			errs = append(errs, sessionStop(ctx, opts, stdout))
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
// §6.3): with the config the caller loaded, it reads the session pointer
// and appends one event. It opens no record store, no index and no git, and builds no App.
// A missing pointer (hooks installed mid-session, an unregistered
// directory, capture turned on mid-session) skips the event; the next stop
// or compaction opens the session lazily.
func recordFastSessionEvent(ctx context.Context, cfg config.BrainConfig, opts sessionOptions, event domain.SessionEvent) error {
	capture := sessionCapture(cfg, opts)
	if !capture.Level.RecordsSession() {
		return nil
	}
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" {
		return nil
	}
	events, pointers, err := fastSessionEventLog(cfg, opts)
	if err != nil || events == nil {
		return err
	}
	pointer, err := pointers.ReadSessionPointer(ctx, harness, nativeID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if cfg.Mode == config.ModeServer {
		if dir, dirErr := sessionMachineDir(); dirErr == nil {
			events = wrapServerSessionEvents(events, dir, harness, nativeID)
		}
	}
	err = app.NewSessionEvents(events, sessionEventNow, capture, nil).Record(ctx, pointer.SessionID, event)
	return reportQueuedEvent(opts, err)
}

// sessionEventNow overrides the event timestamp clock in tests.
var sessionEventNow func() time.Time

type serverSessionMeta struct {
	ProjectID     string              `json:"project_id"`
	SchemaVersion int                 `json:"schema_version"`
	Harness       string              `json:"harness"`
	NativeID      string              `json:"native_id"`
	Machine       string              `json:"machine"`
	MachineID     string              `json:"machine_id"`
	User          string              `json:"user,omitempty"`
	StartedAt     time.Time           `json:"started_at"`
	Git           domain.SessionGit   `json:"git,omitempty"`
	Model         string              `json:"model,omitempty"`
	Capture       domain.CaptureLevel `json:"capture"`
}

func (m serverSessionMeta) toDomain(sessionID string) domain.Session {
	return domain.Session{
		ID:            sessionID,
		ProjectID:     m.ProjectID,
		SchemaVersion: m.SchemaVersion,
		Harness:       m.Harness,
		NativeID:      m.NativeID,
		Machine:       m.Machine,
		MachineID:     m.MachineID,
		User:          m.User,
		StartedAt:     m.StartedAt,
		Git:           m.Git,
		Model:         m.Model,
		Capture:       m.Capture,
	}
}

type serverSessionPointer struct {
	SessionID string             `json:"session_id"`
	ProjectID string             `json:"project_id"`
	LastSeq   int64              `json:"last_seq,omitempty"`
	Session   *serverSessionMeta `json:"session,omitempty"`
}

func serverSessionPointerPath(dir, harness, nativeID string) string {
	sum := sha256.Sum256([]byte(harness + "\x00" + nativeID))
	return filepath.Join(dir, "ptr-"+hex.EncodeToString(sum[:16])+".json")
}

func readServerSessionPointer(dir, harness, nativeID string) (serverSessionPointer, bool) {
	if dir == "" || harness == "" || nativeID == "" {
		return serverSessionPointer{}, false
	}
	raw, err := os.ReadFile(serverSessionPointerPath(dir, harness, nativeID))
	if err != nil {
		return serverSessionPointer{}, false
	}
	var ptr serverSessionPointer
	if json.Unmarshal(raw, &ptr) != nil || !domain.IsSessionID(ptr.SessionID) {
		return serverSessionPointer{}, false
	}
	return ptr, true
}

func writeServerSessionPointer(dir, harness, nativeID string, ptr serverSessionPointer) error {
	if dir == "" || harness == "" || nativeID == "" || !domain.IsSessionID(ptr.SessionID) {
		return nil
	}
	raw, err := json.Marshal(ptr)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ptr-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, serverSessionPointerPath(dir, harness, nativeID)); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func saveServerSessionMeta(opts sessionOptions, session domain.Session) {
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" || !domain.IsSessionID(session.ID) {
		return
	}
	dir, err := sessionMachineDir()
	if err != nil {
		return
	}
	ptr, found := readServerSessionPointer(dir, harness, nativeID)
	if !found {
		ptr = serverSessionPointer{SessionID: session.ID, ProjectID: session.ProjectID}
	}
	ptr.SessionID = session.ID
	if session.ProjectID != "" {
		ptr.ProjectID = session.ProjectID
	}
	ptr.Session = &serverSessionMeta{
		ProjectID:     session.ProjectID,
		SchemaVersion: session.SchemaVersion,
		Harness:       session.Harness,
		NativeID:      session.NativeID,
		Machine:       session.Machine,
		MachineID:     session.MachineID,
		User:          session.User,
		StartedAt:     session.StartedAt,
		Git:           session.Git,
		Model:         session.Model,
		Capture:       session.Capture,
	}
	_ = writeServerSessionPointer(dir, harness, nativeID, ptr)
}

type serverPointerSeqLog struct {
	uploader *httpclient.SessionEventUploader
	dir      string
	harness  string
	nativeID string
}

func wrapServerSessionEvents(events ports.SessionEventLog, dir, harness, nativeID string) ports.SessionEventLog {
	uploader, ok := events.(*httpclient.SessionEventUploader)
	if !ok || dir == "" || harness == "" || nativeID == "" {
		return events
	}
	return &serverPointerSeqLog{uploader: uploader, dir: dir, harness: harness, nativeID: nativeID}
}

func (l *serverPointerSeqLog) AppendSessionEvent(ctx context.Context, sessionID string, event domain.SessionEvent) error {
	var ptr serverSessionPointer
	var found bool
	if event.Kind.IsHookEvent() {
		ptr, found = readServerSessionPointer(l.dir, l.harness, l.nativeID)
		if found && ptr.LastSeq > 0 {
			l.uploader.SetLastSeq(sessionID, ptr.LastSeq)
		}
	}
	err := l.uploader.AppendSessionEvent(ctx, sessionID, event)
	if event.Kind.IsHookEvent() {
		nextSeq := l.uploader.LastSeq(sessionID)
		if nextSeq > 0 && (!found || nextSeq > ptr.LastSeq) {
			if !found {
				ptr.SessionID = sessionID
			}
			ptr.LastSeq = nextSeq
			_ = writeServerSessionPointer(l.dir, l.harness, l.nativeID, ptr)
		}
	}
	return err
}

func (l *serverPointerSeqLog) ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error) {
	return l.uploader.ReadSessionEvents(ctx, sessionID, limit)
}

func (l *serverPointerSeqLog) SessionEventCounters(ctx context.Context, sessionID string) (domain.SessionCounters, error) {
	return l.uploader.SessionEventCounters(ctx, sessionID)
}

func (l *serverPointerSeqLog) PruneSessionLogs(ctx context.Context, cutoff time.Time) (int, error) {
	return l.uploader.PruneSessionLogs(ctx, cutoff)
}

func (l *serverPointerSeqLog) DeleteSessionLog(ctx context.Context, sessionID string) error {
	return l.uploader.DeleteSessionLog(ctx, sessionID)
}

// fastSessionEventLog is the event log and pointer store of the fast path:
// the data directory in local and git mode, the per-user config directory
// with the server upload in server mode (S4 §6.2). nil means no log.
func fastSessionEventLog(cfg config.BrainConfig, opts sessionOptions) (ports.SessionEventLog, ports.SessionPointerStore, error) {
	if cfg.Mode == config.ModeServer {
		return bootstrap.ServerSessionEvents(cfg, sessionBuildOptions(opts))
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, nil, nil
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	return log, log, nil
}

// reportQueuedEvent turns an event upload the client queued in the outbox
// into a hooks.log line instead of a failure. A 401 also prints the login
// hint, on stderr only: stdout belongs to the harness protocol.
func reportQueuedEvent(opts sessionOptions, err error) error {
	var queued *ports.QueuedError
	if !errors.As(err, &queued) {
		return err
	}
	logOutbox(opts, "outbox.queued", fmt.Sprintf("%s queued after %s (%s)", queued.Kind, queued.Class, app.OutboxFailureReason(queued.Class)))
	logOutboxDrops(opts, queued.Dropped)
	if queued.Class == ports.OutboxClassAuth && opts.warn != nil {
		fmt.Fprintln(opts.warn, "brain session: session events wait in the outbox; login required: run brain login --server, then brain sync --outbox")
	}
	return nil
}

// logSessionEventFailure writes one hook log line for a failed fast-path
// event. Successful prompt and tool events are not logged: they fire on
// every turn and tool call. The line carries no prompt or tool text.
func logSessionEventFailure(opts sessionOptions, action string, started time.Time, err error) {
	if opts.noCapture {
		return
	}
	cfg, cfgErr := loadRequiredConfig(opts.cfgPath)
	if cfgErr != nil {
		return
	}
	dir := sessionHookLogDir(cfg)
	if dir == "" {
		return
	}
	appendHookLog(dir, hookLogEntry{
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
func sessionHooksFor(a *app.App, cfg config.BrainConfig, opts sessionOptions) *app.SessionHooks {
	deps := app.SessionHookDeps{Machine: resolveSessionMachine}
	switch {
	case cfg.Mode == config.ModeServer:
		// Server mode: the session record is on the server; events go to
		// the per-user config directory and are uploaded (S4 §6.2).
		if events, pointers, err := bootstrap.ServerSessionEvents(cfg, sessionBuildOptions(opts)); err == nil {
			var wrapped ports.SessionEventLog = events
			if harness, ok := app.SessionHarnessSlug(opts.hook); ok {
				if nativeID := strings.TrimSpace(opts.input.SessionID); nativeID != "" {
					if dir, dirErr := sessionMachineDir(); dirErr == nil {
						wrapped = wrapServerSessionEvents(events, dir, harness, nativeID)
					}
				}
			}
			deps.Events = app.NewSessionEvents(wrapped, sessionEventNow, sessionCapture(cfg, opts), nil)
			deps.Pointers = pointers
		}
	case strings.TrimSpace(cfg.DataDir) != "":
		log := fsstore.NewSessionLog(cfg.DataDir)
		deps.Events = app.NewSessionEvents(log, sessionEventNow, cfg.EffectiveCapture(), nil)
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
	refreshSessionPolicy(ctx, cfg, opts)
	result, err := sessionHooksFor(a, cfg, opts).Start(ctx, ref)
	if result.Recorded && cfg.Mode == config.ModeServer {
		saveServerSessionMeta(opts, result.Session)
	}
	if err != nil {
		reportQueued(opts, err)
		if nonQueued := nonQueuedError(err); nonQueued != nil {
			warnSession(opts, "session record", nonQueued)
		}
	}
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

func nonQueuedError(err error) error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var rest []error
		for _, sub := range joined.Unwrap() {
			if sub := nonQueuedError(sub); sub != nil {
				rest = append(rest, sub)
			}
		}
		return errors.Join(rest...)
	}
	var q *ports.QueuedError
	if errors.As(err, &q) {
		return nil
	}
	return err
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
	_, recorded, err := sessionHooksFor(a, cfg, opts).End(ctx, ref, app.SessionEndInput{
		Reason: sessionEndReason(opts.input.Reason), Summary: summary,
	})
	if err != nil && hookOutbox(opts) && cfg.Mode == config.ModeServer {
		if retry, _ := a.OutboxRetryable(err); retry {
			err = closeSessionOffline(ctx, a, cfg, target, opts, summary, err, recorded)
		}
	}
	if err != nil {
		reportQueued(opts, err)
		if nonQueued := nonQueuedError(err); nonQueued != nil {
			warnSession(opts, "session record", nonQueued)
		}
	}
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

// sessionStop records a stop, refreshes the session counters and then, at
// most once per session, asks the agent to reflect (spec S2 §5 step 1). The
// ask is the only stdout output; every failure is returned for stderr and the
// hook still exits 0, so the stop passes through (fail open).
func sessionStop(ctx context.Context, opts sessionOptions, stdout io.Writer) error {
	if _, ok := sessionRef(opts, app.Resolved{}); !ok {
		return nil
	}
	runtime, cfg, target, err := openSessionRuntime(ctx, opts)
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()
	ref, _ := sessionRef(opts, target)
	session, recorded, err := sessionHooksFor(runtime.App, cfg, opts).Stop(ctx, ref)
	if !recorded || session.ID == "" {
		return err
	}
	if opts.hook == "claude" && !opts.input.StopHookActive {
		// A stop that is not the reflection turn ends new work: its final
		// message, not the one kept at the ask, is the session's final message.
		err = errors.Join(err, removePreAskMessage(cfg, opts.input.SessionID))
	}
	return errors.Join(err, askReflection(ctx, runtime.App, cfg, opts, session, stdout))
}

// reflectionAskText is the one instruction the stop hook returns when a
// session should reflect. It names the session pair the agent already got in
// the session-start attribution block and carries no takeaway text and no
// user data. Arguments: session id and harness, twice (MCP, then CLI).
const reflectionAskText = "Before you finish, reflect on this session once. " +
	"Call brain_reflect with action prepare (session_id=%[1]q, harness=%[2]q), then with action submit: " +
	"the outcome plus the takeaways the rubric asks for (zero is fine for a routine session). " +
	"Without MCP: brain reflect prepare --session %[1]q --harness %[2]q, then " +
	"brain reflect submit --file - --session %[1]q --harness %[2]q with the JSON on stdin. " +
	"Then finish as you intended."

// reflectionAskHarnesses are the harnesses whose stop hook can ask for one
// more turn with {"decision":"block","reason":...} on stdout and exit 0
// (docs/hooks.md cites the documentation). OpenCode has no stop hook that can
// keep the agent going; there the AGENTS.md block is the only trigger.
var reflectionAskHarnesses = map[string]bool{"claude": true, "codex": true}

// reflectionAskMarkerReadLimit reads the whole event log: the marker may lie
// past domain.MaxSessionEvents on a long session (the log stores markers past
// the hook-event limits) and a read is bounded by size anyway.
const reflectionAskMarkerReadLimit = 1 << 30

// askReflection writes the harness's "continue" response when the session is
// due (ReflectionDue reads the counters Stop just refreshed), the harness
// supports it, this stop was not itself a continuation and the session was
// never asked. The native session id must be a plain id (safeSessionID, at
// most 128 runes) before it is put into the instruction. For Claude Code the
// final message of this stop is kept first (the session-end handoff and its
// Decision: lines use it, not the reflection turn's reply); then the marker is
// appended, then the response is written, so a crash can never make the hook
// ask again. A message or marker that cannot be read or written means no ask.
func askReflection(ctx context.Context, a *app.App, cfg config.BrainConfig, opts sessionOptions,
	session domain.Session, stdout io.Writer) error {
	if !reflectionAskHarnesses[opts.hook] || opts.input.StopHookActive || strings.TrimSpace(cfg.DataDir) == "" ||
		!safeSessionID.MatchString(opts.input.SessionID) {
		return nil
	}
	due, err := a.ReflectionDue(ctx, app.ReflectionSessionRef{
		ProjectID: session.ProjectID, SessionID: session.ID, Harness: opts.hook,
	})
	if err != nil || !due.Due {
		return err
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	logged, err := log.ReadSessionEvents(ctx, session.ID, reflectionAskMarkerReadLimit)
	if err != nil {
		return fmt.Errorf("reflection ask: %w", err)
	}
	if domain.HasSessionMarker(logged, domain.SessionEventReflectionAsked, "") {
		return nil
	}
	if opts.hook == "claude" {
		if err := savePreAskMessage(cfg, opts); err != nil {
			return fmt.Errorf("reflection ask: keep the final message: %w", err)
		}
	}
	marker := domain.SessionEvent{Kind: domain.SessionEventReflectionAsked}
	if err := app.NewSessionEvents(log, nil, cfg.EffectiveCapture(), nil).Record(ctx, session.ID, marker); err != nil {
		return fmt.Errorf("reflection ask: %w", err)
	}
	return writeReflectionAsk(stdout, opts.input.SessionID, opts.hook)
}

// reflectionAskedBefore reports whether the session of a hook already holds
// the reflection_asked marker. It uses only the fast-path adapters (the
// session pointer and the event log): no store, no index, no runtime. A
// session without a pointer has no marker.
func reflectionAskedBefore(ctx context.Context, cfg config.BrainConfig, opts sessionOptions) (bool, error) {
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" || strings.TrimSpace(cfg.DataDir) == "" {
		return false, nil
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	pointer, err := log.ReadSessionPointer(ctx, harness, nativeID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reflection ask: %w", err)
	}
	events, err := log.ReadSessionEvents(ctx, pointer.SessionID, reflectionAskMarkerReadLimit)
	if err != nil {
		return false, fmt.Errorf("reflection ask: %w", err)
	}
	return domain.HasSessionMarker(events, domain.SessionEventReflectionAsked, ""), nil
}

// reflectionAsk is the Stop decision Claude Code and Codex both read: block
// the stop, and use the reason as the next instruction.
type reflectionAsk struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func writeReflectionAsk(stdout io.Writer, nativeID, harness string) error {
	return json.NewEncoder(stdout).Encode(reflectionAsk{
		Decision: "block", Reason: fmt.Sprintf(reflectionAskText, nativeID, harness),
	})
}

// reflectionAskWanted reports whether a stop could ask for a reflection at
// all, read from the config alone: local or git mode, a capture level that
// records sessions and reflection.mode agent or both. The Codex Stop path uses
// it to skip the runtime on every other turn.
func reflectionAskWanted(cfg config.BrainConfig) bool {
	mode := cfg.Reflection.EffectiveMode()
	return cfg.Mode != config.ModeServer && strings.TrimSpace(cfg.DataDir) != "" &&
		cfg.EffectiveCapture().Level.RecordsSession() &&
		(mode == config.ReflectionModeAgent || mode == config.ReflectionModeBoth)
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
	_, err = sessionHooksFor(runtime.App, cfg, opts).Compact(ctx, ref, input)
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
