package domain

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Attribution values are opaque tokens: a session id and a harness name. They
// are bounded so a broken hook cannot turn a curated record into a blob.
const (
	maxProvenanceSessionBytes = 256
	maxProvenanceHarnessBytes = 64
)

// Origin names the channel that authored a curated record. An empty origin is
// human: files written before provenance existed, and every CLI write, are
// treated as the owner's own text.
type Origin string

const (
	// OriginHuman is a write by the owner through the CLI or a hand edit.
	OriginHuman Origin = "human"
	// OriginAgent is a write by an agent through MCP or a session hook.
	OriginAgent Origin = "agent"
	// OriginConnector is a record promoted from a connector proposal.
	OriginConnector Origin = "connector"
	// OriginImport is a record created by a migration or importer.
	OriginImport Origin = "import"
)

// Valid reports whether o is a known origin.
func (o Origin) Valid() bool {
	switch o {
	case OriginHuman, OriginAgent, OriginConnector, OriginImport:
		return true
	default:
		return false
	}
}

// Effective returns the origin an empty value stands for. Unknown values are
// returned unchanged so a reader can still report them.
func (o Origin) Effective() Origin {
	if o == "" {
		return OriginHuman
	}
	return o
}

// Trust names how strongly a record's claim is supported.
type Trust string

const (
	// TrustVerified is a claim confirmed by evidence or by the owner. It is the
	// default, so records written before trust existed stay verified.
	TrustVerified Trust = "verified"
	// TrustStated is a claim asserted by its author (a promoted proposal).
	TrustStated Trust = "stated"
	// TrustInferred is a claim derived or guessed rather than asserted.
	TrustInferred Trust = "inferred"
)

// Valid reports whether t is a known trust level.
func (t Trust) Valid() bool {
	switch t {
	case TrustVerified, TrustStated, TrustInferred:
		return true
	default:
		return false
	}
}

// Effective returns the trust level an empty value stands for. An unknown
// value is treated as inferred: the safest level, never as verified.
func (t Trust) Effective() Trust {
	switch {
	case t == "":
		return TrustVerified
	case !t.Valid():
		return TrustInferred
	default:
		return t
	}
}

// Provenance is the authorship, review state, trust level and session
// attribution of a curated record. It is embedded in Note, Decision, Attempt
// and Handoff, so the fields serialize next to the record fields.
//
// The zero value keeps the pre-provenance behavior: a human write, reviewed,
// verified. A record that must be quarantined sets Reviewed to false and an
// origin other than human (agent, connector or import).
type Provenance struct {
	Origin   Origin `json:"origin,omitempty"`
	Reviewed bool   `json:"reviewed,omitempty"`
	Trust    Trust  `json:"trust,omitempty"`
	// Session is the session that created the record, as reported by the
	// harness. It is optional on read and required of agent writes at the MCP
	// surface, so imports and legacy records stay valid.
	Session string `json:"session,omitempty"`
	// Harness is the agent harness that created the record, for example
	// opencode, claude or codex.
	Harness string `json:"harness,omitempty"`
	// LastSession and LastHarness name the writer of the current body after a
	// topic upsert. Empty means the last write was human or predates 0.29.
	LastSession string `json:"lastSession,omitempty"`
	LastHarness string `json:"lastHarness,omitempty"`
}

