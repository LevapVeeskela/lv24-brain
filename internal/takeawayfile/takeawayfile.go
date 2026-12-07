// Package takeawayfile is the one file codec of a takeaway (spec S2 §4): a
// Markdown file with YAML front matter whose body says what happened.
//
// It is shared by the filesystem store (internal/adapters/fsstore) and the
// git merge driver lv24-takeaways (internal/mergedriver), so the mapping
// between the file and domain.Takeaway exists exactly once. It is a pure
// package over domain and markdown: it does no I/O, so both adapters can
// import it without depending on each other.
//
// Output is deterministic: keys in the documented order, lists in the
// canonical order of domain.NormalizeTakeaway, times in UTC with whole
// seconds, LF line endings and one trailing newline. Two machines therefore
// write byte-identical files for the same takeaway.
//
// Unknown front-matter keys are ignored on read and not written back, as for
// session files. A newer engine that adds a field an older engine must not
// drop raises schema_version: Decode refuses a newer schema, so an older
// engine reports such a file as a problem and never rewrites or merges it.
package takeawayfile

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
)

// The lines git writes around a conflicted hunk. Decode refuses only the real
// sequence (an ours line, later a separator line, later a theirs line), so a
// Markdown setext heading underlined with ======= stays a valid body. Encode
// refuses a body line that starts like the ours or theirs line, so an encoded
// file can never read back as conflicted.
const (
	conflictOursPrefix   = "<<<<<<< "
	conflictSeparator    = "======="
	conflictTheirsPrefix = ">>>>>>> "
)

// ErrNotRoundTrip refuses to encode a takeaway whose rendered bytes would not
// decode back to the same canonical takeaway. Encode never returns such bytes:
// a file that reads back differently (or not at all) would turn into a
// problem file or a silently changed record on the next read.
var ErrNotRoundTrip = errors.New("takeawayfile: encoded takeaway does not decode to the same value (not_round_trip)")

// byteOrderMark is the UTF-8 BOM an editor may put in front of a file.
const byteOrderMark = "\xef\xbb\xbf"

// FormatError reports bytes that are not a valid takeaway file. Reason is
// the human-readable cause; the store turns it into a problem file.
type FormatError struct {
	Reason string
}

func (e *FormatError) Error() string {
	return "takeawayfile: " + e.Reason
}

func formatError(format string, args ...any) error {
	return &FormatError{Reason: fmt.Sprintf(format, args...)}
}

// helpfulFrontmatter is the on-disk form of domain.TakeawayHelpful.
type helpfulFrontmatter struct {
	Up   int `yaml:"up"`
	Down int `yaml:"down"`
}

// evidenceFrontmatter is the on-disk form of domain.TakeawayEvidence.
type evidenceFrontmatter struct {
	Kind domain.TakeawayEvidenceKind `yaml:"kind"`
	ID   string                      `yaml:"id"`
}

// frontmatter is the on-disk form of one takeaway in the key order of spec
// S2 §4. project_id is always written (empty for scope global).
type frontmatter struct {
	ProjectID      string                  `yaml:"project_id"`
	Kind           string                  `yaml:"kind"`
	SchemaVersion  int                     `yaml:"schema_version"`
	ID             string                  `yaml:"id"`
	Polarity       domain.TakeawayPolarity `yaml:"polarity"`
	Category       domain.TakeawayCategory `yaml:"category"`
	Scope          domain.TakeawayScope    `yaml:"scope"`
	Status         domain.TakeawayStatus   `yaml:"status"`
	Trigger        string                  `yaml:"trigger"`
	Recommendation string                  `yaml:"recommendation"`
	Confidence     float64                 `yaml:"confidence"`
	Fingerprint    string                  `yaml:"fingerprint"`
	Seen           int                     `yaml:"seen"`
	Helpful        helpfulFrontmatter      `yaml:"helpful"`
	Origin         domain.TakeawayOrigin   `yaml:"origin"`
	Session        string                  `yaml:"session,omitempty"`
	Harness        string                  `yaml:"harness,omitempty"`
	Model          string                  `yaml:"model,omitempty"`
	Evidence       []evidenceFrontmatter   `yaml:"evidence"`
	ReinforcedBy   []string                `yaml:"reinforced_by,omitempty"`
	Reviewed       bool                    `yaml:"reviewed"`
	Trust          domain.Trust            `yaml:"trust,omitempty"`
	CreatedAt      time.Time               `yaml:"created_at"`
	UpdatedAt      time.Time               `yaml:"updated_at"`
}

