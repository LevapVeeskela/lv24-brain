package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// ReflectRefusalCode is the stable, machine-readable reason a submitted
// takeaway was refused. It is one of the codes below or a domain code
// (domain.TakeawayErrorCode, for example missing_evidence or
// unknown_polarity), reported verbatim.
type ReflectRefusalCode string

const (
	// ReflectCodeOverLimit refuses an item past reflection.max_per_session,
	// in this call or counted over every takeaway the session produced.
	ReflectCodeOverLimit ReflectRefusalCode = "over_limit"
	// ReflectCodeMatchesRejected refuses an item that repeats a rejected
	// takeaway of the same project, scope and polarity (spec S2 §5).
	ReflectCodeMatchesRejected ReflectRefusalCode = "matches_rejected"
	// ReflectCodeEvidenceNotFound refuses an item whose evidence names a
	// record or session that does not exist in the project.
	ReflectCodeEvidenceNotFound ReflectRefusalCode = "evidence_not_found"

	// Call-level codes: the whole submit is refused with a *ReflectCallError
	// before anything is written.

	// ReflectCodeReflectionOff: reflection.mode is off, so no takeaway is
	// produced by any origin.
	ReflectCodeReflectionOff ReflectRefusalCode = "reflection_off"
	// ReflectCodeTooManyItems: the call carries more than
	// reflectMaxItemsFactor x reflection.max_per_session items.
	ReflectCodeTooManyItems ReflectRefusalCode = "too_many_items"
	// ReflectCodeSessionMismatch: the session record belongs to another
	// harness than the one given.
	ReflectCodeSessionMismatch ReflectRefusalCode = "session_mismatch"
	// ReflectCodeSessionClosed: an agent submit for a session that ended
	// more than reflectAgentSessionWindow ago.
	ReflectCodeSessionClosed ReflectRefusalCode = "session_closed"
	// ReflectCodeInvalidSession: the session id looks like a secret
	// (redaction would change it).
	ReflectCodeInvalidSession ReflectRefusalCode = "invalid_session"
	// ReflectCodeAlreadyReflected: a worker submit for a session whose record
	// already holds an outcome (the agent reflected first). Nothing is
	// written; origin agent never gets this code.
	ReflectCodeAlreadyReflected ReflectRefusalCode = "already_reflected"
)

// ReflectCallError refuses a whole reflection call (submit or feedback) with a
// stable code. It unwraps to a *domain.ValidationError, so surfaces that map
// validation errors keep working. Message never quotes the input.
type ReflectCallError struct {
	Code    ReflectRefusalCode
	Field   string
	Message string
}

func (e *ReflectCallError) Error() string {
	return fmt.Sprintf("%s (%s)", e.validation().Error(), e.Code)
}

// Unwrap exposes the plain validation error.
func (e *ReflectCallError) Unwrap() error { return e.validation() }

func (e *ReflectCallError) validation() *domain.ValidationError {
	return &domain.ValidationError{Field: e.Field, Message: e.Message}
}

func reflectCallError(code ReflectRefusalCode, field, message string) error {
	return &ReflectCallError{Code: code, Field: field, Message: message}
}

// ReflectItemStatus is what happened to one submitted takeaway.
type ReflectItemStatus string

const (
	ReflectItemCreated    ReflectItemStatus = "created"
	ReflectItemReinforced ReflectItemStatus = "reinforced"
	ReflectItemRefused    ReflectItemStatus = "refused"
)

// ReflectOutcomeSkip says why the session outcome was not stored.
type ReflectOutcomeSkip string

const (
	// ReflectOutcomeNotGiven: the submit carried no outcome.
	ReflectOutcomeNotGiven ReflectOutcomeSkip = "no_outcome"
	// ReflectOutcomeSessionNotFound: no session record exists for the
	// submitted session id; the takeaways are still written.
	ReflectOutcomeSessionNotFound ReflectOutcomeSkip = "session_not_found"
	// ReflectOutcomeHasOutcome: a worker submit found an outcome stored on
	// the record by the time it wrote its own; the stored one is kept.
	ReflectOutcomeHasOutcome ReflectOutcomeSkip = "has_outcome"
)

