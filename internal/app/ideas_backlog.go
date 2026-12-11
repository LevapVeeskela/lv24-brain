package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Backlog limits (S9 §5). The engine has no ideas block in brain.yaml, so
// these are constants; a config key can replace them without changing the
// actions.
const (
	// MaxIdeaDefersPerSession caps the ideas one agent session may defer
	// (Q-S9-3). It is counted from the store, trash included, so a restart
	// or a trashed idea cannot reset it. It guards against a runaway session
	// flooding the backlog; it is not a security boundary (a caller can send
	// another session id).
	MaxIdeaDefersPerSession = 5
	// maxIdeaDeferredSeen caps deferred.seen: past it the count adds nothing.
	maxIdeaDeferredSeen = 99
	// DefaultIdeaMatchLimit and MaxIdeaMatchLimit bound a match answer, so
	// agents cannot feed each other unbounded work.
	DefaultIdeaMatchLimit = 5
	MaxIdeaMatchLimit     = 10
	// IdeaDeferredDropDays is the untouched age after which an unreviewed
	// deferred idea is listed as a drop candidate by the weekly review.
	IdeaDeferredDropDays = 30
	// ideaMatchCandidates is how many index hits a match inspects before
	// keeping the live open, doing and someday ideas.
	ideaMatchCandidates = 40
)

// IdeaActor is the caller of a backlog action. Every MCP call is an agent
// (AgentSurface), with or without a session id; a CLI call is an agent only
// with a session id (--session or BRAIN_SESSION_ID). A CLI call without a
// session and the local API are the owner.
type IdeaActor struct {
	Session string
	Harness string
	// AgentSurface marks a call from an agent surface (MCP) even without a
	// session id.
	AgentSurface bool
}

// Agent reports whether the caller is an agent rather than the owner.
func (a IdeaActor) Agent() bool { return a.AgentSurface || a.hasSession() }

// hasSession reports whether the call carries a session id.
func (a IdeaActor) hasSession() bool { return strings.TrimSpace(a.Session) != "" }

// holds reports whether the caller is the holder of claim. A caller without
// a session holds only the owner's own claim, and only as the owner.
func (a IdeaActor) holds(claim *domain.IdeaClaim) bool {
	if a.hasSession() {
		return claim.SameHolder(a.Session)
	}
	return !a.Agent() && claim.Session == ""
}

// requireSession refuses an agent-surface call without a session id for an
// action that records who holds or noticed the work.
func (a IdeaActor) requireSession(action string) error {
	if a.AgentSurface && !a.hasSession() {
		return domain.NewValidationError("session_id",
			action+" needs session_id: it records which agent session holds or noticed the work")
	}
	return nil
}

func (a IdeaActor) validate() error {
	return domain.ValidateAttribution(a.Session, a.Harness)
}

// IdeaClaimConflictError refuses start or release because another session
// holds a live claim. Holder is that claim.
type IdeaClaimConflictError struct {
	ID     string
	Holder domain.IdeaClaim
	Action string
}

func (e *IdeaClaimConflictError) Error() string {
	holder := e.Holder.Holder()
	if e.Holder.Session != "" {
		holder += " session " + e.Holder.Session
	}
	if e.Holder.Machine != "" {
		holder += " on " + e.Holder.Machine
	}
	var hint string
	switch e.Action {
	case "start":
		hint = "pass --take-over (take_over) to take it, or wait until the claim is older than 3 days"
	case "release":
		hint = "only the holder or the owner may release it before the claim is 3 days old"
	case "done":
		hint = "start it first: brain_idea action=start, or ask the owner"
	default:
		hint = "only the holder or the owner may " + e.Action + " it before the claim is 3 days old"
	}
	return fmt.Sprintf("idea %s is claimed by %s since %s; %s", e.ID, holder,
		e.Holder.At.UTC().Format(time.RFC3339), hint)
}

// Unwrap makes the refusal an ErrConflict for every surface.
func (e *IdeaClaimConflictError) Unwrap() error { return domain.ErrConflict }

// errOwnerAction refuses an owner action for an agent.
func errOwnerAction(action string) error {
	return fmt.Errorf("%w: %s is an owner action and is refused for an agent (any MCP call, or a call with a session id); the owner runs it", domain.ErrForbidden, action)
}

