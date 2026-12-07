package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const takeawaySessionID = "ses-2026-12-06-claude-3fa9000000000001"

// agentTakeaway is a proposed agent takeaway of projectID ("" is global)
// produced by session native-1.
func agentTakeaway(t *testing.T, projectID string, polarity domain.TakeawayPolarity, recommendation string) domain.Takeaway {
	t.Helper()
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	takeaway, err := domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: projectID, Polarity: polarity, Category: domain.TakeawayTooling, Scope: scope,
		Trigger: "Running the kiwi integration packages", Recommendation: recommendation,
		Confidence: 0.8, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence: []domain.TakeawayEvidence{
			{Kind: domain.TakeawayEvidenceAttempt, ID: takeawayTestAttempt},
			{Kind: domain.TakeawayEvidenceSession, ID: takeawaySessionID},
		},
	}, sessionIndexClock)
	if err != nil {
		t.Fatalf("NewTakeaway: %v", err)
	}
	return takeaway
}

func (f *packFixture) createTakeaway(t *testing.T, takeaway domain.Takeaway) domain.Takeaway {
	t.Helper()
	created, err := f.takeaways.CreateTakeaway(context.Background(), takeaway)
	if err != nil {
		t.Fatalf("CreateTakeaway: %v", err)
	}
	return created
}

func (f *packFixture) setStatus(t *testing.T, id string, status domain.TakeawayStatus) domain.Takeaway {
	t.Helper()
	*f.clock = f.clock.Add(time.Minute)
	result, err := f.app.SetTakeawayStatus(context.Background(), TakeawayStatusOptions{ID: id, Status: status, Reviewer: domain.TakeawayReviewerHuman})
	if err != nil {
		t.Fatalf("SetTakeawayStatus %s: %v", status, err)
	}
	return result.Takeaway
}

func takeawayCode(err error) domain.TakeawayErrorCode {
	code, _ := domain.TakeawayErrorCodeOf(err)
	return code
}

func TestSetTakeawayStatusAllowedMoves(t *testing.T) {
	cases := []struct {
		name  string
		steps []domain.TakeawayStatus
	}{
		{"accept", []domain.TakeawayStatus{domain.TakeawayAccepted}},
		{"reject", []domain.TakeawayStatus{domain.TakeawayRejected}},
		{"accept then retire", []domain.TakeawayStatus{domain.TakeawayAccepted, domain.TakeawayRetired}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))

			// Act
			var got domain.Takeaway
			for _, status := range tc.steps {
				got = f.setStatus(t, created.ID, status)
			}

			// Assert
			want := tc.steps[len(tc.steps)-1]
			stored, err := f.takeaways.GetTakeaway(context.Background(), "", created.ID)
			if err != nil || stored.Status != want || got.Status != want || !stored.Reviewed {
				t.Fatalf("stored = %+v, %v; want %s and reviewed", stored, err, want)
			}
			if slices.Contains(tc.steps, domain.TakeawayAccepted) && stored.Trust != domain.TrustVerified {
				t.Fatalf("trust = %q, want verified after a human accept", stored.Trust)
			}
			if stored.Trigger != created.Trigger || stored.Recommendation != created.Recommendation {
				t.Fatal("a status change edited the text")
			}
		})
	}
}

