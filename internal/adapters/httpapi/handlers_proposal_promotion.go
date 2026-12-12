package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// One-call promotion of a proposal (S5 §5.4): POST /v1/proposals/{id}/promotion
// builds the record on the server from the proposal it stores, with the
// mapping and the provenance brain promote uses (domain.BuildProposalRecord),
// and writes the record, the proposal's promoted mark and the audit row in one
// transaction under the proposal's lock. POST .../promote stays the mark-only
// route of the older four-call client flow.

// proposalPromotionRequest is the body of the promotion route. It carries
// only the choices brain promote leaves to the user: no record text and no
// provenance.
type proposalPromotionRequest struct {
	ProjectID string `json:"projectId"`
	// As overrides the record kind (decision, attempt, note); empty keeps
	// the proposal's.
	As domain.ProposalKind `json:"as,omitempty"`
	// Status is the decision status (proposed, accepted); empty is proposed.
	Status domain.DecisionStatus `json:"status,omitempty"`
	// Visibility is the record's visibility, as on a record create; absent
	// or null takes the default.
	Visibility *string `json:"visibility,omitempty"`
	// Force promotes a stale proposal.
	Force bool `json:"force,omitempty"`
	// AllowDuplicate promotes over an exact duplicate or a memory the caller
	// already promoted into another project.
	AllowDuplicate bool `json:"allowDuplicate,omitempty"`
	// Claim is the caller's promotion claim when it holds one.
	Claim string `json:"claim,omitempty"`
}

// promotedRecordRef names a record: the record of a promotion, or in an
// error's details the existing record a refusal is about.
type promotedRecordRef struct {
	Kind      domain.ProposalKind `json:"kind"`
	ID        string              `json:"id"`
	ProjectID string              `json:"projectId"`
}

// promotionRecord is the record of a promotion answer: promotedRecordRef plus
// its review state and visibility, so a client can say that an imported
// memory stays unreviewed (quarantined).
type promotionRecord struct {
	promotedRecordRef
	// Reviewed is the record's provenance review flag; false for a promoted
	// memory import until a person reviews it.
	Reviewed bool `json:"reviewed"`
	// Visibility is the record's visibility; absent when the record is
	// missing.
	Visibility domain.Visibility `json:"visibility,omitempty"`
}

// proposalPromotionResponse is the answer of the promotion route.
type proposalPromotionResponse struct {
	Proposal ports.ServerProposal `json:"proposal"`
	Record   promotionRecord      `json:"record"`
	// Already is true when the proposal was promoted before (200, nothing
	// written).
	Already bool `json:"already"`
	// RecordMissing is true for an already promoted proposal whose record
	// the caller cannot find any more (deleted).
	RecordMissing bool `json:"recordMissing,omitempty"`
}

// Stable codes of the promotion route.
const (
	proposalDismissedCode         = "proposal_dismissed"
	proposalStaleCode             = "proposal_stale"
	proposalChangedCode           = "proposal_changed"
	proposalDuplicateCode         = "duplicate_record"
	proposalImportedElsewhereCode = "proposal_imported_elsewhere"
	proposalKindUnsupportedCode   = "proposal_kind_unsupported"
	// promotionDuplicatePage is the page size of the duplicate scan.
	promotionDuplicatePage = 500
)

// promotionRefusal is a refused promotion with its status and stable code.
type promotionRefusal struct {
	status  int
	code    string
	message string
	// record is the existing record the refusal is about; it is named in
	// the error's details only when the caller may read it.
	record *promotedRecordRef
}

func (e *promotionRefusal) Error() string { return e.message }

func refusePromotion(status int, code, format string, args ...any) error {
	return &promotionRefusal{status: status, code: code, message: fmt.Sprintf(format, args...)}
}

// promotionCheck is what the handler checked before taking the lock: the
// proposal as read then and the exact duplicate of the record it maps to
// ("" for none). The plan refuses a proposal whose content changed since.
type promotionCheck struct {
	payloadHash string
	checked     bool
	duplicateOf string
}

