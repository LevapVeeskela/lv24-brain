package domain

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// forbiddenLineRunes are the code points the review named: controls, line and
// paragraph separators, bidi controls, zero-width characters, BOM and soft
// hyphen.
var forbiddenLineRunes = []rune{
	0x0000, '\t', '\n', '\r', 0x0085, 0x2028, 0x2029,
	0x202A, 0x202B, 0x202C, 0x202D, 0x202E,
	0x2066, 0x2067, 0x2068, 0x2069,
	0x200B, 0x200C, 0x200D, 0xFEFF, 0x00AD,
}

func TestTakeawayLineRefusesHiddenAndBreakingRunes(t *testing.T) {
	for _, r := range forbiddenLineRunes {
		t.Run(fmt.Sprintf("U+%04X", r), func(t *testing.T) {
			// Arrange
			withTrigger := testTakeaway()
			withTrigger.Trigger = "Running the" + string(r) + "Postgres packages"
			withRecommendation := testTakeaway()
			withRecommendation.Recommendation = "Run them" + string(r) + "with -p 1"
			session := testSession()
			session.Outcome, session.OutcomeNote = string(SessionOutcomePartial), "Tests pass"+string(r)+"docs missing."

			// Act
			triggerErr := withTrigger.Validate()
			recommendationErr := withRecommendation.Validate()
			noteErr := session.Validate()

			// Assert
			assertTakeawayCode(t, triggerErr, TakeawayCodeInvalidTrigger, "takeaway.trigger")
			assertTakeawayCode(t, recommendationErr, TakeawayCodeInvalidRecommend, "takeaway.recommendation")
			if noteErr == nil {
				t.Fatalf("outcome note with U+%04X accepted", r)
			}
		})
	}
}

func TestTakeawayBodyRunes(t *testing.T) {
	for _, r := range forbiddenLineRunes {
		t.Run(fmt.Sprintf("U+%04X", r), func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			takeaway.Body = "First part" + string(r) + "second part."

			// Act
			err := takeaway.Validate()

			// Assert: the body is multi-line, so only newline and tab pass.
			if r == '\n' || r == '\t' {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			assertTakeawayCode(t, err, TakeawayCodeInvalidBody, "takeaway.body")
		})
	}
}

func TestNormalizeTakeawayFoldsBodyCRLF(t *testing.T) {
	// Arrange
	takeaway := testTakeaway()
	takeaway.Body = "First line.\r\nSecond line.\r\n"

	// Act
	got := NormalizeTakeaway(takeaway)

	// Assert
	if got.Body != "First line.\nSecond line." || got.Validate() != nil {
		t.Fatalf("body = %q, validate = %v", got.Body, got.Validate())
	}
}

func TestTakeawayContentFreeText(t *testing.T) {
	cases := []struct {
		name  string
		value string
		ok    bool
	}{
		{name: "punctuation only", value: "........!!!!"},
		{name: "emoji only", value: "\U0001F642\U0001F642\U0001F642\U0001F642\U0001F642\U0001F642\U0001F642\U0001F642"},
		{name: "three letters", value: "a. b. c. ... !"},
		{name: "four letters", value: "a. b. c. d. !!", ok: true},
		{name: "digits count", value: "-p 1 -- 2 3 4", ok: true},
		{name: "cyrillic", value: "Тесты по очереди", ok: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			trigger := testTakeaway()
			trigger.Trigger = tc.value
			recommendation := testTakeaway()
			recommendation.Recommendation = tc.value

			// Act
			triggerErr := trigger.Validate()
			recommendationErr := recommendation.Validate()

			// Assert
			if tc.ok {
				if triggerErr != nil || recommendationErr != nil {
					t.Fatalf("Validate: %v / %v", triggerErr, recommendationErr)
				}
				return
			}
			assertTakeawayCode(t, triggerErr, TakeawayCodeInvalidTrigger, "takeaway.trigger")
			assertTakeawayCode(t, recommendationErr, TakeawayCodeInvalidRecommend, "takeaway.recommendation")
		})
	}
}

