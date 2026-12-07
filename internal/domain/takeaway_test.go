package domain

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	testTakeawayID   = "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000"
	testAttemptID    = "attempt-2026-12-06-postgres-parallel-01jd0000000000000000000001"
	testDecisionID   = "decision-2026-12-06-serial-db-tests-01jd0000000000000000000002"
	testTrigger      = "Running the Postgres integration packages in parallel"
	testRecommend    = "Run them with -p 1; the packages share one database"
	testProducer     = "native-1"
	testReinforcerA  = "native-2"
	testReinforcerB  = "native-3"
	testSessionEvid  = "ses-2026-12-06-claude-" + testKeyA
	testCommitEvid   = "def5678"
	testTakeawayBody = "Two packages raced on the shared test database and failed. Running them serially passed."
)

var testTakeawayTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func testTakeaway() Takeaway {
	return NormalizeTakeaway(Takeaway{
		ID:             testTakeawayID,
		ProjectID:      "demo",
		Polarity:       TakeawayNegative,
		Category:       TakeawayTooling,
		Scope:          TakeawayScopeProject,
		Status:         TakeawayProposed,
		Trigger:        testTrigger,
		Recommendation: testRecommend,
		Confidence:     0.8,
		Seen:           1,
		Origin:         TakeawayOriginAgent,
		Session:        testProducer,
		Harness:        "claude",
		Model:          "demo-model",
		Evidence: []TakeawayEvidence{
			{Kind: TakeawayEvidenceAttempt, ID: testAttemptID},
			{Kind: TakeawayEvidenceSession, ID: testSessionEvid},
		},
		CreatedAt: testTakeawayTime,
		UpdatedAt: testTakeawayTime,
		Body:      testTakeawayBody,
	})
}

func testDraft() TakeawayDraft {
	return TakeawayDraft{
		ProjectID: "demo", Polarity: TakeawayNegative, Category: TakeawayTooling, Scope: TakeawayScopeProject,
		Trigger: "  " + testTrigger + " ", Recommendation: testRecommend, Confidence: 0.8,
		Origin: TakeawayOriginAgent, Session: testProducer, Harness: "claude",
		Evidence: []TakeawayEvidence{
			{Kind: TakeawayEvidenceSession, ID: testSessionEvid},
			{Kind: TakeawayEvidenceAttempt, ID: " " + testAttemptID},
			{Kind: TakeawayEvidenceAttempt, ID: testAttemptID},
		},
		Body: testTakeawayBody,
	}
}

func assertTakeawayCode(t *testing.T, err error, code TakeawayErrorCode, field string) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want code %s", code)
	}
	got, ok := TakeawayErrorCodeOf(err)
	if !ok || got != code {
		t.Fatalf("code = %q (%v), want %q; error %v", got, ok, code, err)
	}
	var validation *ValidationError
	if !errors.As(err, &validation) || !errors.Is(err, ErrValidation) {
		t.Fatalf("error %v must unwrap to *ValidationError and ErrValidation", err)
	}
	if field != "" && validation.Field != field {
		t.Fatalf("field = %q, want %q", validation.Field, field)
	}
}

