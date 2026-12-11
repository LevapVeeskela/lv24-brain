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

// writeValidity builds the validity of a new record and checks its supersede
// references against the project before anything is written. supersededBy
// writes history: the new record is already ended (a repair import).
func (a *App) writeValidity(ctx context.Context, projectID, supersedes, supersededBy string, confidence float64, now time.Time) (domain.Validity, error) {
	validity := domain.Validity{ValidFrom: now.UTC(), Confidence: confidence}
	supersedes = strings.TrimSpace(supersedes)
	supersededBy = strings.TrimSpace(supersededBy)
	if supersedes == supersededBy && supersedes != "" {
		return domain.Validity{}, domain.NewValidationError("supersedes", "a new record cannot supersede and be superseded by the same record")
	}
	if supersedes != "" {
		if err := domain.ValidateRecordReference("supersedes", supersedes); err != nil {
			return domain.Validity{}, err
		}
		target, err := a.GetRecord(ctx, projectID, supersedes)
		if err != nil {
			return domain.Validity{}, fmt.Errorf("supersedes %s: %w", supersedes, err)
		}
		if current := strings.TrimSpace(target.Validity().SupersededBy); current != "" {
			return domain.Validity{}, domain.NewValidationError("supersedes",
				fmt.Sprintf("%s is already superseded by %s; supersede that record instead", supersedes, current))
		}
		validity.Supersedes = supersedes
	}
	if supersededBy != "" {
		if err := domain.ValidateRecordReference("superseded-by", supersededBy); err != nil {
			return domain.Validity{}, err
		}
		if _, err := a.GetRecord(ctx, projectID, supersededBy); err != nil {
			return domain.Validity{}, fmt.Errorf("superseded-by %s: %w", supersededBy, err)
		}
		validity.SupersededBy = supersededBy
		validity.ValidTo = now.UTC()
		// A repair write is created and ended at the same instant; keep the
		// documented strict order (valid_to after valid_from) by one
		// nanosecond instead of rejecting the repair.
		if !validity.ValidTo.After(validity.ValidFrom) {
			validity.ValidFrom = validity.ValidTo.Add(-time.Nanosecond)
		}
	}
	return validity, nil
}

// linkNewSupersede marks the record a new write replaces. A failure is
// reported after the new record is safely stored: the operator can finish the
// link with `brain record supersede`.
func (a *App) linkNewSupersede(ctx context.Context, projectID, supersedes, newID string) error {
	supersedes = strings.TrimSpace(supersedes)
	if supersedes == "" {
		return nil
	}
	if _, err := a.linkSupersede(ctx, projectID, supersedes, newID); err != nil {
		return fmt.Errorf("%s was written but superseding %s failed (retry with brain record supersede %s --by %s): %w",
			newID, supersedes, supersedes, newID, err)
	}
	return nil
}

// Note appends a dated note and indexes it for search.
func (a *App) Note(ctx context.Context, input NoteInput) (NoteResult, error) {
	return a.noteWithCandidates(ctx, input, nil)
}