func TestSetTakeawayStatusRefusesForbiddenMoves(t *testing.T) {
	cases := []struct {
		name   string
		before []domain.TakeawayStatus
		target domain.TakeawayStatus
		want   domain.TakeawayErrorCode
	}{
		{"proposed to retired", nil, domain.TakeawayRetired, domain.TakeawayCodeInvalidTransition},
		{"back to proposed", nil, domain.TakeawayProposed, domain.TakeawayCodeInvalidTransition},
		{"rejected to accepted", []domain.TakeawayStatus{domain.TakeawayRejected}, domain.TakeawayAccepted, domain.TakeawayCodeInvalidTransition},
		{"retired to accepted", []domain.TakeawayStatus{domain.TakeawayAccepted, domain.TakeawayRetired}, domain.TakeawayAccepted, domain.TakeawayCodeInvalidTransition},
		{"accepted again", []domain.TakeawayStatus{domain.TakeawayAccepted}, domain.TakeawayAccepted, domain.TakeawayCodeInvalidTransition},
		{"unknown status", nil, "done", domain.TakeawayCodeUnknownStatus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
			for _, status := range tc.before {
				f.setStatus(t, created.ID, status)
			}
			before, _ := f.takeaways.GetTakeaway(context.Background(), "", created.ID)

			// Act
			_, err := f.app.SetTakeawayStatus(context.Background(), TakeawayStatusOptions{ID: created.ID, Status: tc.target, Reviewer: domain.TakeawayReviewerHuman})

			// Assert
			if code := takeawayCode(err); code != tc.want {
				t.Fatalf("err = %v (code %q), want %q", err, code, tc.want)
			}
			after, _ := f.takeaways.GetTakeaway(context.Background(), "", created.ID)
			if !after.UpdatedAt.Equal(before.UpdatedAt) || after.Status != before.Status {
				t.Fatalf("a refused move wrote: %+v -> %+v", before, after)
			}
		})
	}
}

func TestSetTakeawayStatusCompareAndSwapAndLookup(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))

	// Act
	_, staleErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ID: created.ID, Status: domain.TakeawayAccepted,
		Reviewer: domain.TakeawayReviewerHuman, ExpectedUpdatedAt: created.UpdatedAt.Add(-time.Hour)})
	_, badIDErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ID: "../etc", Status: domain.TakeawayAccepted, Reviewer: domain.TakeawayReviewerHuman})
	missing := agentTakeaway(t, "demo", domain.TakeawayNegative, "A takeaway that was never stored")
	_, missingErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ID: missing.ID, Status: domain.TakeawayAccepted, Reviewer: domain.TakeawayReviewerHuman})
	_, unknownProjectErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ProjectID: "nope", ID: created.ID, Status: domain.TakeawayAccepted, Reviewer: domain.TakeawayReviewerHuman})
	withProject, projectErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ProjectID: "demo", ID: created.ID,
		Status: domain.TakeawayAccepted, Reviewer: domain.TakeawayReviewerHuman, ExpectedUpdatedAt: created.UpdatedAt})

	// Assert
	var conflict *domain.RevisionConflictError
	if !errors.As(staleErr, &conflict) {
		t.Fatalf("stale revision = %v, want a revision conflict", staleErr)
	}
	if takeawayCode(badIDErr) != domain.TakeawayCodeInvalidID {
		t.Fatalf("bad id = %v", badIDErr)
	}
	if !errors.Is(missingErr, domain.ErrNotFound) {
		t.Fatalf("missing = %v, want ErrNotFound", missingErr)
	}
	if unknownProjectErr == nil {
		t.Fatal("an unregistered project selector was accepted")
	}
	if projectErr != nil || withProject.Takeaway.Status != domain.TakeawayAccepted || withProject.Previous != domain.TakeawayProposed {
		t.Fatalf("with project = %+v, %v", withProject, projectErr)
	}
}