func TestTakeawayValidate(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Takeaway)
		code   TakeawayErrorCode
		field  string
	}{
		{name: "valid project", mutate: func(*Takeaway) {}},
		{name: "valid global", mutate: func(k *Takeaway) { k.Scope, k.ProjectID = TakeawayScopeGlobal, "" }},
		{name: "valid harness", mutate: func(k *Takeaway) { k.Scope = TakeawayScopeHarness }},
		{name: "valid human without session", mutate: func(k *Takeaway) {
			k.Origin, k.Session, k.Harness, k.Model, k.Seen = TakeawayOriginHuman, "", "", "", 0
		}},
		{name: "valid worker", mutate: func(k *Takeaway) { k.Origin, k.Harness = TakeawayOriginWorker, "" }},
		{name: "text at limits", mutate: func(k *Takeaway) {
			k.Trigger, k.Recommendation = strings.Repeat("т", MinTakeawayTextRunes), strings.Repeat("ж", MaxTakeawayTextRunes)
			k.Body = strings.Repeat("б", MaxTakeawayBodyRunes)
			k.Fingerprint = TakeawayFingerprint(k.Trigger, k.Recommendation)
		}},
		{name: "evidence at cap", mutate: func(k *Takeaway) { k.Evidence = commitEvidence(MaxTakeawayEvidence) }},
		{name: "confidence bounds", mutate: func(k *Takeaway) { k.Confidence = 1 }},
		{name: "accepted auto", mutate: func(k *Takeaway) { k.Status, k.Trust = TakeawayAccepted, TrustInferred }},
		{name: "accepted by a person", mutate: func(k *Takeaway) { k.Status, k.Reviewed, k.Trust = TakeawayAccepted, true, TrustVerified }},
		{name: "rejected by a person", mutate: func(k *Takeaway) { k.Status, k.Reviewed = TakeawayRejected, true }},
		{name: "proposed but reviewed", mutate: func(k *Takeaway) { k.Reviewed = true }, code: TakeawayCodeInvalidReviewState, field: "takeaway.reviewed"},
		{name: "accepted without trust", mutate: func(k *Takeaway) { k.Status, k.Reviewed = TakeawayAccepted, true }, code: TakeawayCodeInvalidReviewState, field: "takeaway.trust"},
		{name: "harness scope with a non-slug harness", mutate: func(k *Takeaway) { k.Scope, k.Harness = TakeawayScopeHarness, "Claude Code" }, code: TakeawayCodeInvalidScope, field: "takeaway.harness"},
		{name: "untrimmed project", mutate: func(k *Takeaway) { k.ProjectID = " demo" }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "long project", mutate: func(k *Takeaway) { k.ProjectID = strings.Repeat("p", MaxTakeawayProjectIDBytes+1) }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "project with front-matter break", mutate: func(k *Takeaway) { k.ProjectID = "a\n---\nkind: x" }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "project with control char", mutate: func(k *Takeaway) { k.ProjectID = "de\x00mo" }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "project with line separator", mutate: func(k *Takeaway) { k.ProjectID = "de mo" }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "project at limit", mutate: func(k *Takeaway) { k.ProjectID = strings.Repeat("p", MaxTakeawayProjectIDBytes) }},
		{name: "commit of 41 characters", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: strings.Repeat("a", 41)}
		}},
		{name: "commit of 64 characters", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: strings.Repeat("b", 64)}
		}},
		{name: "commit of 65 characters", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: strings.Repeat("c", 65)}
		}, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.id"},
		{name: "body with newline and tab", mutate: func(k *Takeaway) { k.Body = "First line.\n\tSecond line." }},
		{name: "schema zero", mutate: func(k *Takeaway) { k.SchemaVersion = 0 }, code: TakeawayCodeInvalidSchemaVersion, field: "takeaway.schemaVersion"},
		{name: "bad id", mutate: func(k *Takeaway) { k.ID = "takeaway-1" }, code: TakeawayCodeInvalidID, field: "takeaway.id"},
		{name: "id of another kind", mutate: func(k *Takeaway) { k.ID = strings.Replace(k.ID, "tk-", "idea-", 1) }, code: TakeawayCodeInvalidID, field: "takeaway.id"},
		{name: "project scope without project", mutate: func(k *Takeaway) { k.ProjectID = "" }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "harness scope without harness", mutate: func(k *Takeaway) {
			k.Scope, k.Origin, k.Harness = TakeawayScopeHarness, TakeawayOriginHuman, ""
		}, code: TakeawayCodeInvalidScope, field: "takeaway.harness"},
		{name: "global with project", mutate: func(k *Takeaway) { k.Scope = TakeawayScopeGlobal }, code: TakeawayCodeInvalidScope, field: "takeaway.projectId"},
		{name: "unknown scope", mutate: func(k *Takeaway) { k.Scope = "team" }, code: TakeawayCodeInvalidScope, field: "takeaway.scope"},
		{name: "unknown polarity", mutate: func(k *Takeaway) { k.Polarity = "neutral" }, code: TakeawayCodeUnknownPolarity, field: "takeaway.polarity"},
		{name: "unknown category", mutate: func(k *Takeaway) { k.Category = "people" }, code: TakeawayCodeUnknownCategory, field: "takeaway.category"},
		{name: "unknown status", mutate: func(k *Takeaway) { k.Status = "pending" }, code: TakeawayCodeUnknownStatus, field: "takeaway.status"},
		{name: "unknown origin", mutate: func(k *Takeaway) { k.Origin = "connector" }, code: TakeawayCodeUnknownOrigin, field: "takeaway.origin"},
		{name: "unknown trust", mutate: func(k *Takeaway) { k.Trust = "high" }, code: TakeawayCodeInvalidTrust, field: "takeaway.trust"},
		{name: "short trigger", mutate: func(k *Takeaway) { k.Trigger = "1234567" }, code: TakeawayCodeInvalidTrigger, field: "takeaway.trigger"},
		{name: "long trigger", mutate: func(k *Takeaway) { k.Trigger = strings.Repeat("a", MaxTakeawayTextRunes+1) }, code: TakeawayCodeInvalidTrigger, field: "takeaway.trigger"},
		{name: "untrimmed trigger", mutate: func(k *Takeaway) { k.Trigger = " " + testTrigger }, code: TakeawayCodeInvalidTrigger, field: "takeaway.trigger"},
		{name: "multi-line recommendation", mutate: func(k *Takeaway) { k.Recommendation = "Run them\nserially" }, code: TakeawayCodeInvalidRecommend, field: "takeaway.recommendation"},
		{name: "long body", mutate: func(k *Takeaway) { k.Body = strings.Repeat("b", MaxTakeawayBodyRunes+1) }, code: TakeawayCodeInvalidBody, field: "takeaway.body"},
		{name: "nul body", mutate: func(k *Takeaway) { k.Body = "a\x00b" }, code: TakeawayCodeInvalidBody, field: "takeaway.body"},
		{name: "negative confidence", mutate: func(k *Takeaway) { k.Confidence = -0.1 }, code: TakeawayCodeInvalidConfidence, field: "takeaway.confidence"},
		{name: "confidence over one", mutate: func(k *Takeaway) { k.Confidence = 1.01 }, code: TakeawayCodeInvalidConfidence, field: "takeaway.confidence"},
		{name: "nan confidence", mutate: func(k *Takeaway) { k.Confidence = math.NaN() }, code: TakeawayCodeInvalidConfidence, field: "takeaway.confidence"},
		{name: "stale but well-formed fingerprint", mutate: func(k *Takeaway) { k.Trigger = "Running the Postgres packages in parallel" }},
		{name: "seen below the session floor", mutate: func(k *Takeaway) { k.Seen, k.ReinforcedBy = 1, []string{testReinforcerA} }},
		{name: "missing fingerprint", mutate: func(k *Takeaway) { k.Fingerprint = "" }, code: TakeawayCodeInvalidFingerprint, field: "takeaway.fingerprint"},
		{name: "malformed fingerprint", mutate: func(k *Takeaway) { k.Fingerprint = "simhash:XYZ" }, code: TakeawayCodeInvalidFingerprint, field: "takeaway.fingerprint"},
		{name: "negative seen", mutate: func(k *Takeaway) { k.Seen = -1 }, code: TakeawayCodeInvalidCounter, field: "takeaway.seen"},
		{name: "negative helpful down", mutate: func(k *Takeaway) { k.Helpful.Down = -1 }, code: TakeawayCodeInvalidCounter, field: "takeaway.helpful.down"},
		{name: "agent without session", mutate: func(k *Takeaway) { k.Session = "" }, code: TakeawayCodeInvalidAttribution, field: "takeaway.session"},
		{name: "agent without harness", mutate: func(k *Takeaway) { k.Harness = "" }, code: TakeawayCodeInvalidAttribution, field: "takeaway.harness"},
		{name: "worker without model", mutate: func(k *Takeaway) { k.Origin, k.Model = TakeawayOriginWorker, "" }, code: TakeawayCodeInvalidAttribution, field: "takeaway.model"},
		{name: "untrimmed session", mutate: func(k *Takeaway) { k.Session = " native-1" }, code: TakeawayCodeInvalidAttribution, field: "takeaway.session"},
		{name: "long harness", mutate: func(k *Takeaway) { k.Harness = strings.Repeat("h", 65) }, code: TakeawayCodeInvalidAttribution, field: "takeaway.harness"},
		{name: "control in model", mutate: func(k *Takeaway) { k.Model = "a\tb" }, code: TakeawayCodeInvalidAttribution, field: "takeaway.model"},
		{name: "no evidence", mutate: func(k *Takeaway) { k.Evidence = nil }, code: TakeawayCodeMissingEvidence, field: "takeaway.evidence"},
		{name: "evidence over cap", mutate: func(k *Takeaway) { k.Evidence = commitEvidence(MaxTakeawayEvidence + 1) }, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence"},
		{name: "duplicate evidence", mutate: func(k *Takeaway) { k.Evidence = append(k.Evidence, k.Evidence[0]) }, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence"},
		{name: "unknown evidence kind", mutate: func(k *Takeaway) { k.Evidence[0].Kind = "idea" }, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.kind"},
		{name: "attempt id of another kind", mutate: func(k *Takeaway) {
			k.Evidence[0] = TakeawayEvidence{Kind: TakeawayEvidenceAttempt, ID: testDecisionID}
		}, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.id"},
		{name: "bad session evidence", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceSession, ID: "ses_native"}
		}, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.id"},
		{name: "short commit", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: "abc"}
		}, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.id"},
		{name: "upper-case commit", mutate: func(k *Takeaway) {
			k.Evidence[1] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: "DEF5678"}
		}, code: TakeawayCodeInvalidEvidence, field: "takeaway.evidence.id"},
		{name: "producer in reinforced_by", mutate: func(k *Takeaway) { k.ReinforcedBy = []string{testProducer} }, code: TakeawayCodeInvalidReinforcedBy, field: "takeaway.reinforcedBy"},
		{name: "duplicate reinforcer", mutate: func(k *Takeaway) { k.ReinforcedBy = []string{testReinforcerA, testReinforcerA} }, code: TakeawayCodeInvalidReinforcedBy, field: "takeaway.reinforcedBy"},
		{name: "empty reinforcer", mutate: func(k *Takeaway) { k.ReinforcedBy = []string{""} }, code: TakeawayCodeInvalidReinforcedBy, field: "takeaway.reinforcedBy"},
		{name: "reinforced_by over cap", mutate: func(k *Takeaway) { k.ReinforcedBy = sessionList(MaxTakeawayReinforcedBy + 1) }, code: TakeawayCodeInvalidReinforcedBy, field: "takeaway.reinforcedBy"},
		{name: "missing created", mutate: func(k *Takeaway) { k.CreatedAt = time.Time{} }, code: TakeawayCodeInvalidTime, field: "takeaway.createdAt"},
		{name: "missing updated", mutate: func(k *Takeaway) { k.UpdatedAt = time.Time{} }, code: TakeawayCodeInvalidTime, field: "takeaway.updatedAt"},
		{name: "updated before created", mutate: func(k *Takeaway) { k.UpdatedAt = k.CreatedAt.Add(-time.Second) }, code: TakeawayCodeInvalidTime, field: "takeaway.updatedAt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			tc.mutate(&takeaway)

			// Act
			err := takeaway.Validate()

			// Assert
			if tc.code == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			assertTakeawayCode(t, err, tc.code, tc.field)
		})
	}
}

