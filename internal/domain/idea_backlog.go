package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Backlog keys of an idea (S9). All three are optional frontmatter keys an
// older engine ignores on read and drops on rewrite; a dropped key turns the
// idea back into an ordinary one, which is harmless. None of them changes the
// meaning of an existing field or adds a status.
const (
	// IdeaClaimStaleAfter is the age after which a claim no longer blocks
	// another session from starting the idea, and anyone may release it.
	IdeaClaimStaleAfter = 3 * 24 * time.Hour
	// MaxIdeaDeferredWhyChars bounds the one-line reason of a deferred idea.
	MaxIdeaDeferredWhyChars = 200
	// maxIdeaMachineBytes bounds the machine label of a claim, like a
	// harness name.
	maxIdeaMachineBytes = 64
	// Commit hashes are abbreviated (7) to full SHA-256 (64) hex digits.
	minIdeaCommitHex = 7
	maxIdeaCommitHex = 64
)

// IdeaClaim records who is working on a doing idea. It is meaningful only
// while the idea is doing: a claim left on another status (a merge, a hand
// edit) is ignored by every reader. An empty Session is the owner's own
// claim from a shell.
type IdeaClaim struct {
	Session string    `json:"session,omitempty"`
	Harness string    `json:"harness,omitempty"`
	Machine string    `json:"machine,omitempty"`
	At      time.Time `json:"at"`
	// From is the status the idea had before start (open or someday), so
	// release puts it back. Empty reads as open.
	From IdeaStatus `json:"from,omitempty"`
}

// IdeaCompletionBy names who marked an idea done.
type IdeaCompletionBy string

const (
	IdeaCompletedByOwner IdeaCompletionBy = "owner"
	IdeaCompletedByAgent IdeaCompletionBy = "agent"
)

// Valid reports whether b is owner or agent.
func (b IdeaCompletionBy) Valid() bool {
	return b == IdeaCompletedByOwner || b == IdeaCompletedByAgent
}

// IdeaCompletion records how a done idea was completed. An agent completion
// stays unconfirmed until the owner confirms it. It is meaningful only while
// the idea is done.
type IdeaCompletion struct {
	Session   string           `json:"session,omitempty"`
	Harness   string           `json:"harness,omitempty"`
	Commit    string           `json:"commit,omitempty"`
	By        IdeaCompletionBy `json:"by"`
	Confirmed bool             `json:"confirmed"`
}

// IdeaDeferred marks an idea an agent wrote down unasked, for later. Seen
// counts how often agents noticed the same work; LastSeenAt is the latest.
type IdeaDeferred struct {
	Session    string    `json:"session,omitempty"`
	Harness    string    `json:"harness,omitempty"`
	Why        string    `json:"why"`
	Seen       int       `json:"seen"`
	LastSeenAt time.Time `json:"lastSeenAt,omitempty"`
}

// Validate checks a claim. The status coupling is not checked here: a claim
// on a non-doing idea is valid on disk and simply not live.
func (c IdeaClaim) Validate() error {
	if err := validateBacklogAttribution("idea.claim", c.Session, c.Harness); err != nil {
		return err
	}
	if err := validateIdeaMachine("idea.claim.machine", c.Machine); err != nil {
		return err
	}
	if c.At.IsZero() {
		return NewValidationError("idea.claim.at", "is required")
	}
	if c.From != "" && c.From != IdeaOpen && c.From != IdeaSomeday {
		return NewValidationError("idea.claim.from", fmt.Sprintf("must be open or someday, not %q", c.From))
	}
	return nil
}

// Stale reports whether the claim is older than IdeaClaimStaleAfter at now.
func (c IdeaClaim) Stale(now time.Time) bool {
	return !c.At.IsZero() && now.Sub(c.At) >= IdeaClaimStaleAfter
}

// SameHolder reports whether the claim belongs to session. The owner's claim
// (no session) is held by every call without a session.
func (c IdeaClaim) SameHolder(session string) bool {
	return c.Session == strings.TrimSpace(session)
}

