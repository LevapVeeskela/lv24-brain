package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/gitinfo"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Server-mode outbox in the session hooks (spec S1 §6.6). Session end queues
// a record create that cannot reach the server; session start replays the
// queue first under a hard budget. BRAIN_HOOK_OFF=1 switches all of it off,
// like the rest of S1: the handoff is then written or fails as before.

const (
	// outboxStartBudget bounds the replay at session start, which must stay
	// inside the 10 s hook budget; outboxStartRequestTimeout bounds each
	// request of it.
	outboxStartBudget         = 3 * time.Second
	outboxStartRequestTimeout = 1500 * time.Millisecond
)

// hookOutbox reports whether this hook run may use the outbox.
func hookOutbox(opts sessionOptions) bool {
	return opts.hook != "" && !opts.noCapture
}

// sessionSecrets overrides the secret store for session commands in tests.
var sessionSecrets func() ports.SecretStore

// sessionBuildOptions are the bootstrap options of a session command: hooks
// queue failed record creates; a manual run fails loudly as before.
func sessionBuildOptions(opts sessionOptions) bootstrap.Options {
	build := bootstrap.Options{QueueFailedWrites: hookOutbox(opts)}
	if dir, err := sessionMachineDir(); err == nil {
		build.ConfigDir = dir
	}
	if sessionSecrets != nil {
		build.Secrets = sessionSecrets()
	}
	return build
}

// sessionHookLogDir is where hooks.log lives: the per-user config directory
// in server mode (matching fastSessionEventLog), or the data directory in
// local and git modes.
func sessionHookLogDir(cfg config.BrainConfig) string {
	if cfg.Mode == config.ModeServer {
		dir, err := sessionMachineDir()
		if err != nil {
			return ""
		}
		return dir
	}
	return strings.TrimSpace(cfg.DataDir)
}

// logOutbox appends one outbox line to hooks.log. It never fails the hook and
// never carries a request body or a credential.
func logOutbox(opts sessionOptions, event, message string) {
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil {
		return
	}
	dir := sessionHookLogDir(cfg)
	if dir == "" {
		return
	}
	host := opts.hook
	if host == "" {
		host = "cli"
	}
	appendHookLog(dir, hookLogEntry{
		Time: time.Now().UTC(), Host: host, Event: event, Machine: hookLogMachine(),
		Session: strings.TrimSpace(opts.input.SessionID), Error: message,
	})
}

// outboxTally collects what one session end queued, so the hook prints one
// stderr line in total (and one more when the limits dropped entries), while
// hooks.log keeps one line per queued write.
type outboxTally struct {
	queued  int
	dropped int
	class   string
}

func (t *outboxTally) add(queued, dropped int, class string) {
	if t == nil {
		return
	}
	t.queued += queued
	t.dropped += dropped
	if t.class == "" {
		t.class = class
	}
}

// reportOutboxTally prints the session end's outbox summary to stderr.
func reportOutboxTally(opts sessionOptions) {
	tally := opts.outbox
	if tally == nil || opts.warn == nil {
		return
	}
	if tally.queued > 0 {
		fmt.Fprintf(opts.warn, "brain session: %s (%s); %s queued in the outbox for the next session start or brain sync --outbox\n",
			app.OutboxFailureReason(tally.class), tally.class, countWrites(tally.queued))
	}
	if tally.dropped > 0 {
		fmt.Fprintf(opts.warn, "brain session: the outbox was full; dropped %d oldest queued entries\n", tally.dropped)
	}
}

func countWrites(n int) string {
	if n == 1 {
		return "1 write"
	}
	return fmt.Sprintf("%d writes", n)
}

// reportQueued records every write the client stored in the outbox. It returns
// false when err contains no queued write.
func reportQueued(opts sessionOptions, err error) bool {
	var queued []*ports.QueuedError
	collectQueuedErrors(err, &queued)
	if len(queued) == 0 {
		return false
	}
	for _, q := range queued {
		opts.outbox.add(1, q.Dropped, q.Class)
		logOutbox(opts, "outbox.queued", fmt.Sprintf("%s queued after %s (%s)", q.Kind, q.Class, app.OutboxFailureReason(q.Class)))
		logOutboxDrops(opts, q.Dropped)
	}
	return true
}

