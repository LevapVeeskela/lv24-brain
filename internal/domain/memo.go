package domain

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxMemoBodyBytes bounds a memo body in bytes (64 KiB).
	MaxMemoBodyBytes = 65536
	// MaxMemoTitleChars bounds a memo title in Unicode code points.
	MaxMemoTitleChars = 200

	maxMemoHarnessLength = 64
)

// memoKind is the record id prefix of a memo. It equals ports.RecordMemo;
// domain cannot import ports.
const memoKind = "memo"

// MemoAuthor says who created or last changed a memo.
type MemoAuthor string

const (
	MemoAuthorHuman MemoAuthor = "human"
	MemoAuthorAgent MemoAuthor = "agent"
)

// Valid reports whether a is human or agent.
func (a MemoAuthor) Valid() bool {
	return a == MemoAuthorHuman || a == MemoAuthorAgent
}

// MemoSource is the surface a memo was created through.
type MemoSource string

const (
	MemoSourceDesktop MemoSource = "desktop"
	MemoSourceCLI     MemoSource = "cli"
	MemoSourceMCP     MemoSource = "mcp"
	MemoSourceAPI     MemoSource = "api"
)

// Valid reports whether s is one of the four memo sources.
func (s MemoSource) Valid() bool {
	switch s {
	case MemoSourceDesktop, MemoSourceCLI, MemoSourceMCP, MemoSourceAPI:
		return true
	default:
		return false
	}
}

// MemoLinks anchors a memo to an idea and/or a curated record. Both are
// optional.
type MemoLinks struct {
	Idea   string `json:"idea,omitempty"`
	Record string `json:"record,omitempty"`
}

// IsZero reports whether the memo has no anchor.
func (l MemoLinks) IsZero() bool {
	return l.Idea == "" && l.Record == ""
}

// Memo is a personal scratch note. It is one file per memo, like an idea, but
// it is excluded from default retrieval and export: notes are personal by
// default. The title is optional; EffectiveTitle derives one from the body.
type Memo struct {
	ID        string     `json:"id"`
	ProjectID string     `json:"projectId"`
	Title     string     `json:"title,omitempty"`
	Body      string     `json:"body"`
	Author    MemoAuthor `json:"author"`
	// Harness names the agent harness that created the memo; agent only.
	Harness   string     `json:"harness,omitempty"`
	Source    MemoSource `json:"source"`
	Links     MemoLinks  `json:"links"`
	Pinned    bool       `json:"pinned"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	UpdatedBy MemoAuthor `json:"updatedBy"`
}

// Validate checks the memo fields. An empty id is allowed (the store allocates
// one) and an empty UpdatedBy is allowed (the store defaults it to Author);
// when set, both must be well formed.
func (m Memo) Validate() error {
	if m.ID != "" && !IsRecordID(memoKind, m.ID) {
		return NewValidationError("memo.id", fmt.Sprintf("%q is not a memo id", m.ID))
	}
	if err := ValidateRequired("memo.projectId", m.ProjectID); err != nil {
		return err
	}
	if err := validateMemoTitle(m.Title); err != nil {
		return err
	}
	if err := validateMemoBody(m.Body); err != nil {
		return err
	}
	if strings.TrimSpace(m.Title) == "" && strings.TrimSpace(m.Body) == "" {
		return NewValidationError("memo.body", "a memo needs a body or a title")
	}
	if !m.Author.Valid() {
		return NewValidationError("memo.author", fmt.Sprintf("must be human or agent, got %q", m.Author))
	}
	if m.UpdatedBy != "" && !m.UpdatedBy.Valid() {
		return NewValidationError("memo.updatedBy", fmt.Sprintf("must be human or agent, got %q", m.UpdatedBy))
	}
	if !m.Source.Valid() {
		return NewValidationError("memo.source", fmt.Sprintf("must be desktop, cli, mcp or api, got %q", m.Source))
	}
	if err := m.validateHarness(); err != nil {
		return err
	}
	return m.Links.validate()
}

func (m Memo) validateHarness() error {
	if m.Harness == "" {
		return nil
	}
	if m.Author != MemoAuthorAgent {
		return NewValidationError("memo.harness", "is only allowed on an agent memo")
	}
	if len(m.Harness) > maxMemoHarnessLength || !utf8.ValidString(m.Harness) ||
		strings.IndexFunc(m.Harness, unicode.IsControl) >= 0 {
		return NewValidationError("memo.harness",
			fmt.Sprintf("must be at most %d bytes of printable UTF-8", maxMemoHarnessLength))
	}
	return nil
}

func (l MemoLinks) validate() error {
	if l.Idea != "" && !IsRecordID("idea", l.Idea) {
		return NewValidationError("memo.links.idea", fmt.Sprintf("%q is not an idea id", l.Idea))
	}
	if l.Record != "" && !IsRecordReference(l.Record) {
		return NewValidationError("memo.links.record", fmt.Sprintf("%q is not a record id", l.Record))
	}
	return nil
}

func validateMemoTitle(title string) error {
	if utf8.RuneCountInString(title) > MaxMemoTitleChars {
		return NewValidationError("memo.title",
			fmt.Sprintf("must be at most %d characters", MaxMemoTitleChars))
	}
	if !utf8.ValidString(title) {
		return NewValidationError("memo.title", "must be valid UTF-8")
	}
	if strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return NewValidationError("memo.title", "must not contain control characters")
	}
	return nil
}

func validateMemoBody(body string) error {
	if len(body) > MaxMemoBodyBytes {
		return NewValidationError("memo.body", fmt.Sprintf("must be at most %d bytes", MaxMemoBodyBytes))
	}
	if !utf8.ValidString(body) {
		return NewValidationError("memo.body", "must be valid UTF-8")
	}
	if strings.ContainsRune(body, '\x00') {
		return NewValidationError("memo.body", "must not contain NUL")
	}
	return nil
}

// EffectiveTitle is the trimmed title, or, when it is empty, the first
// non-blank body line without leading Markdown heading marks. It is capped at
// MaxMemoTitleChars code points. It is the slug source of a new memo id and
// the label a list shows; it is never written back as the stored title.
func (m Memo) EffectiveTitle() string {
	if title := strings.TrimSpace(m.Title); title != "" {
		return title
	}
	for _, line := range strings.Split(m.Body, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line == "" {
			continue
		}
		if runes := []rune(line); len(runes) > MaxMemoTitleChars {
			line = string(runes[:MaxMemoTitleChars])
		}
		return line
	}
	return ""
}

// NewMemoID returns memo-<YYYY-MM-DD>-<slug>-<ULID>, the id and file name stem
// of a new memo. The date is the UTC date of createdAt and the slug is
// Slugify(title); a caller with an empty title passes Memo.EffectiveTitle, so
// the slug comes from the first body line.
//
// Unlike NewIdeaID it returns no error: crypto/rand.Read never fails on the
// supported Go versions (1.24+ crash the program instead), so a returned
// error is unreachable and is turned into a panic rather than an id with a
// broken suffix.
func NewMemoID(createdAt time.Time, title string) string {
	ulid, err := NewULID(createdAt)
	if err != nil {
		panic(fmt.Sprintf("domain: generate memo id: %v", err))
	}
	return NewRecordID(memoKind, createdAt, Slugify(title), ulid)
}