func commitEvidence(count int) []TakeawayEvidence {
	out := make([]TakeawayEvidence, count)
	for i := range out {
		out[i] = TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: fmt.Sprintf("%08x", i)}
	}
	return out
}

func sessionList(count int) []string {
	out := make([]string, count)
	for i := range out {
		out[i] = fmt.Sprintf("native-r%04d", i)
	}
	return out
}

func TestTakeawayEnumsValid(t *testing.T) {
	cases := []struct {
		name  string
		valid func() bool
		want  bool
	}{
		{"positive", TakeawayPositive.Valid, true},
		{"negative", TakeawayNegative.Valid, true},
		{"empty polarity", TakeawayPolarity("").Valid, false},
		{"verification", TakeawayVerification.Valid, true},
		{"environment", TakeawayEnvironment.Valid, true},
		{"empty category", TakeawayCategory("").Valid, false},
		{"global", TakeawayScopeGlobal.Valid, true},
		{"empty scope", TakeawayScope("").Valid, false},
		{"retired", TakeawayRetired.Valid, true},
		{"empty status", TakeawayStatus("").Valid, false},
		{"worker", TakeawayOriginWorker.Valid, true},
		{"connector origin", TakeawayOrigin("connector").Valid, false},
		{"commit", TakeawayEvidenceCommit.Valid, true},
		{"handoff", TakeawayEvidenceHandoff.Valid, true},
		{"memo evidence", TakeawayEvidenceKind("memo").Valid, false},
		{"takeaway evidence", TakeawayEvidenceKind("takeaway").Valid, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := tc.valid()

			// Assert
			if got != tc.want {
				t.Fatalf("Valid() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewTakeaway(t *testing.T) {
	// Arrange
	draft := testDraft()
	now := testTakeawayTime.In(time.FixedZone("plus3", 3*3600))

	// Act
	got, err := NewTakeaway(draft, now)

	// Assert
	if err != nil {
		t.Fatalf("NewTakeaway: %v", err)
	}
	if !IsTakeawayID(got.ID) || !strings.HasPrefix(got.ID, "tk-2026-12-06-run-them-with-p-1-the-packages-share-one-database-") {
		t.Fatalf("id = %q", got.ID)
	}
	wantEvidence := []TakeawayEvidence{
		{Kind: TakeawayEvidenceAttempt, ID: testAttemptID},
		{Kind: TakeawayEvidenceSession, ID: testSessionEvid},
	}
	if !reflect.DeepEqual(got.Evidence, wantEvidence) {
		t.Fatalf("evidence = %+v, want %+v", got.Evidence, wantEvidence)
	}
	if got.Status != TakeawayProposed || got.Seen != 1 || got.SchemaVersion != TakeawaySchemaVersion ||
		got.Trigger != testTrigger || got.Reviewed || got.Trust != "" {
		t.Fatalf("takeaway = %+v", got)
	}
	if got.Fingerprint != TakeawayFingerprint(testTrigger, testRecommend) {
		t.Fatalf("fingerprint = %q", got.Fingerprint)
	}
	if got.CreatedAt != testTakeawayTime || got.UpdatedAt != testTakeawayTime || got.CreatedAt.Location() != time.UTC {
		t.Fatalf("times = %v / %v, want %v UTC", got.CreatedAt, got.UpdatedAt, testTakeawayTime)
	}
}

func TestNewTakeawayRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*TakeawayDraft)
		now    time.Time
		code   TakeawayErrorCode
	}{
		{name: "no evidence", mutate: func(d *TakeawayDraft) { d.Evidence = nil }, now: testTakeawayTime, code: TakeawayCodeMissingEvidence},
		{name: "unknown polarity", mutate: func(d *TakeawayDraft) { d.Polarity = "mixed" }, now: testTakeawayTime, code: TakeawayCodeUnknownPolarity},
		{name: "too much evidence", mutate: func(d *TakeawayDraft) { d.Evidence = commitEvidence(MaxTakeawayEvidence + 1) }, now: testTakeawayTime, code: TakeawayCodeInvalidEvidence},
		{name: "no time", mutate: func(*TakeawayDraft) {}, code: TakeawayCodeInvalidTime},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			draft := testDraft()
			tc.mutate(&draft)

			// Act
			_, err := NewTakeaway(draft, tc.now)

			// Assert
			assertTakeawayCode(t, err, tc.code, "")
		})
	}
}

