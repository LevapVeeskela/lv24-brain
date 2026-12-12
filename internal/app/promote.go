package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// PromoteOptions selects one proposal and how to promote or dismiss it.
// Promotion is the only path from the machine-local proposal zone into curated
// decisions, attempts and notes.
type PromoteOptions struct {
	// ProposalID is the deterministic proposal id.
	ProposalID string
	// ProjectID scopes the lookup; empty searches every registered project.
	ProjectID string
	// As overrides the record kind the proposal selected; empty keeps it.
	As domain.ProposalKind
	// Status is the promoted decision status (proposed or accepted). It is
	// rejected for attempts and notes.
	Status domain.DecisionStatus
	// Title overrides the proposal title on the created record.
	Title string
	// Dismiss marks the proposal dismissed instead of promoting it.
	Dismiss bool
	// Force allows a stale or orphan proposal.
	Force bool
	// Yes confirms promotion from a local-only source.
	Yes bool
	// AllowProtected overrides the protected project and glob refusal. A
	// protected project can still be dismissed: dismissal writes no record.
	AllowProtected bool
	// AllowDuplicate promotes even though a curated record already holds the
	// same normalized text, or a live record of another project already
	// carries the memory's external id (ErrImportedElsewhere). It is the
	// explicit CLI override.
	AllowDuplicate bool
	// DryRun reports what would happen without writing a record or status.
	DryRun bool
	// identityReady is set by a caller that already confirmed the identity
	// map is usable (bulk promotion checks it once per run).
	identityReady bool
}

// PromoteRecord identifies the curated record a promotion created (or would
// create during --dry-run).
type PromoteRecord struct {
	Kind  domain.ProposalKind
	ID    string
	Title string
}

// PromoteResult is the promotion outcome. Already is true for an idempotent
// rerun, including the record-first crash repair path.
type PromoteResult struct {
	Proposal  domain.Proposal
	Record    PromoteRecord
	Already   bool
	Dismissed bool
	DryRun    bool
	// RecordMissing is true for an already promoted proposal whose record is
	// not among the live records (trashed or deleted). The result stays
	// idempotent; ReopenProposal or a restore of the record is the way out.
	RecordMissing bool
}

// Promote creates one curated record from a pending proposal, or dismisses the
// proposal. It writes through the ordinary Decision/Attempt/Note use cases and
// records source.proposal_id, so a retry never duplicates the record: the
// record is created first and the proposal status is repaired afterwards.
//
// When the proposal store implements ports.ProposalLocker, the whole
// load-decide-write window for one (project, proposal) runs under that lock, so
// two concurrent promotions of the same pending proposal cannot both pass the
// idempotency scan and each write a record. Stores without the port (server
// mode has no proposals) keep the previous single-writer behavior.
func (a *App) Promote(ctx context.Context, opts PromoteOptions) (PromoteResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PromoteResult{}, err
	}
	if a.deps.Proposals == nil {
		return PromoteResult{}, notImplemented("promote: proposal store")
	}
	if a.deps.Store == nil {
		return PromoteResult{}, notImplemented("promote: store")
	}
	proposalID := strings.TrimSpace(opts.ProposalID)
	if err := domain.ValidateProposalID("proposal.id", proposalID); err != nil {
		return PromoteResult{}, err
	}
	opts.ProposalID = proposalID
	// Resolve the project first: with --project omitted the id is looked up
	// across registered projects, which is a read-only scan. The decision
	// itself then re-reads the proposal inside the lock, so a concurrent
	// promotion cannot slip between the load and the write.
	proposal, err := a.loadProposal(ctx, opts.ProjectID, proposalID)
	if err != nil {
		return PromoteResult{}, err
	}
	if promoter, ok := a.deps.Proposals.(ports.ProposalPromoter); ok && serverPromotable(opts, proposal) {
		result, err := a.promoteOnServer(ctx, promoter, opts, proposal)
		if !errors.Is(err, ports.ErrProposalPromotionUnsupported) {
			return result, err
		}
		// An older server: promote step by step below.
	}
	result, _, err := a.promoteUnderLock(ctx, opts, proposal, nil, nil, nil, nil)
	return result, err
}

// serverPromotable reports whether a promotion can use the server's one-call
// route: a plain promotion of a decision, attempt or note candidate. A
// dismissal, a dry run, an idea and a --title override (the route takes no
// record text from the client) keep the step-by-step flow.
func serverPromotable(opts PromoteOptions, proposal domain.Proposal) bool {
	return !opts.Dismiss && !opts.DryRun && strings.TrimSpace(opts.Title) == "" &&
		proposal.Kind != domain.ProposalIdea && opts.As != domain.ProposalIdea
}