// errReflectOutcomePresent stops the outcome mutation of a worker submit when
// the record already holds an outcome.
var errReflectOutcomePresent = errors.New("reflect: the session already has an outcome")

const (
	// takeawayCASAttempts bounds the compare-and-swap retries of one
	// takeaway mutation.
	takeawayCASAttempts = 3
	// reflectAgentSessionWindow is how long after its end an agent may still
	// reflect on a session; an open session always qualifies. The worker has
	// no window: it reflects on closed sessions.
	reflectAgentSessionWindow = 24 * time.Hour
	// reflectMaxItemsFactor bounds the items of one call to this multiple of
	// reflection.max_per_session; a larger call is refused before any work.
	reflectMaxItemsFactor = 4
	// minCommitEvidenceLength and maxCommitEvidenceLength bound a commit id
	// accepted as evidence on submit (abbreviated to full SHA-1).
	minCommitEvidenceLength = 7
	maxCommitEvidenceLength = 40
)

// TakeawaySubmission is one takeaway as a producer submits it. Text is
// redacted by SubmitReflection before anything is built from it.
type TakeawaySubmission struct {
	Polarity domain.TakeawayPolarity
	Category domain.TakeawayCategory
	// Scope is project, harness or global; empty selects project.
	Scope          domain.TakeawayScope
	Trigger        string
	Recommendation string
	Body           string
	Confidence     float64
	Evidence       []domain.TakeawayEvidence
}

// ReflectSubmitOptions is the input of SubmitReflection.
type ReflectSubmitOptions struct {
	// ReflectionSessionRef names the project and the session the takeaways
	// come from, resolved exactly as PrepareReflection and ReflectionDue
	// resolve it (reflectionProject, then sessionInProject). ProjectID is
	// required; evidence is resolved in that project and a global-scope
	// takeaway is stored without a project. Harness is the producing harness.
	ReflectionSessionRef
	// Outcome and OutcomeNote are stored on the session record; an empty
	// outcome stores nothing.
	Outcome     domain.SessionOutcome
	OutcomeNote string
	Takeaways   []TakeawaySubmission
	// Origin is agent (default), worker or human. It is a TRUSTED parameter:
	// the surface or composition root sets it and never copies it from
	// agent-supplied input. MCP brain_reflect and CLI brain reflect submit
	// always pass agent; only the background worker passes worker; no S2
	// submit surface exposes human.
	Origin domain.TakeawayOrigin
	// Model is the producer's model name as reported; may be empty. It is
	// redacted before it is stored.
	Model string
}

// ReflectItemResult is the result of one submitted takeaway, in input order.
type ReflectItemResult struct {
	Status ReflectItemStatus
	// ID is the created or reinforced takeaway.
	ID string
	// Code and Message explain a refusal. Message never echoes secret-looking
	// text: it is redacted.
	Code    ReflectRefusalCode
	Message string
	// Contradicts names a live takeaway a created item contradicts (spec S2
	// §5). Nothing is stored for the link; review derives the finding.
	Contradicts string
}

// ReflectSubmitResult is the outcome of SubmitReflection.
type ReflectSubmitResult struct {
	ProjectID string
	// SessionID is the session the takeaways are attributed to: the brain
	// session id when a record exists, otherwise the submitted id.
	SessionID string
	Items     []ReflectItemResult
	// OutcomeStored reports that Outcome and OutcomeNote were written to the
	// session record; OutcomeSkipped says why not.
	OutcomeStored  bool
	OutcomeSkipped ReflectOutcomeSkip
	Outcome        domain.SessionOutcome
	OutcomeNote    string
}

// reflectSubmission is the validated, resolved context of one submit.
type reflectSubmission struct {
	opts      ReflectSubmitOptions
	store     ports.TakeawayStore
	sessions  ports.SessionStore
	project   domain.Project
	harness   string
	session   domain.Session
	hasRecord bool
	sessionID string
	// aliases are every id of the submitting session: the brain id, the
	// submitted id and the record's harness id.
	aliases  []string
	note     string
	limit    int
	produced int
	created  int
	now      time.Time
	// candidates are the takeaways of the project plus the global ones,
	// updated as items are created or reinforced.
	candidates []domain.Takeaway
	records    map[string]Record
	evidence   map[domain.TakeawayEvidence]bool
	startTimes map[string]time.Time
}