func (a *App) noteWithCandidates(ctx context.Context, input NoteInput, candidates *writeCandidateIndex) (NoteResult, error) {
	input.redact()
	if err := a.requireStore(); err != nil {
		return NoteResult{}, err
	}
	title := fallbackTitle(input.Title, input.Body)
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordNote, title, input.AllowProtected); err != nil {
		return NoteResult{}, err
	}
	project, err := a.ensureProject(ctx, input.ProjectID, input.CreateProject)
	if err != nil {
		return NoteResult{}, err
	}
	taxonomy, err := resolveTaxonomy(input.Subtype, input.Scope, input.Topic)
	if err != nil {
		return NoteResult{}, err
	}
	if result, handled, release, upsertErr := a.prepareTopicNote(ctx, project.ID, input, taxonomy); upsertErr != nil {
		if release != nil {
			defer release()
		}
		return NoteResult{}, upsertErr
	} else if handled {
		defer release()
		return result, nil
	} else if release != nil {
		defer release()
	}
	now := a.now()
	validity, err := a.writeValidity(ctx, project.ID, input.Supersedes, input.SupersededBy, input.Confidence, now)
	if err != nil {
		return NoteResult{}, err
	}
	relations, err := a.prepareRelations(ctx, project.ID, input.ID, input.Relations)
	if err != nil {
		return NoteResult{}, err
	}
	note := domain.Note{
		ProjectID:      project.ID,
		Title:          title,
		Body:           input.Body,
		Tags:           input.Tags,
		Source:         input.Source,
		Provenance:     input.Provenance.Normalized(),
		Validity:       validity,
		Taxonomy:       taxonomy,
		Relations:      relations,
		ReviewSchedule: a.newWriteSchedule(ports.RecordNote, validity, now),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := note.Validate(); err != nil {
		return NoteResult{}, err
	}
	idx, loadErr := candidates.loadNotes(ctx, a, project.ID)
	if loadErr == nil {
		note.Relations = append(note.Relations, idx.candidateRelations(Record{Note: &note}, note.Relations)...)
	}
	if err := a.enforceCreateLimits(project.ID, ports.RecordNote, noteWriteContent(note), input.AllowProtected); err != nil {
		return NoteResult{}, err
	}
	if loadErr != nil {
		return NoteResult{}, loadErr
	}
	if prior, ok := idx.findRetry(a, noteRetryKey(note.Title, note.Body), note.Source, true); ok {
		matched := prior.(domain.Note)
		return NoteResult{Note: matched}, a.afterWrite(ctx, JournalNote, matched.ProjectID, matched.ID, matched.Title, noteDocument(matched))
	}
	if err := refuseDuplicateFromIndex(input.AllowDuplicate, validity, ports.RecordNote, project.ID, idx, recordDedupText(note.Title, note.Body)); err != nil {
		return NoteResult{}, err
	}
	slug := domain.Slugify(note.Title)
	for try := 0; try < maxRecordIDAttempts; try++ {
		id, idErr := nextRecordID("note", slug, now, input.ID, try == 0)
		if idErr != nil {
			return NoteResult{}, idErr
		}
		note.ID = id
		revision, appendErr := a.deps.Store.AppendNote(ctx, note)
		if appendErr == nil {
			note.ID = a.assignedRecordID(note.ID)
			candidates.rememberNote(project.ID, note, a)
			result, finishErr := a.finishNote(ctx, note, revision)
			if finishErr != nil {
				return result, finishErr
			}
			return result, a.linkNewSupersede(ctx, project.ID, validity.Supersedes, note.ID)
		}
		if !errors.Is(appendErr, domain.ErrConflict) && !errors.Is(appendErr, domain.ErrTargetExists) {
			return NoteResult{}, appendErr
		}
	}
	return NoteResult{}, fmt.Errorf("note: %w: no free record id", domain.ErrConflict)
}

func (a *App) finishNote(ctx context.Context, note domain.Note, revision domain.SyncRevision) (NoteResult, error) {
	result := NoteResult{Note: note, Revision: revision}
	return result, a.afterWrite(ctx, JournalNote, note.ProjectID, note.ID, note.Title, noteDocument(note))
}

// Decision appends a decision record and indexes it for search.
func (a *App) Decision(ctx context.Context, input DecisionInput) (DecisionResult, error) {
	return a.decisionWithCandidates(ctx, input, nil)
}

