package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SessionKind is the record kind of a work session. It equals the kind the
// session store registers in ports; domain cannot import ports.
const SessionKind = "session"

// SessionSchemaVersion is the front-matter schema version of a session file.
const SessionSchemaVersion = 1

// SessionAbandonAfter is how long an open session may go without activity
// before a later session start on the same machine marks it abandoned.
const SessionAbandonAfter = 24 * time.Hour

const (
	// SessionKeyLength is the number of hex characters of the session key.
	SessionKeyLength = 16
	// MaxSessionHarnessBytes bounds the harness slug in a session id.
	MaxSessionHarnessBytes = 32
	// MaxSessionSummaryBytes bounds the session summary (the file body).
	MaxSessionSummaryBytes = 65536

	// MaxSessionOutcomeNoteBytes bounds the one-sentence outcome note.
	MaxSessionOutcomeNoteBytes = 512

	sessionIDPrefix     = "ses-"
	maxSessionTextBytes = 256
	minGitHeadLength    = 4
	maxGitHeadLength    = 64
)

// SessionStatus is the lifecycle state of a session record.
type SessionStatus string

const (
	SessionOpen      SessionStatus = "open"
	SessionClosed    SessionStatus = "closed"
	SessionAbandoned SessionStatus = "abandoned"
)

// Valid reports whether s is open, closed or abandoned.
func (s SessionStatus) Valid() bool {
	switch s {
	case SessionOpen, SessionClosed, SessionAbandoned:
		return true
	default:
		return false
	}
}

// CanTransitionTo reports whether a session may move from s to next. The only
// moves are open -> closed and open -> abandoned; nothing leaves closed or
// abandoned. Keeping the same status is not a transition and returns false;
// a caller that rewrites an open session without changing its status does not
// ask.
func (s SessionStatus) CanTransitionTo(next SessionStatus) bool {
	return s == SessionOpen && (next == SessionClosed || next == SessionAbandoned)
}

// ValidateSessionTransition returns a validation error when from -> to is not
// an allowed status move.
func ValidateSessionTransition(from, to SessionStatus) error {
	if from.CanTransitionTo(to) {
		return nil
	}
	return NewValidationError("session.status", fmt.Sprintf("cannot move from %q to %q", from, to))
}

// SessionEndReason says why a session ended.
type SessionEndReason string

const (
	SessionEndExit    SessionEndReason = "exit"
	SessionEndClear   SessionEndReason = "clear"
	SessionEndLogout  SessionEndReason = "logout"
	SessionEndIdle    SessionEndReason = "idle"
	SessionEndCompact SessionEndReason = "compact"
	SessionEndUnknown SessionEndReason = "unknown"
)

// Valid reports whether r is one of the six end reasons.
func (r SessionEndReason) Valid() bool {
	switch r {
	case SessionEndExit, SessionEndClear, SessionEndLogout, SessionEndIdle, SessionEndCompact, SessionEndUnknown:
		return true
	default:
		return false
	}
}

// CaptureLevel is how much a hooked session records. It is the value of
// capture.level in brain.yaml and of the capture field of a session record.
type CaptureLevel string

const (
	CaptureOff      CaptureLevel = "off"
	CaptureMetadata CaptureLevel = "metadata"
	CapturePrompts  CaptureLevel = "prompts"
	CaptureExcerpt  CaptureLevel = "excerpt"
	CaptureFull     CaptureLevel = "full"
)

// DefaultCaptureLevel stores counts, tool names and hashes only.
const DefaultCaptureLevel = CaptureMetadata

// Valid reports whether l is one of the five capture levels.
func (l CaptureLevel) Valid() bool {
	switch l {
	case CaptureOff, CaptureMetadata, CapturePrompts, CaptureExcerpt, CaptureFull:
		return true
	default:
		return false
	}
}

// RecordsSession reports whether the level writes a session record: every
// valid level except off.
func (l CaptureLevel) RecordsSession() bool {
	return l.Valid() && l != CaptureOff
}

// SessionOutcome is how a session ended for its goal, as stated by
// reflection (S2). The empty value means unknown: no reflection ran.
type SessionOutcome string

const (
	SessionOutcomeSuccess   SessionOutcome = "success"
	SessionOutcomePartial   SessionOutcome = "partial"
	SessionOutcomeFailed    SessionOutcome = "failed"
	SessionOutcomeAbandoned SessionOutcome = "abandoned"
)

// Valid reports whether o is success, partial, failed or abandoned. The empty
// value is not valid here; Session.Validate accepts it as unknown.
func (o SessionOutcome) Valid() bool {
	switch o {
	case SessionOutcomeSuccess, SessionOutcomePartial, SessionOutcomeFailed, SessionOutcomeAbandoned:
		return true
	default:
		return false
	}
}