// promoteOnServer promotes through ports.ProposalPromoter (server mode): the
// server builds and writes the record and marks the proposal in one
// transaction. The checks only this machine can run (an orphaned or local-only
// source, a protected project, the configured size caps and the local identity
// index) run first, as in promoteLocked; the server repeats the stale check
// and runs its own duplicate and imported-elsewhere checks under the lock.
func (a *App) promoteOnServer(ctx context.Context, promoter ports.ProposalPromoter, opts PromoteOptions,
	proposal domain.Proposal) (PromoteResult, error) {
	targetKind, status, err := promoteTarget(proposal, opts)
	if err != nil {
		return PromoteResult{}, err
	}
	if current := proposal.StatusOrPending(); current != domain.ProposalPromoted && current != domain.ProposalDismissed {
		if err := a.promoteLocalChecks(ctx, opts, proposal, targetKind, status); err != nil {
			return PromoteResult{}, err
		}
	}
	request := ports.ProposalPromotionRequest{
		ProjectID:      proposal.ProjectID,
		ProposalID:     proposal.ID,
		As:             opts.As,
		Force:          opts.Force,
		AllowDuplicate: opts.AllowDuplicate,
	}
	if targetKind == domain.ProposalDecision {
		request.Status = opts.Status
	}
	outcome, err := promoter.PromoteProposal(ctx, request)
	if err != nil {
		return PromoteResult{}, err
	}
	return PromoteResult{
		Proposal:      outcome.Proposal,
		Record:        PromoteRecord{Kind: outcome.RecordKind, ID: outcome.RecordID, Title: outcome.Proposal.Title},
		Already:       outcome.Already,
		RecordMissing: outcome.RecordMissing,
	}, nil
}

// promoteLocalChecks runs the refusals of promoteLocked that need this
// machine's data, in its order: source health (--force, --yes), the identity
// index (--allow-duplicate) and the write's protection, validation and size
// caps (--allow-protected).
func (a *App) promoteLocalChecks(ctx context.Context, opts PromoteOptions, proposal domain.Proposal,
	kind domain.ProposalKind, status domain.DecisionStatus) error {
	health, err := a.proposalSourceHealth(ctx, proposal)
	if err != nil {
		return err
	}
	if err := healthRefusal(proposal, health, opts); err != nil {
		return err
	}
	if err := a.checkNotImportedElsewhere(ctx, proposal, opts); err != nil {
		return err
	}
	return a.checkPromoteWrite(proposal.ProjectID, promoteWriteFor(proposal, kind, status, proposal.Title, opts))
}

// promoteAdmit sees the proposal as re-read under the lock. It returns false
// to decline it (nothing is written), or true with the source health it
// already computed (nil to let promoteLocked compute it).
type promoteAdmit func(current domain.Proposal) (*proposalSourceHealth, bool)

// promoteDuplicateHook runs under the proposal lock when the promotion of the
// re-read proposal was refused as an exact duplicate or as imported elsewhere
// (dup is the refusal: domain.ErrDuplicate or ErrImportedElsewhere). Bulk
// promotion uses it to dismiss the proposal in the same lock window. An error
// it returns replaces the refusal.
type promoteDuplicateHook func(current domain.Proposal, dup error) error

// promoteLockOutcome says how far promoteUnderLock got.
type promoteLockOutcome int

const (
	// promoteLockNotEntered: the lock could not be taken, so promoteLocked
	// never ran.
	promoteLockNotEntered promoteLockOutcome = iota
	// promoteLockReadFailed: the lock was taken but the proposal could not be
	// re-read under it (for example it was deleted after the listing).
	promoteLockReadFailed
	// promoteLockDeclined: admit refused the proposal as re-read under the
	// lock; nothing was written.
	promoteLockDeclined
	// promoteLockRan: promoteLocked ran; its result and error are returned.
	promoteLockRan
)