func TestSetTakeawayStatusJournalsTheRedactedReason(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	secret := "ghp_" + strings.Repeat("b", 36)

	// Act
	_, badReasonErr := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ID: created.ID, Status: domain.TakeawayRejected,
		Reviewer: domain.TakeawayReviewerHuman, Reason: "two\nlines"})
	result, err := f.app.SetTakeawayStatus(ctx, TakeawayStatusOptions{ID: created.ID, Status: domain.TakeawayRejected,
		Reviewer: domain.TakeawayReviewerHuman, Reason: "  duplicate of an older lesson, token " + secret + "  "})
	catchup, catchupErr := f.app.Catchup(ctx, CatchupOptions{ProjectID: "demo", Since: sessionIndexClock.Add(-time.Hour)})

	// Assert
	if takeawayCode(badReasonErr) != TakeawayCodeInvalidReason {
		t.Fatalf("multi-line reason = %v", badReasonErr)
	}
	if err != nil || result.Previous != domain.TakeawayProposed || result.Takeaway.Status != domain.TakeawayRejected {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if strings.Contains(result.Reason, secret) || !strings.HasPrefix(result.Reason, "duplicate of an older lesson") {
		t.Fatalf("reason = %q, want trimmed and redacted", result.Reason)
	}
	if len(f.journal.entries) != 1 {
		t.Fatalf("journal = %+v, want one status line", f.journal.entries)
	}
	entry := f.journal.entries[0]
	if entry.Event != JournalStatus || entry.ID != created.ID || entry.Project != "demo" ||
		entry.Title != "takeaway rejected "+created.ID || entry.Fields["reason"] != result.Reason {
		t.Fatalf("journal entry = %+v", entry)
	}
	if catchupErr != nil || len(catchup.Journal) != 1 {
		t.Fatalf("catchup journal = %+v, %v", catchup.Journal, catchupErr)
	}
	for _, line := range catchup.Journal {
		// The id is a slug of the recommendation (domain id format), so it is
		// taken out before looking for text.
		rendered := strings.ReplaceAll(line.Title+" "+line.ID, created.ID, "<id>")
		if strings.Contains(rendered, "kiwi") || strings.Contains(rendered, "serially") || strings.Contains(rendered, "duplicate") {
			t.Fatalf("a rendered journal line carries takeaway text or the reason: %q", rendered)
		}
	}
}

func TestSetTakeawayStatusReviewerIsRequiredAndAutoOnlyAccepts(t *testing.T) {
	cases := []struct {
		name     string
		reviewer domain.TakeawayReviewer
		status   domain.TakeawayStatus
		wantCode domain.TakeawayErrorCode
	}{
		{"empty reviewer", "", domain.TakeawayAccepted, domain.TakeawayCodeInvalidReviewer},
		{"unknown reviewer", "agent", domain.TakeawayAccepted, domain.TakeawayCodeInvalidReviewer},
		{"auto reject", domain.TakeawayReviewerAuto, domain.TakeawayRejected, domain.TakeawayCodeInvalidReviewer},
		{"auto retire", domain.TakeawayReviewerAuto, domain.TakeawayRetired, domain.TakeawayCodeInvalidReviewer},
		{"auto accept", domain.TakeawayReviewerAuto, domain.TakeawayAccepted, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			created := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))

			// Act
			result, err := f.app.SetTakeawayStatus(context.Background(), TakeawayStatusOptions{
				ID: created.ID, Status: tc.status, Reviewer: tc.reviewer,
			})

			// Assert
			if code := takeawayCode(err); code != tc.wantCode {
				t.Fatalf("err = %v (code %q), want %q", err, code, tc.wantCode)
			}
			stored, _ := f.takeaways.GetTakeaway(context.Background(), "", created.ID)
			if tc.wantCode != "" {
				if stored.Status != domain.TakeawayProposed || len(f.journal.entries) != 0 {
					t.Fatalf("a refused change wrote: %+v", stored)
				}
				return
			}
			if result.Takeaway.Status != domain.TakeawayAccepted || stored.Reviewed || stored.Trust != domain.TrustInferred {
				t.Fatalf("auto accept = %+v, want accepted, unreviewed, trust inferred", stored)
			}
		})
	}
}

