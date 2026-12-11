package domain

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// TakeawayKind is the record kind of a takeaway. It equals the kind the
// takeaway store registers in ports; domain cannot import ports.
const TakeawayKind = "takeaway"

// TakeawaySchemaVersion is the front-matter schema version of a takeaway file.
const TakeawaySchemaVersion = 1

// takeawayIDKind is the id prefix of a takeaway: tk-YYYY-MM-DD-<slug>-<ULID>.
const takeawayIDKind = "tk"

const (
	// MinTakeawayTextRunes and MaxTakeawayTextRunes bound the trimmed trigger
	// and recommendation in Unicode code points.
	MinTakeawayTextRunes = 8
	MaxTakeawayTextRunes = 300
	// MaxTakeawayBodyRunes bounds the body (what happened) in code points.
	MaxTakeawayBodyRunes = 2000
	// MaxTakeawayEvidence bounds the evidence list. A new takeaway over the cap
	// is refused; reinforce and merge keep the first entries of the canonical
	// (sorted) order and drop the rest.
	MaxTakeawayEvidence = 32
	// MaxTakeawayQueryBytes bounds a takeaway full-text query (GET
	// /v1/takeaways?query=); a client cuts a longer one on a word boundary.
	MaxTakeawayQueryBytes = 1024
	// MaxTakeawayReinforcedBy bounds reinforced_by. Past the cap a new session
	// still raises seen but is not listed, so it may be counted again later.
	MaxTakeawayReinforcedBy = 256

	// MinTakeawayContentRunes is the minimum number of letters and digits the
	// trigger and the recommendation must each keep after NormalizeDedupText.
	MinTakeawayContentRunes = 4
	// MaxTakeawayProjectIDBytes bounds the project id, as for a record source.
	MaxTakeawayProjectIDBytes = 100
	// MaxTakeawayIDLength is the longest id NewTakeawayID can produce:
	// "tk-" + date + "-" + a slug of at most MaxSlugBytes + "-" + ULID.
	MaxTakeawayIDLength = len(takeawayIDKind) + 1 + len(recordIDDateLayout) + 1 + MaxSlugBytes + 1 + RecordIDULIDLength

	maxTakeawayModelBytes = 256
	minCommitHashLength   = 4
	maxCommitHashLength   = 64
)

// TakeawayPolarity says whether a takeaway records what worked or what failed.
type TakeawayPolarity string

const (
	TakeawayPositive TakeawayPolarity = "positive"
	TakeawayNegative TakeawayPolarity = "negative"
)

// takeawayPolarities is the closed polarity set; TakeawayPolarities copies it.
var takeawayPolarities = [...]TakeawayPolarity{TakeawayPositive, TakeawayNegative}

// TakeawayPolarities returns every polarity in a fresh slice.
func TakeawayPolarities() []TakeawayPolarity { return slices.Clone(takeawayPolarities[:]) }

// Valid reports whether p is positive or negative.
func (p TakeawayPolarity) Valid() bool {
	return slices.Contains(takeawayPolarities[:], p)
}

// TakeawayCategory names what a takeaway is about.
type TakeawayCategory string

const (
	TakeawayApproach     TakeawayCategory = "approach"
	TakeawayTooling      TakeawayCategory = "tooling"
	TakeawayCodebase     TakeawayCategory = "codebase"
	TakeawayProcess      TakeawayCategory = "process"
	TakeawayEnvironment  TakeawayCategory = "environment"
	TakeawayVerification TakeawayCategory = "verification"
)

// takeawayCategories is the closed category set; TakeawayCategories copies it.
var takeawayCategories = [...]TakeawayCategory{
	TakeawayApproach, TakeawayTooling, TakeawayCodebase, TakeawayProcess, TakeawayEnvironment, TakeawayVerification,
}

// TakeawayCategories returns every category in a fresh slice.
func TakeawayCategories() []TakeawayCategory { return slices.Clone(takeawayCategories[:]) }

// Valid reports whether c is one of the six categories.
func (c TakeawayCategory) Valid() bool {
	return slices.Contains(takeawayCategories[:], c)
}

// TakeawayScope says where a takeaway applies.
//
//	project  one project; ProjectID is required, Harness is the producer
//	harness  sessions of one harness in one project; ProjectID and Harness are
//	         both required and Harness is the harness it applies to
//	global   every project; ProjectID must be empty (global/takeaways/)
type TakeawayScope string

const (
	TakeawayScopeProject TakeawayScope = "project"
	TakeawayScopeHarness TakeawayScope = "harness"
	TakeawayScopeGlobal  TakeawayScope = "global"
)