func (a *App) decisionWithCandidates(ctx context.Context, input DecisionInput, candidates *writeCandidateIndex) (DecisionResult, error) {
	input.redact()
	paths, err := domain.NormalizePaths(input.Paths)
	if err != nil {
		return DecisionResult{}, err
	}
	input.Paths = paths
	if err := a.requireStore(); err != nil {
		return DecisionResult{}, err
	}
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordDecision, strings.TrimSpace(input.Title), input.AllowProtected); err != nil {
		return DecisionResult{}, err
	}
	project, err := a.ensureProject(ctx, input.ProjectID, input.CreateProject)
	if err != nil {
		return DecisionResult{}, err
	}
	taxonomy, err := resolveTaxonomy(input.Subtype, input.Scope, input.Topic)
	if err != nil {
		return DecisionResult{}, err
	}
	if result, handled, release, upsertErr := a.prepareTopicDecision(ctx, project.ID, input, taxonomy); upsertErr != nil {
		if release != nil {
			defer release()
		}
		return DecisionResult{}, upsertErr
	} else if handled {
		defer release()
		return result, nil
	} else if release != nil {
		defer release()
	}
	status := input.Status
	if status == "" {
		status = domain.DecisionProposed
	}
	now := a.now()
	validity, err := a.writeValidity(ctx, project.ID, input.Supersedes, input.SupersededBy, input.Confidence, now)
	if err != nil {
		return DecisionResult{}, err
	}
	relations, err := a.prepareRelations(ctx, project.ID, input.ID, input.Relations)
	if err != nil {
		return DecisionResult{}, err
	}
	if validity.SupersededBy != "" {
		// A repaired record is history by definition.
		status = domain.DecisionSuperseded
	}
	decision := domain.Decision{
		ProjectID:      project.ID,
		Title:          strings.TrimSpace(input.Title),
		Status:         status,
		Context:        input.Context,
		Alternatives:   input.Alternatives,
		Consequences:   input.Consequences,
		Evidence:       input.Evidence,
		Paths:          paths,
		Source:         input.Source,
		Provenance:     input.Provenance.Normalized(),
		Validity:       validity,
		Taxonomy:       taxonomy,
		Relations:      relations,
		ReviewSchedule: a.newWriteSchedule(ports.RecordDecision, validity, now),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := decision.Validate(); err != nil {
		return DecisionResult{}, err
	}
	idx, loadErr := candidates.loadDecisions(ctx, a, project.ID)
	if loadErr == nil {
		decision.Relations = append(decision.Relations, idx.candidateRelations(Record{Decision: &decision}, decision.Relations)...)
	}
	if err := a.enforceCreateLimits(project.ID, ports.RecordDecision, decisionWriteContent(decision), input.AllowProtected); err != nil {
		return DecisionResult{}, err
	}
	if loadErr != nil {
		return DecisionResult{}, loadErr
	}
	if prior, ok := idx.findRetry(a, decisionRetryKey(decision.Title, decision.Context), decision.Source, true); ok {
		matched := prior.(domain.Decision)
		return DecisionResult{Decision: matched}, a.afterWrite(ctx, JournalDecision, matched.ProjectID, matched.ID, matched.Title, decisionDocument(matched))
	}
	if err := refuseDuplicateFromIndex(input.AllowDuplicate, validity, ports.RecordDecision, project.ID, idx, decisionDedupText(decision)); err != nil {
		return DecisionResult{}, err
	}
	slug := domain.Slugify(decision.Title)
	for try := 0; try < maxRecordIDAttempts; try++ {
		id, idErr := nextRecordID("decision", slug, now, input.ID, try == 0)
		if idErr != nil {
			return DecisionResult{}, idErr
		}
		decision.ID = id
		revision, appendErr := a.deps.Store.AppendDecision(ctx, decision)
		if appendErr == nil {
			decision.ID = a.assignedRecordID(decision.ID)
			candidates.rememberDecision(project.ID, decision, a)
			result := DecisionResult{Decision: decision, Revision: revision}
			if err := a.afterWrite(ctx, JournalDecision, decision.ProjectID, decision.ID, decision.Title, decisionDocument(decision)); err != nil {
				return result, err
			}
			return result, a.linkNewSupersede(ctx, project.ID, validity.Supersedes, decision.ID)
		}
		if !errors.Is(appendErr, domain.ErrTargetExists) {
			return DecisionResult{}, appendErr
		}
	}
	return DecisionResult{}, fmt.Errorf("decision: %w: no free record id", domain.ErrConflict)
}

// Attempt appends an attempt record and indexes it for search.
func (a *App) Attempt(ctx context.Context, input AttemptInput) (AttemptResult, error) {
	return a.attemptWithCandidates(ctx, input, nil)
}