func collectQueuedErrors(err error, out *[]*ports.QueuedError) {
	if err == nil {
		return
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, sub := range joined.Unwrap() {
			collectQueuedErrors(sub, out)
		}
		return
	}
	var q *ports.QueuedError
	if errors.As(err, &q) {
		*out = append(*out, q)
	}
}

func logOutboxDrops(opts sessionOptions, dropped int) {
	if dropped > 0 {
		logOutbox(opts, "outbox.dropped", fmt.Sprintf("dropped %d oldest entries to stay within the outbox limits", dropped))
	}
}

// queueable reports whether err is a delivery failure the outbox covers in
// this hook run, and remembers its class for the summary line.
func queueable(a *app.App, opts sessionOptions, err error) bool {
	if !hookOutbox(opts) {
		return false
	}
	retry, class := a.OutboxRetryable(err)
	if retry {
		opts.outbox.add(0, 0, class)
	}
	return retry
}

// queuePending queues offline the records whose reads failed before their
// create. They were not sent and not queued by the client.
func queuePending(a *app.App, opts sessionOptions, decisions []app.DecisionInput, handoff *app.HandoffInput) error {
	if len(decisions) == 0 && handoff == nil {
		return nil
	}
	result, err := a.QueueOffline(decisions, handoff)
	recordOfflineQueue(opts, result)
	return err
}

func recordOfflineQueue(opts sessionOptions, result app.OutboxQueueResult) {
	if result.Queued == 0 {
		return
	}
	class := ""
	if opts.outbox != nil {
		class = opts.outbox.class
	}
	opts.outbox.add(result.Queued, result.Dropped, class)
	logOutbox(opts, "outbox.queued", fmt.Sprintf("%d writes queued after %s (%s)", result.Queued, class, app.OutboxFailureReason(class)))
	logOutboxDrops(opts, result.Dropped)
}

// sessionStartOffline queues the session start (PUT /v1/sessions/{id} and
// start event) and writes the local session pointer when the server could not
// be reached to resolve the project.
func sessionStartOffline(ctx context.Context, opts sessionOptions, stdout io.Writer, cause error) (bool, error) {
	if !hookOutbox(opts) {
		return false, nil
	}
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil || cfg.Mode != config.ModeServer {
		return false, nil
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return false, nil
	}
	defer func() { _ = runtime.Close() }()
	a := runtime.App
	retry, class := a.OutboxRetryable(cause)
	if !retry {
		return false, nil
	}
	dir := opts.cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return true, cause
		}
	}
	target, ok := a.OfflineProject(dir)
	if !ok {
		return true, fmt.Errorf("%s (%s) and this checkout was never resolved while the server was reachable; nothing queued: %w", app.OutboxFailureReason(class), class, cause)
	}
	opts.outbox = &outboxTally{}
	defer reportOutboxTally(opts)
	opts.outbox.add(0, 0, class)
	opts.sessionLine = recordSessionStart(ctx, a, target, opts)
	var parts []string
	if opts.sessionLine != "" {
		parts = append(parts, opts.sessionLine)
	}
	if block := sessionAttributionBlock(opts.hook, opts.input.SessionID); block != "" {
		parts = append(parts, block)
	}
	if len(parts) > 0 {
		_ = writeStartContext(opts, stdout, strings.Join(parts, "\n\n")+"\n")
	}
	return true, nil
}