// SubmitReflection stores the takeaways a session produced (spec S2 §5): each
// item is created, reinforces an existing takeaway, or is refused with a
// stable code; then the session outcome is set on the session record. Items
// are independent: a refused item never rolls back another. An I/O error on
// an item returns the results so far together with the error. Local and git
// mode only; server mode reports domain.ErrUnsupported.
func (a *App) SubmitReflection(ctx context.Context, opts ReflectSubmitOptions) (ReflectSubmitResult, error) {
	sub, err := a.prepareReflectSubmission(ctx, opts)
	if err != nil {
		return ReflectSubmitResult{}, err
	}
	result := ReflectSubmitResult{ProjectID: sub.project.ID, SessionID: sub.sessionID,
		Items: make([]ReflectItemResult, 0, len(opts.Takeaways))}
	var indexErrs []error
	for index, item := range opts.Takeaways {
		itemResult, itemErr := a.submitTakeaway(ctx, sub, index, item)
		if itemErr != nil && itemResult.ID == "" {
			return result, fmt.Errorf("reflect: takeaway %d: %w", index+1, itemErr)
		}
		indexErrs = append(indexErrs, itemErr)
		result.Items = append(result.Items, itemResult)
	}
	if err := a.storeReflectOutcome(ctx, sub, &result); err != nil {
		return result, err
	}
	return result, errors.Join(indexErrs...)
}

// prepareReflectSubmission validates the call and resolves the project, the
// session and the candidate takeaways.
func (a *App) prepareReflectSubmission(ctx context.Context, opts ReflectSubmitOptions) (*reflectSubmission, error) {
	store, err := a.takeawayStore()
	if err != nil {
		return nil, err
	}
	if err := a.requireStore(); err != nil {
		return nil, err
	}
	if a.cfg.Reflection.EffectiveMode() == config.ReflectionModeOff {
		return nil, reflectCallError(ReflectCodeReflectionOff, "reflection.mode", "is off; no takeaways are produced")
	}
	limit := a.cfg.Reflection.EffectiveMaxPerSession()
	if len(opts.Takeaways) > reflectMaxItemsFactor*limit {
		return nil, reflectCallError(ReflectCodeTooManyItems, "reflect.takeaways", fmt.Sprintf(
			"at most %d items per call (%d x reflection.max_per_session)", reflectMaxItemsFactor*limit, reflectMaxItemsFactor))
	}
	if opts.Origin == "" {
		opts.Origin = domain.TakeawayOriginAgent
	}
	note, err := validateReflectInput(&opts)
	if err != nil {
		return nil, err
	}
	project, err := a.reflectionProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	sessions, err := a.sessionStore()
	if err != nil {
		return nil, err
	}
	sub := &reflectSubmission{opts: opts, store: store, sessions: sessions, project: project, note: note,
		harness: reflectHarness(opts.Harness), limit: limit,
		now: a.now(), evidence: map[domain.TakeawayEvidence]bool{}, startTimes: map[string]time.Time{}}
	if err := a.resolveReflectSession(ctx, sub); err != nil {
		return nil, err
	}
	candidates, _, err := store.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: project.ID, IncludeGlobal: true})
	if err != nil {
		return nil, fmt.Errorf("reflect: list takeaways: %w", err)
	}
	sub.candidates = candidates
	sub.produced = producedBySession(candidates, sub.aliases...)
	if sub.records, err = a.reflectEvidenceRecords(ctx, project.ID, opts.Takeaways); err != nil {
		return nil, err
	}
	return sub, nil
}

// validateReflectInput checks the call-level fields at the boundary and
// returns the redacted outcome note.
func validateReflectInput(opts *ReflectSubmitOptions) (string, error) {
	opts.SessionID = strings.TrimSpace(opts.SessionID)
	if opts.SessionID == "" {
		return "", domain.NewValidationError("reflect.session", "is required")
	}
	if !validNativeID(opts.SessionID) {
		return "", domain.NewValidationError("reflect.session",
			"must be trimmed valid UTF-8 without control characters")
	}
	if redacted, _ := Redact(opts.SessionID); redacted != opts.SessionID {
		return "", reflectCallError(ReflectCodeInvalidSession, "reflect.session", "looks like a credential; pass the session id")
	}
	if !opts.Origin.Valid() {
		return "", &domain.TakeawayError{Code: domain.TakeawayCodeUnknownOrigin, Field: "reflect.origin",
			Message: "must be agent, worker or human"}
	}
	opts.Model, _ = Redact(strings.TrimSpace(opts.Model))
	if opts.Outcome != "" && !opts.Outcome.Valid() {
		return "", domain.NewValidationError("reflect.outcome", "must be success, partial, failed or abandoned")
	}
	note, _ := Redact(strings.TrimSpace(opts.OutcomeNote))
	return note, validateOutcomeNote(opts.Outcome, note)
}