func (a *App) attemptWithCandidates(ctx context.Context, input AttemptInput, candidates *writeCandidateIndex) (AttemptResult, error) {
	input.redact()
	if err := a.requireStore(); err != nil {
		return AttemptResult{}, err
	}
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordAttempt, strings.TrimSpace(input.Title), input.AllowProtected); err != nil {
		return AttemptResult{}, err
	}
	project, err := a.ensureProject(ctx, input.ProjectID, input.CreateProject)
	if err != nil {
		return AttemptResult{}, err
	}
	taxonomy, err := resolveTaxonomy(input.Subtype, input.Scope, input.Topic)
	if err != nil {
		return AttemptResult{}, err
	}
	if result, handled, release, upsertErr := a.prepareTopicAttempt(ctx, project.ID, input, taxonomy); upsertErr != nil {
		if release != nil {
			defer release()
		}
		return AttemptResult{}, upsertErr
	} else if handled {
		defer release()
		return result, nil
	} else if release != nil {
		defer release()
	}
	now := a.now()
	validity, err := a.writeValidity(ctx, project.ID, input.Supersedes, input.SupersededBy, input.Confidence, now)
	if err != nil {
		return AttemptResult{}, err
	}
	relations, err := a.prepareRelations(ctx, project.ID, input.ID, input.Relations)
	if err != nil {
		return AttemptResult{}, err
	}
	attempt := domain.Attempt{
		ProjectID:      project.ID,
		Title:          strings.TrimSpace(input.Title),
		Hypothesis:     input.Hypothesis,
		Result:         input.Result,
		Reason:         input.Reason,
		Source:         input.Source,
		Provenance:     input.Provenance.Normalized(),
		Validity:       validity,
		Taxonomy:       taxonomy,
		Relations:      relations,
		ReviewSchedule: a.newWriteSchedule(ports.RecordAttempt, validity, now),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := attempt.Validate(); err != nil {
		return AttemptResult{}, err
	}
	idx, loadErr := candidates.loadAttempts(ctx, a, project.ID)
	if loadErr == nil {
		attempt.Relations = append(attempt.Relations, idx.candidateRelations(Record{Attempt: &attempt}, attempt.Relations)...)
	}
	if err := a.enforceCreateLimits(project.ID, ports.RecordAttempt, attemptWriteContent(attempt), input.AllowProtected); err != nil {
		return AttemptResult{}, err
	}
	if loadErr != nil {
		return AttemptResult{}, loadErr
	}
	if prior, ok := idx.findRetry(a, attemptRetryKey(attempt.Title, attempt.Hypothesis, attempt.Result, attempt.Reason), attempt.Source, true); ok {
		matched := prior.(domain.Attempt)
		return AttemptResult{Attempt: matched}, a.afterWrite(ctx, JournalAttempt, matched.ProjectID, matched.ID, matched.Title, attemptDocument(matched))
	}
	if err := refuseDuplicateFromIndex(input.AllowDuplicate, validity, ports.RecordAttempt, project.ID, idx, attemptDedupText(attempt)); err != nil {
		return AttemptResult{}, err
	}
	slug := domain.Slugify(attempt.Title)
	for try := 0; try < maxRecordIDAttempts; try++ {
		id, idErr := nextRecordID("attempt", slug, now, input.ID, try == 0)
		if idErr != nil {
			return AttemptResult{}, idErr
		}
		attempt.ID = id
		revision, appendErr := a.deps.Store.AppendAttempt(ctx, attempt)
		if appendErr == nil {
			attempt.ID = a.assignedRecordID(attempt.ID)
			candidates.rememberAttempt(project.ID, attempt, a)
			result := AttemptResult{Attempt: attempt, Revision: revision}
			if err := a.afterWrite(ctx, JournalAttempt, attempt.ProjectID, attempt.ID, attempt.Title, attemptDocument(attempt)); err != nil {
				return result, err
			}
			return result, a.linkNewSupersede(ctx, project.ID, validity.Supersedes, attempt.ID)
		}
		if !errors.Is(appendErr, domain.ErrTargetExists) {
			return AttemptResult{}, appendErr
		}
	}
	return AttemptResult{}, fmt.Errorf("attempt: %w: no free record id", domain.ErrConflict)
}

// Handoff appends a session handoff and indexes it for search.
func (a *App) Handoff(ctx context.Context, input HandoffInput) (HandoffResult, error) {
	return a.handoffWithCandidates(ctx, input, nil)
}

