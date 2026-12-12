package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Takeaways on the server (S4 §8, S2 §4–§10). A takeaway of a project is read
// like a knowledge record of that project (project ACL, org bypass, the
// visibility filter of S4 §5); a global takeaway (project "") is readable by
// every caller whose token is not limited to projects. Private takeaways are
// read only by their owner, and by an admin through the access audit.
//
// The server keeps the S2 rules of the file store: create-only ids, fixed
// identity fields, the status lifecycle, a compare-and-swap on updatedAt (in
// whole seconds) and one helpful vote per user and takeaway.

// Takeaway error codes beyond domain.TakeawayErrorCode.
const (
	takeawayCodeStale        = "takeaway_stale"
	takeawayCodeAlreadyVoted = "already_voted"
	takeawayCodeReflectOff   = "reflection_off"
	takeawayCASAttempts      = 3
	// maxTakeawayQueryBytes bounds the full-text query of a listing.
	maxTakeawayQueryBytes = domain.MaxTakeawayQueryBytes
)

// takeawayCreateRequest is the POST /v1/takeaways body: the S2 takeaway plus
// an optional visibility (default: the setting visibility.takeaways).
type takeawayCreateRequest struct {
	domain.Takeaway
	Visibility *string `json:"visibility,omitempty"`
}

// takeawayUpdateRequest is the PUT /v1/takeaways/{id} body: the whole next
// takeaway and the updatedAt it was derived from.
type takeawayUpdateRequest struct {
	Takeaway          domain.Takeaway `json:"takeaway"`
	ExpectedUpdatedAt time.Time       `json:"expectedUpdatedAt"`
}

type takeawayStatusRequest struct {
	Status            domain.TakeawayStatus   `json:"status"`
	Reviewer          domain.TakeawayReviewer `json:"reviewer,omitempty"`
	Reason            string                  `json:"reason,omitempty"`
	ExpectedUpdatedAt time.Time               `json:"expectedUpdatedAt,omitzero"`
}

type takeawayFeedbackRequest struct {
	Helpful bool `json:"helpful"`
}

type takeawayShareRequest struct {
	Visibility        string    `json:"visibility"`
	ExpectedUpdatedAt time.Time `json:"expectedUpdatedAt,omitzero"`
}

func takeawayAccess(takeaway ports.ServerTakeaway) (string, domain.Visibility, string) {
	return takeaway.ID, takeaway.Visibility, takeaway.CreatedBy
}

// canonicalTakeaway is the stored form: normalised, times in whole UTC
// seconds (the file store's form, so both modes compare equal).
func canonicalTakeaway(t domain.Takeaway) domain.Takeaway {
	t = domain.NormalizeTakeaway(t)
	t.CreatedAt = t.CreatedAt.UTC().Truncate(time.Second)
	t.UpdatedAt = t.UpdatedAt.UTC().Truncate(time.Second)
	return t
}

// writeTakeawayError maps the takeaway errors to their codes and falls back
// to writeError.
func (a *API) writeTakeawayError(w http.ResponseWriter, r *http.Request, err error) {
	var takeawayErr *domain.TakeawayError
	var stale *domain.RevisionConflictError
	switch {
	case errors.As(err, &takeawayErr):
		writeErrorCode(w, http.StatusBadRequest, string(takeawayErr.Code), takeawayErr.Error())
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{
			"code": takeawayCodeStale, "message": "the takeaway changed since it was read",
			"currentUpdatedAt": stale.CurrentUpdatedAt.UTC(),
		}})
	case errors.Is(err, ports.ErrTakeawayAlreadyVoted):
		writeErrorCode(w, http.StatusConflict, takeawayCodeAlreadyVoted, "you already voted on this takeaway")
	default:
		a.writeError(w, r, err)
	}
}

