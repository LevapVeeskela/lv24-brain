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
	// same normalized text. It is the explicit CLI override.
	AllowDuplicate bool
	// DryRun reports what would happen without writing a record or status.
	DryRun bool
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
	result, _, err := a.promoteUnderLock(ctx, opts, proposal, nil)
	return result, err
}

// promoteAdmit sees the proposal as re-read under the lock. It returns false
// to decline it (nothing is written), or true with the source health it
// already computed (nil to let promoteLocked compute it).
type promoteAdmit func(current domain.Proposal) (*proposalSourceHealth, bool)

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
// another writer finished while the run waited for its lock).
func (a *App) promoteUnderLock(ctx context.Context, opts PromoteOptions, proposal domain.Proposal,
	admit promoteAdmit) (PromoteResult, promoteLockOutcome, error) {
	decide := func(current domain.Proposal) (PromoteResult, promoteLockOutcome, error) {
		var health *proposalSourceHealth
		if admit != nil {
			admitted, ok := admit(current)
			if !ok {
				return PromoteResult{}, promoteLockDeclined, nil
			}
			health = admitted
		}
		result, err := a.promoteLocked(ctx, opts, current, health)
		return result, promoteLockRan, err
	}
	locker, locked := a.deps.Proposals.(ports.ProposalLocker)
	if !locked {
		return decide(proposal)
	}
	var result PromoteResult
	outcome := promoteLockNotEntered
	lockErr := locker.WithProposalLock(ctx, proposal.ProjectID, proposal.ID, func() error {
		current, err := a.deps.Proposals.Get(ctx, proposal.ProjectID, proposal.ID)
		if err != nil {
			outcome = promoteLockReadFailed
			return fmt.Errorf("load proposal %s: %w", proposal.ID, err)
		}
		result, outcome, err = decide(current)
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
// it; nil computes it here.
func (a *App) promoteLocked(ctx context.Context, opts PromoteOptions, proposal domain.Proposal,
	known *proposalSourceHealth) (PromoteResult, error) {
	targetKind, status, err := promoteTarget(proposal, opts)
	if err != nil {
		return PromoteResult{}, err
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = proposal.Title
	}

	proposalStatus := proposal.StatusOrPending()
	if proposalStatus == domain.ProposalPromoted {
		record, found, err := a.findProposalRecord(ctx, proposal)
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
	record, found, err := a.findProposalRecord(ctx, proposal)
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
		if health.Orphan || health.Stale {
			if !opts.Force {
				kind := "stale"
				if health.Orphan {
					kind = "orphaned"
				}
				return PromoteResult{}, fmt.Errorf("%w: proposal %s is %s (%s); pass --force to promote it anyway",
					domain.ErrConflict, proposal.ID, kind, health.Reason)
			}
		}
		if health.LocalOnly && !opts.Yes {
			return PromoteResult{}, domain.NewValidationError("source",
				"connection "+proposal.ConnectionID+" is local-only; pass --yes to confirm that its content may enter curated records")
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
		result, err := a.Decision(ctx, *write.decision)
		if err != nil {
			return PromoteResult{}, fmt.Errorf("create decision from proposal %s: %w", proposal.ID, err)
		}
		planned = PromoteRecord{Kind: targetKind, ID: result.Decision.ID, Title: result.Decision.Title}
	case write.attempt != nil:
		result, err := a.Attempt(ctx, *write.attempt)
		if err != nil {
			return PromoteResult{}, fmt.Errorf("create attempt from proposal %s: %w", proposal.ID, err)
		}
		planned = PromoteRecord{Kind: targetKind, ID: result.Attempt.ID, Title: result.Attempt.Title}
	case write.note != nil:
		result, err := a.Note(ctx, *write.note)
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

	updated, err := a.deps.Proposals.SetStatus(ctx, proposal.ProjectID, proposal.ID, domain.ProposalPromoted, planned.ID)
	if err != nil {
		return PromoteResult{Proposal: proposal, Record: planned},
			fmt.Errorf("record %s was created but proposal %s could not be marked promoted (rerun to repair): %w",
				planned.ID, proposal.ID, err)
	}
	return PromoteResult{Proposal: updated, Record: planned}, nil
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

// promoteWriteFor builds the write input of one promotion. It is the single
// place that maps proposal fields to record fields, so single and bulk
// promotion (and the bulk dry-run duplicate preview) cannot drift apart.
func promoteWriteFor(proposal domain.Proposal, kind domain.ProposalKind, status domain.DecisionStatus,
	title string, opts PromoteOptions) promoteWrite {
	source := proposalSourceRef(proposal)
	provenance := proposalProvenance(proposal)
	switch kind {
	case domain.ProposalDecision:
		return promoteWrite{decision: &DecisionInput{
			ProjectID:      proposal.ProjectID,
			Title:          title,
			Status:         status,
			Context:        promoteDecisionContext(proposal),
			Evidence:       promoteEvidence(proposal),
			Source:         source,
			Provenance:     provenance,
			AllowProtected: opts.AllowProtected,
			AllowDuplicate: opts.AllowDuplicate,
		}}
	case domain.ProposalAttempt:
		return promoteWrite{attempt: &AttemptInput{
			ProjectID:      proposal.ProjectID,
			Title:          title,
			Hypothesis:     promoteAttemptHypothesis(proposal),
			Result:         proposalSection(proposal, "Result"),
			Reason:         promoteAttemptReason(proposal),
			Source:         source,
			Provenance:     provenance,
			AllowProtected: opts.AllowProtected,
			AllowDuplicate: opts.AllowDuplicate,
		}}
	case domain.ProposalNote:
		body := proposalNoteBody(proposal)
		if strings.TrimSpace(body) == "" {
			body = title
		}
		return promoteWrite{note: &NoteInput{
			ProjectID:      proposal.ProjectID,
			Title:          title,
			Body:           body,
			Source:         source,
			Provenance:     provenance,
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
	if proposal.Kind == domain.ProposalIdea {
		return a.findPromotedIdea(ctx, proposal.ProjectID, proposal.ID)
	}
	return a.findPromotedRecord(ctx, proposal.ProjectID, proposal.ID)
}

// findPromotedRecord scans curated records for source.proposal_id. The scan is
// what makes promotion idempotent across a crash between the record write and
// the proposal status update.
func (a *App) findPromotedRecord(ctx context.Context, projectID, proposalID string) (PromoteRecord, bool, error) {
	decisions, err := a.listDecisions(ctx, projectID)
	if err != nil {
		return PromoteRecord{}, false, err
	}
	for _, decision := range decisions {
		if decision.Source != nil && decision.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalDecision, ID: decision.ID, Title: decision.Title}, true, nil
		}
	}
	attempts, err := a.listAttempts(ctx, projectID)
	if err != nil {
		return PromoteRecord{}, false, err
	}
	for _, attempt := range attempts {
		if attempt.Source != nil && attempt.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalAttempt, ID: attempt.ID, Title: attempt.Title}, true, nil
		}
	}
	notes, err := a.listNotes(ctx, projectID)
	if err != nil {
		return PromoteRecord{}, false, err
	}
	for _, note := range notes {
		if note.Source != nil && note.Source.ProposalID == proposalID {
			return PromoteRecord{Kind: domain.ProposalNote, ID: note.ID, Title: note.Title}, true, nil
		}
	}
	return PromoteRecord{}, false, nil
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

// promotedProvenance is the provenance of a record created from a proposal.
// Promotion is the review, so the record is reviewed; the connector stated the
// claim, so its trust is stated rather than verified.
func promotedProvenance() domain.Provenance {
	return domain.Provenance{Origin: domain.OriginConnector, Reviewed: true, Trust: domain.TrustStated}
}

// proposalProvenance is promotedProvenance except for a memory proposal
// (spec S3 §4.3): an import of another tool's memory is promoted with origin
// import and stays unreviewed, so it is quarantined (kept out of trusted
// context) until a person marks it reviewed.
func proposalProvenance(proposal domain.Proposal) domain.Provenance {
	if proposal.Rule == ProposalRuleMemory {
		return domain.Provenance{Origin: domain.OriginImport, Reviewed: false, Trust: domain.TrustStated}
	}
	return promotedProvenance()
}

// proposalRecordKind recovers the kind from a curated record id prefix, which
// is needed when the record itself is no longer listed.
func proposalRecordKind(recordID string, fallback domain.ProposalKind) domain.ProposalKind {
	for _, kind := range []domain.ProposalKind{domain.ProposalDecision, domain.ProposalAttempt, domain.ProposalNote, domain.ProposalIdea} {
		if strings.HasPrefix(recordID, string(kind)+"-") {
			return kind
		}
	}
	return fallback
}

func promoteDecisionContext(proposal domain.Proposal) string {
	for _, value := range []string{
		proposalSection(proposal, "Context"),
		proposalSection(proposal, "Hypothesis"),
		proposalSection(proposal, "Reason"),
		proposal.Body,
	} {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return proposal.Title
}

func promoteEvidence(proposal domain.Proposal) []string {
	if evidence := strings.TrimSpace(proposalSection(proposal, "Evidence")); evidence != "" {
		return []string{evidence}
	}
	return nil
}

func promoteAttemptHypothesis(proposal domain.Proposal) string {
	if hypothesis := strings.TrimSpace(proposalSection(proposal, "Hypothesis")); hypothesis != "" {
		return hypothesis
	}
	return proposal.Title
}

func promoteAttemptReason(proposal domain.Proposal) string {
	var parts []string
	for _, heading := range []string{"Reason", "Evidence"} {
		if body := strings.TrimSpace(proposalSection(proposal, heading)); body != "" {
			parts = append(parts, body)
		}
	}
	if len(parts) == 0 {
		return proposal.Body
	}
	return strings.Join(parts, "\n\n")
}
