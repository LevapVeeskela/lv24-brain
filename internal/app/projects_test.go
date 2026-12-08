package app_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func newProjectTestApp(t *testing.T) (*app.App, *fsstore.Store) {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	return app.New(cfg, app.Dependencies{Store: store}), store
}

func projectValue[T any](value T) *T {
	return &value
}

func TestSaveProjectCreatesMinimal(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	project, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "  demo  "})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if project.ID != "demo" || project.Name != "demo" || project.Kind != domain.ProjectKindOther {
		t.Fatalf("project = %+v", project)
	}
	if project.CreatedAt.IsZero() || project.UpdatedAt.IsZero() {
		t.Fatalf("timestamps = %+v", project)
	}

	stored, err := useCase.GetProject(ctx, " demo ")
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if stored.ID != project.ID || stored.Name != project.Name || stored.Kind != project.Kind {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestSaveProjectCreatesWithMetadata(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	project, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:            "demo",
		Name:          projectValue("Demo"),
		Paths:         projectValue([]string{"/src/demo"}),
		Aliases:       projectValue([]string{"d"}),
		Kind:          projectValue(domain.ProjectKindRepository),
		RepoURL:       projectValue("https://example.test/demo.git"),
		DefaultBranch: projectValue("main"),
	})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if project.Name != "Demo" || project.Kind != domain.ProjectKindRepository {
		t.Fatalf("project = %+v", project)
	}
	if len(project.Paths) != 1 || project.Paths[0] != "/src/demo" {
		t.Fatalf("paths = %+v", project.Paths)
	}
	if len(project.Aliases) != 1 || project.Aliases[0] != "d" {
		t.Fatalf("aliases = %+v", project.Aliases)
	}
	if project.RepoURL != "https://example.test/demo.git" || project.DefaultBranch != "main" {
		t.Fatalf("repo metadata = %+v", project)
	}
}

func TestSaveProjectRejectsAliasCollisions(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "alpha",
		Aliases: projectValue([]string{"a"}),
	}); err != nil {
		t.Fatalf("SaveProject(alpha): %v", err)
	}

	// An alias may not shadow another project's id (case-insensitively).
	_, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "beta",
		Aliases: projectValue([]string{"ALPHA"}),
	})
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("alias = other id: err = %v, want a validation error naming alpha", err)
	}

	// Nor another project's alias.
	_, err = useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "gamma",
		Aliases: projectValue([]string{"A"}),
	})
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("alias = other alias: err = %v, want a validation error naming alpha", err)
	}

	// A project may keep its own id and alias.
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "alpha",
		Aliases: projectValue([]string{"alpha", "a"}),
	}); err != nil {
		t.Fatalf("same project's own values rejected: %v", err)
	}
}

func TestSaveProjectRejectsPathRegisteredByAnotherProject(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()
	checkout := filepath.Join(t.TempDir(), "checkout")
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:    "alpha",
		Paths: projectValue([]string{checkout}),
	}); err != nil {
		t.Fatalf("SaveProject(alpha): %v", err)
	}

	_, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:    "beta",
		Paths: projectValue([]string{checkout}),
	})
	if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "alpha") {
		t.Fatalf("shared path: err = %v, want a validation error naming alpha", err)
	}

	// Re-saving the owner with its own path is fine.
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:    "alpha",
		Name:  projectValue("Alpha"),
		Paths: projectValue([]string{checkout}),
	}); err != nil {
		t.Fatalf("same project's own path rejected: %v", err)
	}
}

func TestSaveProjectMergesOmittedFields(t *testing.T) {
	useCase, store := newProjectTestApp(t)
	ctx := context.Background()
	createdAt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	seed := domain.Project{
		ID:            "demo",
		Name:          "Demo",
		Paths:         []string{"/src/demo"},
		Aliases:       []string{"d"},
		Kind:          domain.ProjectKindRepository,
		RepoURL:       "https://example.test/demo.git",
		DefaultBranch: "main",
		CreatedAt:     createdAt,
	}
	if err := store.PutProject(ctx, seed); err != nil {
		t.Fatalf("PutProject: %v", err)
	}

	project, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:            "demo",
		DefaultBranch: projectValue("dev"),
	})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if project.Name != "Demo" || project.Kind != domain.ProjectKindRepository {
		t.Fatalf("merge lost identity fields: %+v", project)
	}
	if len(project.Paths) != 1 || project.Paths[0] != "/src/demo" {
		t.Fatalf("merge lost paths: %+v", project.Paths)
	}
	if len(project.Aliases) != 1 || project.Aliases[0] != "d" {
		t.Fatalf("merge lost aliases: %+v", project.Aliases)
	}
	if project.RepoURL != "https://example.test/demo.git" || project.DefaultBranch != "dev" {
		t.Fatalf("merge lost repo metadata: %+v", project)
	}
	if !project.CreatedAt.Equal(createdAt) {
		t.Fatalf("CreatedAt = %s, want %s", project.CreatedAt, createdAt)
	}
	if !project.UpdatedAt.After(createdAt) {
		t.Fatalf("UpdatedAt = %s, want after %s", project.UpdatedAt, createdAt)
	}
}

