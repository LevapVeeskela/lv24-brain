package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The server-mode outbox (spec S1 §6.6). Hook writes that cannot reach the
// server are stored as requests and replayed later, in order, with the
// idempotency key they were first sent with.

// OutboxDependencies wire the outbox. All four are set in server mode only;
// the app reports domain.ErrUnsupported without them.
type OutboxDependencies struct {
	Queue    ports.Outbox
	Projects ports.OutboxProjects
	Sender   ports.OutboxSender
	Records  ports.RecordQueue
}

func (d OutboxDependencies) complete() bool {
	return d.Queue != nil && d.Projects != nil && d.Sender != nil && d.Records != nil
}

// DefaultOutboxRequestTimeout bounds one replayed request when the caller
// sets no timeout.
const DefaultOutboxRequestTimeout = 10 * time.Second

// OutboxReplayOptions bounds one replay. The caller's context bounds the
// whole replay; RequestTimeout bounds each request.
type OutboxReplayOptions struct {
	RequestTimeout time.Duration
}

// OutboxRejectedEntry is an entry the server refused during a replay.
type OutboxRejectedEntry struct {
	ID    string
	Kind  ports.OutboxKind
	Class string
}

// OutboxReplayResult reports one replay. Left counts this server's entries
// still queued; OtherServer counts entries queued for another server, which
// are left alone. Busy means another process held the queue.
type OutboxReplayResult struct {
	Sent            int
	Left            int
	Rejected        []OutboxRejectedEntry
	RejectedTrimmed int
	OtherServer     int
	Problems        []ports.OutboxProblem
	Busy            bool
	// StoppedBy is the failure class that stopped the replay, "" when every
	// entry was tried.
	StoppedBy string
}

// OutboxEnabled reports whether this runtime has an outbox (server mode).
func (a *App) OutboxEnabled() bool { return a.deps.Outbox.complete() }

func (a *App) requireOutbox() error {
	if !a.OutboxEnabled() {
		return fmt.Errorf("the outbox exists only in server mode: %w", domain.ErrUnsupported)
	}
	return nil
}

// ReplayOutbox sends this server's queued requests in creation order. It
// stops at the first entry that fails again and keeps the order; an entry is
// deleted only after a 2xx answer. An entry the server rejects with a
// non-retryable 4xx is moved aside, so nothing is lost silently. Corrupt
// files are reported and skipped. Only one process replays at a time.
func (a *App) ReplayOutbox(ctx context.Context, opts OutboxReplayOptions) (OutboxReplayResult, error) {
	if err := a.requireOutbox(); err != nil {
		return OutboxReplayResult{}, err
	}
	queue := a.deps.Outbox.Queue
	if pending, err := a.outboxPending(); err != nil || !pending {
		return OutboxReplayResult{}, err
	}
	release, err := queue.Lock()
	if errors.Is(err, ports.ErrOutboxBusy) {
		return OutboxReplayResult{Busy: true}, nil
	}
	if err != nil {
		return OutboxReplayResult{}, err
	}
	defer release()
	entries, problems, err := queue.List()
	if err != nil {
		return OutboxReplayResult{}, err
	}
	result := OutboxReplayResult{Problems: problems}
	server := a.deps.Outbox.Sender.OutboxServer()
	for _, entry := range entries {
		switch {
		case entry.Server != server:
			result.OtherServer++
		case result.StoppedBy != "":
			result.Left++
		default:
			if err := a.replayEntry(ctx, entry, opts, &result); err != nil {
				return result, err
			}
		}
	}
	return result, nil
}

// outboxPending reports whether the queue holds any file, reading names only,
// so a replay of an empty queue touches nothing on disk and a replay reads
// each entry file once.
func (a *App) outboxPending() (bool, error) {
	return a.deps.Outbox.Queue.Pending()
}

