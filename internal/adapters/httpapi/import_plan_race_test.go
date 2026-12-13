package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// A bound import whose plan changes between its check and its writes: the
// writes happen, so the answer is never 409 plan_changed. Synthetic data.

func TestBoundImportChangedAfterTheCheckReportsInsteadOfRefusing(t *testing.T) {
	// Arrange: the dry run plans to create project "bound"; a concurrent
	// writer creates it after the real import's check passed.
	f := newWP6Fixture(t, nil)
	noteID := "01JEXCHANGEPLANRACE000001"
	archive := buildArchive(t, []domain.Project{{ID: "bound", Name: "Bound", Kind: domain.ProjectKindOther}},
		syntheticNote(noteID, "bound", "raced", time.Now()))
	plan := decodeSummary(t, f.importArchive(t, f.super, "?dryRun=true&createProjects=true", archive))
	calls := 0
	f.api.importPlanChecked = func() {
		calls++
		if _, _, err := f.store.CreateProject(context.Background(), domain.Project{ID: "bound", Name: "Bound", Kind: domain.ProjectKindOther}); err != nil {
			t.Errorf("concurrent create: %v", err)
		}
	}
	// Act
	got := f.importArchive(t, f.super, "?createProjects=true&planHash="+plan.PlanHash, archive)
	// Assert: 200 with the applied plan flagged, and the note is written.
	summary := decodeSummary(t, got)
	if calls != 1 || !summary.PlanChanged || summary.PlanHash == plan.PlanHash || len(summary.PlanHash) != 64 || summary.Totals.Created != 1 {
		t.Fatalf("calls = %d, summary = %+v", calls, summary)
	}
	if _, err := f.store.GetNote(seeAll(), noteID); err != nil {
		t.Fatalf("the reported import did not write: %v", err)
	}
	events, err := f.store.ListAuditEvents(context.Background(), AuditFilter{Action: AuditExchangeImport})
	if err != nil || len(events) == 0 {
		t.Fatalf("audit = %v, %v", events, err)
	}
	if events[0].Detail["planChanged"] != true || events[0].Detail["complete"] != true || events[0].Detail["planHash"] != summary.PlanHash {
		t.Fatalf("audit detail = %v", events[0].Detail)
	}
}

func TestBoundImportUnchangedAfterTheCheckIsNotFlagged(t *testing.T) {
	f := newWP6Fixture(t, nil)
	archive := buildArchive(t, nil, syntheticNote("01JEXCHANGEPLANSTILL00001", "open", "still", time.Now()))
	plan := decodeSummary(t, f.importArchive(t, f.super, "?dryRun=true", archive))
	f.api.importPlanChecked = func() {}
	got := f.importArchive(t, f.super, "?planHash="+plan.PlanHash, archive)
	summary := decodeSummary(t, got)
	var raw map[string]any
	if err := json.Unmarshal(got.body, &raw); err != nil {
		t.Fatal(err)
	}
	if _, present := raw["planChanged"]; present || summary.PlanHash != plan.PlanHash {
		t.Fatalf("summary = %s", got.body)
	}
}

func TestBoundDryRunWithAChangedPlanIsRefused(t *testing.T) {
	f := newWP6Fixture(t, nil)
	archive := buildArchive(t, nil, syntheticNote("01JEXCHANGEPLANDRY0000001", "open", "dry", time.Now()))
	other := buildArchive(t, nil, syntheticNote("01JEXCHANGEPLANDRY0000002", "open", "other", time.Now()))
	plan := decodeSummary(t, f.importArchive(t, f.super, "?dryRun=true", archive))
	requireExchangeCode(t, f.importArchive(t, f.super, "?dryRun=true&planHash="+plan.PlanHash, other), http.StatusConflict, importPlanChangedCode)
	if _, err := f.store.GetNote(seeAll(), "01JEXCHANGEPLANDRY0000002"); err == nil {
		t.Fatal("a refused dry run wrote")
	}
}