// promoteProposalRecord serves POST /v1/proposals/{id}/promotion.
func (a *API) promoteProposalRecord(w http.ResponseWriter, r *http.Request) {
	var body proposalPromotionRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if strings.TrimSpace(body.ProjectID) == "" {
		a.writeError(w, r, domain.NewValidationError("projectId", "is required"))
		return
	}
	id := r.PathValue("id")
	if err := domain.ValidateProposalID("proposal.id", id); err != nil {
		a.writeError(w, r, err)
		return
	}
	if _, ok := a.requireProject(w, r, body.ProjectID, levelWrite); !ok {
		return
	}
	if err := validatePromotionChoice(body); err != nil {
		a.writeError(w, r, err)
		return
	}
	ctx, ok := a.createVisibility(w, r, body.Visibility)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	check, err := a.promotionPrecheck(ctx, principal.User.ID, id, body)
	if err != nil {
		a.writePromotionError(w, r, err)
		return
	}
	var built promotionBuilt
	plan := a.promotionPlan(body, check, &built)
	result, err := a.store.PromoteProposal(ctx, principal.User.ID, id, body.Claim, plan)
	if err != nil {
		a.writePromotionError(w, r, err)
		return
	}
	a.answerPromotion(w, r, body.ProjectID, result, built)
}

// promotionBuilt is what the plan learned about the record it built: the
// redaction count and the review flag of its provenance.
type promotionBuilt struct {
	redactions int
	reviewed   bool
}

// promotionRecordReviewed is the review flag of the record's provenance.
func promotionRecordReviewed(record domain.ProposalRecord) bool {
	switch {
	case record.Note != nil:
		return record.Note.Provenance.Reviewed
	case record.Decision != nil:
		return record.Decision.Provenance.Reviewed
	case record.Attempt != nil:
		return record.Attempt.Provenance.Reviewed
	}
	return false
}

// validatePromotionChoice checks as and status as brain promote does
// (promoteTarget); the proposal's own kind is checked under the lock.
func validatePromotionChoice(body proposalPromotionRequest) error {
	if body.As != "" && !body.As.Valid() {
		return domain.NewValidationError("as", fmt.Sprintf("unknown kind %q (use decision, attempt or note)", body.As))
	}
	if body.Status != "" && body.Status != domain.DecisionProposed && body.Status != domain.DecisionAccepted {
		return domain.NewValidationError("status", fmt.Sprintf("unknown status %q (use proposed or accepted)", body.Status))
	}
	return nil
}

// promotionTarget is the record kind and decision status of a promotion of
// proposal; an idea is refused with a stable code (the server has no idea
// records: ideas are promoted with the CLI).
func promotionTarget(proposal domain.Proposal, body proposalPromotionRequest) (domain.ProposalKind, domain.DecisionStatus, error) {
	kind := body.As
	if kind == "" {
		kind = proposal.Kind
	}
	if kind == domain.ProposalIdea || proposal.Kind == domain.ProposalIdea {
		return "", "", refusePromotion(http.StatusUnprocessableEntity, proposalKindUnsupportedCode,
			"an idea proposal has no server record; promote it with brain promote")
	}
	if !kind.Valid() {
		return "", "", domain.NewValidationError("as", fmt.Sprintf("unknown kind %q", kind))
	}
	if kind != domain.ProposalDecision && body.Status != "" {
		return "", "", domain.NewValidationError("status", "is only valid for a decision")
	}
	status := body.Status
	if status == "" {
		status = domain.DecisionProposed
	}
	return kind, status, nil
}