func TestNewTakeawayIDAndFileName(t *testing.T) {
	// Act
	id, err := NewTakeawayID(testTakeawayTime, "Run them with -p 1")

	// Assert
	if err != nil {
		t.Fatalf("NewTakeawayID: %v", err)
	}
	if !IsTakeawayID(id) || !strings.HasPrefix(id, "tk-2026-12-06-run-them-with-p-1-") {
		t.Fatalf("id = %q", id)
	}
	if TakeawayFileName(id) != id+".md" {
		t.Fatalf("file name = %q", TakeawayFileName(id))
	}
	for _, bad := range []string{"", "tk-2026-12-06-x", "tk-2026-13-06-x-01jd0000000000000000000000", "tk-2026-12-06-../-01jd0000000000000000000000"} {
		if IsTakeawayID(bad) {
			t.Fatalf("IsTakeawayID(%q) = true", bad)
		}
	}
}

func TestTakeawayErrorCodeOfOtherErrors(t *testing.T) {
	// Act
	_, ok := TakeawayErrorCodeOf(NewValidationError("x", "y"))

	// Assert
	if ok {
		t.Fatal("a plain validation error has no takeaway code")
	}
}

func TestTakeawayStatusTransitions(t *testing.T) {
	statuses := []TakeawayStatus{TakeawayProposed, TakeawayAccepted, TakeawayRejected, TakeawayRetired}
	allowed := map[[2]TakeawayStatus]bool{
		{TakeawayProposed, TakeawayAccepted}: true,
		{TakeawayProposed, TakeawayRejected}: true,
		{TakeawayAccepted, TakeawayRetired}:  true,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			t.Run(string(from)+"->"+string(to), func(t *testing.T) {
				// Act
				got := from.CanTransitionTo(to)

				// Assert
				if want := allowed[[2]TakeawayStatus{from, to}]; got != want {
					t.Fatalf("CanTransitionTo = %v, want %v", got, want)
				}
			})
		}
	}
}