// takeawayScopes is the closed scope set; TakeawayScopes copies it.
var takeawayScopes = [...]TakeawayScope{TakeawayScopeProject, TakeawayScopeHarness, TakeawayScopeGlobal}

// TakeawayScopes returns every scope in a fresh slice.
func TakeawayScopes() []TakeawayScope { return slices.Clone(takeawayScopes[:]) }

// Valid reports whether s is project, harness or global.
func (s TakeawayScope) Valid() bool {
	return slices.Contains(takeawayScopes[:], s)
}

// TakeawayStatus is the review state of a takeaway. Only accepted takeaways
// are injected into context; rejected and retired stay on disk as labels.
type TakeawayStatus string

const (
	TakeawayProposed TakeawayStatus = "proposed"
	TakeawayAccepted TakeawayStatus = "accepted"
	TakeawayRejected TakeawayStatus = "rejected"
	TakeawayRetired  TakeawayStatus = "retired"
)

// Valid reports whether s is one of the four statuses.
func (s TakeawayStatus) Valid() bool {
	switch s {
	case TakeawayProposed, TakeawayAccepted, TakeawayRejected, TakeawayRetired:
		return true
	default:
		return false
	}
}

// TakeawayReviewer names who decided a status change: a person, or the
// auto-accept rule of spec S2 §7. Auto may only accept.
type TakeawayReviewer string

const (
	TakeawayReviewerHuman TakeawayReviewer = "human"
	TakeawayReviewerAuto  TakeawayReviewer = "auto"
)

// Valid reports whether r is human or auto.
func (r TakeawayReviewer) Valid() bool {
	return r == TakeawayReviewerHuman || r == TakeawayReviewerAuto
}

// TakeawayOrigin names who produced a takeaway: the calling agent, the
// background worker or a person. It is a separate set from Origin because a
// worker is neither a connector nor an import.
type TakeawayOrigin string

const (
	TakeawayOriginAgent  TakeawayOrigin = "agent"
	TakeawayOriginWorker TakeawayOrigin = "worker"
	TakeawayOriginHuman  TakeawayOrigin = "human"
)

// TakeawayOrigins returns every takeaway origin in documented order.
func TakeawayOrigins() []TakeawayOrigin {
	return []TakeawayOrigin{TakeawayOriginAgent, TakeawayOriginWorker, TakeawayOriginHuman}
}

// Valid reports whether o is agent, worker or human.
func (o TakeawayOrigin) Valid() bool {
	return o == TakeawayOriginAgent || o == TakeawayOriginWorker || o == TakeawayOriginHuman
}

// TakeawayEvidenceKind is the kind of record or object a takeaway cites.
// Ideas, memos and other takeaways are not evidence: an idea is a plan, a
// memo is personal and excluded from export, and a takeaway citing a takeaway
// would let a claim support itself.
type TakeawayEvidenceKind string

const (
	TakeawayEvidenceAttempt  TakeawayEvidenceKind = "attempt"
	TakeawayEvidenceDecision TakeawayEvidenceKind = "decision"
	TakeawayEvidenceNote     TakeawayEvidenceKind = "note"
	TakeawayEvidenceHandoff  TakeawayEvidenceKind = "handoff"
	TakeawayEvidenceSession  TakeawayEvidenceKind = "session"
	TakeawayEvidenceCommit   TakeawayEvidenceKind = "commit"
)

// takeawayEvidenceKinds is the closed evidence kind set;
// TakeawayEvidenceKinds copies it.
var takeawayEvidenceKinds = [...]TakeawayEvidenceKind{
	TakeawayEvidenceAttempt, TakeawayEvidenceDecision, TakeawayEvidenceNote,
	TakeawayEvidenceHandoff, TakeawayEvidenceSession, TakeawayEvidenceCommit,
}

// TakeawayEvidenceKinds returns every evidence kind in a fresh slice.
func TakeawayEvidenceKinds() []TakeawayEvidenceKind { return slices.Clone(takeawayEvidenceKinds[:]) }

// Valid reports whether k is one of the six evidence kinds.
func (k TakeawayEvidenceKind) Valid() bool {
	return slices.Contains(takeawayEvidenceKinds[:], k)
}

// TakeawayEvidence cites one record (attempt, decision, note, handoff by
// record id; session by brain session id) or one commit (4-64 lowercase hex).
// Validation checks the shape only; whether the id resolves is checked by the
// use case that can read the store.
type TakeawayEvidence struct {
	Kind TakeawayEvidenceKind `json:"kind"`
	ID   string               `json:"id"`
}