// GuardIdeaClaim refuses an agent's edit that would strip another holder's
// live claim: a status or project update, drop, reopen, rm or snooze of a
// doing idea whose claim is younger than domain.IdeaClaimStaleAfter. The
// holder itself and the owner pass. Claims are advisory between agents; the
// guard keeps one agent from silently clearing another's claim sideways.
func (a *App) GuardIdeaClaim(ctx context.Context, id string, actor IdeaActor, action string) error {
	if !actor.Agent() {
		return nil
	}
	idea, err := a.GetIdea(ctx, id)
	if err != nil {
		return err
	}
	return checkIdeaClaimGuard(idea, actor, a.now().UTC(), action)
}

func checkIdeaClaimGuard(idea domain.Idea, actor IdeaActor, now time.Time, action string) error {
	if !actor.Agent() {
		return nil
	}
	live := idea.LiveClaim()
	if live == nil || live.Stale(now) || actor.holds(live) {
		return nil
	}
	return &IdeaClaimConflictError{ID: idea.ID, Holder: *live, Action: action}
}

// checkAgentStatusEdit keeps an agent on the backlog actions: a status edit
// to doing would skip the claim, one to done would record the owner's
// confirmed completion. The owner's edits pass.
func checkAgentStatusEdit(actor IdeaActor, next domain.IdeaStatus) error {
	if !actor.Agent() {
		return nil
	}
	switch next {
	case domain.IdeaDoing:
		return domain.NewValidationError("idea.status",
			"an agent starts an idea with start (brain idea start, brain_idea action=start), not a status edit")
	case domain.IdeaDone:
		return domain.NewValidationError("idea.status",
			"an agent completes an idea with done (brain idea done, brain_idea action=done), not a status edit")
	}
	return nil
}

// cutMachine bounds the machine label of a claim on a rune boundary.
func cutMachine(machine string, maxBytes int) string {
	for len(machine) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(machine)
		machine = machine[:len(machine)-size]
	}
	return strings.TrimSpace(machine)
}

// mutateIdeaBacklog is the shared read-modify-write of the backlog actions:
// the change runs under the store lock, the result is validated against the
// update limits and the search projection is refreshed afterwards.
func (a *App) mutateIdeaBacklog(ctx context.Context, id string, change func(*domain.Idea) error) (domain.Idea, error) {
	store, err := a.ideaStore()
	if err != nil {
		return domain.Idea{}, err
	}
	id = strings.TrimSpace(id)
	if err := domain.ValidateRequired("idea.id", id); err != nil {
		return domain.Idea{}, err
	}
	idea, err := store.MutateIdea(ctx, id, time.Time{}, func(idea *domain.Idea) error {
		if err := change(idea); err != nil {
			return err
		}
		if err := idea.Validate(); err != nil {
			return err
		}
		return a.enforceUpdateLimits(idea.ProjectID, ports.RecordIdea, idea.ID, ideaWriteContent(*idea))
	})
	if err != nil {
		if idea.ID != "" {
			_ = a.afterIdeaWrite(ctx, idea)
		}
		return idea, err
	}
	return idea, a.afterIdeaWrite(ctx, idea)
}

// clearStaleBacklogKeys drops a claim from an idea that is no longer doing
// and a completion from an idea that is no longer done, so a status change
// by any path never leaves a stale holder or completion behind.
func clearStaleBacklogKeys(idea *domain.Idea) {
	if idea.Status != domain.IdeaDoing {
		idea.Claim = nil
	}
	if idea.Status != domain.IdeaDone {
		idea.Completion = nil
	}
}

// ---------------------------------------------------------------------------
// start / release

// IdeaStartInput claims an idea for the caller.
type IdeaStartInput struct {
	ID       string
	Actor    IdeaActor
	TakeOver bool
}

// IdeaStartResult is the claimed idea; Previous is the claim that was taken
// over, nil when there was none or it was the caller's own.
type IdeaStartResult struct {
	Idea     domain.Idea
	Previous *domain.IdeaClaim
}