func TestTakeawayFingerprintOfEmptyText(t *testing.T) {
	// Arrange
	draft := testDraft()
	draft.Trigger, draft.Recommendation = "!!!!!!!!", "\u200b\u200b\u200b\u200b\u200b\u200b\u200b\u200b"

	// Act
	fingerprint := TakeawayFingerprint(draft.Trigger, draft.Recommendation)
	_, err := NewTakeaway(draft, testTakeawayTime)

	// Assert
	if fingerprint != "" {
		t.Fatalf("fingerprint of empty normalised text = %q, want none", fingerprint)
	}
	assertTakeawayCode(t, err, TakeawayCodeInvalidTrigger, "takeaway.trigger")
}

func TestApplyTakeawayTransitionReviewers(t *testing.T) {
	later := testTakeawayTime.Add(time.Hour)
	cases := []struct {
		name         string
		from         TakeawayStatus
		to           TakeawayStatus
		reviewer     TakeawayReviewer
		code         TakeawayErrorCode
		wantReviewed bool
		wantTrust    Trust
	}{
		{name: "human accept", from: TakeawayProposed, to: TakeawayAccepted, reviewer: TakeawayReviewerHuman,
			wantReviewed: true, wantTrust: TrustVerified},
		{name: "human reject", from: TakeawayProposed, to: TakeawayRejected, reviewer: TakeawayReviewerHuman,
			wantReviewed: true},
		{name: "human retire keeps trust", from: TakeawayAccepted, to: TakeawayRetired, reviewer: TakeawayReviewerHuman,
			wantReviewed: true, wantTrust: TrustInferred},
		{name: "auto accept", from: TakeawayProposed, to: TakeawayAccepted, reviewer: TakeawayReviewerAuto,
			wantTrust: TrustInferred},
		{name: "auto reject", from: TakeawayProposed, to: TakeawayRejected, reviewer: TakeawayReviewerAuto,
			code: TakeawayCodeInvalidReviewer},
		{name: "auto retire", from: TakeawayAccepted, to: TakeawayRetired, reviewer: TakeawayReviewerAuto,
			code: TakeawayCodeInvalidReviewer},
		{name: "unknown reviewer", from: TakeawayProposed, to: TakeawayAccepted, reviewer: "bot",
			code: TakeawayCodeInvalidReviewer},
		{name: "empty reviewer", from: TakeawayProposed, to: TakeawayAccepted, code: TakeawayCodeInvalidReviewer},
		{name: "human reopen", from: TakeawayRejected, to: TakeawayProposed, reviewer: TakeawayReviewerHuman,
			code: TakeawayCodeInvalidTransition},
		{name: "auto accept twice", from: TakeawayAccepted, to: TakeawayAccepted, reviewer: TakeawayReviewerAuto,
			code: TakeawayCodeInvalidTransition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			takeaway.Status = tc.from
			if tc.from == TakeawayAccepted {
				takeaway.Trust = TrustInferred
			}
			if tc.from == TakeawayRejected {
				takeaway.Reviewed = true
			}

			// Act
			got, err := ApplyTakeawayTransition(takeaway, tc.to, tc.reviewer, later)

			// Assert
			if tc.code != "" {
				assertTakeawayCode(t, err, tc.code, "")
				if !reflect.DeepEqual(got, takeaway) {
					t.Fatal("a refused transition changed the takeaway")
				}
				return
			}
			if err != nil {
				t.Fatalf("ApplyTakeawayTransition: %v", err)
			}
			if got.Status != tc.to || got.Reviewed != tc.wantReviewed || got.Trust != tc.wantTrust {
				t.Fatalf("status %q reviewed %v trust %q", got.Status, got.Reviewed, got.Trust)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("result does not validate: %v", err)
			}
		})
	}
}

func TestReinforceClosedTakeaway(t *testing.T) {
	for _, status := range []TakeawayStatus{TakeawayRejected, TakeawayRetired} {
		t.Run(string(status), func(t *testing.T) {
			// Arrange
			takeaway := testTakeaway()
			takeaway.Status, takeaway.Reviewed, takeaway.Trust = status, true, TrustVerified

			// Act
			got, counted, err := ReinforceTakeaway(takeaway, testReinforcerA, nil, testTakeawayTime.Add(time.Hour))

			// Assert
			assertTakeawayCode(t, err, TakeawayCodeClosed, "takeaway.status")
			if counted || !reflect.DeepEqual(got, takeaway) {
				t.Fatal("a closed takeaway was changed")
			}
		})
	}
}