// validateOutcomeNote mirrors the session rule for outcome_note, so a bad
// note fails before any takeaway is written.
func validateOutcomeNote(outcome domain.SessionOutcome, note string) error {
	if note == "" {
		return nil
	}
	if outcome == "" {
		return domain.NewValidationError("reflect.outcomeNote", "needs an outcome")
	}
	if len(note) > domain.MaxSessionOutcomeNoteBytes || !utf8.ValidString(note) ||
		strings.IndexFunc(note, unicode.IsControl) >= 0 || strings.IndexFunc(note, domain.IsHiddenOrBreakingRune) >= 0 {
		return domain.NewValidationError("reflect.outcomeNote", fmt.Sprintf(
			"must be one line of valid UTF-8 without control or format characters, at most %d bytes",
			domain.MaxSessionOutcomeNoteBytes))
	}
	return nil
}

// reflectHarness is the harness slug of the session records when the name
// slugs cleanly, otherwise the trimmed name (the domain validates it).
func reflectHarness(harness string) string {
	if slug, ok := SessionHarnessSlug(harness); ok {
		return slug
	}
	return strings.TrimSpace(harness)
}

// resolveReflectSession finds the session record of the submitted id with the
// resolver of PrepareReflection and ReflectionDue (sessionInProject): a brain
// session id is read directly; a harness id goes through this machine's
// session pointer, then the session key of harness, native id and machine.
// Without a record the submitted id is used as is (takeaways are written, the
// outcome is skipped and the session never counts for auto-accept). A record
// is bound to the call: its harness must be the given one, and for origin
// agent it must be open or have ended within reflectAgentSessionWindow.
func (a *App) resolveReflectSession(ctx context.Context, sub *reflectSubmission) error {
	sub.sessionID = sub.opts.SessionID
	sub.aliases = []string{sub.opts.SessionID}
	session, found, err := a.sessionInProject(ctx, sub.sessions, sub.project.ID, sub.opts.ReflectionSessionRef)
	if err != nil || !found {
		return err
	}
	if err := checkReflectSessionBinding(session, sub.harness, sub.opts.Origin, sub.now); err != nil {
		return err
	}
	sub.session, sub.hasRecord, sub.sessionID = session, true, session.ID
	sub.aliases = uniqueNonEmpty(session.ID, sub.opts.SessionID, session.NativeID)
	return nil
}

// checkReflectSessionBinding ties a session record to the call.
func checkReflectSessionBinding(session domain.Session, harness string, origin domain.TakeawayOrigin, now time.Time) error {
	if session.Harness != harness {
		return reflectCallError(ReflectCodeSessionMismatch, "reflect.session",
			"belongs to another harness than the one given")
	}
	if origin == domain.TakeawayOriginAgent && !sessionOpenForAgent(session, now) {
		return reflectCallError(ReflectCodeSessionClosed, "reflect.session", fmt.Sprintf(
			"ended more than %s ago; an agent reflects only on a recent session", reflectAgentSessionWindow))
	}
	if origin == domain.TakeawayOriginWorker && session.Outcome != "" {
		return reflectCallError(ReflectCodeAlreadyReflected, "reflect.session",
			"already has an outcome; the worker does not reflect on it again")
	}
	return nil
}

// sessionOpenForAgent reports an open session, or one that ended no more than
// reflectAgentSessionWindow before now.
func sessionOpenForAgent(session domain.Session, now time.Time) bool {
	if session.Status == domain.SessionOpen {
		return true
	}
	return !session.EndedAt.IsZero() && now.Sub(session.EndedAt) <= reflectAgentSessionWindow
}

func uniqueNonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

// producedBySession counts the takeaways whose first producer is the session,
// under either of its ids.
func producedBySession(takeaways []domain.Takeaway, ids ...string) int {
	count := 0
	for _, takeaway := range takeaways {
		for _, id := range ids {
			if id != "" && takeaway.Session == id {
				count++
				break
			}
		}
	}
	return count
}

// reflectEvidenceRecords loads every attempt, decision, note and handoff the
// submit cites with one listing of the project.
func (a *App) reflectEvidenceRecords(ctx context.Context, projectID string, items []TakeawaySubmission) (map[string]Record, error) {
	var ids []string
	for _, item := range items {
		for _, evidence := range item.Evidence {
			if isRecordEvidence(evidence.Kind) {
				ids = append(ids, strings.TrimSpace(evidence.ID))
			}
		}
	}
	if len(ids) == 0 {
		return map[string]Record{}, nil
	}
	records, err := a.RecordsByIDs(ctx, projectID, ids)
	if err != nil {
		return nil, fmt.Errorf("reflect: read evidence records: %w", err)
	}
	return records, nil
}

func isRecordEvidence(kind domain.TakeawayEvidenceKind) bool {
	switch kind {
	case domain.TakeawayEvidenceAttempt, domain.TakeawayEvidenceDecision,
		domain.TakeawayEvidenceNote, domain.TakeawayEvidenceHandoff:
		return true
	default:
		return false
	}
}

// submitTakeaway processes one item. A refusal is a result with a nil error.
// A non-nil error with an empty result ID is an I/O failure; a non-nil error
// next to an ID is a committed write whose index update failed.
func (a *App) submitTakeaway(ctx context.Context, sub *reflectSubmission, index int, item TakeawaySubmission) (ReflectItemResult, error) {
	if index >= sub.limit {
		return refusedReflectItem(ReflectCodeOverLimit, fmt.Sprintf(
			"reflection.max_per_session allows %d takeaways per session", sub.limit)), nil
	}
	draft, refusal, err := a.buildReflectTakeaway(sub, item)
	if refusal != nil || err != nil {
		return refusalOrEmpty(refusal), err
	}
	if refusal, err := a.checkReflectEvidence(ctx, sub, draft.Evidence); refusal != nil || err != nil {
		return refusalOrEmpty(refusal), err
	}
	match := findTakeawayRepeat(draft, sub.candidates)
	switch {
	case match.found && match.rejected:
		return refusedReflectItem(ReflectCodeMatchesRejected, fmt.Sprintf(
			"repeats the rejected takeaway %s", match.takeaway.ID)), nil
	case match.found:
		return a.reinforceReflectTakeaway(ctx, sub, match.takeaway, draft)
	}
	if sub.produced+sub.created >= sub.limit {
		return refusedReflectItem(ReflectCodeOverLimit, fmt.Sprintf(
			"the session already produced %d takeaways; reflection.max_per_session is %d",
			sub.produced+sub.created, sub.limit)), nil
	}
	return a.createReflectTakeaway(ctx, sub, draft)
}

func refusalOrEmpty(refusal *ReflectItemResult) ReflectItemResult {
	if refusal == nil {
		return ReflectItemResult{}
	}
	return *refusal
}

// buildReflectTakeaway redacts the text, then builds and validates a proposed
// takeaway. A validation failure is a refusal with the domain's code.
func (a *App) buildReflectTakeaway(sub *reflectSubmission, item TakeawaySubmission) (domain.Takeaway, *ReflectItemResult, error) {
	trigger, recommendation, body := item.Trigger, item.Recommendation, item.Body
	redactAll(&trigger, &recommendation, &body)
	scope := item.Scope
	if scope == "" {
		scope = domain.TakeawayScopeProject
	}
	projectID := sub.project.ID
	if scope == domain.TakeawayScopeGlobal {
		projectID = ""
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: item.Polarity, Category: item.Category, Scope: scope,
		Trigger: trigger, Recommendation: recommendation, Confidence: item.Confidence,
		Origin: sub.opts.Origin, Session: sub.sessionID, Harness: sub.harness, Model: sub.opts.Model,
		Evidence: normalizeReflectEvidence(item.Evidence), Body: body,
	}, sub.now)
	if err == nil {
		return takeaway, nil, nil
	}
	if refusal, ok := takeawayErrorRefusal(err); ok {
		return domain.Takeaway{}, &refusal, nil
	}
	return domain.Takeaway{}, nil, err
}