// StartIdea sets the idea doing and records the caller's claim. A live claim
// of another session (younger than domain.IdeaClaimStaleAfter) refuses the
// start unless TakeOver is set; a stale claim never blocks. Starting the
// caller's own claim again refreshes it.
func (a *App) StartIdea(ctx context.Context, input IdeaStartInput) (IdeaStartResult, error) {
	if err := input.Actor.validate(); err != nil {
		return IdeaStartResult{}, err
	}
	if err := input.Actor.requireSession("start"); err != nil {
		return IdeaStartResult{}, err
	}
	now := a.now().UTC().Truncate(time.Second)
	machine := cutMachine(strings.TrimSpace(a.cfg.EffectiveMachineID()), domain.MaxAttributionHarnessBytes)
	var previous *domain.IdeaClaim
	idea, err := a.mutateIdeaBacklog(ctx, input.ID, func(idea *domain.Idea) error {
		if idea.Status.Terminal() {
			return domain.NewValidationError("idea.status",
				fmt.Sprintf("idea %s is %s; reopen it before starting it", idea.ID, idea.Status))
		}
		if input.Actor.hasSession() && idea.Deferred != nil && idea.Deferred.Session == input.Actor.Session {
			return fmt.Errorf("%w: idea %s was deferred by this session; do it within the task or leave it deferred",
				domain.ErrForbidden, idea.ID)
		}
		from := idea.Status
		if live := idea.LiveClaim(); live != nil {
			from = live.From
			if !input.Actor.holds(live) {
				if !live.Stale(now) && !input.TakeOver {
					return &IdeaClaimConflictError{ID: idea.ID, Holder: *live, Action: "start"}
				}
				held := *live
				previous = &held
			}
		}
		if from == domain.IdeaDoing || from == "" {
			from = domain.IdeaOpen
		}
		idea.Status = domain.IdeaDoing
		idea.Claim = &domain.IdeaClaim{
			Session: input.Actor.Session, Harness: input.Actor.Harness,
			Machine: machine, At: now, From: from,
		}
		return nil
	})
	return IdeaStartResult{Idea: idea, Previous: previous}, err
}

// IdeaReleaseInput gives up a claim.
type IdeaReleaseInput struct {
	ID    string
	Actor IdeaActor
}

// ReleaseIdea clears the claim and puts the idea back to the status it had
// before start (open or someday). An agent releases only its own live claim
// or a stale one; the owner releases any claim.
func (a *App) ReleaseIdea(ctx context.Context, input IdeaReleaseInput) (domain.Idea, error) {
	if err := input.Actor.validate(); err != nil {
		return domain.Idea{}, err
	}
	if err := input.Actor.requireSession("release"); err != nil {
		return domain.Idea{}, err
	}
	now := a.now().UTC()
	return a.mutateIdeaBacklog(ctx, input.ID, func(idea *domain.Idea) error {
		live := idea.LiveClaim()
		if live == nil {
			return domain.NewValidationError("idea.claim", fmt.Sprintf("idea %s is not claimed", idea.ID))
		}
		if input.Actor.Agent() && !input.Actor.holds(live) && !live.Stale(now) {
			return &IdeaClaimConflictError{ID: idea.ID, Holder: *live, Action: "release"}
		}
		back := live.From
		if back != domain.IdeaSomeday {
			back = domain.IdeaOpen
		}
		idea.Status = back
		idea.Claim = nil
		return nil
	})
}

// ---------------------------------------------------------------------------
// done / confirm / accept

// IdeaCompleteInput marks one idea done.
type IdeaCompleteInput struct {
	ID     string
	Note   string
	Commit string
	Actor  IdeaActor
}