func TestReinforceEvidenceRules(t *testing.T) {
	later := testTakeawayTime.Add(time.Hour)
	t.Run("evidence at the cap keeps existing entries", func(t *testing.T) {
		// Arrange
		takeaway := testTakeaway()
		takeaway.Evidence = commitEvidence(MaxTakeawayEvidence)
		before := takeaway.Evidence

		// Act
		got, counted, err := ReinforceTakeaway(takeaway, testReinforcerA,
			[]TakeawayEvidence{{Kind: TakeawayEvidenceAttempt, ID: testAttemptID}}, later)

		// Assert
		if err != nil || !counted || !reflect.DeepEqual(got.Evidence, before) || !got.UpdatedAt.Equal(later) {
			t.Fatalf("counted=%v evidence=%d updated=%v err=%v", counted, len(got.Evidence), got.UpdatedAt, err)
		}
	})
	t.Run("ids are trimmed before validation", func(t *testing.T) {
		// Act
		got, _, err := ReinforceTakeaway(testTakeaway(), testReinforcerA,
			[]TakeawayEvidence{{Kind: TakeawayEvidenceCommit, ID: " " + testCommitEvid + " "}}, later)

		// Assert
		if err != nil || !reflect.DeepEqual(got.Evidence[1], TakeawayEvidence{Kind: TakeawayEvidenceCommit, ID: testCommitEvid}) {
			t.Fatalf("evidence = %+v, err = %v", got.Evidence, err)
		}
	})
	t.Run("known session and known evidence change nothing", func(t *testing.T) {
		// Arrange
		takeaway := testTakeaway()

		// Act: same count of entries before and after, compared by content.
		got, counted, err := ReinforceTakeaway(takeaway, testProducer,
			[]TakeawayEvidence{{Kind: TakeawayEvidenceAttempt, ID: " " + testAttemptID}}, later)

		// Assert
		if err != nil || counted || !reflect.DeepEqual(got, takeaway) {
			t.Fatalf("counted=%v err=%v changed=%v", counted, err, !reflect.DeepEqual(got, takeaway))
		}
	})
}

func TestNewTakeawayIDEdgeCases(t *testing.T) {
	cases := []struct {
		name       string
		createdAt  time.Time
		title      string
		wantPrefix string
	}{
		{name: "emoji title", createdAt: testTakeawayTime, title: "\U0001F642\U0001F680", wantPrefix: "tk-2026-12-06-item-"},
		{name: "cjk title", createdAt: testTakeawayTime, title: "测试数据库", wantPrefix: "tk-2026-12-06-item-"},
		{name: "slug cap", createdAt: testTakeawayTime, title: strings.Repeat("abcdefghij ", 20),
			wantPrefix: "tk-2026-12-06-" + strings.Repeat("abcdefghij-", 5) + "abcde-"},
		{name: "non-utc near midnight", createdAt: time.Date(2026, 12, 7, 1, 30, 0, 0, time.FixedZone("plus3", 3*3600)),
			title: "Run serially", wantPrefix: "tk-2026-12-06-run-serially-"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			id, err := NewTakeawayID(tc.createdAt, tc.title)

			// Assert
			if err != nil || !strings.HasPrefix(id, tc.wantPrefix) || !IsTakeawayID(id) || len(id) > MaxTakeawayIDLength {
				t.Fatalf("id = %q (%d bytes), err = %v, want prefix %q", id, len(id), err, tc.wantPrefix)
			}
		})
	}
}