// TakeawayHelpful counts the feedback of later sessions.
type TakeawayHelpful struct {
	Up   int `json:"up"`
	Down int `json:"down"`
}

// Takeaway is one positive or negative lesson drawn from a session: one file
// per takeaway, create-only id, edits by compare-and-swap. The record kind is
// TakeawayKind and is written by the store, like a session's.
type Takeaway struct {
	ID             string           `json:"id"`
	ProjectID      string           `json:"projectId,omitempty"`
	SchemaVersion  int              `json:"schemaVersion"`
	Polarity       TakeawayPolarity `json:"polarity"`
	Category       TakeawayCategory `json:"category"`
	Scope          TakeawayScope    `json:"scope"`
	Status         TakeawayStatus   `json:"status"`
	Trigger        string           `json:"trigger"`
	Recommendation string           `json:"recommendation"`
	// Confidence is stated by the producer, 0..1.
	Confidence float64 `json:"confidence"`
	// Fingerprint is TakeawayFingerprint(Trigger, Recommendation).
	Fingerprint string `json:"fingerprint"`
	// Seen counts the sessions that produced or reinforced the takeaway.
	Seen    int             `json:"seen"`
	Helpful TakeawayHelpful `json:"helpful"`
	Origin  TakeawayOrigin  `json:"origin"`
	// Reviewed and Trust follow the provenance rules of curated records: an
	// auto-accepted takeaway is accepted with Reviewed false and TrustInferred.
	Reviewed bool  `json:"reviewed,omitempty"`
	Trust    Trust `json:"trust,omitempty"`
	// Session is the first producer's session id as the harness reported it.
	Session string `json:"session,omitempty"`
	Harness string `json:"harness,omitempty"`
	// Model is the producer's model name as reported; may be empty.
	Model        string             `json:"model,omitempty"`
	Evidence     []TakeawayEvidence `json:"evidence"`
	ReinforcedBy []string           `json:"reinforcedBy,omitempty"`
	CreatedAt    time.Time          `json:"createdAt"`
	UpdatedAt    time.Time          `json:"updatedAt"`
	// Body says what happened, in two to six sentences (the file body).
	Body string `json:"body,omitempty"`
}

// TakeawayDraft is what a producer submits; NewTakeaway turns it into a
// proposed takeaway.
type TakeawayDraft struct {
	ProjectID      string
	Polarity       TakeawayPolarity
	Category       TakeawayCategory
	Scope          TakeawayScope
	Trigger        string
	Recommendation string
	Confidence     float64
	Origin         TakeawayOrigin
	Session        string
	Harness        string
	Model          string
	Evidence       []TakeawayEvidence
	Body           string
}

// TakeawayErrorCode is the stable refusal code of an invalid takeaway. The
// surfaces report it verbatim (brain_reflect submit: "refused <code>").
type TakeawayErrorCode string

const (
	TakeawayCodeInvalidID            TakeawayErrorCode = "invalid_id"
	TakeawayCodeInvalidSchemaVersion TakeawayErrorCode = "invalid_schema_version"
	TakeawayCodeInvalidScope         TakeawayErrorCode = "invalid_scope"
	TakeawayCodeUnknownPolarity      TakeawayErrorCode = "unknown_polarity"
	TakeawayCodeUnknownCategory      TakeawayErrorCode = "unknown_category"
	TakeawayCodeUnknownStatus        TakeawayErrorCode = "unknown_status"
	TakeawayCodeUnknownOrigin        TakeawayErrorCode = "unknown_origin"
	TakeawayCodeInvalidTrust         TakeawayErrorCode = "invalid_trust"
	TakeawayCodeInvalidTrigger       TakeawayErrorCode = "invalid_trigger"
	TakeawayCodeInvalidRecommend     TakeawayErrorCode = "invalid_recommendation"
	TakeawayCodeInvalidBody          TakeawayErrorCode = "invalid_body"
	TakeawayCodeInvalidConfidence    TakeawayErrorCode = "invalid_confidence"
	TakeawayCodeInvalidFingerprint   TakeawayErrorCode = "invalid_fingerprint"
	TakeawayCodeInvalidCounter       TakeawayErrorCode = "invalid_counter"
	TakeawayCodeInvalidAttribution   TakeawayErrorCode = "invalid_attribution"
	TakeawayCodeMissingEvidence      TakeawayErrorCode = "missing_evidence"
	TakeawayCodeInvalidEvidence      TakeawayErrorCode = "invalid_evidence"
	TakeawayCodeInvalidReinforcedBy  TakeawayErrorCode = "invalid_reinforced_by"
	TakeawayCodeInvalidTime          TakeawayErrorCode = "invalid_time"
	TakeawayCodeInvalidTransition    TakeawayErrorCode = "invalid_transition"
	TakeawayCodeInvalidReviewer      TakeawayErrorCode = "invalid_reviewer"
	TakeawayCodeInvalidReviewState   TakeawayErrorCode = "invalid_review_state"
	// TakeawayCodeClosed refuses a change to a rejected or retired takeaway:
	// after the verdict it is a label and stays as it is.
	TakeawayCodeClosed TakeawayErrorCode = "closed"
)