// promoteUnderLock is the shared promotion core of single and bulk promotion:
// it takes the per-proposal lock when the store offers one, re-reads the
// proposal under it and runs promoteLocked. admit, when set, sees the re-read
// proposal first and may decline it (bulk promotion declines a proposal that
// another writer finished while the run waited for its lock). records is the
// caller's promoted-record index of the proposal's project (bulk promotion
// keeps one per run); nil builds one for this call only. candidates is the
// caller's per-kind write candidate index (bulk promotion keeps one per run);
// nil builds a one-call index in the write path. onDuplicate, when set, runs
// under the same lock after an exact-duplicate refusal.
func (a *App) promoteUnderLock(ctx context.Context, opts PromoteOptions, proposal domain.Proposal,
	admit promoteAdmit, records *promotedRecordIndex, candidates *writeCandidateIndex, onDuplicate promoteDuplicateHook) (PromoteResult, promoteLockOutcome, error) {
	decide := func(ctx context.Context, current domain.Proposal) (PromoteResult, promoteLockOutcome, error) {
		var health *proposalSourceHealth
		if admit != nil {
			admitted, ok := admit(current)
			if !ok {
				return PromoteResult{}, promoteLockDeclined, nil
			}
			health = admitted
		}
		result, err := a.promoteLocked(ctx, opts, current, health, records, candidates)
		if onDuplicate != nil && (errors.Is(err, domain.ErrDuplicate) || errors.Is(err, ErrImportedElsewhere)) {
			if hookErr := onDuplicate(current, err); hookErr != nil {
				return result, promoteLockRan, hookErr
			}
		}
		return result, promoteLockRan, err
	}
	locker, locked := a.deps.Proposals.(ports.ProposalLocker)
	if !locked {
		return decide(ctx, proposal)
	}
	var result PromoteResult
	outcome := promoteLockNotEntered
	// The promotion's writes use the context the lock hands out, so a store
	// that tracks them per claim (the server client) attributes exactly these.
	lockErr := locker.WithProposalLock(ctx, proposal.ProjectID, proposal.ID, func(ctx context.Context) error {
		current, err := a.deps.Proposals.Get(ctx, proposal.ProjectID, proposal.ID)
		if err != nil {
			outcome = promoteLockReadFailed
			return fmt.Errorf("load proposal %s: %w", proposal.ID, err)
		}
		result, outcome, err = decide(ctx, current)
		return err
	})
	if lockErr != nil {
		return result, outcome, lockErr
	}
	return result, outcome, nil
}

