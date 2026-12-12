package httpapi

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// includeUnreviewedRequested reports whether a list request explicitly asks for
// quarantined records (unreviewed agent/connector/import writes and unknown
// origins). They stay out of the default listing like they stay out of context.
func includeUnreviewedRequested(r *http.Request) (bool, error) {
	raw := strings.TrimSpace(queryString(r, "include_unreviewed"))
	if raw == "" {
		return false, nil
	}
	include, err := strconv.ParseBool(raw)
	if err != nil {
		return false, domain.NewValidationError("include_unreviewed", "must be true or false")
	}
	return include, nil
}

// recordListOptions parses the query of a per-kind record list: limit,
// offset, include_unreviewed and createdBy. Quarantined rows are dropped in
// the store before LIMIT unless include_unreviewed=true, so a page counts
// only rows the caller gets. It writes the error and returns false when
// refused.
func (a *API) recordListOptions(w http.ResponseWriter, r *http.Request) (ListOptions, bool, bool) {
	include, err := includeUnreviewedRequested(r)
	if err != nil {
		a.writeError(w, r, err)
		return ListOptions{}, false, false
	}
	createdBy, ok := createdByFilter(w, r)
	if !ok {
		return ListOptions{}, false, false
	}
	limit, offset := limitOffset(r)
	return ListOptions{
		ProjectID:          r.PathValue("id"),
		CreatedBy:          createdBy,
		ExcludeQuarantined: !include,
		Limit:              limit,
		Offset:             offset,
	}, include, true
}

// createdByMe is the createdBy value that names the caller.
const createdByMe = "me"

// userQuery reads a user-id query parameter (user, userId) where "me" names
// the caller, as createdBy does.
func userQuery(r *http.Request, name, callerID string) string {
	value := queryString(r, name)
	if value == createdByMe {
		return callerID
	}
	return value
}

// createdByFilter resolves the optional createdBy query parameter of a list:
// "me" or a user id. Only a caller who may read other users' private data
// may name another user; anyone else gets 403 rather than a silently empty
// or project-only list. It returns "" when the parameter is absent.
func createdByFilter(w http.ResponseWriter, r *http.Request) (string, bool) {
	raw := strings.TrimSpace(queryString(r, "createdBy"))
	if raw == "" {
		return "", true
	}
	principal, _ := principalFrom(r.Context())
	if raw == createdByMe || raw == principal.User.ID {
		return principal.User.ID, true
	}
	if !ports.RecordReaderFromContext(r.Context()).OthersPrivate {
		writeErrorCode(w, http.StatusForbidden, "forbidden",
			"createdBy may only be me without the right to read other users' private data")
		return "", false
	}
	return raw, true
}

