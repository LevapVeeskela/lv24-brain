package takeawayfile

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	testID      = "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000"
	testAttempt = "attempt-2026-12-06-postgres-parallel-01jd0000000000000000000001"
	testSession = "ses-2026-12-06-claude-0123456789abcdef"
)

var testTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func testTakeaway() domain.Takeaway {
	return domain.Takeaway{
		ID: testID, ProjectID: "demo", Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling,
		Scope: domain.TakeawayScopeProject, Status: domain.TakeawayProposed,
		Trigger:        "Running the Postgres integration packages in parallel",
		Recommendation: "Run them with -p 1; the packages share one database",
		Confidence:     0.8, Seen: 1, Origin: domain.TakeawayOriginAgent,
		Session: "native-1", Harness: "claude", Model: "demo-model",
		Evidence: []domain.TakeawayEvidence{
			{Kind: domain.TakeawayEvidenceSession, ID: testSession},
			{Kind: domain.TakeawayEvidenceAttempt, ID: testAttempt},
		},
		ReinforcedBy: []string{"native-3", "native-2"},
		CreatedAt:    testTime, UpdatedAt: testTime.Add(time.Hour),
		Body: "Two packages raced on the shared test database.\n\nRunning them serially passed.",
	}
}

// The golden file pins the key order of spec S2 §4, the canonical list order,
// UTC whole-second times, LF line ends and one trailing newline.
func TestEncodeGolden(t *testing.T) {
	// Arrange
	takeaway := testTakeaway()
	takeaway.CreatedAt = testTime.Add(500 * time.Millisecond).In(time.FixedZone("x", 3*3600))
	want := `---
project_id: demo
kind: takeaway
schema_version: 1
id: tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000
polarity: negative
category: tooling
scope: project
status: proposed
trigger: Running the Postgres integration packages in parallel
recommendation: Run them with -p 1; the packages share one database
confidence: 0.8
fingerprint: ` + domain.TakeawayFingerprint(takeaway.Trigger, takeaway.Recommendation) + `
seen: 3
helpful:
    up: 0
    down: 0
origin: agent
session: native-1
harness: claude
model: demo-model
evidence:
    - kind: attempt
      id: attempt-2026-12-06-postgres-parallel-01jd0000000000000000000001
    - kind: session
      id: ses-2026-12-06-claude-0123456789abcdef
reinforced_by:
    - native-2
    - native-3
reviewed: false
created_at: 2026-12-06T10:00:00Z
updated_at: 2026-12-06T11:00:00Z
---

Two packages raced on the shared test database.

Running them serially passed.
`

	// Act
	raw, err := Encode(takeaway)

	// Assert
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("Encode =\n%s\nwant\n%s", raw, want)
	}
}