// sessionEndOffline queues the session-end records and session close when the
// server could not be reached to resolve the project. It reports handled=false
// when the failure is not one the outbox covers; the caller then reports cause.
func sessionEndOffline(ctx context.Context, opts sessionOptions, cause error) (bool, error) {
	if !hookOutbox(opts) {
		return false, nil
	}
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil || cfg.Mode != config.ModeServer {
		return false, nil
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return false, nil
	}
	defer func() { _ = runtime.Close() }()
	a := runtime.App
	retry, class := a.OutboxRetryable(cause)
	if !retry {
		return false, nil
	}
	opts.outbox.add(0, 0, class)
	dir := opts.cwd
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return true, cause
		}
	}
	target, ok := a.OfflineProject(dir)
	if !ok {
		return true, fmt.Errorf("%s (%s) and this checkout was never resolved while the server was reachable; nothing queued: %w", app.OutboxFailureReason(class), class, cause)
	}
	decisions, handoff := offlineSessionRecords(ctx, a, target, opts)
	var errs []error
	if len(decisions) > 0 || handoff != nil {
		result, qErr := a.QueueOffline(decisions, handoff)
		recordOfflineQueue(opts, result)
		errs = append(errs, qErr)
	}
	summary := ""
	if handoff != nil {
		summary = handoff.Summary
	}
	if closeErr := closeSessionOffline(ctx, a, cfg, target, opts, summary, cause, false); closeErr != nil {
		errs = append(errs, closeErr)
	}
	return true, errors.Join(errs...)
}

// closeSessionOffline records the end event locally/in outbox (when
// eventRecorded is false) and queues the closing PUT /v1/sessions/{id} when
// the server is unreachable.
func closeSessionOffline(ctx context.Context, a *app.App, cfg config.BrainConfig, target app.Resolved, opts sessionOptions, summary string, cause error, eventRecorded bool) error {
	if a == nil || !a.OutboxEnabled() || cfg.Mode != config.ModeServer {
		return nil
	}
	harness, ok := app.SessionHarnessSlug(opts.hook)
	nativeID := strings.TrimSpace(opts.input.SessionID)
	if !ok || nativeID == "" {
		return nil
	}
	dir, err := sessionMachineDir()
	if err != nil {
		return nil
	}
	state, found := readServerSessionPointer(dir, harness, nativeID)
	if !found || !domain.IsSessionID(state.SessionID) {
		return nil
	}
	events, _, err := fastSessionEventLog(cfg, opts)
	if err != nil || events == nil {
		return err
	}
	if !eventRecorded {
		wrapped := wrapServerSessionEvents(events, dir, harness, nativeID)
		if recErr := app.NewSessionEvents(wrapped, sessionEventNow, sessionCapture(cfg, opts), nil).Record(ctx, state.SessionID, domain.SessionEvent{Kind: domain.SessionEventEnd}); recErr != nil {
			if !reportQueued(opts, recErr) {
				_ = reportQueuedEvent(opts, recErr)
			}
		}
	}
	if state.Session == nil || state.Session.StartedAt.IsZero() {
		return nil
	}
	counters, _ := events.SessionEventCounters(ctx, state.SessionID)
	now := time.Now().UTC()
	if sessionEventNow != nil {
		now = sessionEventNow().UTC()
	}
	session := state.Session.toDomain(state.SessionID)
	session.Status = domain.SessionClosed
	session.EndedAt = now
	session.EndReason = sessionEndReason(opts.input.Reason)
	session.Counters = counters
	session.UpdatedAt = now
	if gitPath := gitDir(target); gitPath != "" {
		if summary := gitinfo.Read(ctx, gitPath); summary.IsRepo && summary.Head != "" {
			if session.Git.Branch == "" {
				session.Git.Branch = summary.Branch
			}
			session.Git.HeadEnd = summary.Head
		}
	}
	if cleaned := sanitizeOfflineSessionSummary(summary); cleaned != "" {
		session.Summary = cleaned
	}
	putErr := bootstrap.QueueServerSessionPut(cfg, sessionBuildOptions(opts), session, cause)
	if putErr != nil && !reportQueued(opts, putErr) {
		return putErr
	}
	return nil
}

func sanitizeOfflineSessionSummary(summary string) string {
	cleaned := strings.ToValidUTF8(strings.ReplaceAll(summary, "\x00", ""), "")
	cleaned = app.DropConflictMarkerLines(strings.TrimSpace(cleaned))
	return domain.TruncateSessionBytes(strings.TrimSpace(cleaned), domain.MaxSessionSummaryBytes)
}