// filterQuarantined drops records that must stay out of trusted results unless
// the caller explicitly opted in. It keys off domain.Provenance.Quarantined, so
// a pre-provenance record (empty origin, reviewed=false) is kept: an empty
// origin means a human write, not a quarantined one.
func filterQuarantined[T any](items []T, include bool, provenance func(T) domain.Provenance) []T {
	if include {
		return items
	}
	kept := make([]T, 0, len(items))
	for _, item := range items {
		if provenance(item).Quarantined() {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

// requestProvenance resolves the optional provenance of a create request. An
// absent object keeps the historical human/reviewed/verified default; a present
// one is normalized and validated, so an invalid value is refused with 400
// instead of being stored or silently replaced by the default.
func requestProvenance(p *domain.Provenance) (domain.Provenance, error) {
	if p == nil {
		return domain.Provenance{}.Normalized(), nil
	}
	prov := p.Normalized()
	if err := prov.Validate(); err != nil {
		return domain.Provenance{}, err
	}
	return prov, nil
}

type noteRequest struct {
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Tags      []string `json:"tags"`
	Permalink string   `json:"permalink"`
	Revision  int64    `json:"revision"`
	// Provenance is accepted on create only: an update keeps the provenance
	// stored on the record, so the field is parsed and ignored there.
	Provenance *domain.Provenance `json:"provenance,omitempty"`
	// Visibility is accepted on create only (private, project, org; absent
	// takes the default). An update that names it is refused with 400; use
	// POST /v1/records/{kind}/{id}/share to change it.
	Visibility visibilityField `json:"visibility"`
}

func (a *API) listNotes(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.requireProject(w, r, r.PathValue("id"), levelRead); !ok {
		return
	}
	opts, include, ok := a.recordListOptions(w, r)
	if !ok {
		return
	}
	items, err := a.store.ListNotes(r.Context(), opts)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items = filterQuarantined(items, include, func(record NoteRecord) domain.Provenance {
		return record.Note.Provenance
	})
	if !notePrivateReads(a, w, r, privateReadList, "note", items, noteAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createNote(w http.ResponseWriter, r *http.Request) {
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body noteRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	projectID := r.PathValue("id")
	if _, ok := a.requireProject(w, r, projectID, levelWrite); !ok {
		return
	}
	provenance, err := requestProvenance(body.Provenance)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireSessionAttribution(w, r, projectID, provenance) {
		return
	}
	ctx, ok := a.createVisibility(w, r, body.Visibility.value)
	if !ok {
		return
	}
	id := idempotentRecordID(r.Context(), "note", projectID, key)
	if stored, ok := storedReplay(r.Context(), id, projectID, a.store.GetNote, noteProject); ok {
		writeReplay(w, stored)
		return
	}
	a.redactWrite(r, "note", projectID, redactTexts(&body.Title, &body.Body)+redactList(body.Tags))
	record, revision, err := a.store.CreateNote(ctx, domain.Note{
		ID:         id,
		ProjectID:  projectID,
		Title:      body.Title,
		Body:       body.Body,
		Tags:       body.Tags,
		Permalink:  body.Permalink,
		Provenance: provenance,
	})
	if err != nil {
		if stored, ok := conflictReplay(r.Context(), err, id, projectID, a.store.GetNote, noteProject); ok {
			writeReplay(w, stored)
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "note", record.ID, "create", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusCreated, record)
}

func (a *API) getNote(w http.ResponseWriter, r *http.Request) {
	record, err := a.store.GetNote(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireRecordRead(w, r, record.ProjectID, record.Visibility) {
		return
	}
	if !notePrivateReads(a, w, r, privateReadDetail, "note", []NoteRecord{record}, noteAccess) {
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (a *API) updateNote(w http.ResponseWriter, r *http.Request) {
	var body noteRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	existing, err := a.store.GetNote(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	// An admin updating another user's private record reads it: audited
	// before the write, so the result and a 409 never leave unaudited.
	if !notePrivateReads(a, w, r, privateReadWrite, "note", []NoteRecord{existing}, noteAccess) {
		return
	}
	if !a.rejectUpdateVisibility(w, r, "note", body.Visibility) {
		return
	}
	a.redactWrite(r, "note", existing.ProjectID, redactTexts(&body.Title, &body.Body)+redactList(body.Tags))
	record, revision, err := a.store.UpdateNote(r.Context(), domain.Note{
		ID:        existing.ID,
		ProjectID: existing.ProjectID,
		Title:     body.Title,
		Body:      body.Body,
		Tags:      body.Tags,
		Permalink: body.Permalink,
	}, body.Revision)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The visibility and owner come from the row as the update
	// wrote it (read under its lock), not from the read before it: a
	// concurrent share cannot send this event to the wrong readers.
	a.publishRecord(revision, "note", record.ID, "update", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusOK, record)
}

func (a *API) deleteNote(w http.ResponseWriter, r *http.Request) {
	existing, err := a.store.GetNote(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	revision, err := a.store.DeleteNote(r.Context(), existing.ID, queryInt64(r, "revision"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "note", existing.ID, "delete", existing.ProjectID, existing.Visibility, existing.CreatedBy)
	w.WriteHeader(http.StatusNoContent)
}

type decisionRequest struct {
	Title        string                `json:"title"`
	Status       domain.DecisionStatus `json:"status"`
	Context      string                `json:"context"`
	Alternatives []string              `json:"alternatives"`
	Consequences []string              `json:"consequences"`
	Evidence     []string              `json:"evidence"`
	Permalink    string                `json:"permalink"`
	Revision     int64                 `json:"revision"`
	// Provenance is accepted on create only: an update keeps the provenance
	// stored on the record, so the field is parsed and ignored there.
	Provenance *domain.Provenance `json:"provenance,omitempty"`
	// Visibility is accepted on create only; see noteRequest.
	Visibility visibilityField `json:"visibility"`
}

func (a *API) listDecisions(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.requireProject(w, r, r.PathValue("id"), levelRead); !ok {
		return
	}
	opts, include, ok := a.recordListOptions(w, r)
	if !ok {
		return
	}
	items, err := a.store.ListDecisions(r.Context(), opts)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items = filterQuarantined(items, include, func(record DecisionRecord) domain.Provenance {
		return record.Decision.Provenance
	})
	if !notePrivateReads(a, w, r, privateReadList, "decision", items, decisionAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createDecision(w http.ResponseWriter, r *http.Request) {
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body decisionRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	projectID := r.PathValue("id")
	if _, ok := a.requireProject(w, r, projectID, levelWrite); !ok {
		return
	}
	provenance, err := requestProvenance(body.Provenance)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireSessionAttribution(w, r, projectID, provenance) {
		return
	}
	ctx, ok := a.createVisibility(w, r, body.Visibility.value)
	if !ok {
		return
	}
	id := idempotentRecordID(r.Context(), "decision", projectID, key)
	if stored, ok := storedReplay(r.Context(), id, projectID, a.store.GetDecision, decisionProject); ok {
		writeReplay(w, stored)
		return
	}
	redactions := redactTexts(&body.Title, &body.Context)
	redactions += redactList(body.Alternatives) + redactList(body.Consequences) + redactList(body.Evidence)
	a.redactWrite(r, "decision", projectID, redactions)
	record, revision, err := a.store.CreateDecision(ctx, domain.Decision{
		ID:           id,
		ProjectID:    projectID,
		Title:        body.Title,
		Status:       body.Status,
		Context:      body.Context,
		Alternatives: body.Alternatives,
		Consequences: body.Consequences,
		Evidence:     body.Evidence,
		Permalink:    body.Permalink,
		Provenance:   provenance,
	})
	if err != nil {
		if stored, ok := conflictReplay(r.Context(), err, id, projectID, a.store.GetDecision, decisionProject); ok {
			writeReplay(w, stored)
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "decision", record.ID, "create", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusCreated, record)
}

func (a *API) getDecision(w http.ResponseWriter, r *http.Request) {
	record, err := a.store.GetDecision(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireRecordRead(w, r, record.ProjectID, record.Visibility) {
		return
	}
	if !notePrivateReads(a, w, r, privateReadDetail, "decision", []DecisionRecord{record}, decisionAccess) {
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (a *API) updateDecision(w http.ResponseWriter, r *http.Request) {
	var body decisionRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	existing, err := a.store.GetDecision(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	// An admin updating another user's private record reads it: audited
	// before the write, so the result and a 409 never leave unaudited.
	if !notePrivateReads(a, w, r, privateReadWrite, "decision", []DecisionRecord{existing}, decisionAccess) {
		return
	}
	if !a.rejectUpdateVisibility(w, r, "decision", body.Visibility) {
		return
	}
	redactions := redactTexts(&body.Title, &body.Context)
	redactions += redactList(body.Alternatives) + redactList(body.Consequences) + redactList(body.Evidence)
	a.redactWrite(r, "decision", existing.ProjectID, redactions)
	record, revision, err := a.store.UpdateDecision(r.Context(), domain.Decision{
		ID:           existing.ID,
		ProjectID:    existing.ProjectID,
		Title:        body.Title,
		Status:       body.Status,
		Context:      body.Context,
		Alternatives: body.Alternatives,
		Consequences: body.Consequences,
		Evidence:     body.Evidence,
		Permalink:    body.Permalink,
	}, body.Revision)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The visibility and owner come from the row as the update
	// wrote it (read under its lock), not from the read before it: a
	// concurrent share cannot send this event to the wrong readers.
	a.publishRecord(revision, "decision", record.ID, "update", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusOK, record)
}

func (a *API) deleteDecision(w http.ResponseWriter, r *http.Request) {
	existing, err := a.store.GetDecision(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	revision, err := a.store.DeleteDecision(r.Context(), existing.ID, queryInt64(r, "revision"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "decision", existing.ID, "delete", existing.ProjectID, existing.Visibility, existing.CreatedBy)
	w.WriteHeader(http.StatusNoContent)
}

type attemptRequest struct {
	Title      string             `json:"title"`
	Hypothesis string             `json:"hypothesis"`
	Result     string             `json:"result"`
	Reason     string             `json:"reason"`
	Permalink  string             `json:"permalink"`
	Revision   int64              `json:"revision"`
	Provenance *domain.Provenance `json:"provenance,omitempty"`
	// Visibility is accepted on create only; see noteRequest.
	Visibility visibilityField `json:"visibility"`
}

func (a *API) listAttempts(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.requireProject(w, r, r.PathValue("id"), levelRead); !ok {
		return
	}
	opts, include, ok := a.recordListOptions(w, r)
	if !ok {
		return
	}
	items, err := a.store.ListAttempts(r.Context(), opts)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items = filterQuarantined(items, include, func(record AttemptRecord) domain.Provenance {
		return record.Attempt.Provenance
	})
	if !notePrivateReads(a, w, r, privateReadList, "attempt", items, attemptAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createAttempt(w http.ResponseWriter, r *http.Request) {
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body attemptRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	projectID := r.PathValue("id")
	if _, ok := a.requireProject(w, r, projectID, levelWrite); !ok {
		return
	}
	provenance, err := requestProvenance(body.Provenance)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireSessionAttribution(w, r, projectID, provenance) {
		return
	}
	ctx, ok := a.createVisibility(w, r, body.Visibility.value)
	if !ok {
		return
	}
	id := idempotentRecordID(r.Context(), "attempt", projectID, key)
	if stored, ok := storedReplay(r.Context(), id, projectID, a.store.GetAttempt, attemptProject); ok {
		writeReplay(w, stored)
		return
	}
	a.redactWrite(r, "attempt", projectID,
		redactTexts(&body.Title, &body.Hypothesis, &body.Result, &body.Reason))
	record, revision, err := a.store.CreateAttempt(ctx, domain.Attempt{
		ID:         id,
		ProjectID:  projectID,
		Title:      body.Title,
		Hypothesis: body.Hypothesis,
		Result:     body.Result,
		Reason:     body.Reason,
		Permalink:  body.Permalink,
		Provenance: provenance,
	})
	if err != nil {
		if stored, ok := conflictReplay(r.Context(), err, id, projectID, a.store.GetAttempt, attemptProject); ok {
			writeReplay(w, stored)
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "attempt", record.ID, "create", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusCreated, record)
}

func (a *API) getAttempt(w http.ResponseWriter, r *http.Request) {
	record, err := a.store.GetAttempt(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireRecordRead(w, r, record.ProjectID, record.Visibility) {
		return
	}
	if !notePrivateReads(a, w, r, privateReadDetail, "attempt", []AttemptRecord{record}, attemptAccess) {
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (a *API) updateAttempt(w http.ResponseWriter, r *http.Request) {
	var body attemptRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	existing, err := a.store.GetAttempt(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	// An admin updating another user's private record reads it: audited
	// before the write, so the result and a 409 never leave unaudited.
	if !notePrivateReads(a, w, r, privateReadWrite, "attempt", []AttemptRecord{existing}, attemptAccess) {
		return
	}
	if !a.rejectUpdateVisibility(w, r, "attempt", body.Visibility) {
		return
	}
	a.redactWrite(r, "attempt", existing.ProjectID,
		redactTexts(&body.Title, &body.Hypothesis, &body.Result, &body.Reason))
	record, revision, err := a.store.UpdateAttempt(r.Context(), domain.Attempt{
		ID:         existing.ID,
		ProjectID:  existing.ProjectID,
		Title:      body.Title,
		Hypothesis: body.Hypothesis,
		Result:     body.Result,
		Reason:     body.Reason,
		Permalink:  body.Permalink,
	}, body.Revision)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	// The visibility and owner come from the row as the update
	// wrote it (read under its lock), not from the read before it: a
	// concurrent share cannot send this event to the wrong readers.
	a.publishRecord(revision, "attempt", record.ID, "update", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusOK, record)
}

func (a *API) deleteAttempt(w http.ResponseWriter, r *http.Request) {
	existing, err := a.store.GetAttempt(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	revision, err := a.store.DeleteAttempt(r.Context(), existing.ID, queryInt64(r, "revision"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "attempt", existing.ID, "delete", existing.ProjectID, existing.Visibility, existing.CreatedBy)
	w.WriteHeader(http.StatusNoContent)
}

type handoffRequest struct {
	Summary    string             `json:"summary"`
	GitContext string             `json:"gitContext"`
	NextAction string             `json:"nextAction"`
	Permalink  string             `json:"permalink"`
	Provenance *domain.Provenance `json:"provenance,omitempty"`
	// Visibility is accepted on create only; see noteRequest.
	Visibility visibilityField `json:"visibility"`
}

func (a *API) listHandoffs(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.requireProject(w, r, r.PathValue("id"), levelRead); !ok {
		return
	}
	opts, include, ok := a.recordListOptions(w, r)
	if !ok {
		return
	}
	items, err := a.store.ListHandoffs(r.Context(), opts)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	items = filterQuarantined(items, include, func(record HandoffRecord) domain.Provenance {
		return record.Handoff.Provenance
	})
	if !notePrivateReads(a, w, r, privateReadList, "handoff", items, handoffAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) createHandoff(w http.ResponseWriter, r *http.Request) {
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body handoffRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	projectID := r.PathValue("id")
	if _, ok := a.requireProject(w, r, projectID, levelWrite); !ok {
		return
	}
	provenance, err := requestProvenance(body.Provenance)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireSessionAttribution(w, r, projectID, provenance) {
		return
	}
	ctx, ok := a.createVisibility(w, r, body.Visibility.value)
	if !ok {
		return
	}
	id := idempotentRecordID(r.Context(), "handoff", projectID, key)
	if stored, ok := storedReplay(r.Context(), id, projectID, a.store.GetHandoff, handoffProject); ok {
		writeReplay(w, stored)
		return
	}
	a.redactWrite(r, "handoff", projectID,
		redactTexts(&body.Summary, &body.GitContext, &body.NextAction))
	record, revision, err := a.store.CreateHandoff(ctx, domain.Handoff{
		ID:         id,
		ProjectID:  projectID,
		Summary:    body.Summary,
		GitContext: body.GitContext,
		NextAction: body.NextAction,
		Permalink:  body.Permalink,
		Provenance: provenance,
	})
	if err != nil {
		if stored, ok := conflictReplay(r.Context(), err, id, projectID, a.store.GetHandoff, handoffProject); ok {
			writeReplay(w, stored)
			return
		}
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "handoff", record.ID, "create", record.ProjectID, record.Visibility, record.CreatedBy)
	writeJSON(w, http.StatusCreated, record)
}

func (a *API) getHandoff(w http.ResponseWriter, r *http.Request) {
	record, err := a.store.GetHandoff(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireRecordRead(w, r, record.ProjectID, record.Visibility) {
		return
	}
	if !notePrivateReads(a, w, r, privateReadDetail, "handoff", []HandoffRecord{record}, handoffAccess) {
		return
	}
	writeJSON(w, http.StatusOK, record)
}

func (a *API) deleteHandoff(w http.ResponseWriter, r *http.Request) {
	existing, err := a.store.GetHandoff(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !a.requireOwner(w, r, existing.ProjectID, existing.CreatedBy) {
		return
	}
	revision, err := a.store.DeleteHandoff(r.Context(), existing.ID, queryInt64(r, "revision"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.publishRecord(revision, "handoff", existing.ID, "delete", existing.ProjectID, existing.Visibility, existing.CreatedBy)
	w.WriteHeader(http.StatusNoContent)
}

// requireOwner enforces project access plus "members change only their own
// knowledge": the caller needs write access to the record's project (404 when
// it cannot even read it). Admins, and maintainers of a restricted project,
// may update or delete any record there; members only those they created.
// Records with an unknown owner (created before ownership was tracked) are
// admin- or maintainer-only. It writes the error and returns false if denied.
func (a *API) requireOwner(w http.ResponseWriter, r *http.Request, projectID, createdBy string) bool {
	principal, ok := principalFrom(r.Context())
	if !ok {
		writeAuthError(w)
		return false
	}
	access, ok := a.requireProject(w, r, projectID, levelWrite)
	if !ok {
		return false
	}
	if principal.User.Role.Can(domain.CapManageProjects) {
		return true
	}
	if access.restricted && access.level >= levelMaintain {
		return true
	}
	if createdBy != "" && createdBy == principal.User.ID {
		return true
	}
	writeErrorCode(w, http.StatusForbidden, "forbidden", "only the record owner or an admin can change this record")
	return false
}