// promoteLocked runs the promotion decision for one already loaded proposal.
// Callers that hold the proposal lock pass the proposal as re-read under it;
// the record-first repair and idempotent rerun semantics live here. known is
// the source health of that same proposal when the caller already computed
// it; nil computes it here. records answers the record-first lookups and
// learns the record this call writes; nil builds a one-call index. candidates
// is the write candidate index kept across a bulk run; nil uses a one-call
// listing in the write path.
func (a *App) promoteLocked(ctx context.Context, opts PromoteOptions, proposal domain.Proposal,
	known *proposalSourceHealth, records *promotedRecordIndex, candidates *writeCandidateIndex) (PromoteResult, error) {
	targetKind, status, err := promoteTarget(proposal, opts)
	if err != nil {
		return PromoteResult{}, err
	}
	if records == nil {
		records = newPromotedRecordIndex(proposal.ProjectID)
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = proposal.Title
	}

	proposalStatus := proposal.StatusOrPending()
	if proposalStatus == domain.ProposalPromoted {
		record, found, err := a.findProposalRecordIn(ctx, proposal, records)
		if err != nil {
			return PromoteResult{}, err
		}
		if !found {
			// The status is authoritative even when the scan cannot see the
			// record (for example a trashed record); report what the proposal
			// retained so a rerun stays idempotent, and say that the record is
			// gone so the caller can name the ways out (restore or reopen).
			if proposal.PromotedRecordID == "" {
				return PromoteResult{}, fmt.Errorf("proposal %s is marked promoted but has no promoted record id", proposal.ID)
			}
			record = PromoteRecord{
				Kind:  proposalRecordKind(proposal.PromotedRecordID, proposal.Kind),
				ID:    proposal.PromotedRecordID,
				Title: proposal.Title,
			}
			return PromoteResult{Proposal: proposal, Record: record, Already: true, RecordMissing: true}, nil
		}
		return PromoteResult{Proposal: proposal, Record: record, Already: true}, nil
	}
	if proposalStatus == domain.ProposalDismissed {
		if opts.Dismiss {
			return PromoteResult{Proposal: proposal, Dismissed: true, Already: true}, nil
		}
		return PromoteResult{}, fmt.Errorf("%w: proposal %s is dismissed; rerun with --dismiss to confirm its status", domain.ErrConflict, proposal.ID)
	}

	// Record-first repair: a crash after AppendDecision but before SetStatus
	// leaves a pending proposal whose record already exists.
	record, found, err := a.findProposalRecordIn(ctx, proposal, records)
	if err != nil {
		return PromoteResult{}, err
	}
	if found {
		repaired, err := a.deps.Proposals.SetStatus(ctx, proposal.ProjectID, proposal.ID, domain.ProposalPromoted, record.ID)
		if err != nil {
			return PromoteResult{Proposal: proposal, Record: record, Already: true},
				fmt.Errorf("record %s exists but the proposal status could not be repaired: %w", record.ID, err)
		}
		return PromoteResult{Proposal: repaired, Record: record, Already: true}, nil
	}

	health := proposalSourceHealth{}
	if !opts.Dismiss {
		if known != nil {
			health = *known
		} else if health, err = a.proposalSourceHealth(ctx, proposal); err != nil {
			return PromoteResult{}, err
		}
		if err := healthRefusal(proposal, health, opts); err != nil {
			return PromoteResult{}, err
		}
	}

	if opts.Dismiss {
		if opts.DryRun {
			return PromoteResult{Proposal: proposal, Dismissed: true, DryRun: true}, nil
		}
		updated, err := a.deps.Proposals.SetStatus(ctx, proposal.ProjectID, proposal.ID, domain.ProposalDismissed, "")
		if err != nil {
			return PromoteResult{}, fmt.Errorf("dismiss proposal %s: %w", proposal.ID, err)
		}
		return PromoteResult{Proposal: updated, Dismissed: true}, nil
	}

	if err := a.checkNotImportedElsewhere(ctx, proposal, opts); err != nil {
		return PromoteResult{}, err
	}
	planned := PromoteRecord{Kind: targetKind, Title: title}
	if opts.DryRun {
		// The preview id is informational: the real write allocates its own
		// ULID, so a rerun reports a fresh candidate id.
		previewID, err := a.plannedRecordID(targetKind, title, a.now())
		if err != nil {
			return PromoteResult{}, err
		}
		planned.ID = previewID
		return PromoteResult{Proposal: proposal, Record: planned, DryRun: true}, nil
	}

	write := promoteWriteFor(proposal, targetKind, status, title, opts)
	switch {
	case write.decision != nil:
		result, err := a.decisionWithCandidates(ctx, *write.decision, candidates)
		if err != nil {
			return PromoteResult{}, fmt.Errorf("create decision from proposal %s: %w", proposal.ID, err)
		}
		planned = PromoteRecord{Kind: targetKind, ID: result.Decision.ID, Title: result.Decision.Title}
	case write.attempt != nil:
		result, err := a.attemptWithCandidates(ctx, *write.attempt, candidates)
		if err != nil {
			return PromoteResult{}, fmt.Errorf("create attempt from proposal %s: %w", proposal.ID, err)
		}
		planned = PromoteRecord{Kind: targetKind, ID: result.Attempt.ID, Title: result.Attempt.Title}
	case write.note != nil:
		result, err := a.noteWithCandidates(ctx, *write.note, candidates)
		if err != nil {
			return PromoteResult{}, fmt.Errorf("create note from proposal %s: %w", proposal.ID, err)
		}
		planned = PromoteRecord{Kind: targetKind, ID: result.Note.ID, Title: result.Note.Title}
	case targetKind == domain.ProposalIdea:
		// opts.Title overrides only when given: the idea's own Title section
		// is the default, not the (equal) proposal title.
		created, err := a.promoteIdea(ctx, proposal, strings.TrimSpace(opts.Title), opts.AllowProtected)
		if err != nil {
			return PromoteResult{}, err
		}
		planned = created
	default:
		return PromoteResult{}, domain.NewValidationError("proposal.kind",
			fmt.Sprintf("unknown target kind %q", targetKind))
	}
	if targetKind != domain.ProposalIdea {
		// The record exists from here on, whether or not the status update
		// below succeeds: later lookups of the same index must see it.
		records.remember(proposal.ID, planned)
	}

	updated, err := a.deps.Proposals.SetStatus(ctx, proposal.ProjectID, proposal.ID, domain.ProposalPromoted, planned.ID)
	if err != nil {
		return PromoteResult{Proposal: proposal, Record: planned},
			fmt.Errorf("record %s was created but proposal %s could not be marked promoted (rerun to repair): %w",
				planned.ID, proposal.ID, err)
	}
	return PromoteResult{Proposal: updated, Record: planned}, nil
}