func (a *App) handoffWithCandidates(ctx context.Context, input HandoffInput, candidates *writeCandidateIndex) (HandoffResult, error) {
	input.redact()
	if err := a.requireStore(); err != nil {
		return HandoffResult{}, err
	}
	if err := a.checkProtectedSelector(input.ProjectID, ports.RecordHandoff, "", input.AllowProtected); err != nil {
		return HandoffResult{}, err
	}
	project, err := a.ensureProject(ctx, input.ProjectID, input.CreateProject)
	if err != nil {
		return HandoffResult{}, err
	}
	taxonomy, err := resolveTaxonomy(input.Subtype, input.Scope, input.Topic)
	if err != nil {
		return HandoffResult{}, err
	}
	if result, handled, release, upsertErr := a.prepareTopicHandoff(ctx, project.ID, input, taxonomy); upsertErr != nil {
		if release != nil {
			defer release()
		}
		return HandoffResult{}, upsertErr
	} else if handled {
		defer release()
		return result, nil
	} else if release != nil {
		defer release()
	}
	now := a.now()
	validity, err := a.writeValidity(ctx, project.ID, input.Supersedes, input.SupersededBy, input.Confidence, now)
	if err != nil {
		return HandoffResult{}, err
	}
	relations, err := a.prepareRelations(ctx, project.ID, "", input.Relations)
	if err != nil {
		return HandoffResult{}, err
	}
	handoff := domain.Handoff{
		ProjectID:      project.ID,
		Summary:        input.Summary,
		GitContext:     input.GitContext,
		NextAction:     input.NextAction,
		Source:         input.Source,
		Provenance:     input.Provenance.Normalized(),
		Validity:       validity,
		Taxonomy:       taxonomy,
		Relations:      relations,
		ReviewSchedule: a.newWriteSchedule(ports.RecordHandoff, validity, now),
		CreatedAt:      now,
	}
	if err := handoff.Validate(); err != nil {
		return HandoffResult{}, err
	}
	idx, loadErr := candidates.loadHandoffs(ctx, a, project.ID)
	if loadErr == nil {
		handoff.Relations = append(handoff.Relations, idx.candidateRelations(Record{Handoff: &handoff}, handoff.Relations)...)
	}
	if err := a.enforceCreateLimits(project.ID, ports.RecordHandoff, handoffWriteContent(handoff), input.AllowProtected); err != nil {
		return HandoffResult{}, err
	}
	if loadErr != nil {
		return HandoffResult{}, loadErr
	}
	if prior, ok := idx.findRetry(a, handoffRetryKey(handoff.Summary, handoff.NextAction), nil, false); ok {
		matched := prior.(domain.Handoff)
		return HandoffResult{Handoff: matched}, a.afterWrite(ctx, JournalHandoff, matched.ProjectID, matched.ID, matched.Summary, handoffDocument(matched))
	}
	if err := refuseDuplicateFromIndex(input.AllowDuplicate, validity, ports.RecordHandoff, project.ID, idx, handoffDedupText(handoff)); err != nil {
		return HandoffResult{}, err
	}
	// A handoff has no title, so its id keeps the human readable time segment
	// (<date>-<HHMMSS>) that older handoff ids and file names used.
	slug := now.Format("150405")
	for try := 0; try < maxRecordIDAttempts; try++ {
		id, idErr := nextRecordID("handoff", slug, now, "", try == 0)
		if idErr != nil {
			return HandoffResult{}, idErr
		}
		handoff.ID = id
		revision, appendErr := a.deps.Store.AppendHandoff(ctx, handoff)
		if appendErr == nil {
			handoff.ID = a.assignedRecordID(handoff.ID)
			candidates.rememberHandoff(project.ID, handoff, a)
			result := HandoffResult{Handoff: handoff, Revision: revision}
			if err := a.afterWrite(ctx, JournalHandoff, handoff.ProjectID, handoff.ID, handoff.Summary, handoffDocument(handoff)); err != nil {
				return result, err
			}
			return result, a.linkNewSupersede(ctx, project.ID, validity.Supersedes, handoff.ID)
		}
		if !errors.Is(appendErr, domain.ErrTargetExists) {
			return HandoffResult{}, appendErr
		}
	}
	return HandoffResult{}, fmt.Errorf("handoff: %w: no free record id", domain.ErrConflict)
}

// sameRecordSource scopes the retry heuristic. A plain user write has no
// source and keeps the old title/body behavior; a promoted write only matches
// a prior record from the same proposal, so two proposals with identical
// titles never collapse into one record.
func sameRecordSource(previous, next *domain.SourceRef) bool {
	if next == nil {
		return true
	}
	return previous != nil && previous.ProposalID == next.ProposalID
}

// retryWindow is how long an identical record counts as a retry of the same
// write (for example after "written but the index update failed") instead of
// a new record.
const retryWindow = 10 * time.Minute

// isRetry reports whether a record created at createdAt is recent enough that
// an identical write is a retry and must not create a duplicate.
func (a *App) isRetry(createdAt time.Time) bool {
	age := a.now().Sub(createdAt)
	return age >= -time.Minute && age < retryWindow
}

// assignedRecordID is the id a record just written is known by: the id the
// server answered when the store's server assigns ids
// (ports.RecordIDResolver), so every later process can use what the user is
// shown; otherwise, or for a create queued offline, the planned id.
func (a *App) assignedRecordID(planned string) string {
	if resolver, ok := a.deps.Store.(ports.RecordIDResolver); ok {
		return resolver.ServerRecordID(planned)
	}
	return planned
}