func TestEncodeIsDeterministicAndRoundTrips(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*domain.Takeaway)
	}{
		{"leading dash", func(t *domain.Takeaway) { t.Trigger = "- leading dash looks like a list item" }},
		{"colon space", func(t *domain.Takeaway) { t.Recommendation = "key: value, then another: value" }},
		{"hash", func(t *domain.Takeaway) { t.Trigger = "# looks like a comment line" }},
		{"quotes", func(t *domain.Takeaway) { t.Recommendation = `"double" and 'single' quotes stay` }},
		{"flow and anchors", func(t *domain.Takeaway) { t.Trigger = "{flow: map} [seq] &anchor *alias !tag" }},
		{"block indicators", func(t *domain.Takeaway) { t.Recommendation = "| literal > folded % directive `tick`" }},
		{"digits only", func(t *domain.Takeaway) { t.Trigger = "1234567890" }},
		{"float like", func(t *domain.Takeaway) { t.Recommendation = "1.5e10 0x1F 0o17 .inf" }},
		{"trailing colon", func(t *domain.Takeaway) { t.Trigger = "ends with a colon:" }},
		{"cyrillic", func(t *domain.Takeaway) {
			t.Recommendation = "Запускать тесты по одному пакету"
		}},
		{"model yes", func(t *domain.Takeaway) { t.Model = "yes" }},
		{"model no", func(t *domain.Takeaway) { t.Model = "no" }},
		{"model null", func(t *domain.Takeaway) { t.Model = "null" }},
		{"model tilde", func(t *domain.Takeaway) { t.Model = "~" }},
		{"model number", func(t *domain.Takeaway) { t.Model = "123" }},
		{"model float", func(t *domain.Takeaway) { t.Model = "1.0" }},
		{"model true", func(t *domain.Takeaway) { t.Model = "True" }},
		{"project numeric", func(t *domain.Takeaway) { t.ProjectID = "2026" }},
		{"body with front matter delimiter", func(t *domain.Takeaway) { t.Body = "first\n---\nsecond" }},
		{"empty body", func(t *domain.Takeaway) { t.Body = "" }},
		{"global scope", func(t *domain.Takeaway) { t.ProjectID, t.Scope = "", domain.TakeawayScopeGlobal }},
		{"accepted reviewed", func(t *domain.Takeaway) {
			t.Status, t.Reviewed, t.Trust = domain.TakeawayAccepted, true, domain.TrustVerified
		}},
		{"confidence one", func(t *domain.Takeaway) { t.Confidence = 1 }},
		{"confidence zero", func(t *domain.Takeaway) { t.Confidence = 0 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			tc.mutate(&takeaway)

			// Act
			first, err := Encode(takeaway)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			decoded, err := Decode(first)
			if err != nil {
				t.Fatalf("Decode: %v\n%s", err, first)
			}
			second, err := Encode(decoded)

			// Assert
			if err != nil {
				t.Fatalf("Encode decoded: %v", err)
			}
			if want := Canonical(takeaway); !reflect.DeepEqual(decoded, want) {
				t.Fatalf("Decode(Encode(t)) =\n%+v\nwant\n%+v", decoded, want)
			}
			if string(first) != string(second) {
				t.Fatalf("encoding is not stable:\n%s\n----\n%s", first, second)
			}
		})
	}
}

func TestDecodeAcceptsCRLFAndBOM(t *testing.T) {
	// Arrange
	raw, err := Encode(testTakeaway())
	if err != nil {
		t.Fatal(err)
	}
	crlf := byteOrderMark + strings.ReplaceAll(string(raw), "\n", "\r\n")

	// Act
	decoded, err := Decode([]byte(crlf))

	// Assert
	if err != nil {
		t.Fatalf("Decode CRLF: %v", err)
	}
	if want := Canonical(testTakeaway()); !reflect.DeepEqual(decoded, want) {
		t.Fatalf("CRLF decode =\n%+v\nwant\n%+v", decoded, want)
	}
	again, err := Encode(decoded)
	if err != nil || string(again) != string(raw) {
		t.Fatalf("re-encode of a CRLF file = %q, %v; want the LF bytes", again, err)
	}
}

func TestDecodeIgnoresUnknownKeys(t *testing.T) {
	// Arrange
	raw, err := Encode(testTakeaway())
	if err != nil {
		t.Fatal(err)
	}
	withExtra := strings.Replace(string(raw), "kind: takeaway\n", "kind: takeaway\nfuture_field: kept elsewhere\n", 1)

	// Act
	decoded, err := Decode([]byte(withExtra))

	// Assert
	if err != nil {
		t.Fatalf("Decode with an unknown key: %v", err)
	}
	again, _ := Encode(decoded)
	if strings.Contains(string(again), "future_field") {
		t.Fatalf("unknown key was written back:\n%s", again)
	}
}

// Read repair: an old file with a low seen or a stale fingerprint decodes
// into the corrected value instead of a problem.
func TestDecodeRepairsInMemory(t *testing.T) {
	// Arrange
	raw, err := Encode(testTakeaway())
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(string(raw), "seen: 3\n", "seen: 1\n", 1)
	stale = strings.Replace(stale, "fingerprint: "+domain.TakeawayFingerprint(testTakeaway().Trigger, testTakeaway().Recommendation),
		"fingerprint: simhash:0000000000000000", 1)

	// Act
	decoded, err := Decode([]byte(stale))

	// Assert
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if decoded.Seen != 3 {
		t.Fatalf("seen = %d, want the floor 3", decoded.Seen)
	}
	if decoded.Fingerprint != domain.TakeawayFingerprint(decoded.Trigger, decoded.Recommendation) {
		t.Fatalf("fingerprint = %q, want it recomputed", decoded.Fingerprint)
	}
}

