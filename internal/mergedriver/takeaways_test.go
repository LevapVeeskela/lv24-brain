package mergedriver

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

const takeawayPath = "projects/demo/takeaways/tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000.md"

var takeawayBaseTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func baseTakeaway() domain.Takeaway {
	return domain.Takeaway{
		ID: "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000000", ProjectID: "demo",
		Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Status:         domain.TakeawayProposed,
		Trigger:        "Running the Postgres integration packages in parallel",
		Recommendation: "Run them with -p 1; the packages share one database",
		Confidence:     0.8, Seen: 1, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence:  []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "def5678"}},
		CreatedAt: takeawayBaseTime, UpdatedAt: takeawayBaseTime,
		Body: "Two packages raced on the shared test database.",
	}
}

func encodeForTest(t *testing.T, takeaway domain.Takeaway) []byte {
	t.Helper()
	raw, err := takeawayfile.Encode(takeaway)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return raw
}

func reinforced(t *testing.T, takeaway domain.Takeaway, session string, at time.Time, evidence ...domain.TakeawayEvidence) domain.Takeaway {
	t.Helper()
	out, counted, err := domain.ReinforceTakeaway(takeaway, session, evidence, at)
	if err != nil || !counted {
		t.Fatalf("ReinforceTakeaway(%s) counted=%v err=%v", session, counted, err)
	}
	return out
}

func transitioned(t *testing.T, takeaway domain.Takeaway, next domain.TakeawayStatus, at time.Time) domain.Takeaway {
	t.Helper()
	out, err := domain.ApplyTakeawayTransition(takeaway, next, domain.TakeawayReviewerHuman, at)
	if err != nil {
		t.Fatalf("ApplyTakeawayTransition(%s): %v", next, err)
	}
	return out
}

// mergeBothOrders merges with each side as ours and requires byte-identical
// files and conflict records.
func mergeBothOrders(t *testing.T, base, ours, theirs []byte) Result {
	t.Helper()
	opts := Options{Path: takeawayPath}
	first, err := MergeTakeaways(base, ours, theirs, opts)
	if err != nil {
		t.Fatalf("MergeTakeaways(ours, theirs): %v", err)
	}
	second, err := MergeTakeaways(base, theirs, ours, opts)
	if err != nil {
		t.Fatalf("MergeTakeaways(theirs, ours): %v", err)
	}
	if !bytes.Equal(first.Merged, second.Merged) {
		t.Fatalf("merge depends on the side order:\n%s\n----\n%s", first.Merged, second.Merged)
	}
	if !reflect.DeepEqual(first.Conflicts, second.Conflicts) {
		t.Fatalf("conflicts depend on the side order:\n%+v\n----\n%+v", first.Conflicts, second.Conflicts)
	}
	return first
}

func decodeForTest(t *testing.T, raw []byte) domain.Takeaway {
	t.Helper()
	takeaway, err := takeawayfile.Decode(raw)
	if err != nil {
		t.Fatalf("Decode merged: %v\n%s", err, raw)
	}
	return takeaway
}

// assertStableAgainstSides merges the result with each side, using that side
// as the new base (the next merge git runs after the result is committed),
// and requires the result unchanged. It is not idempotence against the
// original base: three-way counters count a side's increase only once.
func assertStableAgainstSides(t *testing.T, ours, theirs, merged []byte) {
	t.Helper()
	for name, side := range map[string][]byte{"ours": ours, "theirs": theirs} {
		again := mergeBothOrders(t, side, merged, side)
		if !bytes.Equal(again.Merged, merged) {
			t.Fatalf("merging the result with %s as base changed it:\n%s\n----\n%s", name, merged, again.Merged)
		}
	}
}

func TestMergeTakeawaysUnitesReinforcements(t *testing.T) {
	// Arrange
	base := baseTakeaway()
	ours := reinforced(t, base, "native-2", takeawayBaseTime.Add(time.Hour))
	theirs := reinforced(t, base, "native-3", takeawayBaseTime.Add(2*time.Hour),
		domain.TakeawayEvidence{Kind: domain.TakeawayEvidenceCommit, ID: "abc1234"})
	theirs.Helpful.Up = 2
	baseRaw, oursRaw, theirsRaw := encodeForTest(t, base), encodeForTest(t, ours), encodeForTest(t, theirs)

	// Act
	result := mergeBothOrders(t, baseRaw, oursRaw, theirsRaw)

	// Assert
	if len(result.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none", result.Conflicts)
	}
	merged := decodeForTest(t, result.Merged)
	if !reflect.DeepEqual(merged.ReinforcedBy, []string{"native-2", "native-3"}) || merged.Seen != 3 {
		t.Fatalf("reinforced_by = %v seen = %d, want both sessions and 3", merged.ReinforcedBy, merged.Seen)
	}
	if len(merged.Evidence) != 2 || merged.Helpful.Up != 2 || !merged.UpdatedAt.Equal(theirs.UpdatedAt) {
		t.Fatalf("merged = %+v", merged)
	}
	assertStableAgainstSides(t, oursRaw, theirsRaw, result.Merged)
}