func TestIsTakeawayIDLengthCap(t *testing.T) {
	// Arrange
	ulid := "01jd0000000000000000000000"
	atCap := "tk-2026-12-06-" + strings.Repeat("a", MaxSlugBytes) + "-" + ulid
	overCap := "tk-2026-12-06-" + strings.Repeat("a", MaxSlugBytes+1) + "-" + ulid

	// Act
	atCapOK, overCapOK := IsTakeawayID(atCap), IsTakeawayID(overCap)

	// Assert
	if len(atCap) != MaxTakeawayIDLength || !atCapOK || overCapOK {
		t.Fatalf("len %d (max %d): at cap %v, over cap %v", len(atCap), MaxTakeawayIDLength, atCapOK, overCapOK)
	}
}

func TestMergeTakeawaysIdempotentAndAssociative(t *testing.T) {
	// Arrange: three versions of the same takeaway, all below the caps.
	base := testTakeaway()
	a, _, _ := ReinforceTakeaway(base, testReinforcerA,
		[]TakeawayEvidence{{Kind: TakeawayEvidenceCommit, ID: testCommitEvid}}, testTakeawayTime.Add(time.Hour))
	b, _, _ := ReinforceTakeaway(base, testReinforcerB,
		[]TakeawayEvidence{{Kind: TakeawayEvidenceDecision, ID: testDecisionID}}, testTakeawayTime.Add(2*time.Hour))
	b.Helpful.Down = 2
	c, _ := ApplyTakeawayTransition(base, TakeawayAccepted, TakeawayReviewerHuman, testTakeawayTime.Add(3*time.Hour))
	c.Helpful.Up = 4
	merge := func(x, y Takeaway) Takeaway {
		t.Helper()
		result, err := MergeTakeaways(x, y)
		if err != nil {
			t.Fatalf("merge: %v", err)
		}
		return result.Merged
	}

	// Act
	self := merge(a, a)
	left := merge(merge(a, b), c)
	right := merge(a, merge(b, c))
	mixed := merge(merge(c, a), b)

	// Assert
	if !reflect.DeepEqual(self, a) {
		t.Fatalf("merge(a, a) != a:\n%+v\n%+v", self, a)
	}
	if !reflect.DeepEqual(left, right) || !reflect.DeepEqual(left, mixed) {
		t.Fatalf("merge is not associative:\n%+v\n%+v\n%+v", left, right, mixed)
	}
	if left.Seen != 3 || left.Status != TakeawayAccepted || left.Helpful != (TakeawayHelpful{Up: 4, Down: 2}) ||
		len(left.Evidence) != 4 {
		t.Fatalf("merged = %+v", left)
	}
}

func TestMergeTakeawaysTieAcrossZones(t *testing.T) {
	// Arrange: the same instants written in two zones, different bodies.
	zone := time.FixedZone("plus3", 3*3600)
	ours := testTakeaway()
	ours.Body = "Ours."
	theirs := testTakeaway()
	theirs.Body = "Theirs."
	theirs.CreatedAt, theirs.UpdatedAt = theirs.CreatedAt.In(zone), theirs.UpdatedAt.In(zone)

	// Act
	forward, _ := MergeTakeaways(ours, theirs)
	backward, _ := MergeTakeaways(theirs, ours)

	// Assert
	if !reflect.DeepEqual(forward.Merged, backward.Merged) {
		t.Fatalf("tie across zones depends on the order:\n%+v\n%+v", forward.Merged, backward.Merged)
	}
	if forward.Merged.UpdatedAt.Location() != time.UTC || forward.Merged.CreatedAt.Location() != time.UTC {
		t.Fatal("merged times must be UTC")
	}
	if normalized := NormalizeTakeaway(theirs); normalized.UpdatedAt.Location() != time.UTC {
		t.Fatal("NormalizeTakeaway must convert times to UTC")
	}
}

func TestTakeawayAutoAcceptRequiredBounds(t *testing.T) {
	sightings := []TakeawaySighting{
		{"a", time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
		{"b", time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)},
	}
	cases := []struct {
		name      string
		sightings []TakeawaySighting
		required  int
		want      bool
	}{
		{name: "required one, two days apart", sightings: sightings, required: 1, want: true},
		{name: "required one, single session", sightings: sightings[:1], required: 1},
		{name: "negative means never", sightings: sightings, required: -1},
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