func TestPromoteTakeaway(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	source := agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database")
	source.ReinforcedBy, source.Seen, source.Helpful = []string{"native-2"}, 2, domain.TakeawayHelpful{Up: 1}
	source = f.createTakeaway(t, source)
	proposed := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayPositive, "Cache the module downloads in CI"))
	accepted := f.setStatus(t, source.ID, domain.TakeawayAccepted)
	*f.clock = f.clock.Add(time.Hour)

	// Act
	first, firstErr := f.app.PromoteTakeaway(ctx, accepted.ID, domain.TakeawayReviewerHuman)
	second, secondErr := f.app.PromoteTakeaway(ctx, accepted.ID, domain.TakeawayReviewerHuman)
	_, notAcceptedErr := f.app.PromoteTakeaway(ctx, proposed.ID, domain.TakeawayReviewerHuman)
	_, globalErr := f.app.PromoteTakeaway(ctx, first.Takeaway.ID, domain.TakeawayReviewerHuman)
	_, autoErr := f.app.PromoteTakeaway(ctx, accepted.ID, domain.TakeawayReviewerAuto)
	_, emptyErr := f.app.PromoteTakeaway(ctx, accepted.ID, "")

	// Assert
	if firstErr != nil || !first.Created || first.SourceID != accepted.ID {
		t.Fatalf("first promotion = %+v, %v", first, firstErr)
	}
	global := first.Takeaway
	if global.ID == accepted.ID || global.ProjectID != "" || global.Scope != domain.TakeawayScopeGlobal ||
		global.Status != domain.TakeawayAccepted || !global.Reviewed || global.Trust != domain.TrustVerified {
		t.Fatalf("global copy = %+v", global)
	}
	if global.Trigger != accepted.Trigger || global.Fingerprint != accepted.Fingerprint || !slices.Equal(global.Evidence, accepted.Evidence) ||
		global.Origin != domain.TakeawayOriginAgent || global.Session != "native-1" || global.Harness != "claude" ||
		global.Seen != 2 || global.Helpful.Up != 1 || !slices.Equal(global.ReinforcedBy, []string{"native-2"}) {
		t.Fatalf("global copy lost content or counters: %+v", global)
	}
	if !global.CreatedAt.Equal(*f.clock) {
		t.Fatalf("created_at = %s, want the promotion time", global.CreatedAt)
	}
	if secondErr != nil || second.Created || second.Accepted || second.Takeaway.ID != global.ID {
		t.Fatalf("second promotion = %+v, %v; want the existing copy", second, secondErr)
	}
	if takeawayCode(autoErr) != domain.TakeawayCodeInvalidReviewer || takeawayCode(emptyErr) != domain.TakeawayCodeInvalidReviewer {
		t.Fatalf("non-human promotion = %v / %v, want invalid_reviewer", autoErr, emptyErr)
	}
	promoted := f.journal.entries[len(f.journal.entries)-1]
	if promoted.Title != "takeaway promoted "+accepted.ID+" "+global.ID {
		t.Fatalf("promotion journal title = %q, want ids only", promoted.Title)
	}
	if takeawayCode(notAcceptedErr) != TakeawayCodeNotAccepted {
		t.Fatalf("proposed = %v", notAcceptedErr)
	}
	if takeawayCode(globalErr) != TakeawayCodeAlreadyGlobal {
		t.Fatalf("global = %v", globalErr)
	}
	globals, _, _ := f.takeaways.ListTakeaways(ctx, ports.TakeawayFilter{Scope: domain.TakeawayScopeGlobal})
	if len(globals) != 1 {
		t.Fatalf("global takeaways = %d, want one copy", len(globals))
	}
	unchanged, _ := f.takeaways.GetTakeaway(ctx, "demo", accepted.ID)
	if !unchanged.UpdatedAt.Equal(accepted.UpdatedAt) {
		t.Fatal("promotion changed the source")
	}
}