// requireTakeawayRead checks the project part of reading takeaway (the store
// already applied the visibility filter). It writes 404 and returns false
// when refused.
func (a *API) requireTakeawayRead(w http.ResponseWriter, r *http.Request, takeaway ports.ServerTakeaway) bool {
	if takeaway.ProjectID != "" {
		return a.requireRecordRead(w, r, takeaway.ProjectID, takeaway.Visibility)
	}
	// A token limited to projects reaches no global takeaway, its owner's
	// included.
	if grantFrom(r.Context()).projectLimited() {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return false
	}
	return true
}

// requireTakeawayWrite checks write access for projectID ("" is the global
// scope: records.write and a token not limited to projects).
func (a *API) requireTakeawayWrite(w http.ResponseWriter, r *http.Request, projectID string) bool {
	if projectID != "" {
		_, ok := a.requireProject(w, r, projectID, levelWrite)
		return ok
	}
	if !requireCapability(w, r, domain.CapWrite, "your role cannot write takeaways") {
		return false
	}
	if grantFrom(r.Context()).projectLimited() {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "a token limited to projects cannot write global takeaways")
		return false
	}
	return true
}

// loadTakeaway loads one takeaway the caller may read, auditing an admin's
// read of another user's private takeaway with action. It writes the error
// and returns false when refused.
func (a *API) loadTakeaway(w http.ResponseWriter, r *http.Request, id string, action privateReadAction) (ports.ServerTakeaway, bool) {
	if !domain.IsTakeawayID(id) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return ports.ServerTakeaway{}, false
	}
	takeaway, err := a.store.GetTakeaway(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return ports.ServerTakeaway{}, false
	}
	if !a.requireTakeawayRead(w, r, takeaway) {
		return ports.ServerTakeaway{}, false
	}
	if !notePrivateReads(a, w, r, action, ports.RecordTakeaway, []ports.ServerTakeaway{takeaway}, takeawayAccess) {
		return ports.ServerTakeaway{}, false
	}
	return takeaway, true
}