// Canonical returns the stored form of t: domain.NormalizeTakeaway plus both
// times in UTC truncated to whole seconds. Encode writes exactly this value
// and Decode returns it, so Decode(Encode(t)) equals Canonical(t).
func Canonical(t domain.Takeaway) domain.Takeaway {
	t = domain.NormalizeTakeaway(t)
	t.CreatedAt = wholeSecondUTC(t.CreatedAt)
	t.UpdatedAt = wholeSecondUTC(t.UpdatedAt)
	return t
}

// Encode renders the canonical form of t. An invalid takeaway (after
// Canonical) is refused with its domain error, and a body line that starts
// like a git conflict marker line (<<<<<<< or >>>>>>> and a space) is refused
// with domain.TakeawayCodeInvalidBody. As a last guard the rendered bytes are
// decoded again and compared with Canonical(t): a mismatch is ErrNotRoundTrip
// and no bytes are returned, so every encoded file decodes to what was written.
func Encode(t domain.Takeaway) ([]byte, error) {
	t = Canonical(t)
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if bodyHasMarkerLine(t.Body) {
		return nil, &domain.TakeawayError{Code: domain.TakeawayCodeInvalidBody, Field: "takeaway.body",
			Message: `must not have a line that starts with a git conflict marker ("<<<<<<< " or ">>>>>>> ")`}
	}
	raw, err := markdown.Render(toFrontmatter(t), t.Body)
	if err != nil {
		return nil, fmt.Errorf("takeawayfile: render %q: %w", t.ID, err)
	}
	decoded, err := Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %v", ErrNotRoundTrip, t.ID, err)
	}
	if !sameTakeaway(decoded, t) {
		return nil, fmt.Errorf("%w: %q", ErrNotRoundTrip, t.ID)
	}
	return raw, nil
}

// sameTakeaway compares two canonical takeaways: times by instant, an empty
// list equal to a missing one, every other field exactly.
func sameTakeaway(a, b domain.Takeaway) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) || !a.UpdatedAt.Equal(b.UpdatedAt) {
		return false
	}
	return reflect.DeepEqual(withoutTimes(a), withoutTimes(b))
}

func withoutTimes(t domain.Takeaway) domain.Takeaway {
	t.CreatedAt, t.UpdatedAt = time.Time{}, time.Time{}
	if len(t.Evidence) == 0 {
		t.Evidence = nil
	}
	if len(t.ReinforcedBy) == 0 {
		t.ReinforcedBy = nil
	}
	return t
}

// Decode parses one takeaway file and returns its canonical, validated form.
// A UTF-8 BOM and CRLF or CR line endings are accepted. Everything that keeps
// the bytes from being a valid takeaway of a schema this engine knows is a
// *FormatError: git conflict markers, malformed front matter, a kind other
// than takeaway, a newer schema_version, or a failed validation (its reason
// carries the domain message). Read repair is in memory only: seen below the
// floor or a stale fingerprint is corrected in the returned value.
func Decode(raw []byte) (domain.Takeaway, error) {
	if hasConflictBlock(string(raw)) {
		return domain.Takeaway{}, formatError("git conflict markers")
	}
	var fm frontmatter
	body, err := markdown.Parse(raw, &fm)
	if err != nil {
		return domain.Takeaway{}, formatError("%v", err)
	}
	if fm.Kind != domain.TakeawayKind {
		return domain.Takeaway{}, formatError("kind must be %q, found %q", domain.TakeawayKind, fm.Kind)
	}
	if fm.SchemaVersion > domain.TakeawaySchemaVersion {
		return domain.Takeaway{}, formatError("takeaway schema %d requires a newer engine (this engine supports %d)",
			fm.SchemaVersion, domain.TakeawaySchemaVersion)
	}
	takeaway := Canonical(fromFrontmatter(fm, body))
	if err := takeaway.Validate(); err != nil {
		return domain.Takeaway{}, formatError("%v", err)
	}
	return takeaway, nil
}