func TestPromoteTakeawayEarlierGlobalCopy(t *testing.T) {
	cases := []struct {
		name         string
		globalSteps  []domain.TakeawayStatus
		wantCode     domain.TakeawayErrorCode
		wantCreated  bool
		wantAccepted bool
		wantSameID   bool
	}{
		{"accepted copy is returned", []domain.TakeawayStatus{domain.TakeawayAccepted}, "", false, false, true},
		{"proposed copy is accepted", nil, "", false, true, true},
		{"rejected copy refuses", []domain.TakeawayStatus{domain.TakeawayRejected}, TakeawayCodePromoteMatchesRejected, false, false, false},
		{"retired copy is ignored", []domain.TakeawayStatus{domain.TakeawayAccepted, domain.TakeawayRetired}, "", true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := newPackFixture(t)
			ctx := context.Background()
			const recommendation = "Run them serially with one database"
			source := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, recommendation))
			source = f.setStatus(t, source.ID, domain.TakeawayAccepted)
			global := f.createTakeaway(t, agentTakeaway(t, "", domain.TakeawayNegative, recommendation))
			for _, status := range tc.globalSteps {
				global = f.setStatus(t, global.ID, status)
			}
			if global.Fingerprint != source.Fingerprint {
				t.Fatalf("fixture: fingerprints differ: %s / %s", global.Fingerprint, source.Fingerprint)
			}

			// Act
			result, err := f.app.PromoteTakeaway(ctx, source.ID, domain.TakeawayReviewerHuman)

			// Assert
			if code := takeawayCode(err); code != tc.wantCode {
				t.Fatalf("err = %v (code %q), want %q", err, code, tc.wantCode)
			}
			if tc.wantCode != "" {
				return
			}
			if result.Created != tc.wantCreated || result.Accepted != tc.wantAccepted || (result.Takeaway.ID == global.ID) != tc.wantSameID {
				t.Fatalf("result = created %v accepted %v id %s (earlier %s)", result.Created, result.Accepted, result.Takeaway.ID, global.ID)
			}
			stored, _ := f.takeaways.GetTakeaway(ctx, "", result.Takeaway.ID)
			if stored.Status != domain.TakeawayAccepted || !stored.Reviewed {
				t.Fatalf("returned copy = %+v, want accepted by a person", stored)
			}
		})
	}
}

func TestPromoteTakeawayRefusesHarnessScope(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	scoped := agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database")
	scoped.Scope = domain.TakeawayScopeHarness
	created := f.createTakeaway(t, scoped)
	f.setStatus(t, created.ID, domain.TakeawayAccepted)

	// Act
	_, err := f.app.PromoteTakeaway(context.Background(), created.ID, domain.TakeawayReviewerHuman)

	// Assert
	if takeawayCode(err) != TakeawayCodePromoteHarnessScope {
		t.Fatalf("harness promotion = %v, want %s", err, TakeawayCodePromoteHarnessScope)
	}
}

func TestListTakeawaysFilters(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	negative := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	positive := f.createTakeaway(t, agentTakeaway(t, "demo", domain.TakeawayPositive, "Cache the module downloads in CI"))
	global := f.createTakeaway(t, agentTakeaway(t, "", domain.TakeawayNegative, "Never push with force to shared branches"))
	f.setStatus(t, positive.ID, domain.TakeawayAccepted)
	cases := []struct {
		name string
		opts TakeawayListOptions
		want []string
	}{
		{"everything", TakeawayListOptions{}, []string{negative.ID, positive.ID, global.ID}},
		{"project only", TakeawayListOptions{ProjectID: "demo"}, []string{negative.ID, positive.ID}},
		{"project plus global", TakeawayListOptions{ProjectID: "demo", IncludeGlobal: true}, []string{negative.ID, positive.ID, global.ID}},
		{"negative", TakeawayListOptions{Polarity: domain.TakeawayNegative}, []string{negative.ID, global.ID}},
		{"accepted", TakeawayListOptions{Status: domain.TakeawayAccepted}, []string{positive.ID}},
		{"global scope", TakeawayListOptions{Scope: domain.TakeawayScopeGlobal}, []string{global.ID}},
		{"limit", TakeawayListOptions{Limit: 1}, []string{positive.ID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			result, err := f.app.ListTakeaways(ctx, tc.opts)

			// Assert
			if err != nil {
				t.Fatalf("ListTakeaways: %v", err)
			}
			got := make([]string, 0, len(result.Takeaways))
			for _, takeaway := range result.Takeaways {
				got = append(got, takeaway.ID)
			}
			if !slices.Equal(sortedIDs(got...), sortedIDs(tc.want...)) || result.Problems == nil {
				t.Fatalf("ids = %v, want %v (problems %v)", got, tc.want, result.Problems)
			}
		})
	}
}