func TestDecodeRefusals(t *testing.T) {
	raw, err := Encode(testTakeaway())
	if err != nil {
		t.Fatal(err)
	}
	valid := string(raw)
	cases := []struct {
		name   string
		input  string
		reason string
	}{
		{"wrong kind", strings.Replace(valid, "kind: takeaway", "kind: note", 1), `kind must be "takeaway"`},
		{"missing kind", strings.Replace(valid, "kind: takeaway\n", "", 1), `kind must be "takeaway"`},
		{"newer schema", strings.Replace(valid, "schema_version: 1", "schema_version: 2", 1), "requires a newer engine"},
		{"conflict markers", strings.Replace(valid, "seen: 3\n", "<<<<<<< ours\nseen: 3\n=======\nseen: 4\n>>>>>>> theirs\n", 1), "git conflict markers"},
		{"no front matter", "just text\n", "missing YAML frontmatter"},
		{"bad yaml type", strings.Replace(valid, "seen: 3", "seen: many", 1), "decode frontmatter"},
		{"unknown polarity", strings.Replace(valid, "polarity: negative", "polarity: neutral", 1), "takeaway.polarity"},
		{"no evidence", strings.Replace(strings.Replace(valid,
			"    - kind: attempt\n      id: "+testAttempt+"\n", "", 1),
			"    - kind: session\n      id: "+testSession+"\n", "", 1), "takeaway.evidence"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := Decode([]byte(tc.input))

			// Assert
			var formatErr *FormatError
			if !errors.As(err, &formatErr) {
				t.Fatalf("Decode err = %v, want a *FormatError", err)
			}
			if !strings.Contains(formatErr.Reason, tc.reason) {
				t.Fatalf("reason = %q, want it to mention %q", formatErr.Reason, tc.reason)
			}
		})
	}
}

func TestEncodeRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*domain.Takeaway)
		code   domain.TakeawayErrorCode
	}{
		{"invalid takeaway", func(t *domain.Takeaway) { t.Evidence = nil }, domain.TakeawayCodeMissingEvidence},
		{"ours marker in body", func(t *domain.Takeaway) { t.Body = "fine\n<<<<<<< not fine" }, domain.TakeawayCodeInvalidBody},
		{"theirs marker in body", func(t *domain.Takeaway) { t.Body = "fine\n>>>>>>> not fine" }, domain.TakeawayCodeInvalidBody},
		{"project id breaks front matter", func(t *domain.Takeaway) { t.ProjectID = "a\n---\nkind: x" }, domain.TakeawayCodeInvalidScope},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			tc.mutate(&takeaway)

			// Act
			_, err := Encode(takeaway)

			// Assert
			if code, ok := domain.TakeawayErrorCodeOf(err); !ok || code != tc.code {
				t.Fatalf("Encode err = %v, want code %s", err, tc.code)
			}
		})
	}
}

// A Markdown setext heading is underlined with =======; only the real git
// sequence (ours line, separator, theirs line) makes a file conflicted.
func TestSetextHeadingIsNotAConflict(t *testing.T) {
	// Arrange
	takeaway := testTakeaway()
	takeaway.Body = "Heading\n=======\n\nText under it.\n\n<<<<<<<no space is plain text"

	// Act
	raw, err := Encode(takeaway)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	got, err := Decode(raw)

	// Assert
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Body != Canonical(takeaway).Body {
		t.Fatalf("body = %q, want %q", got.Body, Canonical(takeaway).Body)
	}
	// An ours line and a theirs line without the separator is not the git
	// sequence: the file is refused for its broken YAML, not as conflicted.
	partial := strings.Replace(string(raw), "seen: 3\n", "seen: 3\n<<<<<<< a\n>>>>>>> b\n", 1)
	if _, err := Decode([]byte(partial)); err == nil || strings.Contains(err.Error(), "git conflict markers") {
		t.Fatalf("Decode(partial) err = %v, want a YAML error, not a conflict", err)
	}
}
