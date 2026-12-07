package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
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

// sessionBuildOptions are the bootstrap options of a session command: hooks
// queue failed record creates; a manual run fails loudly as before.
func sessionBuildOptions(opts sessionOptions) bootstrap.Options {
	build := bootstrap.Options{QueueFailedWrites: hookOutbox(opts)}
	if dir, err := sessionMachineDir(); err == nil {
		build.ConfigDir = dir
	}
	return build
}

// sessionHookLogDir is where hooks.log lives: the data directory, or the
// per-user config directory in server mode, which has no data directory.
func sessionHookLogDir(cfg config.BrainConfig) string {
	if dir := strings.TrimSpace(cfg.DataDir); dir != "" {
		return dir
	}
	if cfg.Mode != config.ModeServer {
		return ""
	}
	dir, err := sessionMachineDir()
	if err != nil {
		return ""
	}
	return dir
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

// reportQueued records a write the client stored in the outbox. It returns
// false when err is not a queued write.
func reportQueued(opts sessionOptions, err error) bool {
	var queued *ports.QueuedError
	if !errors.As(err, &queued) {
		return false
	}
	opts.outbox.add(1, queued.Dropped, queued.Class)
	logOutbox(opts, "outbox.queued", fmt.Sprintf("%s queued after %s (%s)", queued.Kind, queued.Class, app.OutboxFailureReason(queued.Class)))
	logOutboxDrops(opts, queued.Dropped)
	return true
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

// sessionEndOffline queues the session-end records when the server could not
// be reached to resolve the project. It reports handled=false when the
// failure is not one the outbox covers; the caller then reports cause.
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
	if len(decisions) == 0 && handoff == nil {
		return true, nil
	}
	result, err := a.QueueOffline(decisions, handoff)
	recordOfflineQueue(opts, result)
	return true, err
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
