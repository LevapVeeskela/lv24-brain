package dataset_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// filterSource holds one record per filter dimension.
func filterSource() *fakeSource {
	s := &fakeSource{projects: []domain.Project{project("alpha"), project("beta")}}
	add := func(d domain.Decision) { s.decisions = append(s.decisions, d) }

	add(decision("alpha", "plain", "plain", "c", domain.DecisionAccepted))
	add(decision("beta", "other-project", "t", "c", domain.DecisionAccepted))
	proposed := decision("alpha", "proposed", "t", "c", domain.DecisionProposed)
	add(proposed)
	rejected := decision("alpha", "rejected", "t", "c", domain.DecisionRejected)
	add(rejected)
	quarantined := decision("alpha", "quarantined", "t", "c", domain.DecisionAccepted)
	quarantined.Provenance = domain.Provenance{Origin: domain.OriginAgent, Reviewed: false}
	add(quarantined)
	merged := decision("alpha", "merged", "t", "c", domain.DecisionAccepted)
	merged.MergeInfo.MergedInto = "plain"
	add(merged)
	stated := decision("alpha", "stated", "t", "c", domain.DecisionAccepted)
	stated.Provenance.Trust = domain.TrustStated
	add(stated)
	old := decision("alpha", "old", "t", "c", domain.DecisionAccepted)
	old.CreatedAt, old.UpdatedAt = baseTime.AddDate(0, -6, 0), baseTime.AddDate(0, -6, 0)
	add(old)
	byHarness := decision("alpha", "by-codex", "t", "c", domain.DecisionAccepted)
	byHarness.Provenance.Harness = "codex"
	byHarness.Provenance.Session = "native-codex"
	add(byHarness)

	s.notes = []domain.Note{{ID: "note-1", ProjectID: "alpha", Title: "n", Body: "b", CreatedAt: baseTime, UpdatedAt: baseTime}}
	s.sessions = []domain.Session{{ID: "ses-1", ProjectID: "alpha", Harness: "codex", NativeID: "native-codex",
		Machine: "build-host-7", User: "jdoe-test", Model: "model-x", StartedAt: baseTime}}
	s.takeaways = []domain.Takeaway{
		{ID: "tk-accepted", ProjectID: "alpha", Status: domain.TakeawayAccepted, Reviewed: true, Trigger: "when x", UpdatedAt: baseTime},
		{ID: "tk-auto", ProjectID: "alpha", Status: domain.TakeawayAccepted, Reviewed: false, Trust: domain.TrustInferred, UpdatedAt: baseTime},
		{ID: "tk-proposed", ProjectID: "alpha", Status: domain.TakeawayProposed, UpdatedAt: baseTime},
		{ID: "tk-retired", ProjectID: "alpha", Status: domain.TakeawayRetired, Reviewed: true, UpdatedAt: baseTime},
		{ID: "tk-global", Status: domain.TakeawayAccepted, Reviewed: true, UpdatedAt: baseTime},
	}
	return s
}

