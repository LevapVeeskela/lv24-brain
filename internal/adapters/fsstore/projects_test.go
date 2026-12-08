package fsstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestRegistryDatasetConsentRoundTripAndCompatibility(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := New(root)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Legacy registry without a dataset key reads as unset (effective deny).
	legacy := []byte(`{
  "version": 1,
  "projects": [
    {
      "id": "legacy",
      "name": "Legacy",
      "kind": "repository",
      "paths": [],
      "created_at": "2026-11-01T00:00:00Z",
      "updated_at": "2026-11-01T00:00:00Z"
    },
    {
      "id": "future",
      "name": "Future",
      "kind": "repository",
      "paths": [],
      "dataset": "org-only",
      "created_at": "2026-11-01T00:00:00Z",
      "updated_at": "2026-11-01T00:00:00Z"
    }
  ]
}
`)
	if err := os.WriteFile(filepath.Join(root, registryFile), legacy, 0o644); err != nil {
		t.Fatalf("write legacy registry: %v", err)
	}

	gotLegacy, err := store.GetProject(ctx, "legacy")
	if err != nil {
		t.Fatalf("GetProject(legacy): %v", err)
	}
	if gotLegacy.Dataset != "" || gotLegacy.AllowsDataset() {
		t.Fatalf("legacy dataset = %q (allows=%v), want empty/deny", gotLegacy.Dataset, gotLegacy.AllowsDataset())
	}

	// An unknown non-empty value fails closed as deny without breaking reads.
	gotFuture, err := store.GetProject(ctx, "future")
	if err != nil {
		t.Fatalf("GetProject(future): %v", err)
	}
	if gotFuture.Dataset != domain.DatasetConsentDeny || gotFuture.AllowsDataset() {
		t.Fatalf("future dataset = %q (allows=%v), want deny", gotFuture.Dataset, gotFuture.AllowsDataset())
	}

	// Round-trip allow and deny.
	if err := store.PutProject(ctx, domain.Project{ID: "alpha", Name: "Alpha", Kind: domain.ProjectKindApp, Dataset: domain.DatasetConsentAllow}); err != nil {
		t.Fatalf("PutProject(alpha): %v", err)
	}
	if err := store.PutProject(ctx, domain.Project{ID: "beta", Name: "Beta", Kind: domain.ProjectKindApp, Dataset: domain.DatasetConsentDeny}); err != nil {
		t.Fatalf("PutProject(beta): %v", err)
	}

	alpha, err := store.GetProject(ctx, "alpha")
	if err != nil || alpha.Dataset != domain.DatasetConsentAllow || !alpha.AllowsDataset() {
		t.Fatalf("alpha = %+v, err = %v", alpha, err)
	}
	beta, err := store.GetProject(ctx, "beta")
	if err != nil || beta.Dataset != domain.DatasetConsentDeny || beta.AllowsDataset() {
		t.Fatalf("beta = %+v, err = %v", beta, err)
	}

	// ListProjects returns the same stored values.
	list, err := store.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	byID := map[string]domain.Project{}
	for _, p := range list {
		byID[p.ID] = p
	}
	if byID["alpha"].Dataset != domain.DatasetConsentAllow || byID["beta"].Dataset != domain.DatasetConsentDeny ||
		byID["legacy"].Dataset != "" || byID["future"].Dataset != domain.DatasetConsentDeny {
		t.Fatalf("ListProjects dataset values = %+v", byID)
	}

	// On-disk JSON keeps "dataset" on alpha and beta and omits it on legacy.
	raw, err := os.ReadFile(filepath.Join(root, registryFile))
	if err != nil {
		t.Fatalf("read registry.json: %v", err)
	}
	var doc struct {
		Projects []map[string]any `json:"projects"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse registry.json: %v", err)
	}
	rawByID := map[string]map[string]any{}
	for _, entry := range doc.Projects {
		rawByID[entry["id"].(string)] = entry
	}
	if rawByID["alpha"]["dataset"] != "allow" || rawByID["beta"]["dataset"] != "deny" {
		t.Fatalf("disk registry dataset values = alpha:%v beta:%v", rawByID["alpha"]["dataset"], rawByID["beta"]["dataset"])
	}
	if _, hasKey := rawByID["legacy"]["dataset"]; hasKey {
		t.Fatalf("legacy entry unexpectedly gained dataset key: %v", rawByID["legacy"])
	}
}
