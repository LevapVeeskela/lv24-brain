package memmap

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseTimeForms(t *testing.T) {
	want := time.Date(2026, 11, 2, 18, 30, 0, 0, time.UTC)
	cases := map[string]time.Time{
		`"2026-11-02T18:30:00Z"`:          want,
		`"2026-11-02T10:30:00-08:00"`:     want,
		`"2026-11-02T18:30:00"`:           want,
		`"2026-11-02T18:30:00.5"`:         want.Add(500 * time.Millisecond),
		` 1793644200 `:                    want,
		`1793644200000`:                   want,
		`1793644200.9`:                    want,
		`null`:                            {},
		`""`:                              {},
		`"yesterday"`:                     {},
		`"2026-11-02"`:                    {},
		`0`:                               {},
		`-5`:                              {},
		`1e16`:                            {},
		`true`:                            {},
		`{"at":"2026-11-02T18:30:00Z"}`:   {},
		`["2026-11-02T18:30:00Z"]`:        {},
		`"2026-11-02T18:30:00Z" trailing`: {},
		`"2026-11-02T18:30:00+25:00"`:     {},
		`"2026-11-02 18:30:00"`:           {},
		`"2026-11-02T18:30:00Z\u0000"`:    {},
		``:                                {},
	}
	for raw, expect := range cases {
		if got := ParseTime(json.RawMessage(raw)); !got.Equal(expect) {
			t.Errorf("ParseTime(%s) = %v, want %v", raw, got, expect)
		}
	}
}

func TestScalarAndStringValues(t *testing.T) {
	scalars := map[string]struct {
		value string
		ok    bool
	}{
		`"abc"`:         {"abc", true},
		`42`:            {"42", true},
		`-7`:            {"-7", true},
		`1.50`:          {"1.50", true},
		`1e3`:           {"1e3", true},
		`true`:          {"", false},
		`null`:          {"", false},
		`{"a":1}`:       {"", false},
		`["a"]`:         {"", false},
		`"é"`:           {"é", true},
		`--1`:           {"", false},
		`"unterminated`: {"", false},
	}
	for raw, expect := range scalars {
		value, ok := scalarValue(json.RawMessage(raw))
		if value != expect.value || ok != expect.ok {
			t.Errorf("scalarValue(%s) = %q, %v", raw, value, ok)
		}
	}
	if _, ok := stringValue(json.RawMessage(`42`)); ok {
		t.Error("stringValue accepted a number")
	}
	if got := StringList(json.RawMessage(`["a", 1, true, {"b":2}, "c", null]`)); !slices.Equal(got, []string{"a", "c"}) {
		t.Errorf("StringList = %v", got)
	}
	if got := StringList(json.RawMessage(`"single"`)); !slices.Equal(got, []string{"single"}) {
		t.Errorf("StringList single = %v", got)
	}
	if got := StringList(json.RawMessage(`{"a":"b"}`)); got != nil {
		t.Errorf("StringList object = %v", got)
	}
}

func TestMapTextTypesAndEncoding(t *testing.T) {
	mapping := PayloadMapping{Text: "data", Created: "created_at", LabelKeys: []LabelKey{{Key: "user_id", Prefix: "user:"}}}
	for raw, want := range map[string]Outcome{
		`"Likes tea."`: OutcomeItem,
		`42`:           OutcomeMissingText,
		`true`:         OutcomeMissingText,
		`{"text":"x"}`: OutcomeMissingText,
		`["x"]`:        OutcomeMissingText,
		`"   "`:        OutcomeMissingText,
		`"a\u0000b"`:   OutcomeBadEncoding,
	} {
		_, outcome := mapping.Map(map[string]json.RawMessage{"data": json.RawMessage(raw)})
		if outcome != want {
			t.Errorf("Map(data=%s) = %v, want %v", raw, outcome, want)
		}
	}
	// Invalid UTF-8 inside a JSON string is replaced by the decoder, never
	// passed through as invalid bytes.
	fields, outcome := mapping.Map(map[string]json.RawMessage{"data": json.RawMessage("\"ok \xff\"")})
	if outcome != OutcomeItem || !strings.Contains(fields.Text, "�") {
		t.Errorf("invalid UTF-8: %q, %v", fields.Text, outcome)
	}
	long := `"` + strings.Repeat("a", MaxTextBytes+1) + `"`
	if _, outcome := mapping.Map(map[string]json.RawMessage{"data": json.RawMessage(long)}); outcome != OutcomeTooLong {
		t.Errorf("long text = %v", outcome)
	}
	fields, _ = mapping.Map(map[string]json.RawMessage{"data": json.RawMessage(`"x"`), "user_id": json.RawMessage(`7`), "created_at": json.RawMessage(`{"nested":1}`)})
	if !slices.Equal(fields.Labels, []string{"user:7"}) || !fields.CreatedAt.IsZero() {
		t.Errorf("fields = %+v", fields)
	}
}

func TestExternalIDRules(t *testing.T) {
	if id, ok := ExternalID("qdrant", "memories", "ns:topic/item 7"); !ok || id != "qdrant:memories:ns:topic/item 7" {
		t.Fatalf("ExternalID = %q, %v", id, ok)
	}
	for _, bad := range []string{"", " a", "a ", "\ta", "a\n", "a\x00b", "a\x1bb", strings.Repeat("x", 1100)} {
		if _, ok := ExternalID("qdrant", "memories", bad); ok {
			t.Errorf("ExternalID accepted %q", bad)
		}
	}
	if foreign, ok := ForeignID("qdrant", "memories", "qdrant:memories:a:b"); !ok || foreign != "a:b" {
		t.Fatalf("ForeignID = %q, %v", foreign, ok)
	}
	for _, bad := range []string{"qdrant:other:a", "pgvector:memories:a", "qdrant:memories:", "qdrant:memories: a"} {
		if _, ok := ForeignID("qdrant", "memories", bad); ok {
			t.Errorf("ForeignID accepted %q", bad)
		}
	}
}

func TestValidateKey(t *testing.T) {
	for _, bad := range []string{"", " a", "a\nb", strings.Repeat("k", MaxKeyBytes+1), "\xff"} {
		if ValidateKey("x", bad) == nil {
			t.Errorf("ValidateKey accepted %q", bad)
		}
	}
	if ValidateKey("x", "user_id") != nil {
		t.Error("ValidateKey refused user_id")
	}
}