func TestApplyTakeawayTransition(t *testing.T) {
	// Arrange
	proposed := testTakeaway()
	later := testTakeawayTime.Add(time.Hour)

	// Act
	accepted, acceptErr := ApplyTakeawayTransition(proposed, TakeawayAccepted, TakeawayReviewerHuman, later)
	backwards, backErr := ApplyTakeawayTransition(accepted, TakeawayRetired, TakeawayReviewerHuman, testTakeawayTime.Add(-time.Hour))
	reopened, reopenErr := ApplyTakeawayTransition(backwards, TakeawayProposed, TakeawayReviewerHuman, later)

	// Assert
	if acceptErr != nil || accepted.Status != TakeawayAccepted || !accepted.UpdatedAt.Equal(later) {
		t.Fatalf("accept = %+v, %v", accepted, acceptErr)
	}
	if backErr != nil || backwards.Status != TakeawayRetired || !backwards.UpdatedAt.Equal(later) {
		t.Fatalf("retire with an older clock must keep updatedAt: %v, %v", backwards.UpdatedAt, backErr)
	}
	assertTakeawayCode(t, reopenErr, TakeawayCodeInvalidTransition, "takeaway.status")
	if reopened.Status != TakeawayRetired {
		t.Fatalf("a refused transition changed the status to %q", reopened.Status)
	}
	if proposed.Status != TakeawayProposed {
		t.Fatal("the input was modified")
	}
}

// Measured fingerprint distances against testTrigger/testRecommend. The
// sketch is deterministic (FNV-64a words, Simhash64), so the exact values are
// asserted: a change to normalisation or hashing shows up here.
func TestTakeawayFingerprintDistances(t *testing.T) {
	cases := []struct {
		name           string
		trigger        string
		recommendation string
		distance       int
	}{
		{"case and punctuation", "running the postgres integration packages, in parallel!",
			"RUN them with -p 1 -- the packages share ONE database.", 0},
		{"whitespace and layout", "  Running   the Postgres\tintegration packages in parallel ",
			"Run them with -p 1;\n the packages share one database", 0},
		{"word order", "Running in parallel the Postgres integration packages",
			"the packages share one database; run them with -p 1", 0},
		{"one word added", testTrigger, "Always run them with -p 1; the packages share one database", 2},
		{"one word replaced", "Running the Postgres integration packages concurrently", testRecommend, 14},
		{"two words replaced", "Running the Postgres integration tests in parallel",
			"Run them with -p 1; the tests share one database", 16},
		{"same trigger other advice", testTrigger, "Give each package its own database schema instead", 21},
		{"different topic", "Editing a generated SVG diagram by hand",
			"Regenerate it from the Mermaid source with the diagram tool", 21},
		{"different topic two", "Staging a case-only rename of a docs file on Windows",
			"Use git -c core.ignorecase=false add -A so the new name is recorded", 24},
	}
	base := TakeawayFingerprint(testTrigger, testRecommend)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			distance, err := TakeawayFingerprintDistance(base, TakeawayFingerprint(tc.trigger, tc.recommendation))

			// Assert
			if err != nil {
				t.Fatalf("distance: %v", err)
			}
			if distance != tc.distance {
				t.Fatalf("distance = %d, want %d", distance, tc.distance)
			}
			reinforces := distance <= TakeawayReinforceDistance
			if want := tc.distance <= 3; reinforces != want {
				t.Fatalf("reinforces = %v at distance %d", reinforces, distance)
			}
		})
	}
}

func TestTakeawayFingerprintFormat(t *testing.T) {
	// Act
	first := TakeawayFingerprint(testTrigger, testRecommend)
	second := TakeawayFingerprint(testTrigger, testRecommend)
	sketch, err := ParseTakeawayFingerprint(first)

	// Assert
	if first != second || len(first) != len(TakeawayFingerprintPrefix)+16 || !strings.HasPrefix(first, "simhash:") {
		t.Fatalf("fingerprint = %q / %q", first, second)
	}
	if err != nil || sketch != Simhash64(TakeawayFingerprintText(testTrigger, testRecommend)) {
		t.Fatalf("parse = %x, %v", sketch, err)
	}
	if TakeawayReinforceDistance != 3 {
		t.Fatalf("reinforce distance = %d, want 3 (spec S2 §5)", TakeawayReinforceDistance)
	}
	for _, bad := range []string{"", "simhash:", "simhash:0123", "simhash:0123456789ABCDEF", "minhash:0123456789abcdef",
		"simhash:0123456789abcdeg", "simhash:0123456789abcdef0"} {
		if _, err := ParseTakeawayFingerprint(bad); err == nil {
			t.Fatalf("ParseTakeawayFingerprint(%q) accepted", bad)
		}
		if _, err := TakeawayFingerprintDistance(first, bad); err == nil {
			t.Fatalf("TakeawayFingerprintDistance with %q accepted", bad)
		}
	}
}