// normalizeReflectEvidence trims ids and lowercases commit ids, so a commit
// copied from a tool that prints upper case still validates.
func normalizeReflectEvidence(list []domain.TakeawayEvidence) []domain.TakeawayEvidence {
	out := make([]domain.TakeawayEvidence, 0, len(list))
	for _, evidence := range list {
		evidence.ID = strings.TrimSpace(evidence.ID)
		if evidence.Kind == domain.TakeawayEvidenceCommit {
			evidence.ID = strings.ToLower(evidence.ID)
		}
		out = append(out, evidence)
	}
	return out
}

// checkReflectEvidence resolves every evidence entry (spec S2 §10.1): records
// and sessions must exist in the project; a commit is checked for its form
// only (7-40 hex), never against git.
func (a *App) checkReflectEvidence(ctx context.Context, sub *reflectSubmission, list []domain.TakeawayEvidence) (*ReflectItemResult, error) {
	for _, evidence := range list {
		if evidence.Kind == domain.TakeawayEvidenceCommit {
			if n := len(evidence.ID); n < minCommitEvidenceLength || n > maxCommitEvidenceLength {
				refusal := refusedReflectItem(ReflectRefusalCode(domain.TakeawayCodeInvalidEvidence), fmt.Sprintf(
					"a commit must be %d to %d hex characters", minCommitEvidenceLength, maxCommitEvidenceLength))
				return &refusal, nil
			}
			continue
		}
		found, err := a.reflectEvidenceExists(ctx, sub, evidence)
		if err != nil {
			return nil, err
		}
		if !found {
			refusal := refusedReflectItem(ReflectCodeEvidenceNotFound, fmt.Sprintf(
				"%s %s does not exist in project %s", evidence.Kind, evidence.ID, sub.project.ID))
			return &refusal, nil
		}
	}
	return nil, nil
}

func (a *App) reflectEvidenceExists(ctx context.Context, sub *reflectSubmission, evidence domain.TakeawayEvidence) (bool, error) {
	if known, ok := sub.evidence[evidence]; ok {
		return known, nil
	}
	found := false
	switch {
	case evidence.Kind == domain.TakeawayEvidenceSession:
		var err error
		found, err = sub.sessionExists(ctx, evidence.ID)
		if err != nil {
			return false, err
		}
	default:
		record, ok := sub.records[evidence.ID]
		found = ok && record.Kind == string(evidence.Kind)
	}
	sub.evidence[evidence] = found
	return found, nil
}

// sessionExists reports a session record in the project; the submitting
// session, already resolved, needs no second read.
func (sub *reflectSubmission) sessionExists(ctx context.Context, id string) (bool, error) {
	if id == sub.sessionID && sub.hasRecord {
		return true, nil
	}
	if sub.sessions == nil {
		return false, nil
	}
	_, err := sub.sessions.GetSession(ctx, sub.project.ID, id)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, domain.ErrNotFound):
		return false, nil
	default:
		return false, fmt.Errorf("reflect: read session %s: %w", id, err)
	}
}

// createReflectTakeaway writes a new proposed takeaway and names a live
// takeaway it contradicts.
func (a *App) createReflectTakeaway(ctx context.Context, sub *reflectSubmission, draft domain.Takeaway) (ReflectItemResult, error) {
	stored, err := sub.store.CreateTakeaway(ctx, draft)
	if stored.ID == "" {
		if refusal, ok := takeawayErrorRefusal(err); ok {
			return refusal, nil
		}
		return ReflectItemResult{}, err
	}
	sub.created++
	result := ReflectItemResult{Status: ReflectItemCreated, ID: stored.ID}
	if other, ok := findTakeawayContradiction(stored, sub.candidates); ok {
		result.Contradicts = other.ID
	}
	sub.candidates = append(sub.candidates, stored)
	return result, err
}