func TestListTakeawaysValidatesFiltersAndServerMode(t *testing.T) {
	f := newPackFixture(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		opts TakeawayListOptions
		want domain.TakeawayErrorCode
	}{
		"polarity": {TakeawayListOptions{Polarity: "mixed"}, domain.TakeawayCodeUnknownPolarity},
		"status":   {TakeawayListOptions{Status: "done"}, domain.TakeawayCodeUnknownStatus},
		"scope":    {TakeawayListOptions{Scope: "team"}, domain.TakeawayCodeInvalidScope},
	} {
		if _, err := f.app.ListTakeaways(ctx, tc.opts); takeawayCode(err) != tc.want {
			t.Fatalf("%s: err = %v, want %s", name, err, tc.want)
		}
	}
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	server := New(cfg, Dependencies{})
	if _, err := server.ListTakeaways(ctx, TakeawayListOptions{}); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("server ListTakeaways = %v", err)
	}
	if _, err := server.SetTakeawayStatus(ctx, TakeawayStatusOptions{}); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("server SetTakeawayStatus = %v", err)
	}
	if _, err := server.PromoteTakeaway(ctx, "x", domain.TakeawayReviewerHuman); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("server PromoteTakeaway = %v", err)
	}
}

// TestMergeConflictArtifactsAreNotTakeaways checks the real store: a conflict
// artifact under takeaways/merge-conflicts/ (here a byte copy of a valid
// takeaway, the worst case) is neither listed nor a problem file, and neither
// the doctor check nor the index count sees it.
func TestMergeConflictArtifactsAreNotTakeaways(t *testing.T) {
	// Arrange
	f := newPackFixture(t)
	ctx := context.Background()
	f.app.deps.Takeaways = f.store
	project, err := f.store.CreateTakeaway(ctx, agentTakeaway(t, "demo", domain.TakeawayNegative, "Run them serially with one database"))
	if err != nil {
		t.Fatal(err)
	}
	global, err := f.store.CreateTakeaway(ctx, agentTakeaway(t, "", domain.TakeawayNegative, "Never push with force to shared branches"))
	if err != nil {
		t.Fatal(err)
	}
	for _, place := range []struct{ dir, id string }{
		{filepath.Join(f.store.Root(), "projects", "demo", "takeaways"), project.ID},
		{filepath.Join(f.store.Root(), "global", "takeaways"), global.ID},
	} {
		raw, err := os.ReadFile(filepath.Join(place.dir, domain.TakeawayFileName(place.id)))
		if err != nil {
			t.Fatal(err)
		}
		conflicts := filepath.Join(place.dir, "merge-conflicts")
		if err := os.MkdirAll(conflicts, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(conflicts, "x.md"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(conflicts, "y.md"), []byte("not a takeaway\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	listed, listErr := f.app.ListTakeaways(ctx, TakeawayListOptions{})
	doctor := f.app.doctorTakeaways(ctx)
	reindexed, reindexErr := f.app.Reindex(ctx, IndexOptions{})

	// Assert
	if listErr != nil || len(listed.Takeaways) != 2 || len(listed.Problems) != 0 {
		t.Fatalf("ListTakeaways = %d takeaways, problems %+v, %v; want 2 and none", len(listed.Takeaways), listed.Problems, listErr)
	}
	if doctor.Status != doctorOK || !strings.Contains(doctor.Message, "2 takeaways") {
		t.Fatalf("doctor = %+v", doctor)
	}
	if reindexErr != nil || reindexed.Takeaways != 2 {
		t.Fatalf("Reindex = %+v, %v; want 2 takeaways", reindexed, reindexErr)
	}
}