// Holder is the short display name of the claim holder: the harness, else
// "owner" for a claim without a session, else "agent".
func (c IdeaClaim) Holder() string {
	switch {
	case c.Harness != "":
		return c.Harness
	case c.Session == "":
		return "owner"
	default:
		return "agent"
	}
}

// Validate checks a completion.
func (c IdeaCompletion) Validate() error {
	if err := validateBacklogAttribution("idea.completion", c.Session, c.Harness); err != nil {
		return err
	}
	if !c.By.Valid() {
		return NewValidationError("idea.completion.by", fmt.Sprintf("must be owner or agent, not %q", c.By))
	}
	if c.Commit != "" {
		if err := ValidateIdeaCommit(c.Commit); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks a deferred marker.
func (d IdeaDeferred) Validate() error {
	if err := validateBacklogAttribution("idea.deferred", d.Session, d.Harness); err != nil {
		return err
	}
	if err := ValidateIdeaDeferredWhy(d.Why); err != nil {
		return err
	}
	if d.Seen < 1 {
		return NewValidationError("idea.deferred.seen", "must be at least 1")
	}
	return nil
}

// ValidateIdeaCommit accepts a commit hash of 7 to 64 hexadecimal digits.
func ValidateIdeaCommit(commit string) error {
	if len(commit) < minIdeaCommitHex || len(commit) > maxIdeaCommitHex {
		return NewValidationError("idea.completion.commit",
			fmt.Sprintf("must be %d to %d hexadecimal digits", minIdeaCommitHex, maxIdeaCommitHex))
	}
	for _, r := range commit {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return NewValidationError("idea.completion.commit", "must be hexadecimal")
		}
	}
	return nil
}

// ValidateIdeaDeferredWhy accepts one non-empty line of at most
// MaxIdeaDeferredWhyChars code points without control characters.
func ValidateIdeaDeferredWhy(why string) error {
	if strings.TrimSpace(why) == "" {
		return NewValidationError("idea.deferred.why", "is required")
	}
	if !utf8.ValidString(why) || strings.IndexFunc(why, unicode.IsControl) >= 0 {
		return NewValidationError("idea.deferred.why", "must be one line of valid UTF-8 without control characters")
	}
	if utf8.RuneCountInString(why) > MaxIdeaDeferredWhyChars {
		return NewValidationError("idea.deferred.why",
			fmt.Sprintf("must be at most %d characters", MaxIdeaDeferredWhyChars))
	}
	return nil
}

func validateBacklogAttribution(field, session, harness string) error {
	if err := ValidateAttribution(session, harness); err != nil {
		if validation, ok := err.(*ValidationError); ok {
			return NewValidationError(field+"."+validation.Field, validation.Message)
		}
		return err
	}
	return nil
}

func validateIdeaMachine(field, machine string) error {
	if machine == "" {
		return nil
	}
	if machine != strings.TrimSpace(machine) {
		return NewValidationError(field, "must not contain surrounding whitespace")
	}
	return validateIdeaSourceText(field, machine, maxIdeaMachineBytes)
}

func (i Idea) validateBacklog() error {
	if i.Claim != nil {
		if err := i.Claim.Validate(); err != nil {
			return err
		}
	}
	if i.Completion != nil {
		if err := i.Completion.Validate(); err != nil {
			return err
		}
	}
	if i.Deferred != nil {
		if err := i.Deferred.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// LiveClaim returns the claim of a doing idea, nil otherwise.
func (i Idea) LiveClaim() *IdeaClaim {
	if i.Status != IdeaDoing || i.Claim == nil {
		return nil
	}
	return i.Claim
}

// AwaitingConfirmation reports a done idea an agent completed that the owner
// has not confirmed yet.
func (i Idea) AwaitingConfirmation() bool {
	return i.Status == IdeaDone && i.Completion != nil &&
		i.Completion.By == IdeaCompletedByAgent && !i.Completion.Confirmed
}

// AwaitingAcceptance reports a deferred idea the owner has not accepted yet:
// agent-written and unreviewed, not done or dropped.
func (i Idea) AwaitingAcceptance() bool {
	return i.Deferred != nil && !i.Status.Terminal() && i.Provenance.NeedsReview()
}