// A status one side changed survives a later edit of the other side, with
// its review fields.
func TestMergeTakeawaysKeepsOneSidedStatusChange(t *testing.T) {
	// Arrange
	base := baseTakeaway()
	accepted := transitioned(t, base, domain.TakeawayAccepted, takeawayBaseTime.Add(time.Hour))
	laterReinforce := reinforced(t, base, "native-2", takeawayBaseTime.Add(2*time.Hour))
	baseRaw, acceptedRaw, reinforcedRaw := encodeForTest(t, base), encodeForTest(t, accepted), encodeForTest(t, laterReinforce)

	// Act
	result := mergeBothOrders(t, baseRaw, acceptedRaw, reinforcedRaw)

	// Assert
	if len(result.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none", result.Conflicts)
	}
	merged := decodeForTest(t, result.Merged)
	if merged.Status != domain.TakeawayAccepted || !merged.Reviewed || merged.Trust != domain.TrustVerified {
		t.Fatalf("status = %s reviewed = %v trust = %s, want the accept kept", merged.Status, merged.Reviewed, merged.Trust)
	}
	if merged.Seen != 2 || !merged.UpdatedAt.Equal(laterReinforce.UpdatedAt) {
		t.Fatalf("merged = %+v, want the reinforce kept too", merged)
	}
	assertStableAgainstSides(t, acceptedRaw, reinforcedRaw, result.Merged)
}

func TestMergeTakeawaysStatusConflict(t *testing.T) {
	cases := []struct {
		name            string
		hasBase         bool
		rejectedIsLater bool
	}{
		{"both sides changed the status", true, true},
		{"both sides changed, the rejection is older", true, false},
		{"add/add with different statuses", false, true},
		{"add/add, the rejection is older", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the more restrictive status wins whatever its time.
			base := baseTakeaway()
			acceptedAt, rejectedAt := takeawayBaseTime.Add(time.Hour), takeawayBaseTime.Add(2*time.Hour)
			if !tc.rejectedIsLater {
				acceptedAt, rejectedAt = rejectedAt, acceptedAt
			}
			accepted := transitioned(t, base, domain.TakeawayAccepted, acceptedAt)
			rejected := transitioned(t, base, domain.TakeawayRejected, rejectedAt)
			var baseRaw []byte
			if tc.hasBase {
				baseRaw = encodeForTest(t, base)
			}
			acceptedRaw, rejectedRaw := encodeForTest(t, accepted), encodeForTest(t, rejected)

			// Act
			result := mergeBothOrders(t, baseRaw, acceptedRaw, rejectedRaw)

			// Assert
			merged := decodeForTest(t, result.Merged)
			if merged.Status != domain.TakeawayRejected || !merged.Reviewed || merged.Trust != rejected.Trust {
				t.Fatalf("status = %s reviewed = %v trust = %s, want the rejection with its review state",
					merged.Status, merged.Reviewed, merged.Trust)
			}
			if len(result.Conflicts) != 1 {
				t.Fatalf("conflicts = %+v, want one", result.Conflicts)
			}
			conflict := result.Conflicts[0]
			if conflict.Kind != "takeaway" || conflict.Field != "status" || conflict.Path != takeawayPath {
				t.Fatalf("conflict = %+v", conflict)
			}
			if conflict.Ours != string(rejectedRaw) || conflict.Theirs != string(acceptedRaw) {
				t.Fatalf("conflict versions = %q / %q, want the kept then the other full file", conflict.Ours, conflict.Theirs)
			}
			if (conflict.Base != "") != tc.hasBase {
				t.Fatalf("conflict base = %q, want present = %v", conflict.Base, tc.hasBase)
			}
			dir := t.TempDir()
			path, err := WriteConflict(dir, conflict, takeawayBaseTime)
			if err != nil {
				t.Fatalf("WriteConflict: %v", err)
			}
			record, _ := os.ReadFile(path)
			if !strings.Contains(string(record), "status: rejected") || !strings.Contains(string(record), "status: accepted") {
				t.Fatalf("conflict record misses a version:\n%s", record)
			}
		})
	}
}