// TakeawayError is a takeaway validation error with a stable code. It unwraps
// to a *ValidationError (and so to ErrValidation), so the surfaces that map
// validation errors keep working unchanged.
type TakeawayError struct {
	Code  TakeawayErrorCode
	Field string
	// Message is the human-readable reason.
	Message string
}

func (e *TakeawayError) Error() string {
	return e.validation().Error()
}

// Unwrap exposes the plain validation error.
func (e *TakeawayError) Unwrap() error { return e.validation() }

func (e *TakeawayError) validation() *ValidationError {
	return &ValidationError{Field: e.Field, Message: e.Message}
}

func newTakeawayError(code TakeawayErrorCode, field, message string) error {
	return &TakeawayError{Code: code, Field: field, Message: message}
}

// TakeawayErrorCodeOf returns the stable code of a takeaway error anywhere in
// err's chain.
func TakeawayErrorCodeOf(err error) (TakeawayErrorCode, bool) {
	var takeawayErr *TakeawayError
	if errors.As(err, &takeawayErr) {
		return takeawayErr.Code, true
	}
	return "", false
}

// NewTakeawayID returns tk-<YYYY-MM-DD>-<slug>-<ULID>, the id and file name
// stem of a new takeaway. The date is the UTC date of createdAt and the slug
// is Slugify(title), at most MaxSlugBytes; a title without Latin or mapped
// Cyrillic letters slugs to "item". The title must already be redacted: the
// slug becomes an immutable file name committed to git. A failure of the OS
// random source is returned as an error, as NewIdeaID does.
func NewTakeawayID(createdAt time.Time, title string) (string, error) {
	ulid, err := NewULID(createdAt)
	if err != nil {
		return "", fmt.Errorf("domain: generate takeaway id: %w", err)
	}
	return NewRecordID(takeawayIDKind, createdAt, Slugify(title), ulid), nil
}

// IsTakeawayID reports whether id has the tk-YYYY-MM-DD-<slug>-<ULID> shape
// and is at most MaxTakeawayIDLength bytes long.
func IsTakeawayID(id string) bool {
	return len(id) <= MaxTakeawayIDLength && IsRecordID(takeawayIDKind, id)
}

// TakeawayFileName returns the file name of a takeaway: its id plus ".md".
// The caller joins it under projects/<project>/takeaways/ or
// global/takeaways/.
func TakeawayFileName(id string) string {
	return id + ".md"
}

// NewTakeaway builds a proposed takeaway from a draft at now: a new id (slug
// from the recommendation), seen 1 when a session produced it, normalised
// text, canonical evidence and the fingerprint. The result is validated.
//
// The draft must already be redacted: the slug becomes an immutable file name
// committed to git, so WP3 redacts every text field before it calls this.
func NewTakeaway(draft TakeawayDraft, now time.Time) (Takeaway, error) {
	if now.IsZero() {
		return Takeaway{}, newTakeawayError(TakeawayCodeInvalidTime, "takeaway.createdAt", "is required")
	}
	id, err := NewTakeawayID(now, strings.TrimSpace(draft.Recommendation))
	if err != nil {
		return Takeaway{}, err
	}
	seen := 0
	if draft.Session != "" {
		seen = 1
	}
	takeaway := NormalizeTakeaway(Takeaway{
		ID: id, ProjectID: draft.ProjectID, SchemaVersion: TakeawaySchemaVersion,
		Polarity: draft.Polarity, Category: draft.Category, Scope: draft.Scope, Status: TakeawayProposed,
		Trigger: draft.Trigger, Recommendation: draft.Recommendation, Confidence: draft.Confidence,
		Seen: seen, Origin: draft.Origin, Session: draft.Session, Harness: draft.Harness, Model: draft.Model,
		Evidence: draft.Evidence, CreatedAt: now.UTC(), UpdatedAt: now.UTC(), Body: draft.Body,
	})
	if err := takeaway.Validate(); err != nil {
		return Takeaway{}, err
	}
	return takeaway, nil
}