// replayEntry sends one entry and records the outcome in result.
func (a *App) replayEntry(ctx context.Context, entry ports.OutboxEntry, opts OutboxReplayOptions, result *OutboxReplayResult) error {
	queue := a.deps.Outbox.Queue
	if ctx.Err() != nil {
		result.StoppedBy = "budget"
		result.Left++
		return nil
	}
	if err := ports.ValidateOutboxRequest(entry.Method, entry.Path, entry.Kind); err != nil {
		// A tampered or unknown request is never sent.
		return a.rejectEntry(entry, ports.OutboxClassNotAllowed, result)
	}
	timeout := opts.RequestTimeout
	if timeout <= 0 {
		timeout = DefaultOutboxRequestTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	err := a.deps.Outbox.Sender.SendOutbox(requestCtx, entry)
	cancel()
	if err == nil {
		result.Sent++
		return queue.Remove(entry.ID)
	}
	failure := a.deliveryFailure(err)
	entry.Attempts++
	entry.LastError = failure.Class
	if failure.Retry {
		result.StoppedBy = failure.Class
		result.Left++
		return queue.Update(entry)
	}
	return a.rejectEntry(entry, failure.Class, result)
}

// rejectEntry moves an entry to the rejected area and records it.
func (a *App) rejectEntry(entry ports.OutboxEntry, class string, result *OutboxReplayResult) error {
	entry.LastError = class
	trimmed, err := a.deps.Outbox.Queue.Reject(entry)
	if err != nil {
		return err
	}
	result.RejectedTrimmed += trimmed
	result.Rejected = append(result.Rejected, OutboxRejectedEntry{ID: entry.ID, Kind: entry.Kind, Class: class})
	return nil
}

// OutboxFailureReason words a failure class for people: a login is
// required, the server is unreachable or timed out, or the server answered
// with an error status.
func OutboxFailureReason(class string) string {
	switch {
	case class == ports.OutboxClassAuth:
		return "login required"
	case class == ports.OutboxClassUnreachable:
		return "server unreachable"
	case class == ports.OutboxClassTimeout:
		return "server timed out"
	case class == "budget":
		return "time budget used up"
	case strings.HasPrefix(class, "http_"):
		return "server answered " + strings.TrimPrefix(class, "http_")
	default:
		return class
	}
}

func (a *App) deliveryFailure(err error) ports.DeliveryError {
	var delivery *ports.DeliveryError
	if errors.As(err, &delivery) {
		return *delivery
	}
	return a.deps.Outbox.Sender.DeliveryFailure(err)
}

// OutboxRetryable reports whether err is a server failure worth queueing
// (unreachable, timeout, 401, 408, 429, 5xx), with its class. Outside server mode
// it is always false.
func (a *App) OutboxRetryable(err error) (bool, string) {
	if err == nil || !a.OutboxEnabled() {
		return false, ""
	}
	failure := a.deliveryFailure(err)
	return failure.Retry, failure.Class
}

// RememberProjectPath records which project a checkout resolved to while the
// server was reachable, for OfflineProject. It is best effort.
func (a *App) RememberProjectPath(target Resolved) error {
	if !a.OutboxEnabled() || strings.TrimSpace(target.Path) == "" || target.Project.ID == "" {
		return nil
	}
	return a.deps.Outbox.Projects.RememberProject(a.deps.Outbox.Sender.OutboxServer(), normalizePath(target.Path), target.Project.ID)
}

// OfflineProject resolves dir to a project without the server: the
// remembered checkout with the longest path that contains dir. It returns
// the project id and that checkout path.
func (a *App) OfflineProject(dir string) (Resolved, bool) {
	if !a.OutboxEnabled() || strings.TrimSpace(dir) == "" {
		return Resolved{}, false
	}
	hints, err := a.deps.Outbox.Projects.Projects(a.deps.Outbox.Sender.OutboxServer())
	if err != nil {
		return Resolved{}, false
	}
	full := normalizePath(dir)
	best, bestPath := "", ""
	for path, project := range hints {
		if pathWithin(full, path) && len(path) > len(bestPath) {
			best, bestPath = project, path
		}
	}
	if best == "" {
		return Resolved{}, false
	}
	return Resolved{Project: domain.Project{ID: best}, Path: bestPath}, true
}

// OutboxQueueResult reports an offline queueing.
type OutboxQueueResult struct {
	Queued  int
	Dropped int
}

// QueueOffline queues record creates without contacting the server, for a
// hook that already knows the server is unreachable. Inputs are redacted,
// normalized and validated as a direct write would be; checks that need the
// server (duplicates, the retry window, supersede targets) are skipped.
// Nothing is queued unless every record is valid.
func (a *App) QueueOffline(decisions []DecisionInput, handoff *HandoffInput) (OutboxQueueResult, error) {
	if err := a.requireOutbox(); err != nil {
		return OutboxQueueResult{}, err
	}
	built, err := a.offlineDecisions(decisions)
	if err != nil {
		return OutboxQueueResult{}, err
	}
	var handoffRecord *domain.Handoff
	if handoff != nil {
		record, err := a.offlineHandoff(*handoff)
		if err != nil {
			return OutboxQueueResult{}, err
		}
		handoffRecord = &record
	}
	var result OutboxQueueResult
	for _, decision := range built {
		dropped, err := a.deps.Outbox.Records.QueueDecision(decision)
		if err != nil {
			return result, err
		}
		result.Queued++
		result.Dropped += dropped
	}
	if handoffRecord != nil {
		dropped, err := a.deps.Outbox.Records.QueueHandoff(*handoffRecord)
		if err != nil {
			return result, err
		}
		result.Queued++
		result.Dropped += dropped
	}
	return result, nil
}

func (a *App) offlineDecisions(inputs []DecisionInput) ([]domain.Decision, error) {
	out := make([]domain.Decision, 0, len(inputs))
	for _, input := range inputs {
		input.redact()
		title := strings.TrimSpace(input.Title)
		if err := a.checkProtectedSelector(input.ProjectID, ports.RecordDecision, title, input.AllowProtected); err != nil {
			return nil, err
		}
		status := input.Status
		if status == "" {
			status = domain.DecisionProposed
		}
		now := a.now()
		decision := domain.Decision{
			ProjectID: input.ProjectID, Title: title, Status: status, Context: input.Context,
			Alternatives: input.Alternatives, Consequences: input.Consequences, Evidence: input.Evidence,
			Provenance: input.Provenance.Normalized(), CreatedAt: now, UpdatedAt: now,
		}
		if err := decision.Validate(); err != nil {
			return nil, err
		}
		if err := a.enforceCreateLimits(input.ProjectID, ports.RecordDecision, decisionWriteContent(decision), input.AllowProtected); err != nil {
			return nil, err
		}
		out = append(out, decision)
	}
	return out, nil
}

func (a *App) offlineHandoff(input HandoffInput) (domain.Handoff, error) {
	input.redact()
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordHandoff, "", input.AllowProtected); err != nil {
		return domain.Handoff{}, err
	}
	handoff := domain.Handoff{
		ProjectID: input.ProjectID, Summary: input.Summary, GitContext: input.GitContext,
		NextAction: input.NextAction, Provenance: input.Provenance.Normalized(), CreatedAt: a.now(),
	}
	if err := handoff.Validate(); err != nil {
		return domain.Handoff{}, err
	}
	if err := a.enforceCreateLimits(input.ProjectID, ports.RecordHandoff, handoffWriteContent(handoff), input.AllowProtected); err != nil {
		return domain.Handoff{}, err
	}
	return handoff, nil
}
