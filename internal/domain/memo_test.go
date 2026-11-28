package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func testMemo() Memo {
	created := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	return Memo{
		ID:        "memo-2026-11-28-pricing-thoughts-01jcs6abcdefghjkmnpqrstvwx",
		ProjectID: "lv24-brain",
		Title:     "Pricing thoughts",
		Body:      "Tiered pricing per seat.",
		Author:    MemoAuthorHuman,
		Source:    MemoSourceDesktop,
		CreatedAt: created,
		UpdatedAt: created,
		UpdatedBy: MemoAuthorHuman,
	}
}

func TestMemoValidate(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Memo)
		field  string
	}{
		{name: "valid", mutate: func(*Memo) {}},
		{name: "title only", mutate: func(m *Memo) { m.Body = "" }},
		{name: "body only", mutate: func(m *Memo) { m.Title = "" }},
		{name: "body at limit", mutate: func(m *Memo) { m.Body = strings.Repeat("a", MaxMemoBodyBytes) }},
		{name: "title at limit", mutate: func(m *Memo) { m.Title = strings.Repeat("я", MaxMemoTitleChars) }},
		{name: "agent with harness", mutate: func(m *Memo) { m.Author = MemoAuthorAgent; m.Harness = "opencode" }},
		{name: "links", mutate: func(m *Memo) {
			m.Links = MemoLinks{
				Idea:   "idea-2026-11-28-dark-theme-01jcs6abcdefghjkmnpqrstvwx",
				Record: "decision-2026-11-28-pricing-01jcs6abcdefghjkmnpqrstvwx",
			}
		}},
		{name: "empty body and title", mutate: func(m *Memo) { m.Title = ""; m.Body = "" }, field: "memo.body"},
		{name: "blank body and title", mutate: func(m *Memo) { m.Title = "  "; m.Body = "\n\t" }, field: "memo.body"},
		{name: "body over limit", mutate: func(m *Memo) { m.Body = strings.Repeat("a", MaxMemoBodyBytes+1) }, field: "memo.body"},
		{name: "title over limit", mutate: func(m *Memo) { m.Title = strings.Repeat("я", MaxMemoTitleChars+1) }, field: "memo.title"},
		{name: "title control char", mutate: func(m *Memo) { m.Title = "a\nb" }, field: "memo.title"},
		{name: "body NUL", mutate: func(m *Memo) { m.Body = "a\x00b" }, field: "memo.body"},
		{name: "missing author", mutate: func(m *Memo) { m.Author = "" }, field: "memo.author"},
		{name: "unknown author", mutate: func(m *Memo) { m.Author = "robot" }, field: "memo.author"},
		{name: "unknown updated_by", mutate: func(m *Memo) { m.UpdatedBy = "robot" }, field: "memo.updatedBy"},
		{name: "unknown source", mutate: func(m *Memo) { m.Source = "email" }, field: "memo.source"},
		{name: "missing source", mutate: func(m *Memo) { m.Source = "" }, field: "memo.source"},
		{name: "missing project", mutate: func(m *Memo) { m.ProjectID = "" }, field: "memo.projectId"},
		{name: "harness on human", mutate: func(m *Memo) { m.Harness = "opencode" }, field: "memo.harness"},
		{name: "bad idea link", mutate: func(m *Memo) { m.Links.Idea = "decision-x" }, field: "memo.links.idea"},
		{name: "bad record link", mutate: func(m *Memo) { m.Links.Record = "../etc/passwd" }, field: "memo.links.record"},
		{name: "bad id", mutate: func(m *Memo) { m.ID = "idea-2026-11-28-x-01jcs6abcdefghjkmnpqrstvwx" }, field: "memo.id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			memo := testMemo()
			tc.mutate(&memo)

			// Act
			err := memo.Validate()

			// Assert
			if tc.field == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var validation *ValidationError
			if !errors.As(err, &validation) || validation.Field != tc.field {
				t.Fatalf("Validate() = %v, want a validation error on %s", err, tc.field)
			}
		})
	}
}

func TestMemoAuthorAndSourceConstants(t *testing.T) {
	if MemoAuthorHuman != "human" || MemoAuthorAgent != "agent" {
		t.Fatalf("author constants = %q, %q", MemoAuthorHuman, MemoAuthorAgent)
	}
	sources := []MemoSource{MemoSourceDesktop, MemoSourceCLI, MemoSourceMCP, MemoSourceAPI}
	want := []string{"desktop", "cli", "mcp", "api"}
	for i, source := range sources {
		if string(source) != want[i] || !source.Valid() {
			t.Fatalf("source %d = %q, want valid %q", i, source, want[i])
		}
	}
	if MaxMemoBodyBytes != 65536 || MaxMemoTitleChars != 200 {
		t.Fatalf("limits = %d, %d", MaxMemoBodyBytes, MaxMemoTitleChars)
	}
}

func TestNewMemoID(t *testing.T) {
	// Arrange
	at := time.Date(2026, 11, 28, 23, 30, 0, 0, time.FixedZone("MSK", 3*60*60))

	// Act
	id := NewMemoID(at, "Pricing thoughts")
	other := NewMemoID(at, "Pricing thoughts")

	// Assert
	if !IsRecordID("memo", id) {
		t.Fatalf("NewMemoID = %q, not a memo record id", id)
	}
	if !strings.HasPrefix(id, "memo-2026-11-28-pricing-thoughts-") {
		t.Fatalf("NewMemoID = %q, want the UTC date and the title slug", id)
	}
	if id == other {
		t.Fatalf("two ids are equal: %q", id)
	}
}

func TestMemoEffectiveTitle(t *testing.T) {
	cases := []struct{ title, body, want string }{
		{title: "  Pricing  ", body: "x", want: "Pricing"},
		{title: "", body: "\n\n# Цены на тарифы\nsecond line", want: "Цены на тарифы"},
		{title: "", body: "", want: ""},
	}
	for _, tc := range cases {
		memo := Memo{Title: tc.title, Body: tc.body}
		if got := memo.EffectiveTitle(); got != tc.want {
			t.Fatalf("EffectiveTitle(%q, %q) = %q, want %q", tc.title, tc.body, got, tc.want)
		}
	}
	long := Memo{Body: strings.Repeat("я", MaxMemoTitleChars+50)}
	if got := []rune(long.EffectiveTitle()); len(got) != MaxMemoTitleChars {
		t.Fatalf("EffectiveTitle length = %d, want %d", len(got), MaxMemoTitleChars)
	}
	slugged := NewMemoID(time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC), Memo{Body: "Цены на тарифы\nmore"}.EffectiveTitle())
	if !strings.HasPrefix(slugged, "memo-2026-11-28-tseny-na-tarify-") {
		t.Fatalf("id from first body line = %q", slugged)
	}
}