func TestReinforceTakeaway(t *testing.T) {
	later := testTakeawayTime.Add(48 * time.Hour)
	commit := TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: testCommitEvid}
	cases := []struct {
		name         string
		session      string
		evidence     []TakeawayEvidence
		wantCounted  bool
		wantSeen     int
		wantBy       []string
		wantEvidence int
		wantUpdated  time.Time
	}{
		{name: "new session", session: testReinforcerA, evidence: []TakeawayEvidence{commit},
			wantCounted: true, wantSeen: 3, wantBy: []string{testReinforcerA, testReinforcerB}, wantEvidence: 3, wantUpdated: later},
		{name: "already counted session adds evidence", session: testReinforcerB, evidence: []TakeawayEvidence{commit},
			wantSeen: 2, wantBy: []string{testReinforcerB}, wantEvidence: 3, wantUpdated: later},
		{name: "first producer again changes nothing", session: testProducer,
			wantSeen: 2, wantBy: []string{testReinforcerB}, wantEvidence: 2, wantUpdated: testTakeawayTime},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			takeaway.Seen, takeaway.ReinforcedBy = 2, []string{testReinforcerB}
			before := testTakeaway()
			before.Seen, before.ReinforcedBy = 2, []string{testReinforcerB}

			// Act
			got, counted, err := ReinforceTakeaway(takeaway, tc.session, tc.evidence, later)

			// Assert
			if err != nil {
				t.Fatalf("ReinforceTakeaway: %v", err)
			}
			if counted != tc.wantCounted || got.Seen != tc.wantSeen || !reflect.DeepEqual(got.ReinforcedBy, tc.wantBy) ||
				len(got.Evidence) != tc.wantEvidence || !got.UpdatedAt.Equal(tc.wantUpdated) {
				t.Fatalf("got counted=%v seen=%d by=%v evidence=%d updated=%v", counted, got.Seen,
					got.ReinforcedBy, len(got.Evidence), got.UpdatedAt)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("result does not validate: %v", err)
			}
			if !reflect.DeepEqual(takeaway, before) {
				t.Fatal("the input was modified")
			}
		})
	}
}

func TestReinforceTakeawayRefusalsAndCaps(t *testing.T) {
	t.Run("missing session", func(t *testing.T) {
		// Act
		_, _, err := ReinforceTakeaway(testTakeaway(), "", nil, testTakeawayTime)

		// Assert
		assertTakeawayCode(t, err, TakeawayCodeInvalidAttribution, "takeaway.session")
	})
	t.Run("bad evidence", func(t *testing.T) {
		// Act
		_, _, err := ReinforceTakeaway(testTakeaway(), testReinforcerA,
			[]TakeawayEvidence{{Kind: TakeawayEvidenceCommit, ID: "xyz"}}, testTakeawayTime)

		// Assert
		assertTakeawayCode(t, err, TakeawayCodeInvalidEvidence, "takeaway.evidence.id")
	})
	t.Run("full lists stay bounded", func(t *testing.T) {
		// Arrange
		takeaway := testTakeaway()
		takeaway.Evidence = commitEvidence(MaxTakeawayEvidence)
		takeaway.ReinforcedBy = sessionList(MaxTakeawayReinforcedBy)
		takeaway.Seen = MaxTakeawayReinforcedBy + 1
		before := takeaway

		// Act
		got, counted, err := ReinforceTakeaway(takeaway, "native-zz",
			[]TakeawayEvidence{{Kind: TakeawayEvidenceNote, ID: "note-extra"}}, testTakeawayTime.Add(time.Hour))

		// Assert: the unlisted session is not counted, the new evidence is
		// dropped, the existing entries are kept and updatedAt does not move.
		if err != nil || counted || got.Seen != MaxTakeawayReinforcedBy+1 {
			t.Fatalf("counted=%v seen=%d err=%v", counted, got.Seen, err)
		}
		if !reflect.DeepEqual(got.ReinforcedBy, before.ReinforcedBy) || !reflect.DeepEqual(got.Evidence, before.Evidence) ||
			!got.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("lists or time changed: %d / %d, updated %v", len(got.ReinforcedBy), len(got.Evidence), got.UpdatedAt)
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("result does not validate: %v", err)
		}
	})
}

func TestMergeTakeaways(t *testing.T) {
	// Arrange: two clones reinforce the same takeaway (spec S2 §10 item 7);
	// theirs is later and also got feedback and a body edit.
	ours, _, err := ReinforceTakeaway(testTakeaway(), testReinforcerA,
		[]TakeawayEvidence{{Kind: TakeawayEvidenceCommit, ID: testCommitEvid}}, testTakeawayTime.Add(time.Hour))
	if err != nil {
		t.Fatalf("reinforce ours: %v", err)
	}
	ours.Helpful = TakeawayHelpful{Up: 3, Down: 0}
	theirs, _, err := ReinforceTakeaway(testTakeaway(), testReinforcerB,
		[]TakeawayEvidence{{Kind: TakeawayEvidenceDecision, ID: testDecisionID}}, testTakeawayTime.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("reinforce theirs: %v", err)
	}
	theirs.Helpful = TakeawayHelpful{Up: 1, Down: 2}
	theirs.Body = "Edited body."

	// Act
	forward, forwardErr := MergeTakeaways(ours, theirs)
	backward, backwardErr := MergeTakeaways(theirs, ours)

	// Assert
	if forwardErr != nil || backwardErr != nil {
		t.Fatalf("merge: %v / %v", forwardErr, backwardErr)
	}
	if !reflect.DeepEqual(forward.Merged, backward.Merged) {
		t.Fatalf("merge is not commutative:\n%+v\n%+v", forward.Merged, backward.Merged)
	}
	merged := forward.Merged
	// Each clone counted two sessions; together they name three.
	if !reflect.DeepEqual(merged.ReinforcedBy, []string{testReinforcerA, testReinforcerB}) || merged.Seen != 3 {
		t.Fatalf("reinforced_by = %v, seen = %d", merged.ReinforcedBy, merged.Seen)
	}
	if len(merged.Evidence) != 4 || merged.Helpful != (TakeawayHelpful{Up: 3, Down: 2}) {
		t.Fatalf("evidence = %v, helpful = %+v", merged.Evidence, merged.Helpful)
	}
	if merged.Body != "Edited body." || !merged.UpdatedAt.Equal(testTakeawayTime.Add(2*time.Hour)) ||
		!merged.CreatedAt.Equal(testTakeawayTime) {
		t.Fatalf("scalars: body %q updated %v created %v", merged.Body, merged.UpdatedAt, merged.CreatedAt)
	}
	if forward.Divergence != nil || backward.Divergence != nil {
		t.Fatal("equal statuses must not diverge")
	}
	if err := merged.Validate(); err != nil {
		t.Fatalf("merged does not validate: %v", err)
	}
}