func ids(snap *dataset.Snapshot) []string {
	var out []string
	for _, d := range snap.Decisions {
		out = append(out, d.ID)
	}
	for _, t := range snap.Takeaways {
		out = append(out, t.ID)
	}
	for _, n := range snap.Notes {
		out = append(out, n.ID)
	}
	for _, s := range snap.Sessions {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return out
}

func TestSnapshotFilters(t *testing.T) {
	defaults := []string{"by-codex", "note-1", "old", "plain", "rejected", "ses-1", "stated", "tk-accepted", "tk-retired"}
	tests := []struct {
		name   string
		filter domain.DatasetFilter
		want   []string
	}{
		{"defaults", domain.DatasetFilter{Projects: []string{"alpha"}}, defaults},
		{"kinds", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"note"}}, []string{"note-1"}},
		{"since", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"decision"}, Since: baseTime.AddDate(0, -1, 0)},
			[]string{"by-codex", "plain", "rejected", "stated"}},
		{"until", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"decision"}, Until: baseTime.AddDate(0, -1, 0)},
			[]string{"old"}},
		{"min trust", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"decision"}, MinTrust: domain.TrustVerified},
			[]string{"by-codex", "old", "plain", "rejected"}},
		{"harness", domain.DatasetFilter{Projects: []string{"alpha"}, Harness: "codex"}, []string{"by-codex", "ses-1"}},
		{"model through the session", domain.DatasetFilter{Projects: []string{"alpha"}, Model: "model-x"}, []string{"by-codex", "ses-1"}},
		{"include unreviewed", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"takeaway"}, IncludeUnreviewed: true},
			[]string{"tk-accepted", "tk-auto", "tk-retired"}},
		{"include proposed", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"decision", "takeaway"}, IncludeProposed: true},
			[]string{"by-codex", "old", "plain", "proposed", "rejected", "stated", "tk-accepted", "tk-proposed", "tk-retired"}},
		{"quarantined never", domain.DatasetFilter{Projects: []string{"alpha"}, Kinds: []string{"decision"}, IncludeUnreviewed: true, IncludeProposed: true},
			[]string{"by-codex", "old", "plain", "proposed", "rejected", "stated"}},
		{"all projects", domain.DatasetFilter{Kinds: []string{"decision"}}, []string{"by-codex", "old", "other-project", "plain", "rejected", "stated"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			snap, err := dataset.ReadSnapshot(context.Background(), filterSource(), dataset.SnapshotOptions{Filter: tt.filter, Consent: allowAll()})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(snap); !slices.Equal(got, tt.want) {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSnapshotPairOnlyAndExclusions(t *testing.T) {
	// Act
	snap, err := dataset.ReadSnapshot(context.Background(), filterSource(),
		dataset.SnapshotOptions{Filter: domain.DatasetFilter{Projects: []string{"alpha"}}, Consent: allowAll()})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	rejected, _ := snap.Decision("alpha", "rejected")
	retired, _ := snap.Takeaway("alpha", "tk-retired")
	plain, _ := snap.Decision("alpha", "plain")
	if !snap.PairOnly(dataset.RefDecision(rejected)) || !snap.PairOnly(dataset.RefTakeaway(retired)) || snap.PairOnly(dataset.RefDecision(plain)) {
		t.Fatal("pair-only classification is wrong")
	}
	st := snap.Stats
	for reason, want := range map[string]int{dataset.ExcludedQuarantined: 1, dataset.ExcludedMerged: 1,
		dataset.ExcludedProposed: 2, dataset.ExcludedUnreviewed: 1, dataset.ExcludedGlobal: 1} {
		if st.Excluded[reason] != want {
			t.Errorf("excluded %s = %d, want %d (%v)", reason, st.Excluded[reason], want, st.Excluded)
		}
	}
	if _, ok := snap.Decision("alpha", "quarantined"); ok {
		t.Fatal("a quarantined decision is in the snapshot")
	}
}

func TestSnapshotGroupKeysJoinSessionTopicAndChain(t *testing.T) {
	// Arrange
	s := &fakeSource{projects: []domain.Project{project("alpha")}}
	a := decision("alpha", "a", "t", "c", domain.DecisionAccepted)
	a.Provenance.Session = "s1"
	b := decision("alpha", "b", "t", "c", domain.DecisionAccepted)
	b.Validity.Supersedes = "a"
	s.decisions = []domain.Decision{a, b}

	// Act
	snap, err := dataset.ReadSnapshot(context.Background(), s, dataset.SnapshotOptions{Consent: allowAll()})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	keysA := snap.GroupKeys(dataset.RefDecision(a))
	keysB := snap.GroupKeys(dataset.RefDecision(b))
	shared := false
	for _, k := range keysB {
		shared = shared || slices.Contains(keysA, k)
	}
	if !shared || len(keysA) != 2 {
		t.Fatalf("keys a=%q b=%q", keysA, keysB)
	}
}

func TestConsent(t *testing.T) {
	tests := []struct {
		name     string
		filter   domain.DatasetFilter
		consent  dataset.Consent
		wantErr  error
		projects []string
		skipped  int
	}{
		{"named project without consent", domain.DatasetFilter{Projects: []string{"alpha", "beta"}},
			dataset.AllowProjects("registry", "alpha"), dataset.ErrConsent, nil, 0},
		{"named project with consent", domain.DatasetFilter{Projects: []string{"alpha"}},
			dataset.AllowProjects("registry", "alpha"), nil, []string{"alpha"}, 0},
		{"unnamed projects skip the unconsented", domain.DatasetFilter{},
			dataset.AllowProjects("registry", "beta"), nil, []string{"beta"}, 1},
		{"no project consented", domain.DatasetFilter{}, dataset.AllowProjects("registry"), dataset.ErrConsent, nil, 0},
		{"no consent policy fails closed", domain.DatasetFilter{}, dataset.Consent{}, dataset.ErrNoConsent, nil, 0},
		{"unknown project", domain.DatasetFilter{Projects: []string{"gamma"}}, allowAll(), domain.ErrNotFound, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			snap, err := dataset.ReadSnapshot(context.Background(), filterSource(), dataset.SnapshotOptions{Filter: tt.filter, Consent: tt.consent})

			// Assert
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if errors.Is(tt.wantErr, dataset.ErrConsent) && !errors.Is(err, domain.ErrForbidden) {
					t.Fatalf("consent error does not wrap ErrForbidden: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range snap.Projects {
				got = append(got, p.ID)
			}
			if !slices.Equal(got, tt.projects) || snap.Stats.Unconsented != tt.skipped {
				t.Fatalf("projects = %v skipped %d", got, snap.Stats.Unconsented)
			}
		})
	}
}

func TestConsentErrorNamesDeniedProjects(t *testing.T) {
	_, err := dataset.Build(context.Background(), filterSource(), registry(t, rationale), newMemDir(), dataset.BuildOptions{
		Recipe: rationale.Name(), Consent: dataset.AllowProjects("registry", "alpha"), Filter: domain.DatasetFilter{Projects: []string{"beta"}}})
	var ce *dataset.ConsentError
	if !errors.As(err, &ce) || !slices.Equal(ce.Denied, []string{"beta"}) {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionEventsGuard(t *testing.T) {
	// Arrange
	snap, err := dataset.ReadSnapshot(context.Background(), filterSource(),
		dataset.SnapshotOptions{Filter: domain.DatasetFilter{Projects: []string{"alpha"}}, Consent: allowAll()})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, errOutside := snap.SessionEvents(context.Background(), domain.Session{ID: "ses-x", ProjectID: "beta"}, 0)
	sess, _ := snap.Session("alpha", "ses-1")
	_, errNoReader := snap.SessionEvents(context.Background(), sess, 0)

	// Assert
	if !errors.Is(errOutside, dataset.ErrNotInSnapshot) || !errors.Is(errNoReader, domain.ErrUnsupported) {
		t.Fatalf("outside %v, no reader %v", errOutside, errNoReader)
	}
}

func TestFilterValidation(t *testing.T) {
	bad := []domain.DatasetFilter{
		{Kinds: []string{"memo"}},
		{MinTrust: "certain"},
		{Since: baseTime, Until: baseTime.Add(-time.Hour)},
	}
	for _, f := range bad {
		_, err := dataset.ReadSnapshot(context.Background(), filterSource(), dataset.SnapshotOptions{Filter: f, Consent: allowAll()})
		if !errors.Is(err, domain.ErrValidation) {
			t.Errorf("filter %+v: err = %v", f, err)
		}
	}
}