// NormalizeTakeaway returns t with trimmed trigger, recommendation and body,
// the current schema version when it is unset, evidence and reinforced_by
// deduplicated and sorted (reinforced_by without the first producer), seen
// raised to TakeawaySeenFloor, CRLF in the body folded to LF, times in UTC,
// and the fingerprint recomputed when the normalised text is not empty. It does not truncate: Validate reports a list
// over its cap. Attribution values are not trimmed; Validate rejects
// surrounding whitespace there, as for curated records.
//
// Readers call it on every file they load: an old file whose seen is below the
// floor, or whose fingerprint predates a normalisation change, is corrected in
// memory instead of being refused as a problem file.
func NormalizeTakeaway(t Takeaway) Takeaway {
	t.Trigger = strings.TrimSpace(t.Trigger)
	t.Recommendation = strings.TrimSpace(t.Recommendation)
	t.Body = strings.TrimSpace(strings.ReplaceAll(t.Body, "\r\n", "\n"))
	if t.SchemaVersion == 0 {
		t.SchemaVersion = TakeawaySchemaVersion
	}
	t.Evidence = canonicalEvidence(t.Evidence)
	t.ReinforcedBy = canonicalSessions(t.ReinforcedBy, t.Session)
	t.Seen = max(t.Seen, TakeawaySeenFloor(t))
	t.CreatedAt, t.UpdatedAt = t.CreatedAt.UTC(), t.UpdatedAt.UTC()
	if fingerprint := TakeawayFingerprint(t.Trigger, t.Recommendation); fingerprint != "" {
		t.Fingerprint = fingerprint
	}
	return t
}