func TestSaveProjectClearsFields(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:            "demo",
		Name:          projectValue("Demo"),
		Paths:         projectValue([]string{"/src/demo"}),
		Aliases:       projectValue([]string{"d"}),
		Kind:          projectValue(domain.ProjectKindRepository),
		RepoURL:       projectValue("https://example.test/demo.git"),
		DefaultBranch: projectValue("main"),
	}); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}

	project, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:            "demo",
		Paths:         projectValue([]string{}),
		Aliases:       projectValue([]string{}),
		RepoURL:       projectValue(""),
		DefaultBranch: projectValue(""),
	})
	if err != nil {
		t.Fatalf("SaveProject(clear): %v", err)
	}
	if len(project.Paths) != 0 || len(project.Aliases) != 0 {
		t.Fatalf("lists were not cleared: paths=%+v aliases=%+v", project.Paths, project.Aliases)
	}
	if project.RepoURL != "" || project.DefaultBranch != "" {
		t.Fatalf("text fields were not cleared: %+v", project)
	}
	if project.Name != "Demo" || project.Kind != domain.ProjectKindRepository {
		t.Fatalf("clear lost other fields: %+v", project)
	}
}

func TestSaveProjectRejectsInvalidKind(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	_, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:   "demo",
		Kind: projectValue(domain.ProjectKind("bogus")),
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if _, getErr := useCase.GetProject(ctx, "demo"); !errors.Is(getErr, domain.ErrNotFound) {
		t.Fatalf("invalid project was stored: %v", getErr)
	}
}

func TestSaveProjectRequiresID(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	for _, id := range []string{"", "   "} {
		if _, err := useCase.SaveProject(ctx, app.ProjectInput{ID: id}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("SaveProject(%q) err = %v, want ErrValidation", id, err)
		}
		if _, err := useCase.GetProject(ctx, id); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("GetProject(%q) err = %v, want ErrValidation", id, err)
		}
	}
}

func TestSaveProjectRejectsEmptyNameOnUpdate(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo", Name: projectValue("Demo")}); err != nil {
		t.Fatalf("SaveProject: %v", err)
	}

	if _, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo", Name: projectValue("  ")}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	stored, err := useCase.GetProject(ctx, "demo")
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if stored.Name != "Demo" {
		t.Fatalf("name = %q, want Demo", stored.Name)
	}
}

func TestSaveProjectDefaultsNameToIDOnCreate(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	project, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo"})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if project.Name != "demo" {
		t.Fatalf("name = %q, want demo", project.Name)
	}
}

func TestSaveProjectRejectsEmptyNameOnCreate(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	_, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo", Name: projectValue("  ")})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	if _, getErr := useCase.GetProject(ctx, "demo"); !errors.Is(getErr, domain.ErrNotFound) {
		t.Fatalf("explicit empty name created a project: %v", getErr)
	}
}

func TestListProjectsSortsByID(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()
	for _, project := range []struct {
		id   string
		name string
	}{
		{id: "zeta", name: "Alpha Name"},
		{id: "alpha", name: "Zulu Name"},
		{id: "beta", name: "Mike Name"},
	} {
		if _, err := useCase.SaveProject(ctx, app.ProjectInput{ID: project.id, Name: projectValue(project.name)}); err != nil {
			t.Fatalf("SaveProject(%s): %v", project.id, err)
		}
	}

	projects, err := useCase.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	want := []string{"alpha", "beta", "zeta"}
	if len(projects) != len(want) {
		t.Fatalf("projects = %+v", projects)
	}
	for i, id := range want {
		if projects[i].ID != id {
			t.Fatalf("projects[%d].ID = %q, want %q (all: %+v)", i, projects[i].ID, id, projects)
		}
	}
}

func TestProjectOperationsRequireStore(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	useCase := app.New(cfg, app.Dependencies{})
	ctx := context.Background()

	if _, err := useCase.ListProjects(ctx); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("ListProjects err = %v, want ErrUnsupported", err)
	}
	if _, err := useCase.GetProject(ctx, "demo"); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("GetProject err = %v, want ErrUnsupported", err)
	}
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo"}); !errors.Is(err, domain.ErrUnsupported) {
		t.Fatalf("SaveProject err = %v, want ErrUnsupported", err)
	}
}

// recordingProjectStore captures PutProject so tests can inspect the exact
// record a server-like (or filesystem) adapter would receive.
type recordingProjectStore struct {
	ports.Store
	project domain.Project
	puts    []domain.Project
}

func (s *recordingProjectStore) GetProject(_ context.Context, id string) (domain.Project, error) {
	if s.project.ID == "" || id != s.project.ID {
		return domain.Project{}, domain.ErrNotFound
	}
	return s.project, nil
}

func (s *recordingProjectStore) ListProjects(context.Context) ([]domain.Project, error) {
	if s.project.ID == "" {
		return []domain.Project{}, nil
	}
	return []domain.Project{s.project}, nil
}

func (s *recordingProjectStore) PutProject(_ context.Context, project domain.Project) error {
	s.project = project
	s.puts = append(s.puts, project)
	return nil
}