// healthRefusal refuses a stale or orphaned proposal without --force and a
// local-only source without --yes.
func healthRefusal(proposal domain.Proposal, health proposalSourceHealth, opts PromoteOptions) error {
	if (health.Orphan || health.Stale) && !opts.Force {
		kind := "stale"
		if health.Orphan {
			kind = "orphaned"
		}
		return fmt.Errorf("%w: proposal %s is %s (%s); pass --force to promote it anyway",
			domain.ErrConflict, proposal.ID, kind, health.Reason)
	}
	if health.LocalOnly && !opts.Yes {
		return domain.NewValidationError("source",
			"connection "+proposal.ConnectionID+" is local-only; pass --yes to confirm that its content may enter curated records")
	}
	return nil
}

// promoteTarget validates --as/--status/--dismiss combinations and returns the
// effective record kind and decision status.
func promoteTarget(proposal domain.Proposal, opts PromoteOptions) (domain.ProposalKind, domain.DecisionStatus, error) {
	if opts.Dismiss && (opts.As != "" || opts.Status != "" || strings.TrimSpace(opts.Title) != "") {
		return "", "", domain.NewValidationError("promote",
			"--dismiss cannot be combined with --as, --status or --title")
	}
	kind := opts.As
	if kind == "" {
		kind = proposal.Kind
	}
	if !kind.Valid() {
		return "", "", domain.NewValidationError("promote.as",
			fmt.Sprintf("unknown kind %q (use decision, attempt, note or idea)", kind))
	}
	// An idea proposal only becomes an idea, and only an idea proposal does:
	// the two shapes carry different fields.
	if (kind == domain.ProposalIdea) != (proposal.Kind == domain.ProposalIdea) {
		return "", "", domain.NewValidationError("promote.as",
			fmt.Sprintf("a %s proposal cannot be promoted as %s", proposal.Kind, kind))
	}
	status := opts.Status
	if status == "" {
		status = domain.DecisionProposed
	}
	if kind != domain.ProposalDecision && opts.Status != "" {
		return "", "", domain.NewValidationError("promote.status",
			"--status is only valid for a decision")
	}
	if opts.Status != "" && status != domain.DecisionProposed && status != domain.DecisionAccepted {
		return "", "", domain.NewValidationError("promote.status",
			fmt.Sprintf("unknown status %q (use proposed or accepted)", opts.Status))
	}
	return kind, status, nil
}

// promoteWrite is the input of the record write a promotion performs. Exactly
// one field is set for a decision, attempt or note; an idea sets none (it goes
// through promoteIdea).
type promoteWrite struct {
	decision *DecisionInput
	attempt  *AttemptInput
	note     *NoteInput
}

// promoteWriteFor builds the write input of one promotion. The mapping of
// proposal fields to record fields is domain.BuildProposalRecord, shared with
// the server's promotion route, so single and bulk promotion (and the bulk
// dry-run duplicate preview) and the server cannot drift apart.
func promoteWriteFor(proposal domain.Proposal, kind domain.ProposalKind, status domain.DecisionStatus,
	title string, opts PromoteOptions) promoteWrite {
	record, ok := domain.BuildProposalRecord(proposal, kind, status, title)
	if !ok {
		return promoteWrite{}
	}
	switch {
	case record.Decision != nil:
		d := record.Decision
		return promoteWrite{decision: &DecisionInput{
			ProjectID:      d.ProjectID,
			Title:          d.Title,
			Status:         d.Status,
			Context:        d.Context,
			Evidence:       d.Evidence,
			Source:         d.Source,
			Provenance:     d.Provenance,
			AllowProtected: opts.AllowProtected,
			AllowDuplicate: opts.AllowDuplicate,
		}}
	case record.Attempt != nil:
		t := record.Attempt
		return promoteWrite{attempt: &AttemptInput{
			ProjectID:      t.ProjectID,
			Title:          t.Title,
			Hypothesis:     t.Hypothesis,
			Result:         t.Result,
			Reason:         t.Reason,
			Source:         t.Source,
			Provenance:     t.Provenance,
			AllowProtected: opts.AllowProtected,
			AllowDuplicate: opts.AllowDuplicate,
		}}
	case record.Note != nil:
		n := record.Note
		return promoteWrite{note: &NoteInput{
			ProjectID:      n.ProjectID,
			Title:          n.Title,
			Body:           n.Body,
			Source:         n.Source,
			Provenance:     n.Provenance,
			AllowProtected: opts.AllowProtected,
			AllowDuplicate: opts.AllowDuplicate,
		}}
	}
	return promoteWrite{}
}