// reinforceReflectTakeaway adds the session and the evidence to an existing
// takeaway under compare-and-swap, applying the auto-accept rule in the same
// mutation. Nothing is written when nothing would change, so a repeated
// submit of the same session is idempotent.
func (a *App) reinforceReflectTakeaway(ctx context.Context, sub *reflectSubmission, current, draft domain.Takeaway) (ReflectItemResult, error) {
	result := ReflectItemResult{Status: ReflectItemReinforced, ID: current.ID}
	for attempt := 0; ; attempt++ {
		next, changed, err := a.planReinforce(ctx, sub, current, draft)
		if refusal, ok := takeawayErrorRefusal(err); ok {
			return refusal, nil
		}
		if err != nil {
			return ReflectItemResult{}, err
		}
		if !changed {
			return result, nil
		}
		stored, err := sub.store.MutateTakeaway(ctx, current.ProjectID, current.ID, current.UpdatedAt,
			func(t *domain.Takeaway) error { *t = next; return nil })
		if stored.ID != "" {
			sub.replaceCandidate(stored)
			return result, err
		}
		var conflict *domain.RevisionConflictError
		if !errors.As(err, &conflict) || attempt+1 >= takeawayCASAttempts {
			if refusal, ok := takeawayErrorRefusal(err); ok {
				return refusal, nil
			}
			return ReflectItemResult{}, fmt.Errorf("reinforce takeaway %s: %w", current.ID, err)
		}
		if current, err = sub.store.GetTakeaway(ctx, current.ProjectID, result.ID); err != nil {
			return ReflectItemResult{}, fmt.Errorf("reinforce takeaway %s: %w", result.ID, err)
		}
	}
}

// planReinforce computes the reinforced takeaway and whether it differs from
// current: a newly counted session, new evidence or an auto-accept.
func (a *App) planReinforce(ctx context.Context, sub *reflectSubmission, current, draft domain.Takeaway) (domain.Takeaway, bool, error) {
	next, counted, err := domain.ReinforceTakeaway(current, sub.reinforcingSession(current), draft.Evidence, sub.now)
	if err != nil {
		return domain.Takeaway{}, false, err
	}
	changed := counted || !evidenceEqual(next.Evidence, current.Evidence)
	accepted, err := a.autoAcceptTakeaway(ctx, sub, next)
	if err != nil {
		return domain.Takeaway{}, false, err
	}
	if accepted.Status != next.Status {
		next, changed = accepted, true
	}
	return next, changed, nil
}

// reinforcingSession is the id the session reinforces t under: an alias t
// already names (so the brain id and the harness id of one session never
// count twice), otherwise the attributed session id.
func (sub *reflectSubmission) reinforcingSession(t domain.Takeaway) string {
	for _, alias := range sub.aliases {
		if alias == t.Session || slices.Contains(t.ReinforcedBy, alias) {
			return alias
		}
	}
	return sub.sessionID
}

func evidenceEqual(a, b []domain.TakeawayEvidence) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[domain.TakeawayEvidence]struct{}, len(a))
	for _, item := range a {
		set[item] = struct{}{}
	}
	for _, item := range b {
		if _, ok := set[item]; !ok {
			return false
		}
	}
	return true
}

// autoAcceptTakeaway applies reflection.auto_accept_seen (spec S2 §7) to a
// proposed takeaway: N independent sessions whose records' start dates are
// at least two calendar days apart accept it with reviewed false and trust
// inferred. Sessions without a record have no time and do not count. With
// security.quarantine_agent an agent or worker takeaway is never
// auto-accepted: quarantine is lifted only by a person.
func (a *App) autoAcceptTakeaway(ctx context.Context, sub *reflectSubmission, t domain.Takeaway) (domain.Takeaway, error) {
	required := a.cfg.Reflection.EffectiveAutoAcceptSeen()
	if required <= 0 || t.Status != domain.TakeawayProposed || t.Seen < required {
		return t, nil
	}
	if a.cfg.Security.QuarantineAgent && t.Origin != domain.TakeawayOriginHuman {
		return t, nil
	}
	if !domain.TakeawayAutoAcceptReady(sub.sightings(ctx, t), required) {
		return t, nil
	}
	return domain.ApplyTakeawayTransition(t, domain.TakeawayAccepted, domain.TakeawayReviewerAuto, sub.now)
}