// Validate rejects origin and trust values outside the documented enums and
// attribution values that cannot be stored verbatim. An empty value is valid
// and means human/verified or unknown attribution. Reads preserve unknown
// values instead of rejecting the file, so only write paths call Validate.
func (p Provenance) Validate() error {
	if p.Origin != "" && !p.Origin.Valid() {
		return NewValidationError("origin", fmt.Sprintf("unknown origin %q (human, agent, connector, import)", p.Origin))
	}
	if p.Trust != "" && !p.Trust.Valid() {
		return NewValidationError("trust", fmt.Sprintf("unknown trust %q (verified, stated, inferred)", p.Trust))
	}
	if p.Session != "" {
		if err := validateProvenanceAttribution("session", p.Session, maxProvenanceSessionBytes); err != nil {
			return err
		}
	}
	if p.Harness != "" {
		if err := validateProvenanceAttribution("harness", p.Harness, maxProvenanceHarnessBytes); err != nil {
			return err
		}
	}
	if p.LastSession != "" {
		if err := validateProvenanceAttribution("lastSession", p.LastSession, maxProvenanceSessionBytes); err != nil {
			return err
		}
	}
	if p.LastHarness != "" {
		if err := validateProvenanceAttribution("lastHarness", p.LastHarness, maxProvenanceHarnessBytes); err != nil {
			return err
		}
	}
	return nil
}

// MaxAttributionSessionBytes and MaxAttributionHarnessBytes are the limits
// of an attribution pair, shared by the surfaces that accept it optionally
// (brain_idea and brain_memo writes) with the record writes that require it.
const (
	MaxAttributionSessionBytes = maxProvenanceSessionBytes
	MaxAttributionHarnessBytes = maxProvenanceHarnessBytes
)

// ValidateAttribution checks an optional session/harness pair with the same
// rules as a record's provenance. An empty value is valid and means unknown.
func ValidateAttribution(session, harness string) error {
	if session != "" {
		if err := validateProvenanceAttribution("session", session, maxProvenanceSessionBytes); err != nil {
			return err
		}
	}
	if harness != "" {
		if err := validateProvenanceAttribution("harness", harness, maxProvenanceHarnessBytes); err != nil {
			return err
		}
	}
	return nil
}

// validateProvenanceAttribution rejects an attribution value that cannot be
// stored verbatim. Surrounding whitespace is rejected rather than trimmed: a
// value that differs from what the harness reported is not the same session.
func validateProvenanceAttribution(field, value string, maxBytes int) error {
	if value != strings.TrimSpace(value) {
		return NewValidationError(field, "must not contain surrounding whitespace")
	}
	if len(value) > maxBytes || !utf8.ValidString(value) ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return NewValidationError(field, fmt.Sprintf("must be valid UTF-8 without control characters and at most %d bytes", maxBytes))
	}
	return nil
}

// Normalized fills the defaults of an omitted provenance. A human write is
// reviewed by definition: the CLI action is the review. Agent, connector and
// import writes keep Reviewed as given, so an unreviewed write stays
// quarantined.
func (p Provenance) Normalized() Provenance {
	if p.Origin == "" {
		p.Origin = OriginHuman
	}
	if p.Origin == OriginHuman {
		p.Reviewed = true
	}
	if p.Trust == "" {
		p.Trust = TrustVerified
	}
	return p
}

// ReviewedState reports whether the record counts as reviewed. A human origin
// is reviewed by definition: the owner typed it, or it predates provenance. To
// quarantine a record, write it with an agent, connector or import origin and
// Reviewed false.
func (p Provenance) ReviewedState() bool {
	if p.Origin == "" || p.Origin == OriginHuman {
		return true
	}
	return p.Reviewed
}

// Quarantined reports whether the record must stay out of trusted context:
// an explicit unreviewed non-human write, or an origin this engine does not
// know. An unknown origin is preserved on read, but it cannot be trusted to
// mean human.
func (p Provenance) Quarantined() bool {
	if p.Origin != "" && !p.Origin.Valid() {
		return true
	}
	return !p.ReviewedState()
}

// NeedsReview reports whether marking the record reviewed clears its
// quarantine. A malformed origin is not fixed by review; it needs a hand edit.
func (p Provenance) NeedsReview() bool {
	return p.Origin != "" && p.Origin.Valid() && p.Origin != OriginHuman && !p.Reviewed
}

// EffectiveTrust returns the trust level to act on, folding unknown values to
// inferred.
func (p Provenance) EffectiveTrust() Trust {
	return p.Trust.Effective()
}