func TestMergeTakeawaysAddAddUnites(t *testing.T) {
	// Arrange
	first := baseTakeaway()
	second := reinforced(t, baseTakeaway(), "native-2", takeawayBaseTime.Add(time.Hour))

	// Act
	result := mergeBothOrders(t, nil, encodeForTest(t, first), encodeForTest(t, second))

	// Assert
	merged := decodeForTest(t, result.Merged)
	if len(result.Conflicts) != 0 || merged.Seen != 2 || !reflect.DeepEqual(merged.ReinforcedBy, []string{"native-2"}) {
		t.Fatalf("add/add = %+v, conflicts %+v", merged, result.Conflicts)
	}
}

func TestMergeTakeawaysShortcutsAndCRLF(t *testing.T) {
	// Arrange
	base := encodeForTest(t, baseTakeaway())
	changed := encodeForTest(t, reinforced(t, baseTakeaway(), "native-2", takeawayBaseTime.Add(time.Hour)))
	other := reinforced(t, baseTakeaway(), "native-3", takeawayBaseTime.Add(2*time.Hour))
	crlf := []byte(strings.ReplaceAll(string(encodeForTest(t, other)), "\n", "\r\n"))

	// Act
	unchanged, err := MergeTakeaways(base, base, changed, Options{Path: takeawayPath})
	mixed := mergeBothOrders(t, base, changed, crlf)

	// Assert
	if err != nil || !bytes.Equal(unchanged.Merged, changed) {
		t.Fatalf("unchanged ours: %v, merged = %s", err, unchanged.Merged)
	}
	if bytes.Contains(mixed.Merged, []byte("\r\n")) || decodeForTest(t, mixed.Merged).Seen != 3 {
		t.Fatalf("CRLF side merged into:\n%q", mixed.Merged)
	}
}

func TestMergeTakeawaysRefusesUnreadableSides(t *testing.T) {
	base := encodeForTest(t, baseTakeaway())
	valid := encodeForTest(t, reinforced(t, baseTakeaway(), "native-2", takeawayBaseTime.Add(time.Hour)))
	otherID := baseTakeaway()
	otherID.ID = "tk-2026-12-06-run-them-with-p-1-01jd0000000000000000000009"
	cases := []struct {
		name               string
		base, ours, theirs []byte
	}{
		{"conflict markers", base, valid, []byte("<<<<<<< ours\n---\n=======\n>>>>>>> theirs\n")},
		{"newer schema", base, valid, bytes.Replace(encodeForTest(t, reinforced(t, baseTakeaway(), "native-3",
			takeawayBaseTime.Add(time.Hour))), []byte("schema_version: 1"), []byte("schema_version: 2"), 1)},
		{"wrong kind", base, valid, bytes.Replace(encodeForTest(t, reinforced(t, baseTakeaway(), "native-3",
			takeawayBaseTime.Add(time.Hour))), []byte("kind: takeaway"), []byte("kind: note"), 1)},
		{"different ids", nil, valid, encodeForTest(t, otherID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, order := range [][2][]byte{{tc.ours, tc.theirs}, {tc.theirs, tc.ours}} {
				if _, err := MergeTakeaways(tc.base, order[0], order[1], Options{Path: takeawayPath}); err == nil {
					t.Fatal("MergeTakeaways accepted an unreadable side; git must fall back to a content conflict")
				}
			}
		})
	}
}

func TestStatusRankIsRestrictiveFirst(t *testing.T) {
	order := []domain.TakeawayStatus{domain.TakeawayProposed, domain.TakeawayAccepted, domain.TakeawayRetired, domain.TakeawayRejected}
	for i := 1; i < len(order); i++ {
		if statusRank(order[i]) <= statusRank(order[i-1]) {
			t.Fatalf("statusRank(%s) <= statusRank(%s)", order[i], order[i-1])
		}
	}
}