// CompleteIdea marks an idea done and records how. An agent with a session
// may complete only an idea it claimed itself. An agent without a session
// (an MCP call without session_id, the 0.32 path) may complete an idea no
// one else holds a live claim on. Either way the completion is the agent's
// and stays unconfirmed until the owner confirms it. The owner completes any
// open, doing or someday idea, confirmed.
func (a *App) CompleteIdea(ctx context.Context, input IdeaCompleteInput) (domain.Idea, error) {
	if err := input.Actor.validate(); err != nil {
		return domain.Idea{}, err
	}
	commit := strings.ToLower(strings.TrimSpace(input.Commit))
	if commit != "" {
		if err := domain.ValidateIdeaCommit(commit); err != nil {
			return domain.Idea{}, err
		}
	}
	note := redactEditedText(input.Note)
	now := a.now().UTC().Truncate(time.Second)
	return a.mutateIdeaBacklog(ctx, input.ID, func(idea *domain.Idea) error {
		if !domain.CanTransition(idea.Status, domain.IdeaDone) {
			return domain.NewValidationError("idea.status",
				fmt.Sprintf("cannot move an idea from %s to done", idea.Status))
		}
		completion := domain.IdeaCompletion{Commit: commit, By: domain.IdeaCompletedByOwner, Confirmed: true}
		if input.Actor.Agent() {
			live := idea.LiveClaim()
			switch {
			case input.Actor.hasSession() && (live == nil || !live.SameHolder(input.Actor.Session)):
				return fmt.Errorf("%w: an agent session may mark done only an idea it started itself; idea %s is not claimed by this session; start it first: brain_idea action=start, or ask the owner",
					domain.ErrForbidden, idea.ID)
			case !input.Actor.hasSession() && live != nil && !live.Stale(now):
				return &IdeaClaimConflictError{ID: idea.ID, Holder: *live, Action: "done"}
			}
			completion = domain.IdeaCompletion{
				Session: input.Actor.Session, Harness: input.Actor.Harness, Commit: commit,
				By: domain.IdeaCompletedByAgent, Confirmed: false,
			}
		}
		idea.Status = domain.IdeaDone
		if idea.CompletedAt == nil {
			idea.CompletedAt = &now
		}
		if strings.TrimSpace(note) != "" {
			idea.CompletionNote = note
		}
		idea.Completion = &completion
		idea.Claim = nil
		return nil
	})
}

// IdeaOwnerBatchInput selects the ideas of an owner action: explicit ids, or
// every eligible idea of one project with All.
type IdeaOwnerBatchInput struct {
	IDs       []string
	All       bool
	ProjectID string
	Actor     IdeaActor
}

// IdeaBatchSkip is an id an owner action left unchanged, with the reason.
type IdeaBatchSkip struct {
	ID     string
	Reason string
}

// IdeaOwnerBatchResult lists the changed ideas and the skipped ids.
type IdeaOwnerBatchResult struct {
	Changed []domain.Idea
	Skipped []IdeaBatchSkip
}

// ConfirmIdeas confirms agents' completions. It is refused for an agent
// session in code: an agent never confirms its own work.
func (a *App) ConfirmIdeas(ctx context.Context, input IdeaOwnerBatchInput) (IdeaOwnerBatchResult, error) {
	return a.ownerIdeaBatch(ctx, "confirm", input, domain.Idea.AwaitingConfirmation,
		"not a done idea awaiting confirmation", func(idea *domain.Idea) {
			idea.Completion.Confirmed = true
		})
}

// AcceptIdeas accepts agents' deferred ideas: the item becomes reviewed. An
// explicit id also accepts an unreviewed agent idea that lost its deferred
// block (an older engine rewrote the file); --all takes only the deferred
// ones the review lists. It is refused for an agent in code: an agent cannot
// accept its own deferred items.
func (a *App) AcceptIdeas(ctx context.Context, input IdeaOwnerBatchInput) (IdeaOwnerBatchResult, error) {
	return a.ownerIdeaBatch(ctx, "accept", input, ideaAcceptable,
		"not an unreviewed agent idea awaiting acceptance", func(idea *domain.Idea) {
			idea.Reviewed = true
		})
}

// ideaAcceptable is a live idea an agent wrote that the owner has not
// reviewed: a deferred one, or one whose deferred block an older engine
// dropped.
func ideaAcceptable(idea domain.Idea) bool {
	return idea.AwaitingAcceptance() || (!idea.Status.Terminal() && idea.Provenance.Origin == domain.OriginAgent && idea.Provenance.NeedsReview())
}

