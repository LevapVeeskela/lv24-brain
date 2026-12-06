package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// seedOriginDecision writes a decision with a source straight into the
// Markdown store: no CLI command writes external origins.
func seedOriginDecision(t *testing.T, cfg, id string, source *domain.SourceRef) {
	t.Helper()
	store, err := fsstore.New(filepath.Dir(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendDecision(context.Background(), domain.Decision{
		ID: id, ProjectID: "demo", Title: "Cache plan " + id, Status: domain.DecisionAccepted,
		Context: "one store", Source: source, CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordShowPrintsOrigins(t *testing.T) {
	cfg := setupLimitsMCPBrain(t, "")
	seen := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	seedOriginDecision(t, cfg, "decision-origins", &domain.SourceRef{
		ExternalID:  "engram:sync-1",
		ExternalIDs: []domain.ExternalOrigin{{System: "chroma", ID: "c-1", FirstSeen: seen}},
	})

	code, stdout, stderr := runForTest(t, "record", "show", "decision-origins", "--config", cfg, "--project", "demo")
	if code != 0 {
		t.Fatalf("record show: exit %d: %s", code, stderr)
	}
	for _, want := range []string{"origins:\n", "  engram  engram:sync-1  -  (primary)\n", "  chroma  c-1  2026-11-01T08:00:00Z\n"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("record show lacks %q:\n%s", want, stdout)
		}
	}

	_, data := runJSONForTest(t, "record", "show", "decision-origins", "--config", cfg, "--project", "demo", "--json")
	origins := asList(data["origins"])
	if len(origins) != 2 {
		t.Fatalf("origins = %+v", data["origins"])
	}
	if origins[0]["system"] != "engram" || origins[0]["id"] != "engram:sync-1" || origins[0]["primary"] != true || origins[0]["first_seen"] != nil {
		t.Fatalf("primary origin = %+v", origins[0])
	}
	if origins[1]["system"] != "chroma" || origins[1]["first_seen"] != "2026-11-01T08:00:00Z" || origins[1]["primary"] != nil {
		t.Fatalf("listed origin = %+v", origins[1])
	}
}

func TestRecordShowWithoutOriginsIsUnchanged(t *testing.T) {
	cfg := setupLimitsMCPBrain(t, "")
	seedOriginDecision(t, cfg, "decision-plain", nil)
	seedOriginDecision(t, cfg, "decision-proposal", &domain.SourceRef{URL: "https://example.test/issue/1"})

	for _, id := range []string{"decision-plain", "decision-proposal"} {
		code, stdout, stderr := runForTest(t, "record", "show", id, "--config", cfg, "--project", "demo")
		if code != 0 || strings.Contains(stdout, "origins:") {
			t.Fatalf("record show %s: exit %d stderr %q stdout:\n%s", id, code, stderr, stdout)
		}
		_, data := runJSONForTest(t, "record", "show", id, "--config", cfg, "--project", "demo", "--json")
		if _, present := data["origins"]; present {
			t.Fatalf("record show %s --json has origins: %+v", id, data)
		}
	}
}

func TestRecordMergePlanShowsOrigins(t *testing.T) {
	cfg := setupLimitsMCPBrain(t, "")
	seedOriginDecision(t, cfg, "decision-a", &domain.SourceRef{ExternalID: "engram:a"})
	seedOriginDecision(t, cfg, "decision-b", &domain.SourceRef{ConnectionID: "qdrant", ExternalID: "q-1"})

	code, stdout, stderr := runForTest(t, "record", "merge", "decision-a", "decision-b", "--config", cfg, "--project", "demo", "--dry-run")
	if code != 0 {
		t.Fatalf("record merge --dry-run: exit %d: %s\n%s", code, stderr, stdout)
	}
	for _, want := range []string{"origins:\n", "  engram  engram:a  -  (primary)\n", "  qdrant  q-1  -\n"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("merge plan lacks %q:\n%s", want, stdout)
		}
	}

	_, data := runJSONForTest(t, "record", "merge", "decision-a", "decision-b", "--config", cfg, "--project", "demo", "--dry-run", "--json")
	origins := asList(data["origins"])
	if len(origins) != 2 || origins[0]["id"] != "engram:a" || origins[0]["primary"] != true ||
		origins[1]["id"] != "q-1" || origins[1]["primary"] != nil {
		t.Fatalf("merge plan origins = %+v, want the primary marked like record show", data["origins"])
	}
}