// dedupKey is the record kind and the normalized-text fingerprint the
// write-time duplicate check of that kind would compare, computed from the
// input exactly as Note, Decision and Attempt prepare it (redaction, title
// fallback, trimming). ok is false for an idea, which has no such check.
func (w promoteWrite) dedupKey() (kind, fingerprint string, ok bool) {
	switch {
	case w.decision != nil:
		input := *w.decision
		input.redact()
		text := decisionDedupText(domain.Decision{Title: strings.TrimSpace(input.Title), Context: input.Context,
			Alternatives: input.Alternatives, Consequences: input.Consequences})
		return ports.RecordDecision, domain.BodyFingerprint(text), true
	case w.attempt != nil:
		input := *w.attempt
		input.redact()
		text := attemptDedupText(domain.Attempt{Title: strings.TrimSpace(input.Title), Hypothesis: input.Hypothesis,
			Result: input.Result, Reason: input.Reason})
		return ports.RecordAttempt, domain.BodyFingerprint(text), true
	case w.note != nil:
		input := *w.note
		input.redact()
		text := recordDedupText(fallbackTitle(input.Title, input.Body), input.Body)
		return ports.RecordNote, domain.BodyFingerprint(text), true
	}
	return "", "", false
}

// checkPromoteWrite runs, without writing, the refusals the record write of w
// performs before it touches the store, in the same order: protection, the
// record's own validation and the configured size caps. The bulk dry run uses
// it so its prediction matches the real run. Relations and the exact-duplicate
// check are not part of it (relations are not size-capped; the duplicate
// check is predicted separately from fingerprints).
func (a *App) checkPromoteWrite(projectID string, w promoteWrite) error {
	now := a.now()
	validity := domain.Validity{ValidFrom: now.UTC()}
	switch {
	case w.decision != nil:
		input := *w.decision
		input.redact()
		title := strings.TrimSpace(input.Title)
		if err := a.checkProtectedSelector(projectID, ports.RecordDecision, title, input.AllowProtected); err != nil {
			return err
		}
		status := input.Status
		if status == "" {
			status = domain.DecisionProposed
		}
		decision := domain.Decision{ProjectID: projectID, Title: title, Status: status, Context: input.Context,
			Alternatives: input.Alternatives, Consequences: input.Consequences, Evidence: input.Evidence,
			Source: input.Source, Provenance: input.Provenance.Normalized(), Validity: validity,
			ReviewSchedule: a.newWriteSchedule(ports.RecordDecision, validity, now), CreatedAt: now, UpdatedAt: now}
		if err := decision.Validate(); err != nil {
			return err
		}
		return a.enforceCreateLimits(projectID, ports.RecordDecision, decisionWriteContent(decision), input.AllowProtected)
	case w.attempt != nil:
		input := *w.attempt
		input.redact()
		title := strings.TrimSpace(input.Title)
		if err := a.checkProtectedSelector(projectID, ports.RecordAttempt, title, input.AllowProtected); err != nil {
			return err
		}
		attempt := domain.Attempt{ProjectID: projectID, Title: title, Hypothesis: input.Hypothesis,
			Result: input.Result, Reason: input.Reason, Source: input.Source,
			Provenance: input.Provenance.Normalized(), Validity: validity,
			ReviewSchedule: a.newWriteSchedule(ports.RecordAttempt, validity, now), CreatedAt: now, UpdatedAt: now}
		if err := attempt.Validate(); err != nil {
			return err
		}
		return a.enforceCreateLimits(projectID, ports.RecordAttempt, attemptWriteContent(attempt), input.AllowProtected)
	case w.note != nil:
		input := *w.note
		input.redact()
		title := fallbackTitle(input.Title, input.Body)
		if err := a.checkProtectedSelector(projectID, ports.RecordNote, title, input.AllowProtected); err != nil {
			return err
		}
		note := domain.Note{ProjectID: projectID, Title: title, Body: input.Body, Tags: input.Tags,
			Source: input.Source, Provenance: input.Provenance.Normalized(), Validity: validity,
			ReviewSchedule: a.newWriteSchedule(ports.RecordNote, validity, now), CreatedAt: now, UpdatedAt: now}
		if err := note.Validate(); err != nil {
			return err
		}
		return a.enforceCreateLimits(projectID, ports.RecordNote, noteWriteContent(note), input.AllowProtected)
	}
	return nil
}