// promotionPrecheck reads the proposal and, when it can still be promoted,
// looks for an exact duplicate of the record it maps to among the records of
// the project the caller can see. The scan lists records, so it runs before
// the transaction; the plan refuses the promotion when the proposal changed
// in between.
//
// Known race: the scan is not under the proposal's lock (the lock is per
// proposal, and the record lists are not read in the transaction), so two
// different proposals with identical text promoted at the same instant can
// both pass it and create two identical records. Promoting one proposal twice
// cannot: that is serialised by the lock and answered idempotently. Taking
// the scan into the transaction would need transaction-bound record listing
// in both stores and a lock per project and text, which is not worth it for
// a duplicate a later merge removes.
func (a *API) promotionPrecheck(ctx context.Context, ownerID, id string, body proposalPromotionRequest) (promotionCheck, error) {
	stored, err := a.store.GetProposal(ctx, ownerID, id)
	if err != nil {
		return promotionCheck{}, err
	}
	proposal := stored.Proposal
	if proposal.ProjectID != body.ProjectID {
		return promotionCheck{}, domain.ErrNotFound
	}
	status := proposal.StatusOrPending()
	if status == domain.ProposalPromoted || status == domain.ProposalDismissed {
		return promotionCheck{}, nil
	}
	check := promotionCheck{payloadHash: proposal.PayloadHash, checked: true}
	if body.AllowDuplicate {
		return check, nil
	}
	kind, decisionStatus, err := promotionTarget(proposal, body)
	if err != nil {
		return promotionCheck{}, err
	}
	record, _ := domain.BuildProposalRecord(proposal, kind, decisionStatus, proposal.Title)
	redactPromotionRecord(record)
	check.duplicateOf, err = a.promotionDuplicate(ctx, body.ProjectID, record)
	return check, err
}

// promotionPlan decides the promotion under the proposal's lock, in the
// order of brain promote: promoted (idempotent), dismissed, kind, stale,
// imported elsewhere, exact duplicate; then it builds the record.
func (a *API) promotionPlan(body proposalPromotionRequest, check promotionCheck, built *promotionBuilt) ports.ProposalPromotionPlan {
	return func(current *domain.Proposal, facts ports.ProposalPromotionFacts) (ports.ProposalPromotionStep, error) {
		if current == nil || current.ProjectID != body.ProjectID {
			return ports.ProposalPromotionStep{}, domain.ErrNotFound
		}
		switch current.StatusOrPending() {
		case domain.ProposalPromoted:
			return ports.ProposalPromotionStep{Already: true}, nil
		case domain.ProposalDismissed:
			return ports.ProposalPromotionStep{}, refusePromotion(http.StatusConflict, proposalDismissedCode,
				"proposal %s is dismissed; reopen it before promoting", current.ID)
		}
		kind, status, err := promotionTarget(*current, body)
		if err != nil {
			return ports.ProposalPromotionStep{}, err
		}
		now := a.cfg.Now().UTC()
		if stale, reason := domain.ProposalFreshness(*current, now); stale && !body.Force {
			return ports.ProposalPromotionStep{}, refusePromotion(http.StatusConflict, proposalStaleCode,
				"proposal %s is stale (%s); pass force to promote it anyway", current.ID, reason)
		}
		if !check.checked || current.PayloadHash != check.payloadHash {
			return ports.ProposalPromotionStep{}, refusePromotion(http.StatusConflict, proposalChangedCode,
				"proposal %s changed while it was being promoted; retry", current.ID)
		}
		// Imported elsewhere is the caller's own earlier promotion (the facts
		// are owner-scoped: the caller promoted that memory into another
		// project), so naming its record reveals nothing the caller did not
		// write; it is still named only while the caller may read it
		// (readableRefusalRecord), e.g. not after losing that project.
		if facts.ImportedElsewhere && !body.AllowDuplicate {
			refusal := &promotionRefusal{status: http.StatusConflict, code: proposalImportedElsewhereCode,
				message: fmt.Sprintf("%v (proposal %s); dismiss it, or pass allowDuplicate to promote it anyway", ports.ErrImportedElsewhere, current.ID)}
			if facts.ImportedRecordID != "" {
				refusal.record = &promotedRecordRef{Kind: domain.RecordKindOfID(facts.ImportedRecordID, ""), ID: facts.ImportedRecordID, ProjectID: facts.ImportedProjectID}
			}
			return ports.ProposalPromotionStep{}, refusal
		}
		if check.duplicateOf != "" && !body.AllowDuplicate {
			return ports.ProposalPromotionStep{}, &promotionRefusal{status: http.StatusConflict, code: proposalDuplicateCode,
				message: fmt.Sprintf("%s %q already records the same text; pass allowDuplicate to promote it anyway", kind, check.duplicateOf),
				record:  &promotedRecordRef{Kind: kind, ID: check.duplicateOf, ProjectID: body.ProjectID}}
		}
		record, ok := domain.BuildProposalRecord(*current, kind, status, current.Title)
		if !ok {
			return ports.ProposalPromotionStep{}, domain.NewValidationError("as", fmt.Sprintf("unknown kind %q", kind))
		}
		built.redactions = redactPromotionRecord(record)
		if err := validatePromotionRecord(record); err != nil {
			return ports.ProposalPromotionStep{}, err
		}
		built.reviewed = promotionRecordReviewed(record)
		return ports.ProposalPromotionStep{Record: record, Now: now}, nil
	}
}

