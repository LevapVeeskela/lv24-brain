package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestRelationListPendingAcrossManyDailyFiles(t *testing.T) {
	t.Setenv("BRAIN_CONFIG", "")
	dataDir := filepath.Join(t.TempDir(), "brain")
	cfg := filepath.Join(dataDir, "brain.yaml")
	if code, _, stderr := runForTest(t, "init", "--mode", "local", "--data-dir", dataDir); code != 0 {
		t.Fatalf("init exit %d: %s", code, stderr)
	}
	if code, _, stderr := runForTest(t, "project", "set", "demo", "--config", cfg); code != 0 {
		t.Fatalf("project set exit %d: %s", code, stderr)
	}

	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	ctx := context.Background()
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	anchorID := "note-anchor"
	if _, err := store.AppendNote(ctx, domain.Note{
		ID: anchorID, ProjectID: "demo", Title: "Anchor", Body: "anchor target", CreatedAt: base,
	}); err != nil {
		t.Fatalf("AppendNote anchor: %v", err)
	}

	// Seed >100 accepted decision relations that sort ahead of note-* in the
	// search index, ensuring `relation list --pending` does not truncate to the
	// few pending rows that happen to fall in an unfiltered index slice.
	for i := 0; i < 120; i++ {
		if _, err := store.AppendDecision(ctx, domain.Decision{
			ID:        fmt.Sprintf("decision-%03d", i),
			ProjectID: "demo",
			Title:     fmt.Sprintf("Accepted %d", i),
			Status:    domain.DecisionAccepted,
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
			Relations: domain.RelationList{{
				Target: anchorID, Relation: domain.RelationRelatesTo, Reason: "accepted",
				Status: domain.RelationAccepted, JudgedAt: base, VerdictBy: domain.VerdictByHuman,
			}},
		}); err != nil {
			t.Fatalf("AppendDecision %d: %v", i, err)
		}
	}

	const days = 16
	const perDay = 16
	const wantPending = days * perDay // 256 pending relations across 16 daily files
	for day := 0; day < days; day++ {
		dayTime := base.Add(time.Duration(day+1) * 24 * time.Hour)
		for i := 0; i < perDay; i++ {
			if _, err := store.AppendNote(ctx, domain.Note{
				ID:        fmt.Sprintf("note-d%02d-%02d", day, i),
				ProjectID: "demo",
				Title:     fmt.Sprintf("Day %d Note %d", day, i),
				Body:      fmt.Sprintf("unique content day %d note %d", day, i),
				CreatedAt: dayTime.Add(time.Duration(i) * time.Minute),
				Relations: domain.RelationList{{
					Target: anchorID, Relation: domain.RelationRelatesTo,
					Confidence: 0.72, Status: domain.RelationPending,
				}},
			}); err != nil {
				t.Fatalf("AppendNote d%02d-%02d: %v", day, i, err)
			}
		}
	}

	if code, _, stderr := runForTest(t, "index", "--rebuild", "--config", cfg); code != 0 {
		t.Fatalf("index --rebuild exit %d: %s", code, stderr)
	}

	decodeCount := func(args ...string) int {
		t.Helper()
		code, stdout, stderr := runForTest(t, args...)
		if code != 0 {
			t.Fatalf("%v exit %d: %s", args, code, stderr)
		}
		var env struct {
			Data struct {
				Relations []struct {
					Status string `json:"status"`
				} `json:"relations"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(stdout), &env); err != nil {
			t.Fatalf("decode JSON: %v\n%s", err, stdout)
		}
		for _, r := range env.Data.Relations {
			if r.Status != "pending" {
				t.Fatalf("unexpected non-pending status %q in --pending output", r.Status)
			}
		}
		return len(env.Data.Relations)
	}

	if got := decodeCount("relation", "list", "demo", "--pending", "--json", "--config", cfg); got != 200 {
		t.Fatalf("default `relation list --pending` count = %d, want 200", got)
	}
	if got := decodeCount("relation", "list", "demo", "--pending", "--limit", "500", "--json", "--config", cfg); got != wantPending {
		t.Fatalf("`relation list --pending --limit 500` count = %d, want %d", got, wantPending)
	}
}