// listTakeaways serves GET /v1/takeaways.
func (a *API) listTakeaways(w http.ResponseWriter, r *http.Request) {
	filter, ok := a.takeawayFilter(w, r)
	if !ok {
		return
	}
	items, err := a.store.ListTakeaways(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !notePrivateReads(a, w, r, privateReadList, ports.RecordTakeaway, items, takeawayAccess) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// takeawayFilter parses the listing query and pushes the caller's project
// access into the filter.
func (a *API) takeawayFilter(w http.ResponseWriter, r *http.Request) (ports.ServerTakeawayFilter, bool) {
	limit, offset := limitOffset(r)
	principal, _ := principalFrom(r.Context())
	filter := ports.ServerTakeawayFilter{
		CallerID:      principal.User.ID,
		ProjectID:     queryString(r, "project"),
		IncludeGlobal: queryString(r, "includeGlobal") == "true",
		Scope:         domain.TakeawayScope(queryString(r, "scope")),
		Polarity:      domain.TakeawayPolarity(queryString(r, "polarity")),
		Status:        domain.TakeawayStatus(queryString(r, "status")),
		Query:         strings.TrimSpace(queryString(r, "query")),
		Session:       queryString(r, "session"),
		Harness:       strings.ToLower(queryString(r, "harness")),
		Limit:         clampProgramLimit(limit),
		Offset:        max(offset, 0),
	}
	if err := validateTakeawayFilter(filter); err != nil {
		a.writeError(w, r, err)
		return filter, false
	}
	createdBy, ok := createdByFilter(w, r)
	if !ok {
		return filter, false
	}
	filter.CreatedBy = createdBy
	if filter.ProjectID != "" {
		if _, ok := a.requireProject(w, r, filter.ProjectID, levelRead); !ok {
			return filter, false
		}
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return filter, false
	}
	filter.Unreadable = view.unreadable()
	if grant := grantFrom(r.Context()); grant.projectLimited() {
		filter.Allowed = append([]string{}, grant.projects...)
		filter.NoGlobal = true
	}
	if !a.takeawaySessionAliases(w, r, &filter, view) {
		return filter, false
	}
	return filter, true
}

func validateTakeawayFilter(filter ports.ServerTakeawayFilter) error {
	if filter.Scope != "" && !filter.Scope.Valid() {
		return domain.NewValidationError("scope", fmt.Sprintf("unknown scope %q", filter.Scope))
	}
	if filter.Polarity != "" && !filter.Polarity.Valid() {
		return domain.NewValidationError("polarity", fmt.Sprintf("unknown polarity %q", filter.Polarity))
	}
	if filter.Status != "" && !filter.Status.Valid() {
		return domain.NewValidationError("status", fmt.Sprintf("unknown status %q", filter.Status))
	}
	if filter.Harness != "" && filter.Session == "" {
		return domain.NewValidationError("harness", "needs session")
	}
	if len(filter.Query) > maxTakeawayQueryBytes || !utf8.ValidString(filter.Query) {
		return domain.NewValidationError("query", fmt.Sprintf("must be valid UTF-8 of at most %d bytes", maxTakeawayQueryBytes))
	}
	return nil
}

// getTakeaway serves GET /v1/takeaways/{id}.
func (a *API) getTakeaway(w http.ResponseWriter, r *http.Request) {
	takeaway, ok := a.loadTakeaway(w, r, r.PathValue("id"), privateReadDetail)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, takeaway)
}

// createTakeaway serves POST /v1/takeaways: create-only, the caller becomes
// the owner, the server sets createdAt and updatedAt (client times are
// ignored). An Idempotency-Key binds the create the way record creates are
// bound: to the caller, the project and the key (idempotentRecordID), and
// here also to the request body. A repeat with the same key and body
// replays the stored takeaway (200, Idempotent-Replay); the same key with
// another body is 409 idempotency_conflict; a create without a key whose id
// exists is 409.
func (a *API) createTakeaway(w http.ResponseWriter, r *http.Request) {
	key, ok := requestIdempotencyKey(w, r)
	if !ok {
		return
	}
	var body takeawayCreateRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	takeaway := canonicalTakeaway(body.Takeaway)
	requestHash, err := takeawayRequestHash(takeaway, body.Visibility)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	now := a.cfg.Now().UTC().Truncate(time.Second)
	takeaway.CreatedAt, takeaway.UpdatedAt = now, now
	if err := takeaway.Validate(); err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	if !a.requireTakeawayWrite(w, r, takeaway.ProjectID) || !a.allowReflectionOrigin(w, r, takeaway.Origin) {
		return
	}
	visibility, ok := a.takeawayVisibility(w, r, body.Visibility)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	keyID := idempotentRecordID(r.Context(), ports.RecordTakeaway, takeaway.ProjectID, key)
	if a.replayTakeawayCreate(w, r, principal.User.ID, keyID, requestHash) {
		return
	}
	stored, err := a.store.CreateTakeaway(r.Context(), ports.ServerTakeaway{
		Takeaway: takeaway, CreatedBy: principal.User.ID, Visibility: visibility,
		IdempotencyKey: keyID, RequestHash: requestHash,
	})
	if err != nil {
		// A concurrent create with the same key lost the race to this one.
		if errors.Is(err, domain.ErrConflict) && a.replayTakeawayCreate(w, r, principal.User.ID, keyID, requestHash) {
			return
		}
		a.writeTakeawayError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, stored)
}

// replayTakeawayCreate answers a keyed create whose key the caller already
// used: the stored takeaway for the same body, 409 for another body. It
// returns false when the key is unused (or there is no key).
func (a *API) replayTakeawayCreate(w http.ResponseWriter, r *http.Request, callerID, keyID, requestHash string) bool {
	if keyID == "" {
		return false
	}
	existing, err := a.store.TakeawayByIdempotencyKey(r.Context(), callerID, keyID)
	if errors.Is(err, domain.ErrNotFound) {
		return false
	}
	if err != nil {
		a.writeError(w, r, err)
		return true
	}
	if existing.RequestHash != requestHash {
		writeErrorCode(w, http.StatusConflict, idempotencyConflictCode, "Idempotency-Key was already used with a different request body")
		return true
	}
	writeReplay(w, existing)
	return true
}

// takeawayRequestHash is the hash of a create request as the client sent it
// (the canonical takeaway and the requested visibility).
func takeawayRequestHash(takeaway domain.Takeaway, visibility *string) (string, error) {
	raw, err := json.Marshal(struct {
		Takeaway   domain.Takeaway `json:"takeaway"`
		Visibility *string         `json:"visibility"`
	}{takeaway, visibility})
	if err != nil {
		return "", fmt.Errorf("hash takeaway request: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// allowReflectionOrigin enforces reflection.mode (S2 §10, S4 §7) on a
// takeaway written by reflection: an agent takeaway needs mode agent or
// both, a worker takeaway worker or both. A human takeaway is always
// allowed. It writes 403 reflection_off and returns false when refused.
func (a *API) allowReflectionOrigin(w http.ResponseWriter, r *http.Request, origin domain.TakeawayOrigin) bool {
	if origin == domain.TakeawayOriginHuman {
		return true
	}
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	mode := values.String(domain.SettingReflectionMode)
	allowed := mode == "both" || (origin == domain.TakeawayOriginAgent && mode == "agent") ||
		(origin == domain.TakeawayOriginWorker && mode == "worker")
	if !allowed {
		writeErrorCode(w, http.StatusForbidden, takeawayCodeReflectOff,
			"reflection is off on this server for "+string(origin)+" takeaways (setting reflection.mode)")
	}
	return allowed
}

// takeawayVisibility resolves the visibility of a new takeaway: the value
// named, or the setting visibility.takeaways capped to what the caller may
// give. A value wider than the caller may give is 403.
func (a *API) takeawayVisibility(w http.ResponseWriter, r *http.Request, raw *string) (domain.Visibility, bool) {
	requested, err := domain.ParseVisibility("visibility", derefString(raw))
	if err != nil {
		a.writeError(w, r, err)
		return "", false
	}
	ctx := r.Context()
	if requested == "" {
		values, err := a.settingValues(ctx)
		if err != nil {
			a.writeError(w, r, err)
			return "", false
		}
		requested = domain.Visibility(values.String(domain.SettingVisibilityTakeaways))
		if max := maxWritableVisibility(ctx); max != "" && requested.Wider(max) {
			requested = max
		}
	}
	if !mayGiveVisibility(ctx, requested) {
		writeVisibilityNotAllowed(w, "takeaway", requested)
		return "", false
	}
	return requested, true
}

// updateTakeaway serves PUT /v1/takeaways/{id}: the compare-and-swap write
// behind ports.TakeawayStore.MutateTakeaway. Identity fields are fixed, a
// status change must be a lifecycle transition, and helpful counts may move
// by exactly one vote of the caller.
func (a *API) updateTakeaway(w http.ResponseWriter, r *http.Request) {
	var body takeawayUpdateRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	current, ok := a.loadTakeaway(w, r, r.PathValue("id"), privateReadWrite)
	if !ok {
		return
	}
	update, err := a.planTakeawayUpdate(r.Context(), current, body.Takeaway, body.ExpectedUpdatedAt)
	if err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	if !a.requireTakeawayChange(w, r, current, classifyTakeawayChange(current.Takeaway, update.Next)) {
		return
	}
	bindReinforcement(r.Context(), current, &update)
	stored, err := a.store.UpdateTakeaway(r.Context(), current.ID, update)
	if err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stored)
}

// planTakeawayUpdate checks next against current and builds the store write.
func (a *API) planTakeawayUpdate(ctx context.Context, current ports.ServerTakeaway, next domain.Takeaway, expected time.Time) (ports.ServerTakeawayUpdate, error) {
	if expected.IsZero() {
		return ports.ServerTakeawayUpdate{}, domain.NewValidationError("expectedUpdatedAt", "is required")
	}
	if !expected.UTC().Truncate(time.Second).Equal(current.UpdatedAt) {
		return ports.ServerTakeawayUpdate{}, domain.NewRevisionConflictError(ports.RecordTakeaway, current.ID, current.UpdatedAt)
	}
	next = canonicalTakeaway(next)
	if err := checkTakeawayIdentity(current.Takeaway, next); err != nil {
		return ports.ServerTakeawayUpdate{}, err
	}
	// The server owns the times and the review stamp: client values are
	// ignored (createdAt, updatedAt) or re-derived from the transition
	// (reviewed, trust).
	// An accept that the client marks unreviewed declares the auto-accept
	// rule; every other move is stamped as the person's.
	declaredAuto := next.Status == domain.TakeawayAccepted && !next.Reviewed
	next.CreatedAt = current.CreatedAt
	next.UpdatedAt = nextTakeawayRevision(a.cfg.Now(), current.UpdatedAt)
	next.Reviewed, next.Trust = current.Reviewed, current.Trust
	if next.Status != current.Status {
		reviewer := domain.TakeawayReviewerHuman
		if declaredAuto {
			reviewer = domain.TakeawayReviewerAuto
		}
		reviewed, err := domain.ApplyTakeawayTransition(current.Takeaway, next.Status, reviewer, a.cfg.Now())
		if err != nil {
			return ports.ServerTakeawayUpdate{}, err
		}
		next.Reviewed, next.Trust = reviewed.Reviewed, reviewed.Trust
	}
	if err := next.Validate(); err != nil {
		return ports.ServerTakeawayUpdate{}, err
	}
	principal, _ := principalFrom(ctx)
	update := ports.ServerTakeawayUpdate{Expected: current.UpdatedAt, Next: next, ActorID: principal.User.ID}
	vote, err := takeawayVote(current.Helpful, next.Helpful)
	if err != nil {
		return ports.ServerTakeawayUpdate{}, err
	}
	if vote != nil {
		vote.UserID = principal.User.ID
		update.Vote = vote
	}
	if next.Status != current.Status {
		update.StatusChange = &ports.ServerTakeawayStatusChange{From: current.Status, To: next.Status}
	}
	return update, nil
}

// takeawayVote reads the vote a helpful change carries: none, or exactly one
// helpful or unhelpful vote.
func takeawayVote(before, after domain.TakeawayHelpful) (*ports.ServerTakeawayVote, error) {
	up, down := after.Up-before.Up, after.Down-before.Down
	switch {
	case up == 0 && down == 0:
		return nil, nil
	case up == 1 && down == 0:
		return &ports.ServerTakeawayVote{Helpful: true}, nil
	case up == 0 && down == 1:
		return &ports.ServerTakeawayVote{Helpful: false}, nil
	default:
		return nil, domain.NewValidationError("takeaway.helpful", "may change by one vote per write")
	}
}

// checkTakeawayIdentity refuses a change of the fields fixed at creation (the
// file store's rule).
func checkTakeawayIdentity(current, next domain.Takeaway) error {
	fields := []struct{ name, before, after string }{
		{"takeaway.id", current.ID, next.ID},
		{"takeaway.projectId", current.ProjectID, next.ProjectID},
		{"takeaway.scope", string(current.Scope), string(next.Scope)},
		{"takeaway.origin", string(current.Origin), string(next.Origin)},
		{"takeaway.session", current.Session, next.Session},
		{"takeaway.harness", current.Harness, next.Harness},
	}
	for _, field := range fields {
		if field.before != field.after {
			return domain.NewValidationError(field.name, "cannot change after the takeaway was created")
		}
	}
	return nil
}

// nextTakeawayRevision is the next updatedAt: now in whole seconds, at least
// one second after stored.
func nextTakeawayRevision(now, stored time.Time) time.Time {
	now = now.UTC().Truncate(time.Second)
	if !now.After(stored) {
		return stored.Add(time.Second)
	}
	return now
}

// setTakeawayStatus serves POST /v1/takeaways/{id}/status: a review by a
// person (or the auto-accept rule) with its reason in the status trail.
func (a *API) setTakeawayStatus(w http.ResponseWriter, r *http.Request) {
	var body takeawayStatusRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if body.Reviewer != "" && !body.Reviewer.Valid() {
		a.writeTakeawayError(w, r, &domain.TakeawayError{Code: domain.TakeawayCodeInvalidReviewer, Field: "reviewer",
			Message: fmt.Sprintf("must be human or auto, got %q", body.Reviewer)})
		return
	}
	if len(body.Reason) > 500 {
		a.writeError(w, r, domain.NewValidationError("reason", "must be at most 500 bytes"))
		return
	}
	current, ok := a.loadTakeaway(w, r, r.PathValue("id"), privateReadWrite)
	if !ok || !a.requireTakeawayChange(w, r, current, takeawayChange{status: true}) {
		return
	}
	if !body.ExpectedUpdatedAt.IsZero() && !body.ExpectedUpdatedAt.UTC().Truncate(time.Second).Equal(current.UpdatedAt) {
		a.writeTakeawayError(w, r, domain.NewRevisionConflictError(ports.RecordTakeaway, current.ID, current.UpdatedAt))
		return
	}
	if current.Status == body.Status {
		writeJSON(w, http.StatusOK, current)
		return
	}
	next, err := domain.ApplyTakeawayTransition(current.Takeaway, body.Status, stampedReviewer(body.Reviewer), a.cfg.Now())
	if err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	next = canonicalTakeaway(next)
	next.UpdatedAt = nextTakeawayRevision(a.cfg.Now(), current.UpdatedAt)
	principal, _ := principalFrom(r.Context())
	stored, err := a.store.UpdateTakeaway(r.Context(), current.ID, ports.ServerTakeawayUpdate{
		Expected: current.UpdatedAt, Next: next, ActorID: principal.User.ID,
		StatusChange: &ports.ServerTakeawayStatusChange{From: current.Status, To: next.Status, Reason: strings.TrimSpace(body.Reason)},
	})
	if err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stored)
}

// takeawayFeedback serves POST /v1/takeaways/{id}/feedback: one helpful or
// unhelpful vote of the caller, retried on a concurrent write.
func (a *API) takeawayFeedback(w http.ResponseWriter, r *http.Request) {
	var body takeawayFeedbackRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	// Anyone who can see the takeaway may vote (one vote per user).
	current, ok := a.loadTakeaway(w, r, r.PathValue("id"), privateReadWrite)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	for attempt := 1; ; attempt++ {
		next := current.Takeaway
		if body.Helpful {
			next.Helpful.Up++
		} else {
			next.Helpful.Down++
		}
		next.UpdatedAt = nextTakeawayRevision(a.cfg.Now(), current.UpdatedAt)
		stored, err := a.store.UpdateTakeaway(r.Context(), current.ID, ports.ServerTakeawayUpdate{
			Expected: current.UpdatedAt, Next: next, ActorID: principal.User.ID,
			Vote: &ports.ServerTakeawayVote{UserID: principal.User.ID, Helpful: body.Helpful},
		})
		var stale *domain.RevisionConflictError
		if errors.As(err, &stale) && attempt < takeawayCASAttempts {
			if current, err = a.store.GetTakeaway(r.Context(), current.ID); err != nil {
				a.writeError(w, r, err)
				return
			}
			continue
		}
		if err != nil {
			a.writeTakeawayError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, stored)
		return
	}
}

// shareTakeaway serves POST /v1/takeaways/{id}/share with the share rule of
// knowledge records (S4 §5): the owner moves its own takeaway between private
// and project; an admin may set any visibility it may give.
func (a *API) shareTakeaway(w http.ResponseWriter, r *http.Request) {
	var body takeawayShareRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	target, err := domain.ParseVisibility("visibility", body.Visibility)
	if err == nil && target == "" {
		err = domain.NewValidationError("visibility", "is required")
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	current, ok := a.loadTakeaway(w, r, r.PathValue("id"), privateReadWrite)
	if !ok || !a.allowTakeawayShare(w, r, current, target) {
		return
	}
	if !body.ExpectedUpdatedAt.IsZero() && !body.ExpectedUpdatedAt.UTC().Truncate(time.Second).Equal(current.UpdatedAt) {
		a.writeTakeawayError(w, r, domain.NewRevisionConflictError(ports.RecordTakeaway, current.ID, current.UpdatedAt))
		return
	}
	if current.Visibility == target {
		writeJSON(w, http.StatusOK, current)
		return
	}
	next := current.Takeaway
	next.UpdatedAt = nextTakeawayRevision(a.cfg.Now(), current.UpdatedAt)
	principal, _ := principalFrom(r.Context())
	stored, err := a.store.UpdateTakeaway(r.Context(), current.ID, ports.ServerTakeawayUpdate{
		Expected: current.UpdatedAt, Next: next, Visibility: target, ActorID: principal.User.ID,
	})
	if err != nil {
		a.writeTakeawayError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditRecordVisibility, EntityKind: ports.RecordTakeaway, EntityID: current.ID,
		Detail: map[string]any{
			"projectId": current.ProjectID, "ownerId": current.CreatedBy,
			"from": string(current.Visibility), "to": string(target), "widened": target.Wider(current.Visibility),
		},
	})
	writeJSON(w, http.StatusOK, stored)
}

// allowTakeawayShare is allowShare for a takeaway.
func (a *API) allowTakeawayShare(w http.ResponseWriter, r *http.Request, current ports.ServerTakeaway, target domain.Visibility) bool {
	ctx := r.Context()
	if !mayGiveVisibility(ctx, target) {
		writeVisibilityNotAllowed(w, "takeaway", target)
		return false
	}
	if callerCan(ctx, domain.CapManageProjects) {
		return true
	}
	principal, _ := principalFrom(ctx)
	if current.CreatedBy == "" || current.CreatedBy != principal.User.ID {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "only the takeaway owner or an admin can change its visibility")
		return false
	}
	if !requireCapability(w, r, domain.CapShareOwn, "your role cannot share takeaways") {
		return false
	}
	return a.requireTakeawayWrite(w, r, current.ProjectID)
}

// stampedReviewer is the reviewer of a status change: the authenticated
// person, unless the caller declares the auto-accept rule. The declaration
// can only lower the stamp (auto gives Reviewed false and Trust inferred,
// and may only accept), never raise it.
func stampedReviewer(declared domain.TakeawayReviewer) domain.TakeawayReviewer {
	if declared == domain.TakeawayReviewerAuto {
		return domain.TakeawayReviewerAuto
	}
	return domain.TakeawayReviewerHuman
}

// takeawayChange says what one write changes on a takeaway.
type takeawayChange struct {
	// text: the trigger, recommendation, body, category, polarity,
	// confidence or model.
	text bool
	// status: a lifecycle move (accept, reject, retire, reopen).
	status bool
	// reinforce: seen, reinforced_by or evidence (a reflection that
	// produced the same lesson again).
	reinforce bool
	// boundedReinforce: the reinforcement is one ReinforceTakeaway step
	// (domain.IsSingleReinforcement), the most a non-owner may do.
	boundedReinforce bool
	// vote: one helpful or unhelpful vote.
	vote bool
}

// classifyTakeawayChange compares a planned write with the stored takeaway.
func classifyTakeawayChange(current, next domain.Takeaway) takeawayChange {
	return takeawayChange{
		text: current.Trigger != next.Trigger || current.Recommendation != next.Recommendation || current.Body != next.Body ||
			current.Category != next.Category || current.Polarity != next.Polarity ||
			current.Confidence != next.Confidence || current.Model != next.Model,
		status: current.Status != next.Status,
		reinforce: current.Seen != next.Seen || !slices.Equal(current.ReinforcedBy, next.ReinforcedBy) ||
			!slices.Equal(current.Evidence, next.Evidence),
		boundedReinforce: domain.IsSingleReinforcement(current, next),
		vote:             current.Helpful != next.Helpful,
	}
}

// bindReinforcement binds a counted reinforcement to the user who wrote it
// (S4 WP9a): ports.ServerTakeaway.ReinforcedUsers maps each session a
// non-owner, non-admin caller added to reinforced_by to that caller, and a
// caller already in the map is not counted again: the write keeps its
// evidence, but seen and reinforced_by stay as stored. The owner and admins
// keep the unbounded rule and are not recorded. Entries of sessions no
// longer in reinforced_by are dropped. Rows older than the map count each
// user's first reinforcement from now on.
func bindReinforcement(ctx context.Context, current ports.ServerTakeaway, update *ports.ServerTakeawayUpdate) {
	listed := append([]string{current.Session}, current.ReinforcedBy...)
	var added []string
	for _, session := range update.Next.ReinforcedBy {
		if !slices.Contains(listed, session) {
			added = append(added, session)
		}
	}
	principal, _ := principalFrom(ctx)
	trusted := (current.CreatedBy != "" && current.CreatedBy == principal.User.ID) || callerCan(ctx, domain.CapManageProjects)
	users := make(map[string]string, len(current.ReinforcedUsers)+1)
	for session, user := range current.ReinforcedUsers {
		if slices.Contains(update.Next.ReinforcedBy, session) {
			users[session] = user
		}
	}
	if !trusted && len(added) == 1 {
		if slices.Contains(slices.Collect(maps.Values(users)), principal.User.ID) {
			update.Next.Seen, update.Next.ReinforcedBy = current.Seen, slices.Clone(current.ReinforcedBy)
		} else {
			users[added[0]] = principal.User.ID
		}
	}
	if len(users) != len(current.ReinforcedUsers) || !maps.Equal(users, current.ReinforcedUsers) {
		update.ReinforcedUsers = users
	}
}

// requireTakeawayChange authorizes a write of a takeaway the caller can see
// (S4 review item 7):
//
//   - text: the owner or an admin;
//   - status: the owner, a maintainer of its project or an admin;
//   - reinforce: the owner or an admin freely; anyone else who may write
//     the takeaway's project (a global takeaway: anyone who may write global
//     takeaways) only one step: seen up by one with one new session in
//     reinforced_by, evidence only added;
//   - vote: anyone who can see it.
//
// Other members get 403; a takeaway they cannot see was already 404.
func (a *API) requireTakeawayChange(w http.ResponseWriter, r *http.Request, current ports.ServerTakeaway, change takeawayChange) bool {
	if (change.text || change.status || change.reinforce) && !a.requireTakeawayWrite(w, r, current.ProjectID) {
		return false
	}
	unboundedReinforce := change.reinforce && !change.boundedReinforce
	if !change.text && !change.status && !unboundedReinforce {
		return true
	}
	ctx := r.Context()
	principal, _ := principalFrom(ctx)
	if (current.CreatedBy != "" && current.CreatedBy == principal.User.ID) || callerCan(ctx, domain.CapManageProjects) {
		return true
	}
	if unboundedReinforce {
		writeErrorCode(w, http.StatusForbidden, "forbidden",
			"only the takeaway owner or an admin can change seen, reinforced_by or evidence beyond one reinforcement")
		return false
	}
	if change.text {
		writeErrorCode(w, http.StatusForbidden, "forbidden", "only the takeaway owner or an admin can change its text")
		return false
	}
	if current.ProjectID != "" {
		view, err := a.accessView(ctx)
		if err != nil {
			a.writeError(w, r, err)
			return false
		}
		if view.project(current.ProjectID).level >= levelMaintain {
			return true
		}
	}
	writeErrorCode(w, http.StatusForbidden, "forbidden", "only the takeaway owner, a project maintainer or an admin can change its status")
	return false
}