func toFrontmatter(t domain.Takeaway) frontmatter {
	evidence := make([]evidenceFrontmatter, 0, len(t.Evidence))
	for _, item := range t.Evidence {
		evidence = append(evidence, evidenceFrontmatter{Kind: item.Kind, ID: item.ID})
	}
	return frontmatter{
		ProjectID: t.ProjectID, Kind: domain.TakeawayKind, SchemaVersion: t.SchemaVersion, ID: t.ID,
		Polarity: t.Polarity, Category: t.Category, Scope: t.Scope, Status: t.Status,
		Trigger: t.Trigger, Recommendation: t.Recommendation, Confidence: t.Confidence,
		Fingerprint: t.Fingerprint, Seen: t.Seen, Helpful: helpfulFrontmatter{Up: t.Helpful.Up, Down: t.Helpful.Down},
		Origin: t.Origin, Session: t.Session, Harness: t.Harness, Model: t.Model,
		Evidence: evidence, ReinforcedBy: t.ReinforcedBy, Reviewed: t.Reviewed, Trust: t.Trust,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func fromFrontmatter(fm frontmatter, body string) domain.Takeaway {
	evidence := make([]domain.TakeawayEvidence, 0, len(fm.Evidence))
	for _, item := range fm.Evidence {
		evidence = append(evidence, domain.TakeawayEvidence{Kind: item.Kind, ID: item.ID})
	}
	return domain.Takeaway{
		ID: fm.ID, ProjectID: fm.ProjectID, SchemaVersion: fm.SchemaVersion,
		Polarity: fm.Polarity, Category: fm.Category, Scope: fm.Scope, Status: fm.Status,
		Trigger: fm.Trigger, Recommendation: fm.Recommendation, Confidence: fm.Confidence,
		Fingerprint: fm.Fingerprint, Seen: fm.Seen, Helpful: domain.TakeawayHelpful{Up: fm.Helpful.Up, Down: fm.Helpful.Down},
		Origin: fm.Origin, Reviewed: fm.Reviewed, Trust: fm.Trust,
		Session: fm.Session, Harness: fm.Harness, Model: fm.Model,
		Evidence: evidence, ReinforcedBy: fm.ReinforcedBy,
		CreatedAt: fm.CreatedAt, UpdatedAt: fm.UpdatedAt, Body: body,
	}
}

func wholeSecondUTC(at time.Time) time.Time {
	if at.IsZero() {
		return time.Time{}
	}
	return at.UTC().Truncate(time.Second)
}

// hasConflictBlock reports the line sequence git writes into a conflicted
// file: a line starting with "<<<<<<< ", later a line that is exactly
// "=======", later a line starting with ">>>>>>> ".
func hasConflictBlock(text string) bool {
	stage := 0
	for _, line := range textLines(text) {
		switch {
		case stage == 0 && strings.HasPrefix(line, conflictOursPrefix):
			stage = 1
		case stage == 1 && line == conflictSeparator:
			stage = 2
		case stage == 2 && strings.HasPrefix(line, conflictTheirsPrefix):
			return true
		}
	}
	return false
}

// bodyHasMarkerLine reports a body line that starts like the ours or theirs
// line of a git conflict block.
func bodyHasMarkerLine(body string) bool {
	for _, line := range textLines(body) {
		if strings.HasPrefix(line, conflictOursPrefix) || strings.HasPrefix(line, conflictTheirsPrefix) {
			return true
		}
	}
	return false
}

// textLines splits text into lines after dropping a BOM and folding CRLF and
// CR line endings into LF.
func textLines(text string) []string {
	text = strings.ReplaceAll(strings.TrimPrefix(text, byteOrderMark), "\r\n", "\n")
	return strings.Split(strings.ReplaceAll(text, "\r", "\n"), "\n")
}