// offlineSessionRecords builds what session end writes, from what is known
// without the server: the Decision: lines and the final message. The 30-minute
// rule and the digest fallback need the server and are skipped.
func offlineSessionRecords(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions) ([]app.DecisionInput, *app.HandoffInput) {
	decisions := decisionInputs(a, target.Project.ID, finalMessage(opts), opts.input.SessionID, opts.hook)
	if len(decisions) > maxCapturedDecisions {
		decisions = decisions[:maxCapturedDecisions]
	}
	return decisions, offlineHandoffInput(ctx, a, target, opts)
}

// offlineEndHandoff is the handoff to queue when a read before the handoff
// create failed with a retryable error in a server-mode hook: the [auto]
// handoff from the final message, as when the server is down. Any other
// error is returned as it is.
func offlineEndHandoff(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions, cause error) (string, *app.HandoffInput, error) {
	if !queueable(a, opts, cause) {
		return "", nil, cause
	}
	handoff := offlineHandoffInput(ctx, a, target, opts)
	if handoff == nil {
		return "", nil, nil
	}
	return handoff.Summary, handoff, nil
}

// offlineHandoffInput is the [auto] handoff from the final message, nil when
// there is no message.
func offlineHandoffInput(ctx context.Context, a *app.App, target app.Resolved, opts sessionOptions) *app.HandoffInput {
	summary := strings.Join(strings.Fields(finalMessage(opts)), " ")
	if summary == "" {
		return nil
	}
	return &app.HandoffInput{
		ProjectID:  target.Project.ID,
		Summary:    autoHandoffPrefix + truncateRunes(summary, sessionSummaryRunes),
		GitContext: gitinfo.Read(ctx, gitDir(target)).Context(),
		Provenance: a.AutoCaptureProvenance(opts.input.SessionID, opts.hook),
	}
}

// replayOutboxAtStart sends what earlier hooks queued before the session
// starts. It is bounded by outboxStartBudget; what is left stays queued and
// a failure never fails the hook.
func replayOutboxAtStart(ctx context.Context, opts sessionOptions) {
	if !hookOutbox(opts) {
		return
	}
	cfg, err := loadRequiredConfig(opts.cfgPath)
	if err != nil || cfg.Mode != config.ModeServer {
		return
	}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return
	}
	defer func() { _ = runtime.Close() }()
	if !runtime.App.OutboxEnabled() {
		return
	}
	replayCtx, cancel := context.WithTimeout(ctx, outboxStartBudget)
	defer cancel()
	result, err := runtime.App.ReplayOutbox(replayCtx, app.OutboxReplayOptions{RequestTimeout: outboxStartRequestTimeout})
	logReplay(opts, result, err)
	if err == nil && result.StoppedBy == ports.OutboxClassAuth && opts.warn != nil {
		// stderr only: stdout carries the session-start context.
		fmt.Fprintf(opts.warn, "brain session: %s wait in the outbox; login required: run brain login, then brain sync --outbox\n", countWrites(result.Left))
	}
}

// logReplay writes the outcome of a replay to hooks.log: one summary line
// when anything happened, one line per rejected entry.
func logReplay(opts sessionOptions, result app.OutboxReplayResult, err error) {
	if err != nil {
		logOutbox(opts, "outbox.replay", "replay failed: "+err.Error())
		return
	}
	for _, rejected := range result.Rejected {
		logOutbox(opts, "outbox.rejected", fmt.Sprintf("%s %s rejected by the server (%s); moved to outbox/rejected", rejected.Kind, rejected.ID, rejected.Class))
	}
	if result.RejectedTrimmed > 0 {
		logOutbox(opts, "outbox.dropped", fmt.Sprintf("removed %d oldest rejected entries to keep outbox/rejected bounded", result.RejectedTrimmed))
	}
	if len(result.Problems) > 0 {
		logOutbox(opts, "outbox.corrupt", fmt.Sprintf("%d outbox files are not valid entries and were skipped", len(result.Problems)))
	}
	if result.Sent+len(result.Rejected)+result.Left == 0 {
		return
	}
	message := fmt.Sprintf("sent %d, left %d, rejected %d", result.Sent, result.Left, len(result.Rejected))
	if result.StoppedBy != "" {
		message += fmt.Sprintf(" (stopped by %s: %s)", result.StoppedBy, app.OutboxFailureReason(result.StoppedBy))
	}
	logOutbox(opts, "outbox.replay", message)
}