// loadProposal resolves the proposal's project when --project is omitted by
// searching the registered projects for the deterministic id.
func (a *App) loadProposal(ctx context.Context, projectID, proposalID string) (domain.Proposal, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID != "" {
		project, err := a.ensureProject(ctx, projectID, false)
		if err != nil {
			return domain.Proposal{}, err
		}
		proposal, err := a.deps.Proposals.Get(ctx, project.ID, proposalID)
		if err != nil {
			return domain.Proposal{}, fmt.Errorf("load proposal %s: %w", proposalID, err)
		}
		return proposal, nil
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return domain.Proposal{}, err
	}
	for _, project := range projects {
		proposal, err := a.deps.Proposals.Get(ctx, project.ID, proposalID)
		if err == nil {
			return proposal, nil
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return domain.Proposal{}, fmt.Errorf("load proposal %s: %w", proposalID, err)
		}
	}
	return domain.Proposal{}, fmt.Errorf("load proposal %s: %w", proposalID, domain.ErrNotFound)
}

// findProposalRecord finds the record an earlier promotion of proposal created:
// an idea for an idea proposal, otherwise a decision, attempt or note.
func (a *App) findProposalRecord(ctx context.Context, proposal domain.Proposal) (PromoteRecord, bool, error) {
	return a.findProposalRecordIn(ctx, proposal, nil)
}

// findProposalRecordIn is findProposalRecord answered from records, an index
// of the proposal's project that the caller keeps across lookups (nil builds
// a one-call index). Idea proposals are not indexed: they scan the ideas.
func (a *App) findProposalRecordIn(ctx context.Context, proposal domain.Proposal,
	records *promotedRecordIndex) (PromoteRecord, bool, error) {
	if proposal.Kind == domain.ProposalIdea {
		return a.findPromotedIdea(ctx, proposal.ProjectID, proposal.ID)
	}
	if records == nil {
		records = newPromotedRecordIndex(proposal.ProjectID)
	}
	return records.lookup(ctx, a, proposal.ProjectID, proposal.ID)
}

// findPromotedRecord scans curated records for source.proposal_id. The scan is
// what makes promotion idempotent across a crash between the record write and
// the proposal status update. It is a one-call promotedRecordIndex, so the
// match rule has a single implementation.
func (a *App) findPromotedRecord(ctx context.Context, projectID, proposalID string) (PromoteRecord, bool, error) {
	return newPromotedRecordIndex(projectID).lookup(ctx, a, projectID, proposalID)
}

// promotedRecordStages is the scan order of the match rule: decisions, then
// attempts, then notes. The first record in that order (and in listing order
// within a kind) whose source.proposal_id equals the proposal id wins.
var promotedRecordStages = [...]domain.ProposalKind{domain.ProposalDecision, domain.ProposalAttempt, domain.ProposalNote}

// promotedRecordIndex maps source.proposal_id to the curated decision, attempt
// or note that carries it, for one project. It replaces a full scan per
// proposal with one listing per kind per index: bulk promotion keeps one index
// for its whole run, a single promotion builds one for its call.
//
// The index is built lazily, one kind at a time in promotedRecordStages order,
// and a lookup stops at the first kind that holds the id, so it lists exactly
// what the former scan listed for that lookup (including which listing error
// it surfaces). A failed listing leaves the kinds before it in place; the next
// lookup retries the failed kind. It holds ids and titles only, never bodies.
// Only live records are listed (the stores' List* contract), so a trashed
// record is not found, exactly as before.
type promotedRecordIndex struct {
	projectID string
	// stages is the number of kinds of promotedRecordStages already listed.
	stages  int
	records map[string]PromoteRecord
}

func newPromotedRecordIndex(projectID string) *promotedRecordIndex {
	return &promotedRecordIndex{projectID: projectID, records: map[string]PromoteRecord{}}
}

// lookup returns the record holding proposalID in projectID. A project other
// than the index's own resets it (bulk runs are single-project; this keeps a
// misuse correct rather than wrong).
func (x *promotedRecordIndex) lookup(ctx context.Context, a *App, projectID, proposalID string) (PromoteRecord, bool, error) {
	if projectID != x.projectID {
		*x = *newPromotedRecordIndex(projectID)
	}
	for {
		if record, ok := x.records[proposalID]; ok {
			return record, true, nil
		}
		if x.stages == len(promotedRecordStages) {
			return PromoteRecord{}, false, nil
		}
		if err := x.listStage(ctx, a); err != nil {
			return PromoteRecord{}, false, err
		}
	}
}