func (a *App) ownerIdeaBatch(ctx context.Context, action string, input IdeaOwnerBatchInput,
	eligible func(domain.Idea) bool, notEligible string, apply func(*domain.Idea)) (IdeaOwnerBatchResult, error) {
	if input.Actor.Agent() {
		return IdeaOwnerBatchResult{}, errOwnerAction(action)
	}
	listEligible := eligible
	if action == "accept" {
		listEligible = domain.Idea.AwaitingAcceptance
	}
	ids, err := a.ownerBatchIDs(ctx, action, input, listEligible)
	if err != nil {
		return IdeaOwnerBatchResult{}, err
	}
	// A batch is not all-or-nothing: each id is changed or skipped on its
	// own, and an idea of a protected project is skipped ("protected") so one
	// protected id neither fails the call after earlier writes nor hides the
	// later ids.
	result := IdeaOwnerBatchResult{Changed: []domain.Idea{}, Skipped: []IdeaBatchSkip{}}
	for _, id := range ids {
		var skipped bool
		idea, err := a.mutateIdeaBacklog(ctx, id, func(idea *domain.Idea) error {
			if !eligible(*idea) {
				skipped = true
				return errBatchSkip
			}
			apply(idea)
			return nil
		})
		switch {
		case skipped:
			result.Skipped = append(result.Skipped, IdeaBatchSkip{ID: id, Reason: notEligible})
		case errors.Is(err, domain.ErrNotFound):
			result.Skipped = append(result.Skipped, IdeaBatchSkip{ID: id, Reason: "not found"})
		case errors.As(err, new(*domain.ProtectedError)):
			result.Skipped = append(result.Skipped, IdeaBatchSkip{ID: id, Reason: ideaBatchProtected})
		case err != nil:
			return result, err
		default:
			result.Changed = append(result.Changed, idea)
		}
	}
	return result, nil
}

// ideaBatchProtected is the skip reason of an idea in a protected project.
const ideaBatchProtected = "protected"

// errBatchSkip aborts one mutation of a batch without writing.
var errBatchSkip = errors.New("idea batch: not eligible")