// Votes cast on two machines both count: base + each side's increase. Without
// a base the larger value is kept.
func TestMergeTakeawaysAddsHelpfulVotes(t *testing.T) {
	cases := []struct {
		name             string
		hasBase          bool
		wantUp, wantDown int
	}{
		{"three-way adds both increases", true, 4, 1},
		{"add/add keeps the larger", false, 3, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			base := baseTakeaway()
			base.Helpful = domain.TakeawayHelpful{Up: 1}
			ours := reinforced(t, base, "native-2", takeawayBaseTime.Add(time.Hour))
			ours.Helpful = domain.TakeawayHelpful{Up: 2, Down: 1}
			theirs := reinforced(t, base, "native-3", takeawayBaseTime.Add(2*time.Hour))
			theirs.Helpful = domain.TakeawayHelpful{Up: 3}
			var baseRaw []byte
			if tc.hasBase {
				baseRaw = encodeForTest(t, base)
			}
			oursRaw, theirsRaw := encodeForTest(t, ours), encodeForTest(t, theirs)

			// Act
			result := mergeBothOrders(t, baseRaw, oursRaw, theirsRaw)

			// Assert
			merged := decodeForTest(t, result.Merged)
			if merged.Helpful.Up != tc.wantUp || merged.Helpful.Down != tc.wantDown {
				t.Fatalf("helpful = %+v, want up %d down %d", merged.Helpful, tc.wantUp, tc.wantDown)
			}
			assertStableAgainstSides(t, oursRaw, theirsRaw, result.Merged)
		})
	}
}

func TestMergeHelpfulIsStableAgainstASide(t *testing.T) {
	base := domain.TakeawayHelpful{Up: 1, Down: 2}
	ours := domain.TakeawayHelpful{Up: 4, Down: 1}
	theirs := domain.TakeawayHelpful{Up: 2, Down: 5}
	result := mergeHelpful(base, ours, theirs)
	if result != mergeHelpful(base, theirs, ours) {
		t.Fatalf("mergeHelpful depends on the side order")
	}
	if result != (domain.TakeawayHelpful{Up: 5, Down: 5}) {
		t.Fatalf("mergeHelpful = %+v, want up 5 down 5", result)
	}
	for _, side := range []domain.TakeawayHelpful{ours, theirs} {
		if again := mergeHelpful(side, result, side); again != result {
			t.Fatalf("merging %+v with side %+v as base = %+v", result, side, again)
		}
	}
}

// Equal statuses keep reviewed: true and the stronger trust whichever side is
// later: a human accept is not downgraded by a later auto-accept.
func TestMergeTakeawaysEqualStatusKeepsStrongerReview(t *testing.T) {
	// Arrange
	base := baseTakeaway()
	human, err := domain.ApplyTakeawayTransition(base, domain.TakeawayAccepted, domain.TakeawayReviewerHuman,
		takeawayBaseTime.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	auto, err := domain.ApplyTakeawayTransition(base, domain.TakeawayAccepted, domain.TakeawayReviewerAuto,
		takeawayBaseTime.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	baseRaw, humanRaw, autoRaw := encodeForTest(t, base), encodeForTest(t, human), encodeForTest(t, auto)

	// Act
	result := mergeBothOrders(t, baseRaw, humanRaw, autoRaw)

	// Assert
	if len(result.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none", result.Conflicts)
	}
	merged := decodeForTest(t, result.Merged)
	if merged.Status != domain.TakeawayAccepted || !merged.Reviewed || merged.Trust != domain.TrustVerified {
		t.Fatalf("status = %s reviewed = %v trust = %s, want accepted, reviewed, verified",
			merged.Status, merged.Reviewed, merged.Trust)
	}
}

// A base that does not decode is treated as missing: the two readable sides
// merge by the add/add rules instead of failing.
func TestMergeTakeawaysUnreadableBaseIsMissing(t *testing.T) {
	// Arrange
	ours := encodeForTest(t, reinforced(t, baseTakeaway(), "native-2", takeawayBaseTime.Add(time.Hour)))
	theirs := encodeForTest(t, reinforced(t, baseTakeaway(), "native-3", takeawayBaseTime.Add(2*time.Hour)))

	// Act
	broken := mergeBothOrders(t, []byte("not a takeaway\n"), ours, theirs)
	missing := mergeBothOrders(t, nil, ours, theirs)

	// Assert
	if !bytes.Equal(broken.Merged, missing.Merged) || len(broken.Conflicts) != 0 {
		t.Fatalf("broken base merged into:\n%s\nwant the add/add result:\n%s", broken.Merged, missing.Merged)
	}
	if decodeForTest(t, broken.Merged).Seen != 3 {
		t.Fatalf("broken base lost a reinforcement:\n%s", broken.Merged)
	}
}