// redactPromotionRecord redacts the record's text fields in place, as the
// record create routes redact theirs, and returns the count.
func redactPromotionRecord(record domain.ProposalRecord) int {
	switch {
	case record.Note != nil:
		n := record.Note
		return redactTexts(&n.Title, &n.Body) + redactList(n.Tags)
	case record.Decision != nil:
		d := record.Decision
		return redactTexts(&d.Title, &d.Context) + redactList(d.Alternatives) + redactList(d.Consequences) + redactList(d.Evidence)
	case record.Attempt != nil:
		t := record.Attempt
		return redactTexts(&t.Title, &t.Hypothesis, &t.Result, &t.Reason)
	}
	return 0
}

// validatePromotionRecord normalizes the server-set provenance and validates
// it, as requestProvenance does for a create body.
func validatePromotionRecord(record domain.ProposalRecord) error {
	var provenance *domain.Provenance
	switch {
	case record.Note != nil:
		provenance = &record.Note.Provenance
	case record.Decision != nil:
		provenance = &record.Decision.Provenance
	case record.Attempt != nil:
		provenance = &record.Attempt.Provenance
	default:
		return nil
	}
	*provenance = provenance.Normalized()
	return provenance.Validate()
}

// promotionDuplicate returns the id of a record of the project the caller can
// see that holds the same normalized text as record (the write-time duplicate
// check of brain promote), "" for none.
func (a *API) promotionDuplicate(ctx context.Context, projectID string, record domain.ProposalRecord) (string, error) {
	switch {
	case record.Note != nil:
		want := domain.BodyFingerprint(domain.NoteDedupText(*record.Note))
		return scanDuplicates(ctx, projectID, a.store.ListNotes, func(n NoteRecord) (string, bool) {
			return n.ID, n.Validity.IsCurrent() && domain.BodyFingerprint(domain.NoteDedupText(n.Note)) == want
		})
	case record.Decision != nil:
		want := domain.BodyFingerprint(domain.DecisionDedupText(*record.Decision))
		return scanDuplicates(ctx, projectID, a.store.ListDecisions, func(d DecisionRecord) (string, bool) {
			live := d.Status != domain.DecisionRejected && d.Status != domain.DecisionSuperseded && d.Validity.IsCurrent()
			return d.ID, live && domain.BodyFingerprint(domain.DecisionDedupText(d.Decision)) == want
		})
	case record.Attempt != nil:
		want := domain.BodyFingerprint(domain.AttemptDedupText(*record.Attempt))
		return scanDuplicates(ctx, projectID, a.store.ListAttempts, func(t AttemptRecord) (string, bool) {
			return t.ID, t.Validity.IsCurrent() && domain.BodyFingerprint(domain.AttemptDedupText(t.Attempt)) == want
		})
	}
	return "", nil
}

// scanDuplicates pages through one record kind of a project and returns the
// first record match accepts.
func scanDuplicates[T any](ctx context.Context, projectID string, list func(context.Context, ListOptions) ([]T, error),
	match func(T) (string, bool)) (string, error) {
	for offset := 0; ; offset += promotionDuplicatePage {
		items, err := list(ctx, ListOptions{ProjectID: projectID, Limit: promotionDuplicatePage, Offset: offset})
		if err != nil {
			return "", err
		}
		for _, item := range items {
			if id, ok := match(item); ok {
				return id, nil
			}
		}
		if len(items) < promotionDuplicatePage {
			return "", nil
		}
	}
}