func (a *App) ownerBatchIDs(ctx context.Context, action string, input IdeaOwnerBatchInput, eligible func(domain.Idea) bool) ([]string, error) {
	if input.All == (len(input.IDs) > 0) {
		return nil, domain.NewValidationError("ids", action+" takes idea ids or --all --project <id>, not both and not neither")
	}
	if !input.All {
		ids := make([]string, 0, len(input.IDs))
		for _, id := range input.IDs {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
	if strings.TrimSpace(input.ProjectID) == "" {
		return nil, domain.NewValidationError("project", action+" --all needs --project <id>")
	}
	// --all over a protected project is refused before anything is written.
	if _, err := a.ideaStore(); err != nil {
		return nil, err
	}
	project, _, err := a.resolveIdeaProject(ctx, input.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := a.checkWriteProtection(project.ID, recordDataPath(project.ID, ports.RecordIdea, ""), false); err != nil {
		return nil, err
	}
	list, err := a.ListIdeas(ctx, IdeaListOptions{ProjectID: project.ID, SkipProblems: true})
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, idea := range list.Ideas {
		if eligible(idea) {
			ids = append(ids, idea.ID)
		}
	}
	return ids, nil
}

// ---------------------------------------------------------------------------
// defer

// IdeaDeferInput is work an agent noticed and writes down for later.
type IdeaDeferInput struct {
	ProjectID string
	Title     string
	Why       string
	Body      string
	DueAt     *time.Time
	DueDate   string
	Priority  domain.IdeaPriority
	Tags      []string
	Actor     IdeaActor
}

// IdeaDeferResult is the deferred idea. Duplicate reports that an existing
// idea already covers the work and no new one was written.
type IdeaDeferResult struct {
	Idea          domain.Idea
	Duplicate     bool
	ProjectSource string
}

// DeferIdea records deferred work for an agent session (S9 D2): an agent
// origin, unreviewed idea, someday (open when a due is given), low priority
// unless stated. At most MaxIdeaDefersPerSession are created per session. A
// non-terminal idea of the project with the same normalised title or a
// near-duplicate text is not created again: a deferred one counts the
// sighting (seen + 1), any other is only named.
func (a *App) DeferIdea(ctx context.Context, input IdeaDeferInput) (IdeaDeferResult, error) {
	if !input.Actor.hasSession() {
		return IdeaDeferResult{}, domain.NewValidationError("session",
			"defer needs a session id (session_id, --session): it records work an agent session noticed; the owner uses add")
	}
	if err := input.Actor.validate(); err != nil {
		return IdeaDeferResult{}, err
	}
	redactAll(&input.Title, &input.Body, &input.Why)
	input.Tags = redactCopy(input.Tags)
	input.Title, input.Why = strings.TrimSpace(input.Title), strings.TrimSpace(input.Why)
	if err := domain.ValidateIdeaDeferredWhy(input.Why); err != nil {
		return IdeaDeferResult{}, err
	}
	store, err := a.ideaStore()
	if err != nil {
		return IdeaDeferResult{}, err
	}
	project, source, err := a.resolveIdeaProject(ctx, input.ProjectID)
	if err != nil {
		return IdeaDeferResult{}, err
	}
	existing, err := store.ListIdeas(ctx, ports.IdeaFilter{ProjectID: project.ID})
	if err != nil {
		return IdeaDeferResult{}, err
	}
	if match, ok := deferDuplicate(existing, input.Title, input.Body); ok {
		return a.recordDeferSighting(ctx, match, source)
	}
	if err := a.checkDeferCap(ctx, store, input.Actor.Session); err != nil {
		return IdeaDeferResult{}, err
	}
	status := domain.IdeaSomeday
	if input.DueAt != nil || strings.TrimSpace(input.DueDate) != "" {
		status = domain.IdeaOpen
	}
	priority := input.Priority
	if priority == "" {
		priority = domain.IdeaPriorityLow
	}
	now := a.now().UTC().Truncate(time.Second)
	result, err := a.AddIdea(ctx, IdeaInput{
		ProjectID: project.ID, Title: input.Title, Body: input.Body, Status: status, Priority: priority,
		DueAt: input.DueAt, DueDate: input.DueDate, Tags: input.Tags,
		Source: &domain.IdeaSource{Type: domain.IdeaSourceSession, ID: input.Actor.Session, Harness: input.Actor.Harness},
		Provenance: domain.Provenance{
			Origin: domain.OriginAgent, Reviewed: false, Trust: domain.TrustStated,
			Session: input.Actor.Session, Harness: input.Actor.Harness,
		},
		deferred: &domain.IdeaDeferred{
			Session: input.Actor.Session, Harness: input.Actor.Harness, Why: input.Why, Seen: 1, LastSeenAt: now,
		},
	})
	if err != nil && result.Idea.ID == "" {
		return IdeaDeferResult{}, err
	}
	return IdeaDeferResult{Idea: result.Idea, ProjectSource: source}, err
}

// recordDeferSighting counts another sighting of an existing deferred idea.
// An idea without the marker (the owner's own) is only named, never changed.
func (a *App) recordDeferSighting(ctx context.Context, match domain.Idea, source string) (IdeaDeferResult, error) {
	if match.Deferred == nil {
		return IdeaDeferResult{Idea: match, Duplicate: true, ProjectSource: source}, nil
	}
	now := a.now().UTC().Truncate(time.Second)
	idea, err := a.mutateIdeaBacklog(ctx, match.ID, func(idea *domain.Idea) error {
		if idea.Deferred == nil {
			return nil
		}
		deferred := *idea.Deferred
		if deferred.Seen < maxIdeaDeferredSeen {
			deferred.Seen++
		}
		deferred.LastSeenAt = now
		idea.Deferred = &deferred
		return nil
	})
	if err != nil && idea.ID == "" {
		return IdeaDeferResult{}, err
	}
	return IdeaDeferResult{Idea: idea, Duplicate: true, ProjectSource: source}, err
}

// checkDeferCap counts the ideas this session deferred, across projects and
// their trash, from the store.
func (a *App) checkDeferCap(ctx context.Context, store ports.IdeaStore, session string) error {
	all, err := store.ListIdeas(ctx, ports.IdeaFilter{})
	if err != nil {
		return err
	}
	if lister, ok := store.(ports.TrashedIdeaLister); ok {
		projects, err := a.deps.Store.ListProjects(ctx)
		if err != nil {
			return err
		}
		for _, project := range projects {
			trashed, err := lister.ListTrashedIdeas(ctx, project.ID)
			if err != nil {
				return err
			}
			all = append(all, trashed...)
		}
	}
	count := 0
	counted := map[string]bool{}
	for _, idea := range all {
		if idea.Deferred != nil && idea.Deferred.Session == session && !counted[idea.ID] {
			counted[idea.ID] = true
			count++
		}
	}
	if count >= MaxIdeaDefersPerSession {
		return domain.NewValidationError("defer",
			fmt.Sprintf("this session already deferred %d ideas (at most %d per session); mention further work in the handoff instead", count, MaxIdeaDefersPerSession))
	}
	return nil
}

// deferDuplicate finds a non-terminal idea that already covers the work: the
// same normalised title, the same normalised text, or a near-duplicate by the
// detectors `brain duplicates` uses for records. Done and dropped ideas never
// block a new one.
func deferDuplicate(ideas []domain.Idea, title, body string) (domain.Idea, bool) {
	candidate := newDupRecord("", time.Time{}, title, body, false)
	for _, idea := range ideas {
		if idea.Status.Terminal() {
			continue
		}
		existing := newDupRecord(idea.ID, idea.CreatedAt, idea.Title, idea.Body, false)
		if candidate.title != "" && candidate.title == existing.title {
			return idea, true
		}
		if candidate.fingerprint == existing.fingerprint {
			return idea, true
		}
		if _, _, ok := duplicatePair(existing, candidate); ok {
			return idea, true
		}
	}
	return domain.Idea{}, false
}

// ---------------------------------------------------------------------------
// match

// IdeaMatchOptions ranks a project's live ideas against free text.
type IdeaMatchOptions struct {
	ProjectID string
	Text      string
	Limit     int
}

// IdeaMatch is one ranked idea.
type IdeaMatch struct {
	Idea  domain.Idea
	Score float64
}

// IdeaMatchResult is the ranked answer. Note explains an empty answer caused
// by an unusable index; it is never an error.
type IdeaMatchResult struct {
	ProjectID     string
	ProjectSource string
	Matches       []IdeaMatch
	Note          string
}

// MatchIdeas ranks the project's open, doing and someday ideas against text
// with the lexical full-text index and its support gate: an answer that is
// not even related returns nothing. It is read-only and local (no index
// repair, no embedding call even when hybrid search is configured), returns at most MaxIdeaMatchLimit
// ideas and falls back to an empty answer with a note when the index cannot
// be used. Ideas stay out of `brain context` and the session bootstrap.
func (a *App) MatchIdeas(ctx context.Context, opts IdeaMatchOptions) (IdeaMatchResult, error) {
	store, err := a.ideaStore()
	if err != nil {
		return IdeaMatchResult{}, err
	}
	text := strings.TrimSpace(opts.Text)
	if text == "" {
		return IdeaMatchResult{}, domain.NewValidationError("text", "is required")
	}
	limit := opts.Limit
	switch {
	case limit < 0:
		return IdeaMatchResult{}, domain.NewValidationError("limit", fmt.Sprintf("must be between 1 and %d", MaxIdeaMatchLimit))
	case limit == 0:
		limit = DefaultIdeaMatchLimit
	case limit > MaxIdeaMatchLimit:
		limit = MaxIdeaMatchLimit
	}
	project, source, err := a.resolveIdeaProject(ctx, opts.ProjectID)
	if err != nil {
		return IdeaMatchResult{}, err
	}
	result := IdeaMatchResult{ProjectID: project.ID, ProjectSource: source, Matches: []IdeaMatch{}}
	live, err := store.ListIdeas(ctx, ports.IdeaFilter{
		ProjectID: project.ID,
		Statuses:  []domain.IdeaStatus{domain.IdeaOpen, domain.IdeaDoing, domain.IdeaSomeday},
	})
	if err != nil {
		return IdeaMatchResult{}, err
	}
	if len(live) == 0 {
		return result, nil
	}
	byID := make(map[string]domain.Idea, len(live))
	for _, idea := range live {
		byID[idea.ID] = idea
	}
	// match must stay side-effect free and local: it never starts an index
	// repair (SearchWithReport would) and never sends the task text to an
	// embedding provider, so it reads the lexical projection as it is.
	if a.deps.Index == nil {
		result.Note = "the search index could not be used: no local index"
		return result, nil
	}
	if a.indexDirty() {
		// Answer from the projection as it is; the next ordinary search or
		// brain index repairs it.
		result.Note = "index is stale; results may miss recent ideas"
	}
	report, err := a.searchLocal(ctx, SearchOptions{
		Text: text, ProjectID: project.ID, Kinds: []string{ports.RecordIdea},
		Limit: ideaMatchCandidates, IncludeStubs: true, Hybrid: SearchHybridOff,
	})
	if err != nil {
		result.Note = "the search index could not be used: " + err.Error()
		return result, nil
	}
	if report.Support.Tier == SupportNone {
		return result, nil
	}
	seen := map[string]bool{}
	for _, hit := range report.Hits {
		id := hit.ID
		if slash := strings.LastIndex(id, "/"); slash >= 0 {
			id = id[slash+1:]
		}
		idea, ok := byID[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		result.Matches = append(result.Matches, IdeaMatch{Idea: idea, Score: hit.Score})
		if len(result.Matches) == limit {
			break
		}
	}
	return result, nil
}