// Validate checks every takeaway field. Time is never read: CreatedAt and
// UpdatedAt are checked against each other only. It does not compare seen
// with TakeawaySeenFloor or the fingerprint with the text; NormalizeTakeaway
// repairs both, so an old file never becomes a problem file.
func (t Takeaway) Validate() error {
	checks := []func() error{
		t.validateIdentity,
		t.validateClassification,
		t.validateText,
		t.validateNumbers,
		t.validateAttribution,
		t.validateEvidence,
		t.validateReinforcedBy,
		t.validateTimes,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (t Takeaway) validateIdentity() error {
	if t.SchemaVersion != TakeawaySchemaVersion {
		return newTakeawayError(TakeawayCodeInvalidSchemaVersion, "takeaway.schemaVersion",
			fmt.Sprintf("must be %d", TakeawaySchemaVersion))
	}
	if !IsTakeawayID(t.ID) {
		return newTakeawayError(TakeawayCodeInvalidID, "takeaway.id", fmt.Sprintf("%q is not a takeaway id", t.ID))
	}
	return t.validateScope()
}

// validateScope ties the project id and harness to the scope; see
// TakeawayScope.
func (t Takeaway) validateScope() error {
	switch t.Scope {
	case TakeawayScopeProject, TakeawayScopeHarness:
		if t.ProjectID == "" {
			return newTakeawayError(TakeawayCodeInvalidScope, "takeaway.projectId",
				fmt.Sprintf("is required for scope %s", t.Scope))
		}
		// A control character or line break would let a project id break out
		// of its front-matter line or a file path, so it is refused outright.
		if t.ProjectID != strings.TrimSpace(t.ProjectID) || len(t.ProjectID) > MaxTakeawayProjectIDBytes ||
			!utf8.ValidString(t.ProjectID) || strings.IndexFunc(t.ProjectID, isLineBreakOrControl) >= 0 {
			return newTakeawayError(TakeawayCodeInvalidScope, "takeaway.projectId", fmt.Sprintf(
				"must be trimmed valid UTF-8 of at most %d bytes without control characters or line breaks",
				MaxTakeawayProjectIDBytes))
		}
		if t.Scope == TakeawayScopeHarness && !validHarnessSlug(t.Harness) {
			return newTakeawayError(TakeawayCodeInvalidScope, "takeaway.harness", fmt.Sprintf(
				"scope harness needs a harness slug of 1-%d lowercase letters, digits or inner dashes, got %q",
				MaxSessionHarnessBytes, t.Harness))
		}
	case TakeawayScopeGlobal:
		if t.ProjectID != "" {
			return newTakeawayError(TakeawayCodeInvalidScope, "takeaway.projectId", "must be empty for scope global")
		}
	default:
		return newTakeawayError(TakeawayCodeInvalidScope, "takeaway.scope",
			fmt.Sprintf("must be project, harness or global, got %q", t.Scope))
	}
	return nil
}

// isLineBreakOrControl reports a control character (C0, C1, including CR, LF
// and NEL) or a Unicode line or paragraph separator.
func isLineBreakOrControl(r rune) bool {
	return unicode.IsControl(r) || r == ' ' || r == ' '
}

func (t Takeaway) validateClassification() error {
	if !t.Polarity.Valid() {
		return newTakeawayError(TakeawayCodeUnknownPolarity, "takeaway.polarity",
			fmt.Sprintf("must be positive or negative, got %q", t.Polarity))
	}
	if !t.Category.Valid() {
		return newTakeawayError(TakeawayCodeUnknownCategory, "takeaway.category", fmt.Sprintf(
			"must be approach, tooling, codebase, process, environment or verification, got %q", t.Category))
	}
	if !t.Status.Valid() {
		return newTakeawayError(TakeawayCodeUnknownStatus, "takeaway.status",
			fmt.Sprintf("must be proposed, accepted, rejected or retired, got %q", t.Status))
	}
	if !t.Origin.Valid() {
		return newTakeawayError(TakeawayCodeUnknownOrigin, "takeaway.origin",
			fmt.Sprintf("must be agent, worker or human, got %q", t.Origin))
	}
	if t.Trust != "" && !t.Trust.Valid() {
		return newTakeawayError(TakeawayCodeInvalidTrust, "takeaway.trust",
			fmt.Sprintf("must be verified, stated or inferred, got %q", t.Trust))
	}
	return t.validateReviewState()
}

// validateReviewState ties the review fields to the status: a proposed
// takeaway is not reviewed yet, and an accepted one says how far it is trusted
// (verified after a person, inferred after the auto-accept rule).
func (t Takeaway) validateReviewState() error {
	if t.Status == TakeawayProposed && t.Reviewed {
		return newTakeawayError(TakeawayCodeInvalidReviewState, "takeaway.reviewed",
			"must be false while the takeaway is proposed")
	}
	if t.Status == TakeawayAccepted && t.Trust == "" {
		return newTakeawayError(TakeawayCodeInvalidReviewState, "takeaway.trust",
			"is required on an accepted takeaway")
	}
	return nil
}

func (t Takeaway) validateText() error {
	if err := validateTakeawayLine(TakeawayCodeInvalidTrigger, "takeaway.trigger", t.Trigger); err != nil {
		return err
	}
	if err := validateTakeawayLine(TakeawayCodeInvalidRecommend, "takeaway.recommendation", t.Recommendation); err != nil {
		return err
	}
	return validateTakeawayBody(t.Body)
}

// validateTakeawayLine requires trimmed valid UTF-8 of MinTakeawayTextRunes to
// MaxTakeawayTextRunes code points, with no rune of IsHiddenOrBreakingRune
// (the text is injected into prompts as one line) and at least
// MinTakeawayContentRunes letters or digits.
func validateTakeawayLine(code TakeawayErrorCode, field, value string) error {
	runes := utf8.RuneCountInString(value)
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) ||
		strings.IndexFunc(value, IsHiddenOrBreakingRune) >= 0 ||
		runes < MinTakeawayTextRunes || runes > MaxTakeawayTextRunes {
		return newTakeawayError(code, field, fmt.Sprintf(
			"must be trimmed valid UTF-8 on one line without control, format or separator characters, %d-%d characters",
			MinTakeawayTextRunes, MaxTakeawayTextRunes))
	}
	if takeawayContentRunes(value) < MinTakeawayContentRunes {
		return newTakeawayError(code, field, fmt.Sprintf(
			"must contain at least %d letters or digits", MinTakeawayContentRunes))
	}
	return nil
}

// IsHiddenOrBreakingRune reports a rune that must not appear in text injected
// into a prompt as one line: Unicode categories Cc (controls, including tab,
// newline and U+0085), Cf (format: bidi controls U+202A-202E and U+2066-2069,
// zero-width U+200B-200D, U+FEFF, soft hyphen U+00AD), Zl (U+2028) and Zp
// (U+2029).
func IsHiddenOrBreakingRune(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// isForbiddenBodyRune is IsHiddenOrBreakingRune except newline and tab: the
// body is multi-line.
func isForbiddenBodyRune(r rune) bool {
	return r != '\n' && r != '\t' && IsHiddenOrBreakingRune(r)
}

// takeawayContentRunes counts the letters and digits left after
// NormalizeDedupText, so punctuation, emoji and invisible runes do not count.
func takeawayContentRunes(value string) int {
	count := 0
	for _, r := range NormalizeDedupText(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			count++
		}
	}
	return count
}

func validateTakeawayBody(body string) error {
	if !utf8.ValidString(body) || strings.IndexFunc(body, isForbiddenBodyRune) >= 0 {
		return newTakeawayError(TakeawayCodeInvalidBody, "takeaway.body",
			"must be valid UTF-8 without control, format or separator characters other than newline and tab")
	}
	if utf8.RuneCountInString(body) > MaxTakeawayBodyRunes {
		return newTakeawayError(TakeawayCodeInvalidBody, "takeaway.body",
			fmt.Sprintf("must be at most %d characters", MaxTakeawayBodyRunes))
	}
	return nil
}

func (t Takeaway) validateNumbers() error {
	if math.IsNaN(t.Confidence) || math.IsInf(t.Confidence, 0) || t.Confidence < 0 || t.Confidence > 1 {
		return newTakeawayError(TakeawayCodeInvalidConfidence, "takeaway.confidence", "must be between 0 and 1")
	}
	// Only the form is checked: a stored value computed by an older
	// normalisation stays valid; TakeawayFingerprintStale detects it.
	if _, err := ParseTakeawayFingerprint(t.Fingerprint); err != nil {
		return err
	}
	counters := []struct {
		field string
		value int
	}{
		{"takeaway.seen", t.Seen},
		{"takeaway.helpful.up", t.Helpful.Up},
		{"takeaway.helpful.down", t.Helpful.Down},
	}
	for _, counter := range counters {
		if counter.value < 0 {
			return newTakeawayError(TakeawayCodeInvalidCounter, counter.field, "must not be negative")
		}
	}
	return nil
}

// validateAttribution checks session, harness and model. An agent takeaway
// names its session and harness; a worker takeaway names the session it
// reflected on and the model that produced it; a human one may name neither.
func (t Takeaway) validateAttribution() error {
	if err := validateTakeawayAttribution("takeaway.session", t.Session, maxProvenanceSessionBytes); err != nil {
		return err
	}
	if err := validateTakeawayAttribution("takeaway.harness", t.Harness, maxProvenanceHarnessBytes); err != nil {
		return err
	}
	if err := validateTakeawayModel(t.Model); err != nil {
		return err
	}
	required := map[TakeawayOrigin][]struct{ field, value string }{
		TakeawayOriginAgent:  {{"takeaway.session", t.Session}, {"takeaway.harness", t.Harness}},
		TakeawayOriginWorker: {{"takeaway.session", t.Session}, {"takeaway.model", t.Model}},
	}
	for _, item := range required[t.Origin] {
		if item.value == "" {
			return newTakeawayError(TakeawayCodeInvalidAttribution, item.field,
				fmt.Sprintf("is required for origin %s", t.Origin))
		}
	}
	return nil
}

func validateTakeawayAttribution(field, value string, maxBytes int) error {
	if value == "" {
		return nil
	}
	if err := validateProvenanceAttribution(field, value, maxBytes); err != nil {
		var validation *ValidationError
		if errors.As(err, &validation) {
			return newTakeawayError(TakeawayCodeInvalidAttribution, field, validation.Message)
		}
		return err
	}
	return nil
}

func validateTakeawayModel(model string) error {
	if model == "" {
		return nil
	}
	if model != strings.TrimSpace(model) || len(model) > maxTakeawayModelBytes || !utf8.ValidString(model) ||
		strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return newTakeawayError(TakeawayCodeInvalidAttribution, "takeaway.model", fmt.Sprintf(
			"must be trimmed valid UTF-8 without control characters and at most %d bytes", maxTakeawayModelBytes))
	}
	return nil
}