// answerPromotion writes the promotion's answer: 201 for a new record, 200
// with Idempotent-Replay for an earlier promotion.
func (a *API) answerPromotion(w http.ResponseWriter, r *http.Request, projectID string, result ports.ServerProposalPromotion, built promotionBuilt) {
	response := proposalPromotionResponse{
		Proposal: result.Proposal,
		Record: promotionRecord{
			promotedRecordRef: promotedRecordRef{Kind: result.RecordKind, ID: result.RecordID, ProjectID: projectID},
			Reviewed:          built.reviewed, Visibility: result.Visibility,
		},
		Already: result.Already,
	}
	if result.Already {
		provenance, visibility, found, err := a.promotedRecordState(r.Context(), projectID, result.RecordKind, result.RecordID)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		response.RecordMissing = !found
		response.Record.Reviewed, response.Record.Visibility = provenance.Reviewed, visibility
		w.Header().Set(IdempotentReplayHeader, "true")
		writeJSON(w, http.StatusOK, response)
		return
	}
	a.redactWrite(r, string(result.RecordKind), projectID, built.redactions)
	a.publishRecord(result.Revision, string(result.RecordKind), result.RecordID, "create", projectID, result.Visibility, result.CreatedBy)
	writeJSON(w, http.StatusCreated, response)
}

// promotedRecordState reads the promoted record through the caller's reader:
// its provenance and visibility, and whether the caller finds it in projectID.
func (a *API) promotedRecordState(ctx context.Context, projectID string, kind domain.ProposalKind, id string) (domain.Provenance, domain.Visibility, bool, error) {
	var (
		provenance domain.Provenance
		visibility domain.Visibility
		project    string
		err        error
	)
	switch kind {
	case domain.ProposalNote:
		var record NoteRecord
		record, err = a.store.GetNote(ctx, id)
		provenance, visibility, project = record.Provenance, record.Visibility, record.ProjectID
	case domain.ProposalDecision:
		var record DecisionRecord
		record, err = a.store.GetDecision(ctx, id)
		provenance, visibility, project = record.Provenance, record.Visibility, record.ProjectID
	case domain.ProposalAttempt:
		var record AttemptRecord
		record, err = a.store.GetAttempt(ctx, id)
		provenance, visibility, project = record.Provenance, record.Visibility, record.ProjectID
	default:
		return provenance, "", false, nil
	}
	if errors.Is(err, domain.ErrNotFound) || (err == nil && project != projectID) {
		return domain.Provenance{}, "", false, nil
	}
	return provenance, visibility, err == nil, err
}

// readableRefusalRecord returns the refusal's record when the caller may read
// it (read access to its project and the record visible to the reader), nil
// otherwise, so the details never name a record the caller cannot see.
func (a *API) readableRefusalRecord(ctx context.Context, record *promotedRecordRef) *promotedRecordRef {
	if record == nil || record.ID == "" || record.ProjectID == "" {
		return nil
	}
	view, err := a.accessView(ctx)
	if err != nil || view.project(record.ProjectID).level < levelRead {
		return nil
	}
	refs, err := a.store.LookupRecords(ctx, record.ProjectID, []string{record.ID})
	if err != nil {
		return nil
	}
	if _, ok := refs[record.ID]; !ok {
		return nil
	}
	return record
}

// writePromotionError maps the refusals of the promotion route.
func (a *API) writePromotionError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal *promotionRefusal
	switch {
	case errors.As(err, &refusal):
		body := errorBody{Code: refusal.code, Message: refusal.message}
		if record := a.readableRefusalRecord(r.Context(), refusal.record); record != nil {
			body.Details = &errorDetails{Record: record}
		}
		writeJSON(w, refusal.status, errorEnvelope{Error: body})
	case errors.Is(err, ports.ErrProposalClaimed):
		writeProposalClaimed(w)
	default:
		a.writeError(w, r, err)
	}
}