func TestMergeTakeawaysStatusDivergence(t *testing.T) {
	// Arrange
	ours, _ := ApplyTakeawayTransition(testTakeaway(), TakeawayAccepted, TakeawayReviewerHuman, testTakeawayTime.Add(time.Hour))
	theirs, _ := ApplyTakeawayTransition(testTakeaway(), TakeawayRejected, TakeawayReviewerHuman, testTakeawayTime.Add(time.Hour))

	// Act
	forward, _ := MergeTakeaways(ours, theirs)
	backward, _ := MergeTakeaways(theirs, ours)

	// Assert
	want := &TakeawayStatusDivergence{Ours: TakeawayAccepted, Theirs: TakeawayRejected}
	if !reflect.DeepEqual(forward.Divergence, want) {
		t.Fatalf("divergence = %+v, want %+v", forward.Divergence, want)
	}
	if backward.Divergence == nil || backward.Divergence.Ours != TakeawayRejected {
		t.Fatalf("backward divergence = %+v", backward.Divergence)
	}
	if !reflect.DeepEqual(forward.Merged, backward.Merged) {
		t.Fatal("a tie of updatedAt must pick the same side in both orders")
	}
}

func TestMergeTakeawaysKeepsBothProducers(t *testing.T) {
	// Arrange: the same id written with two different first producers.
	ours := testTakeaway()
	theirs := testTakeaway()
	theirs.Session = testReinforcerB
	theirs.UpdatedAt = theirs.UpdatedAt.Add(time.Minute)

	// Act
	result, err := MergeTakeaways(ours, theirs)

	// Assert
	if err != nil || result.Merged.Session != testReinforcerB ||
		!reflect.DeepEqual(result.Merged.ReinforcedBy, []string{testProducer}) {
		t.Fatalf("merged session %q reinforced_by %v, err %v", result.Merged.Session, result.Merged.ReinforcedBy, err)
	}
}

func TestMergeTakeawaysRefusesDifferentIDs(t *testing.T) {
	// Arrange
	other := testTakeaway()
	other.ID = "tk-2026-12-06-other-01jd0000000000000000000009"

	// Act
	_, err := MergeTakeaways(testTakeaway(), other)

	// Assert
	assertTakeawayCode(t, err, TakeawayCodeInvalidID, "takeaway.id")
}

func TestTakeawayAutoAcceptReady(t *testing.T) {
	day := func(d, hour int) time.Time { return time.Date(2026, 12, d, hour, 0, 0, 0, time.UTC) }
	cases := []struct {
		name      string
		sightings []TakeawaySighting
		required  int
		want      bool
	}{
		{name: "never when zero", sightings: []TakeawaySighting{{"a", day(1, 9)}, {"b", day(5, 9)}}, required: 0},
		{name: "three sessions over two days", sightings: []TakeawaySighting{{"a", day(1, 9)}, {"b", day(2, 9)}, {"c", day(3, 9)}}, required: 3, want: true},
		{name: "two calendar days apart across midnight", sightings: []TakeawaySighting{{"a", day(1, 23)}, {"b", day(3, 0)}}, required: 2, want: true},
		{name: "only one day apart", sightings: []TakeawaySighting{{"a", day(1, 0)}, {"b", day(2, 23)}}, required: 2},
		{name: "same day burst", sightings: []TakeawaySighting{{"a", day(1, 8)}, {"b", day(1, 9)}, {"c", day(1, 10)}}, required: 3},
		{name: "repeated session counts once", sightings: []TakeawaySighting{{"a", day(1, 9)}, {"a", day(4, 9)}, {"b", day(4, 9)}}, required: 3},
		{name: "repeated session uses its earliest time", sightings: []TakeawaySighting{{"a", day(4, 9)}, {"a", day(1, 9)}, {"b", day(3, 9)}}, required: 2, want: true},
		{name: "empty session and zero time ignored", sightings: []TakeawaySighting{{"", day(1, 9)}, {"a", time.Time{}}, {"b", day(4, 9)}}, required: 1},
		{name: "local zones use the utc date", sightings: []TakeawaySighting{
			{"a", time.Date(2026, 12, 2, 1, 0, 0, 0, time.FixedZone("plus3", 3*3600))}, {"b", day(3, 9)}}, required: 2, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := TakeawayAutoAcceptReady(tc.sightings, tc.required)

			// Assert
			if got != tc.want {
				t.Fatalf("TakeawayAutoAcceptReady = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTakeawayFingerprintStale(t *testing.T) {
	cases := []struct {
		name      string
		mutate    func(*Takeaway)
		wantStale bool
	}{
		{name: "fresh", mutate: func(*Takeaway) {}},
		{name: "older sketch of the same text", mutate: func(k *Takeaway) { k.Fingerprint = "simhash:0000000000000000" }, wantStale: true},
		{name: "text edited without refresh", mutate: func(k *Takeaway) { k.Recommendation = "Run every package with -p 1" }, wantStale: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			tc.mutate(&takeaway)

			// Act
			stale := TakeawayFingerprintStale(takeaway)
			validateErr := takeaway.Validate()
			refreshed := NormalizeTakeaway(takeaway)

			// Assert
			if stale != tc.wantStale {
				t.Fatalf("stale = %v, want %v", stale, tc.wantStale)
			}
			if validateErr != nil {
				t.Fatalf("a well-formed stale fingerprint must validate: %v", validateErr)
			}
			if TakeawayFingerprintStale(refreshed) {
				t.Fatal("NormalizeTakeaway must refresh the fingerprint")
			}
		})
	}
}

func TestTakeawaySeenFloor(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Takeaway)
		wantSeen int
	}{
		{name: "producer only", mutate: func(k *Takeaway) { k.Seen = 0 }, wantSeen: 1},
		{name: "producer and two reinforcers", mutate: func(k *Takeaway) {
			k.Seen, k.ReinforcedBy = 1, []string{testReinforcerA, testReinforcerB}
		}, wantSeen: 3},
		{name: "duplicates and producer are not counted twice", mutate: func(k *Takeaway) {
			k.Seen, k.ReinforcedBy = 0, []string{testReinforcerA, testReinforcerA, testProducer}
		}, wantSeen: 2},
		{name: "higher seen is kept", mutate: func(k *Takeaway) { k.Seen, k.ReinforcedBy = 7, []string{testReinforcerA} }, wantSeen: 7},
		{name: "human without session", mutate: func(k *Takeaway) {
			k.Origin, k.Session, k.Harness, k.Seen, k.ReinforcedBy = TakeawayOriginHuman, "", "", 0, []string{testReinforcerA}
		}, wantSeen: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: an old file read as stored, before normalisation.
			takeaway := testTakeaway()
			tc.mutate(&takeaway)

			// Act
			got := NormalizeTakeaway(takeaway)

			// Assert
			if got.Seen != tc.wantSeen {
				t.Fatalf("seen = %d, want %d", got.Seen, tc.wantSeen)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("normalised takeaway does not validate: %v", err)
			}
		})
	}
}