// listStage lists the next kind of promotedRecordStages into the index. A
// proposal id already held by an earlier kind keeps that record.
func (x *promotedRecordIndex) listStage(ctx context.Context, a *App) error {
	kind := promotedRecordStages[x.stages]
	switch kind {
	case domain.ProposalDecision:
		decisions, err := a.listDecisions(ctx, x.projectID)
		if err != nil {
			return err
		}
		for _, decision := range decisions {
			x.add(decision.Source, PromoteRecord{Kind: kind, ID: decision.ID, Title: decision.Title})
		}
	case domain.ProposalAttempt:
		attempts, err := a.listAttempts(ctx, x.projectID)
		if err != nil {
			return err
		}
		for _, attempt := range attempts {
			x.add(attempt.Source, PromoteRecord{Kind: kind, ID: attempt.ID, Title: attempt.Title})
		}
	case domain.ProposalNote:
		notes, err := a.listNotes(ctx, x.projectID)
		if err != nil {
			return err
		}
		for _, note := range notes {
			x.add(note.Source, PromoteRecord{Kind: kind, ID: note.ID, Title: note.Title})
		}
	}
	x.stages++
	return nil
}

// add keeps the first record of a proposal id (a record without a source
// carries no proposal id and is skipped, as the scan skipped it).
func (x *promotedRecordIndex) add(source *domain.SourceRef, record PromoteRecord) {
	if source == nil {
		return
	}
	if _, held := x.records[source.ProposalID]; !held {
		x.records[source.ProposalID] = record
	}
}

// remember records a decision, attempt or note this process just wrote for
// proposalID. A record of a kind the index has not listed yet is skipped: that
// later listing returns it from the store, and adding it early could let it
// shadow a record of an earlier kind that is not listed yet either.
func (x *promotedRecordIndex) remember(proposalID string, record PromoteRecord) {
	stage := slices.Index(promotedRecordStages[:], record.Kind)
	if stage < 0 || stage >= x.stages {
		return
	}
	if _, held := x.records[proposalID]; !held {
		x.records[proposalID] = record
	}
}

// plannedRecordID previews the id of the record a promotion would create. The
// real write allocates its own ULID, so the preview is informational.
func (a *App) plannedRecordID(kind domain.ProposalKind, title string, now time.Time) (string, error) {
	if kind == domain.ProposalIdea {
		return domain.NewIdeaID(now, title)
	}
	ulid, err := domain.NewULID(now)
	if err != nil {
		return "", err
	}
	return domain.NewRecordID(string(kind), now, domain.Slugify(title), ulid), nil
}

// promotedProvenance is domain.PromotedProvenance.
func promotedProvenance() domain.Provenance { return domain.PromotedProvenance() }

// proposalRecordKind recovers the kind from a curated record id prefix, which
// is needed when the record itself is no longer listed. A local id is
// "<kind>-...", a server id "<kind>_<hex>".
func proposalRecordKind(recordID string, fallback domain.ProposalKind) domain.ProposalKind {
	return domain.RecordKindOfID(recordID, fallback)
}

func promoteDecisionContext(proposal domain.Proposal) string {
	return domain.ProposalDecisionContext(proposal)
}

func promoteAttemptHypothesis(proposal domain.Proposal) string {
	return domain.ProposalAttemptHypothesis(proposal)
}

func promoteAttemptReason(proposal domain.Proposal) string {
	return domain.ProposalAttemptReason(proposal)
}

// ErrImportedElsewhere refuses the promotion of a memory proposal whose
// external id a live record of another project already carries (two
// connections over one store, mapped to different projects): promoting it
// would put the same memory into two projects. The error text never names
// the other project or its record. The server's promotion route checks the
// caller's own earlier promotions only and names that record in the error's
// details when the caller may still read it.
var ErrImportedElsewhere = ports.ErrImportedElsewhere

// checkNotImportedElsewhere applies the identity check of follow-up F1 at
// promotion time, under the proposal lock: the digest checked the memory when
// it proposed it, but another connection may have imported it into another
// project since. AllowDuplicate overrides it.
func (a *App) checkNotImportedElsewhere(ctx context.Context, proposal domain.Proposal, opts PromoteOptions) error {
	if opts.AllowDuplicate || proposal.Rule != ProposalRuleMemory || strings.TrimSpace(proposal.ExternalID) == "" {
		return nil
	}
	if !opts.identityReady {
		if err := a.checkIdentityMap(ctx); err != nil {
			return err
		}
	}
	live, err := a.liveIdentity(ctx, proposal.ProjectID, identityForms(proposal.ExternalID))
	if err != nil {
		return err
	}
	if live == identityLiveElsewhere {
		return fmt.Errorf("%w: %w (proposal %s); dismiss it, or pass --allow-duplicate to promote it anyway",
			domain.ErrConflict, ErrImportedElsewhere, proposal.ID)
	}
	return nil
}