// SessionGit is the git range of a session.
type SessionGit struct {
	Branch    string `json:"branch,omitempty"`
	HeadStart string `json:"headStart,omitempty"`
	HeadEnd   string `json:"headEnd,omitempty"`
	Commits   int    `json:"commits"`
}

// SessionCounters are the event counts of a session.
type SessionCounters struct {
	Prompts        int `json:"prompts"`
	ToolCalls      int `json:"toolCalls"`
	ToolErrors     int `json:"toolErrors"`
	FilesTouched   int `json:"filesTouched"`
	Compactions    int `json:"compactions"`
	Subagents      int `json:"subagents"`
	RecordsWritten int `json:"recordsWritten"`
}

// Session is one hooked work session: one file per session, written only by
// the machine that hosts it, at
// projects/<project>/sessions/<id>.md. Records written in the session are
// not listed here; they carry the session/harness attribution.
type Session struct {
	ID            string `json:"id"`
	ProjectID     string `json:"projectId"`
	SchemaVersion int    `json:"schemaVersion"`
	Harness       string `json:"harness"`
	// NativeID is the harness's own session id, as stored in record
	// attribution (front-matter key "session").
	NativeID string `json:"session"`
	// Machine is the label the record shows: the machine name or its id,
	// per capture.machine_name.
	Machine   string           `json:"machine"`
	MachineID string           `json:"machineId"`
	User      string           `json:"user,omitempty"`
	Status    SessionStatus    `json:"status"`
	StartedAt time.Time        `json:"startedAt"`
	EndedAt   time.Time        `json:"endedAt,omitzero"`
	EndReason SessionEndReason `json:"endReason,omitempty"`
	Git       SessionGit       `json:"git"`
	Counters  SessionCounters  `json:"counters"`
	Model     string           `json:"model,omitempty"`
	Capture   CaptureLevel     `json:"capture"`
	// Outcome is set by reflection (S2): a SessionOutcome value. Empty means
	// unknown. It stays a string so files and adapters written before S2 read
	// unchanged; Validate enforces the closed set.
	Outcome string `json:"outcome,omitempty"`
	// OutcomeNote is the one sentence that explains Outcome. It is optional,
	// single-line (no rune of IsHiddenOrBreakingRune), at most
	// MaxSessionOutcomeNoteBytes, and only allowed with an outcome. Callers
	// redact it before it is stored.
	OutcomeNote string    `json:"outcomeNote,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
	// Summary is the file body: the handoff summary, or empty.
	Summary string `json:"summary,omitempty"`
}

// SessionKey returns the first 16 hex characters of
// sha256(harness \0 nativeID \0 machineID). Start, checkpoint and end of one
// session address the same key, and two machines never share one.
func SessionKey(harness, nativeID, machineID string) string {
	sum := sha256.Sum256([]byte(harness + "\x00" + nativeID + "\x00" + machineID))
	return hex.EncodeToString(sum[:])[:SessionKeyLength]
}

// NewSessionID returns ses-YYYY-MM-DD-<harness>-<key>, the id and file name
// stem of a session. The date is the UTC date of startedAt. The inputs are
// validated first, so the result is always a safe file name.
func NewSessionID(harness, nativeID, machineID string, startedAt time.Time) (string, error) {
	if err := ValidateSessionHarness(harness); err != nil {
		return "", err
	}
	if err := validateNativeSessionID(nativeID); err != nil {
		return "", err
	}
	if !IsULID(machineID) {
		return "", NewValidationError("session.machineId", fmt.Sprintf("%q is not a lowercase ULID", machineID))
	}
	if startedAt.IsZero() {
		return "", NewValidationError("session.startedAt", "is required")
	}
	return sessionIDPrefix + startedAt.UTC().Format(recordIDDateLayout) + "-" + harness + "-" +
		SessionKey(harness, nativeID, machineID), nil
}

// SessionFileName returns the file name of a session record: its id plus
// ".md". The caller joins it under projects/<project>/sessions/.
func SessionFileName(id string) string {
	return id + ".md"
}

// IsSessionID reports whether id has the ses-YYYY-MM-DD-<harness>-<key>
// shape with a valid harness slug and a 16-character lowercase hex key.
func IsSessionID(id string) bool {
	rest, ok := strings.CutPrefix(id, sessionIDPrefix)
	if !ok || len(rest) < len(recordIDDateLayout)+1+1+1+SessionKeyLength {
		return false
	}
	if rest[len(recordIDDateLayout)] != '-' {
		return false
	}
	if _, err := time.Parse(recordIDDateLayout, rest[:len(recordIDDateLayout)]); err != nil {
		return false
	}
	keyStart := len(rest) - SessionKeyLength
	if rest[keyStart-1] != '-' || !isLowerHex(rest[keyStart:]) {
		return false
	}
	harness := rest[len(recordIDDateLayout)+1 : keyStart-1]
	return ValidateSessionHarness(harness) == nil
}

// ValidateSessionHarness requires a safe slug: 1-32 bytes of lowercase ASCII
// letters, digits and inner dashes, starting with a letter.
func ValidateSessionHarness(harness string) error {
	if !validHarnessSlug(harness) {
		return NewValidationError("session.harness", fmt.Sprintf(
			"%q must be 1-%d lowercase letters, digits or inner dashes, starting with a letter",
			harness, MaxSessionHarnessBytes))
	}
	return nil
}

func validHarnessSlug(harness string) bool {
	if harness == "" || len(harness) > MaxSessionHarnessBytes {
		return false
	}
	if harness[0] < 'a' || harness[0] > 'z' || harness[len(harness)-1] == '-' {
		return false
	}
	for i := 0; i < len(harness); i++ {
		char := harness[i]
		if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '-') {
			return false
		}
	}
	return true
}

func isLowerHex(value string) bool {
	for i := 0; i < len(value); i++ {
		char := value[i]
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return value != ""
}

// IsSessionAbandoned reports whether an open session should become
// abandoned at now: its last activity (the later of StartedAt and UpdatedAt)
// is strictly more than SessionAbandonAfter in the past. Exactly 24 h is not
// abandoned. Closed and abandoned sessions return false.
func IsSessionAbandoned(s Session, now time.Time) bool {
	if s.Status != SessionOpen {
		return false
	}
	last := s.StartedAt
	if s.UpdatedAt.After(last) {
		last = s.UpdatedAt
	}
	return now.Sub(last) > SessionAbandonAfter
}

// Validate checks every session field, including that the id matches the
// harness, native id, machine id and start date it is derived from.
func (s Session) Validate() error {
	checks := []func() error{
		s.validateIdentity,
		s.validateLifecycle,
		s.validateDescriptive,
		s.Git.validate,
		s.Counters.validate,
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

func (s Session) validateIdentity() error {
	if err := ValidateRequired("session.projectId", s.ProjectID); err != nil {
		return err
	}
	if s.SchemaVersion != SessionSchemaVersion {
		return NewValidationError("session.schemaVersion", fmt.Sprintf("must be %d", SessionSchemaVersion))
	}
	want, err := NewSessionID(s.Harness, s.NativeID, s.MachineID, s.StartedAt)
	if err != nil {
		return err
	}
	if s.ID != want {
		return NewValidationError("session.id", fmt.Sprintf("%q does not match the derived id %q", s.ID, want))
	}
	if err := validateSessionText("session.machine", s.Machine, MaxMachineNameBytes, true); err != nil {
		return err
	}
	return validateSessionText("session.user", s.User, maxSessionTextBytes, false)
}

func (s Session) validateLifecycle() error {
	if !s.Status.Valid() {
		return NewValidationError("session.status", fmt.Sprintf("must be open, closed or abandoned, got %q", s.Status))
	}
	if s.UpdatedAt.IsZero() {
		return NewValidationError("session.updatedAt", "is required")
	}
	if s.UpdatedAt.Before(s.StartedAt) {
		return NewValidationError("session.updatedAt", "must not be before startedAt")
	}
	if !s.EndedAt.IsZero() && s.EndedAt.Before(s.StartedAt) {
		return NewValidationError("session.endedAt", "must not be before startedAt")
	}
	if s.EndReason != "" && !s.EndReason.Valid() {
		return NewValidationError("session.endReason", fmt.Sprintf(
			"must be exit, clear, logout, idle, compact or unknown, got %q", s.EndReason))
	}
	return s.validateStatusFields()
}

// validateStatusFields ties the end fields to the status: an open session has
// neither, a closed one has both, an abandoned one may have either.
func (s Session) validateStatusFields() error {
	switch s.Status {
	case SessionOpen:
		if !s.EndedAt.IsZero() || s.EndReason != "" {
			return NewValidationError("session.status", "an open session has no endedAt or endReason")
		}
	case SessionClosed:
		if s.EndedAt.IsZero() {
			return NewValidationError("session.endedAt", "is required on a closed session")
		}
		if s.EndReason == "" {
			return NewValidationError("session.endReason", "is required on a closed session")
		}
	}
	return nil
}

func (s Session) validateDescriptive() error {
	if !s.Capture.RecordsSession() {
		return NewValidationError("session.capture", fmt.Sprintf(
			"must be metadata, prompts, excerpt or full, got %q", s.Capture))
	}
	if err := validateSessionText("session.model", s.Model, maxSessionTextBytes, false); err != nil {
		return err
	}
	if err := s.validateOutcome(); err != nil {
		return err
	}
	return validateSessionSummary(s.Summary)
}

// validateOutcome accepts an empty outcome (unknown) or one of the four
// values, and a note only next to an outcome.
func (s Session) validateOutcome() error {
	if s.Outcome != "" && !SessionOutcome(s.Outcome).Valid() {
		return NewValidationError("session.outcome", fmt.Sprintf(
			"must be success, partial, failed or abandoned, got %q", s.Outcome))
	}
	if s.OutcomeNote != "" && s.Outcome == "" {
		return NewValidationError("session.outcomeNote", "needs an outcome")
	}
	if err := validateSessionText("session.outcomeNote", s.OutcomeNote, MaxSessionOutcomeNoteBytes, false); err != nil {
		return err
	}
	// The note is injected into prompts as one line: no line or paragraph
	// separators and no invisible format characters either.
	if strings.IndexFunc(s.OutcomeNote, IsHiddenOrBreakingRune) >= 0 {
		return NewValidationError("session.outcomeNote",
			"must not contain control, format or line/paragraph separator characters")
	}
	return nil
}

func (g SessionGit) validate() error {
	if err := validateSessionText("session.git.branch", g.Branch, maxSessionTextBytes, false); err != nil {
		return err
	}
	if err := validateGitHead("session.git.headStart", g.HeadStart); err != nil {
		return err
	}
	if err := validateGitHead("session.git.headEnd", g.HeadEnd); err != nil {
		return err
	}
	if g.Commits < 0 {
		return NewValidationError("session.git.commits", "must not be negative")
	}
	return nil
}

func (c SessionCounters) validate() error {
	counters := []struct {
		field string
		value int
	}{
		{"session.counters.prompts", c.Prompts},
		{"session.counters.toolCalls", c.ToolCalls},
		{"session.counters.toolErrors", c.ToolErrors},
		{"session.counters.filesTouched", c.FilesTouched},
		{"session.counters.compactions", c.Compactions},
		{"session.counters.subagents", c.Subagents},
		{"session.counters.recordsWritten", c.RecordsWritten},
	}
	for _, counter := range counters {
		if counter.value < 0 {
			return NewValidationError(counter.field, "must not be negative")
		}
	}
	return nil
}

func validateNativeSessionID(nativeID string) error {
	if nativeID == "" {
		return NewValidationError("session.session", "is required")
	}
	if nativeID != strings.TrimSpace(nativeID) || len(nativeID) > MaxAttributionSessionBytes ||
		!utf8.ValidString(nativeID) || strings.IndexFunc(nativeID, unicode.IsControl) >= 0 {
		return NewValidationError("session.session", fmt.Sprintf(
			"must be trimmed valid UTF-8 without control characters and at most %d bytes", MaxAttributionSessionBytes))
	}
	return nil
}

func validateGitHead(field, head string) error {
	if head == "" {
		return nil
	}
	if len(head) < minGitHeadLength || len(head) > maxGitHeadLength || !isLowerHex(head) {
		return NewValidationError(field, fmt.Sprintf(
			"must be %d-%d lowercase hex characters", minGitHeadLength, maxGitHeadLength))
	}
	return nil
}

// validateSessionText checks an optional or required single-line value.
func validateSessionText(field, value string, maxBytes int, required bool) error {
	if value == "" {
		if required {
			return NewValidationError(field, "is required")
		}
		return nil
	}
	if strings.TrimSpace(value) == "" || len(value) > maxBytes || !utf8.ValidString(value) ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return NewValidationError(field, fmt.Sprintf(
			"must be non-blank valid UTF-8 without control characters and at most %d bytes", maxBytes))
	}
	return nil
}

func validateSessionSummary(summary string) error {
	if len(summary) > MaxSessionSummaryBytes {
		return NewValidationError("session.summary", fmt.Sprintf("must be at most %d bytes", MaxSessionSummaryBytes))
	}
	if !utf8.ValidString(summary) {
		return NewValidationError("session.summary", "must be valid UTF-8")
	}
	if strings.ContainsRune(summary, '\x00') {
		return NewValidationError("session.summary", "must not contain NUL")
	}
	return nil
}