func (t Takeaway) validateEvidence() error {
	if len(t.Evidence) == 0 {
		return newTakeawayError(TakeawayCodeMissingEvidence, "takeaway.evidence", "needs at least one entry")
	}
	if len(t.Evidence) > MaxTakeawayEvidence {
		return newTakeawayError(TakeawayCodeInvalidEvidence, "takeaway.evidence",
			fmt.Sprintf("must have at most %d entries", MaxTakeawayEvidence))
	}
	seen := make(map[TakeawayEvidence]struct{}, len(t.Evidence))
	for _, evidence := range t.Evidence {
		if err := evidence.Validate(); err != nil {
			return err
		}
		if _, dup := seen[evidence]; dup {
			return newTakeawayError(TakeawayCodeInvalidEvidence, "takeaway.evidence",
				fmt.Sprintf("%s %q is listed twice", evidence.Kind, evidence.ID))
		}
		seen[evidence] = struct{}{}
	}
	return nil
}

// Validate checks the kind and the shape of the id for that kind.
func (e TakeawayEvidence) Validate() error {
	if !e.Kind.Valid() {
		return newTakeawayError(TakeawayCodeInvalidEvidence, "takeaway.evidence.kind", fmt.Sprintf(
			"must be attempt, decision, note, handoff, session or commit, got %q", e.Kind))
	}
	if !validEvidenceID(e.Kind, e.ID) {
		return newTakeawayError(TakeawayCodeInvalidEvidence, "takeaway.evidence.id",
			fmt.Sprintf("%q is not a %s id", e.ID, e.Kind))
	}
	return nil
}