// sightings returns the producer and reinforcing sessions of t with the
// start time of their session records.
func (sub *reflectSubmission) sightings(ctx context.Context, t domain.Takeaway) []domain.TakeawaySighting {
	ids := append([]string{t.Session}, t.ReinforcedBy...)
	sightings := make([]domain.TakeawaySighting, 0, len(ids))
	for _, id := range ids {
		if at := sub.sessionStart(ctx, id); !at.IsZero() {
			sightings = append(sightings, domain.TakeawaySighting{Session: id, At: at})
		}
	}
	return sightings
}

// sessionStart is the start time of a session record of the submitting
// project (also for a global takeaway). A session without a record, or one
// that cannot be read (missing, ambiguous, unreadable), has no time: it
// never counts for auto-accept and never aborts the submit.
func (sub *reflectSubmission) sessionStart(ctx context.Context, id string) time.Time {
	if !domain.IsSessionID(id) || sub.sessions == nil {
		return time.Time{}
	}
	if at, ok := sub.startTimes[id]; ok {
		return at
	}
	session, err := sub.sessions.GetSession(ctx, sub.project.ID, id)
	if err != nil {
		session = domain.Session{}
	}
	sub.startTimes[id] = session.StartedAt
	return session.StartedAt
}

func (sub *reflectSubmission) replaceCandidate(stored domain.Takeaway) {
	for i := range sub.candidates {
		if sub.candidates[i].ID == stored.ID && sub.candidates[i].ProjectID == stored.ProjectID {
			sub.candidates[i] = stored
			return
		}
	}
	sub.candidates = append(sub.candidates, stored)
}

// storeReflectOutcome sets the outcome on the session record; the later call
// wins. A missing record is reported in the result, not as an error.
func (a *App) storeReflectOutcome(ctx context.Context, sub *reflectSubmission, result *ReflectSubmitResult) error {
	if sub.opts.Outcome == "" {
		result.OutcomeSkipped = ReflectOutcomeNotGiven
		return nil
	}
	if !sub.hasRecord {
		result.OutcomeSkipped = ReflectOutcomeSessionNotFound
		return nil
	}
	result.OutcomeStored = true
	result.Outcome, result.OutcomeNote = sub.opts.Outcome, sub.note
	if sub.session.Outcome == string(sub.opts.Outcome) && sub.session.OutcomeNote == sub.note {
		return nil // a replay: unchanged, so no write and no updated_at bump
	}
	worker := sub.opts.Origin == domain.TakeawayOriginWorker
	stored, err := sub.sessions.MutateSession(ctx, sub.session.ProjectID, sub.session.ID, time.Time{},
		func(s *domain.Session) error {
			if worker && s.Outcome != "" {
				return errReflectOutcomePresent // never overwrite the agent's outcome
			}
			s.Outcome, s.OutcomeNote = string(sub.opts.Outcome), sub.note
			return nil
		})
	if errors.Is(err, errReflectOutcomePresent) {
		result.OutcomeStored, result.Outcome, result.OutcomeNote = false, "", ""
		result.OutcomeSkipped = ReflectOutcomeHasOutcome
		return nil
	}
	if stored.ID == "" {
		result.OutcomeStored, result.Outcome, result.OutcomeNote = false, "", ""
		return fmt.Errorf("reflect: store outcome on session %s: %w", sub.session.ID, err)
	}
	result.Outcome, result.OutcomeNote = domain.SessionOutcome(stored.Outcome), stored.OutcomeNote
	return err
}

// takeawayErrorRefusal turns a domain takeaway error into a refusal with its
// stable code.
func takeawayErrorRefusal(err error) (ReflectItemResult, bool) {
	var takeawayErr *domain.TakeawayError
	if !errors.As(err, &takeawayErr) {
		return ReflectItemResult{}, false
	}
	return refusedReflectItem(ReflectRefusalCode(takeawayErr.Code), takeawayErr.Field+": "+takeawayErr.Message), true
}

// refusedReflectItem builds a refusal whose message is redacted, so a value a
// validation message quotes never carries a secret back to the caller.
func refusedReflectItem(code ReflectRefusalCode, message string) ReflectItemResult {
	message, _ = Redact(message)
	return ReflectItemResult{Status: ReflectItemRefused, Code: code, Message: message}
}