func TestSaveProjectClearKeepsNonNilEmptySlices(t *testing.T) {
	store := &recordingProjectStore{project: domain.Project{
		ID:      "demo",
		Name:    "Demo",
		Paths:   []string{"/src/demo"},
		Aliases: []string{"d"},
		Kind:    domain.ProjectKindRepository,
	}}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	useCase := app.New(cfg, app.Dependencies{Store: store})

	project, err := useCase.SaveProject(context.Background(), app.ProjectInput{
		ID:      "demo",
		Paths:   projectValue([]string{}),
		Aliases: projectValue([]string{}),
	})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if len(store.puts) != 1 {
		t.Fatalf("PutProject calls = %d, want 1", len(store.puts))
	}
	saved := store.puts[0]
	if saved.Paths == nil || len(saved.Paths) != 0 {
		t.Fatalf("saved paths = %#v, want non-nil empty", saved.Paths)
	}
	if saved.Aliases == nil || len(saved.Aliases) != 0 {
		t.Fatalf("saved aliases = %#v, want non-nil empty", saved.Aliases)
	}
	if project.Paths == nil || project.Aliases == nil {
		t.Fatalf("returned project lost explicit empty slices: %+v", project)
	}
}

// Path provenance records which machine registered each checkout path. It is
// stamped on every path write, a later machine never steals an existing
// owner's path, and the map survives the registry.json round-trip.
func TestSaveProjectStampsPathProvenance(t *testing.T) {
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatalf("fsstore.New: %v", err)
	}
	ctx := context.Background()
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	cfg.MachineID = "m1"
	first := app.New(cfg, app.Dependencies{Store: store})

	project, err := first.SaveProject(ctx, app.ProjectInput{ID: "demo", Paths: projectValue([]string{"/src/demo"})})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if owner := project.PathProvenance["/src/demo"]; owner != "m1" {
		t.Fatalf("provenance = %+v, want /src/demo owned by m1", project.PathProvenance)
	}

	// A second machine adds a path; the first path keeps its owner.
	cfg.MachineID = "m2"
	second := app.New(cfg, app.Dependencies{Store: store})
	project, err = second.SaveProject(ctx, app.ProjectInput{ID: "demo", Paths: projectValue([]string{"/src/demo", "/src/other"})})
	if err != nil {
		t.Fatalf("SaveProject: %v", err)
	}
	if project.PathProvenance["/src/demo"] != "m1" || project.PathProvenance["/src/other"] != "m2" {
		t.Fatalf("provenance = %+v, want m1 for /src/demo and m2 for /src/other", project.PathProvenance)
	}

	stored, err := second.GetProject(ctx, "demo")
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if stored.PathProvenance["/src/demo"] != "m1" || stored.PathProvenance["/src/other"] != "m2" {
		t.Fatalf("stored provenance = %+v, want the registry to keep both owners", stored.PathProvenance)
	}
}

func TestSaveProjectDatasetConsent(t *testing.T) {
	useCase, _ := newProjectTestApp(t)
	ctx := context.Background()

	// New project has empty (deny) consent by default.
	created, err := useCase.SaveProject(ctx, app.ProjectInput{ID: "demo"})
	if err != nil {
		t.Fatalf("SaveProject(create): %v", err)
	}
	if created.Dataset != "" || created.AllowsDataset() {
		t.Fatalf("default Dataset = %q (allows=%v), want empty/deny", created.Dataset, created.AllowsDataset())
	}

	// Setting allow persists and survives an unrelated update with Dataset == nil.
	allowed, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "demo",
		Dataset: projectValue(domain.DatasetConsentAllow),
	})
	if err != nil {
		t.Fatalf("SaveProject(allow): %v", err)
	}
	if allowed.Dataset != domain.DatasetConsentAllow || !allowed.AllowsDataset() {
		t.Fatalf("allowed = %+v", allowed)
	}

	unchanged, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:            "demo",
		DefaultBranch: projectValue("main"),
	})
	if err != nil {
		t.Fatalf("SaveProject(branch): %v", err)
	}
	if unchanged.Dataset != domain.DatasetConsentAllow || !unchanged.AllowsDataset() {
		t.Fatalf("unrelated update dropped Dataset consent: %+v", unchanged)
	}

	// Invalid consent is rejected without changing the stored value.
	if _, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "demo",
		Dataset: projectValue(domain.ProjectDatasetConsent("invalid")),
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("SaveProject(invalid) err = %v, want ErrValidation", err)
	}
	stored, err := useCase.GetProject(ctx, "demo")
	if err != nil || stored.Dataset != domain.DatasetConsentAllow {
		t.Fatalf("stored after invalid write = %+v, err = %v", stored, err)
	}

	// Setting deny revokes consent.
	denied, err := useCase.SaveProject(ctx, app.ProjectInput{
		ID:      "demo",
		Dataset: projectValue(domain.DatasetConsentDeny),
	})
	if err != nil {
		t.Fatalf("SaveProject(deny): %v", err)
	}
	if denied.Dataset != domain.DatasetConsentDeny || denied.AllowsDataset() {
		t.Fatalf("denied = %+v", denied)
	}
}