func TestMergeTakeawaysSeenFloorAndFingerprint(t *testing.T) {
	// Arrange: both sides under-count (old files), the later side edited its
	// recommendation without refreshing the fingerprint, and the union of
	// sessions exceeds the reinforced_by cap.
	ours := testTakeaway()
	ours.Seen, ours.ReinforcedBy = 1, sessionList(MaxTakeawayReinforcedBy)
	theirs := testTakeaway()
	theirs.Seen, theirs.ReinforcedBy = 2, []string{"native-zz-1", "native-zz-2"}
	theirs.Recommendation = "Run every Postgres package with -p 1"
	theirs.UpdatedAt = theirs.UpdatedAt.Add(time.Hour)

	// Act
	forward, forwardErr := MergeTakeaways(ours, theirs)
	backward, backwardErr := MergeTakeaways(theirs, ours)

	// Assert
	if forwardErr != nil || backwardErr != nil {
		t.Fatalf("merge: %v / %v", forwardErr, backwardErr)
	}
	if !reflect.DeepEqual(forward.Merged, backward.Merged) {
		t.Fatal("merge is not commutative")
	}
	merged := forward.Merged
	if want := 1 + MaxTakeawayReinforcedBy + 2; merged.Seen != want {
		t.Fatalf("seen = %d, want %d (counted before the cap)", merged.Seen, want)
	}
	if len(merged.ReinforcedBy) != MaxTakeawayReinforcedBy {
		t.Fatalf("reinforced_by = %d entries, want the cap %d", len(merged.ReinforcedBy), MaxTakeawayReinforcedBy)
	}
	if merged.Recommendation != theirs.Recommendation || TakeawayFingerprintStale(merged) {
		t.Fatalf("merged text %q with fingerprint %q", merged.Recommendation, merged.Fingerprint)
	}
	if err := merged.Validate(); err != nil {
		t.Fatalf("merged does not validate: %v", err)
	}
}

// TestTakeawayEnumeratorsMatchValid keeps the enumerators and Valid in step:
// every listed value is valid, values are unique, unknown values are not
// valid, and each call returns a fresh slice the caller may change.
func TestTakeawayEnumeratorsMatchValid(t *testing.T) {
	checkEnumerator(t, "polarity", TakeawayPolarities, func(v TakeawayPolarity) bool { return v.Valid() }, 2)
	checkEnumerator(t, "category", TakeawayCategories, func(v TakeawayCategory) bool { return v.Valid() }, 6)
	checkEnumerator(t, "scope", TakeawayScopes, func(v TakeawayScope) bool { return v.Valid() }, 3)
	checkEnumerator(t, "evidence kind", TakeawayEvidenceKinds, func(v TakeawayEvidenceKind) bool { return v.Valid() }, 6)
}

func checkEnumerator[T ~string](t *testing.T, name string, list func() []T, valid func(T) bool, want int) {
	t.Helper()
	values := list()
	if len(values) != want {
		t.Fatalf("%s: %d values, want %d", name, len(values), want)
	}
	seen := map[T]bool{}
	for _, value := range values {
		if !valid(value) || seen[value] {
			t.Fatalf("%s: %q is invalid or listed twice", name, value)
		}
		seen[value] = true
	}
	if valid("") || valid("unknown") {
		t.Fatalf("%s: an unknown value is valid", name)
	}
	values[0] = "changed"
	if list()[0] == "changed" {
		t.Fatalf("%s: the enumerator returned shared storage", name)
	}
}