func validEvidenceID(kind TakeawayEvidenceKind, id string) bool {
	switch kind {
	case TakeawayEvidenceSession:
		return IsSessionID(id)
	case TakeawayEvidenceCommit:
		return len(id) >= minCommitHashLength && len(id) <= maxCommitHashLength && isLowerHex(id)
	default:
		if strings.HasPrefix(id, string(kind)+"_") {
			return IsServerRecordID(id)
		}
		return strings.HasPrefix(id, string(kind)+"-") && IsRecordReference(id)
	}
}

func (t Takeaway) validateReinforcedBy() error {
	if len(t.ReinforcedBy) > MaxTakeawayReinforcedBy {
		return newTakeawayError(TakeawayCodeInvalidReinforcedBy, "takeaway.reinforcedBy",
			fmt.Sprintf("must have at most %d entries", MaxTakeawayReinforcedBy))
	}
	listed := make(map[string]struct{}, len(t.ReinforcedBy))
	for _, session := range t.ReinforcedBy {
		if session == "" || validateProvenanceAttribution("takeaway.reinforcedBy", session, maxProvenanceSessionBytes) != nil {
			return newTakeawayError(TakeawayCodeInvalidReinforcedBy, "takeaway.reinforcedBy",
				fmt.Sprintf("%q is not a session id", session))
		}
		if _, dup := listed[session]; dup || session == t.Session {
			return newTakeawayError(TakeawayCodeInvalidReinforcedBy, "takeaway.reinforcedBy",
				fmt.Sprintf("session %q is counted twice", session))
		}
		listed[session] = struct{}{}
	}
	return nil
}

func (t Takeaway) validateTimes() error {
	if t.CreatedAt.IsZero() {
		return newTakeawayError(TakeawayCodeInvalidTime, "takeaway.createdAt", "is required")
	}
	if t.UpdatedAt.IsZero() {
		return newTakeawayError(TakeawayCodeInvalidTime, "takeaway.updatedAt", "is required")
	}
	if t.UpdatedAt.Before(t.CreatedAt) {
		return newTakeawayError(TakeawayCodeInvalidTime, "takeaway.updatedAt", "must not be before createdAt")
	}
	return nil
}

// trimEvidence returns a new slice with every id trimmed: the one trimming rule
// of NormalizeTakeaway and ReinforceTakeaway, applied before validation.
func trimEvidence(list []TakeawayEvidence) []TakeawayEvidence {
	out := make([]TakeawayEvidence, 0, len(list))
	for _, evidence := range list {
		evidence.ID = strings.TrimSpace(evidence.ID)
		out = append(out, evidence)
	}
	return out
}

// canonicalEvidence returns a new slice with ids trimmed, duplicates removed
// and entries sorted by kind then id. It never aliases the input.
func canonicalEvidence(list []TakeawayEvidence) []TakeawayEvidence {
	out := trimEvidence(list)
	slices.SortFunc(out, compareEvidence)
	return slices.Compact(out)
}

func compareEvidence(a, b TakeawayEvidence) int {
	if byKind := strings.Compare(string(a.Kind), string(b.Kind)); byKind != 0 {
		return byKind
	}
	return strings.Compare(a.ID, b.ID)
}

// canonicalSessions returns a new sorted, duplicate-free slice without
// exclude (the first producer) and without empty values; nil when empty.
func canonicalSessions(list []string, exclude string) []string {
	out := make([]string, 0, len(list))
	for _, session := range list {
		if session != "" && session != exclude {
			out = append(out, session)
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		return nil
	}
	return out
}
