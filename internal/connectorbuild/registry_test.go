package connectorbuild

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/connectors"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

type stubSource struct{ descriptor domain.SourceDescriptor }

func (s stubSource) Descriptor() domain.SourceDescriptor { return s.descriptor }
func (s stubSource) Check(context.Context) error         { return nil }
func (s stubSource) Read(context.Context, ports.ReadRequest) (ports.ReadBatch, error) {
	return ports.ReadBatch{}, nil
}

func stubDescriptor(provider string) domain.SourceDescriptor {
	return domain.SourceDescriptor{
		Provider:       provider,
		DisplayName:    provider,
		Capabilities:   domain.Capabilities{AuthModes: []domain.AuthMode{domain.AuthNone}},
		DefaultPublish: domain.PublishShared,
	}
}

func stubFactory(conn domain.Connection, _ Deps) (ports.Source, error) {
	return stubSource{descriptor: stubDescriptor(conn.Provider)}, nil
}

func TestRegistryDescriptorsSortedByProvider(t *testing.T) {
	// Arrange
	registry := NewRegistry()
	for _, provider := range []string{"slack", "jira", "notion"} {
		if err := registry.Register(stubDescriptor(provider), stubFactory); err != nil {
			t.Fatal(err)
		}
	}

	// Act
	providers := registry.Providers()

	// Assert
	if !slices.Equal(providers, []string{"jira", "notion", "slack"}) {
		t.Fatalf("Providers() = %v", providers)
	}
}

func TestRegistryRejectsDuplicatesInvalidAndNilFactory(t *testing.T) {
	// Arrange
	registry := NewRegistry()
	if err := registry.Register(stubDescriptor("jira"), stubFactory); err != nil {
		t.Fatal(err)
	}

	// Act
	duplicate := registry.Register(stubDescriptor("jira"), stubFactory)
	invalid := registry.Register(stubDescriptor("Jira"), stubFactory)
	nilFactory := registry.Register(stubDescriptor("linear"), nil)

	// Assert
	if !errors.Is(duplicate, domain.ErrConflict) {
		t.Fatalf("duplicate = %v", duplicate)
	}
	if !errors.Is(invalid, domain.ErrValidation) || !errors.Is(nilFactory, domain.ErrValidation) {
		t.Fatalf("invalid = %v, nilFactory = %v", invalid, nilFactory)
	}
}

func TestRegistryUnknownProvider(t *testing.T) {
	// Arrange
	registry := Builtin()

	// Act
	_, lookupErr := registry.Lookup("bitbucket")
	_, buildErr := registry.Build(domain.Connection{ID: "bb", Provider: "bitbucket"}, Deps{})

	// Assert
	if !errors.Is(lookupErr, domain.ErrNotFound) || !errors.Is(buildErr, domain.ErrNotFound) {
		t.Fatalf("Lookup = %v, Build = %v", lookupErr, buildErr)
	}
}

func TestRegistryDescriptorsAreCopies(t *testing.T) {
	// Arrange
	registry := Builtin()

	// Act
	registry.Descriptors()[0].ConfigFields[0].Key = "mutated"
	entry, err := registry.Lookup(registry.Providers()[0])

	// Assert
	if err != nil || entry.Descriptor.ConfigFields[0].Key == "mutated" {
		t.Fatalf("registry state mutated through a copy: %+v, %v", entry.Descriptor, err)
	}
}

func TestRegistryBuildRejectsMismatchedFactory(t *testing.T) {
	// Arrange
	registry := NewRegistry()
	wrong := func(domain.Connection, Deps) (ports.Source, error) {
		return stubSource{descriptor: stubDescriptor("other")}, nil
	}
	if err := registry.Register(stubDescriptor("jira"), wrong); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := registry.Build(domain.Connection{ID: "jira-1", Provider: "jira"}, Deps{})

	// Assert
	if err == nil {
		t.Fatal("Build accepted a source reporting another provider")
	}
}

func TestBuiltinRegistersProviders(t *testing.T) {
	// Arrange
	registry := Builtin()

	// Act
	providers := registry.Providers()

	// Assert
	want := []string{"chroma", "claude-memory", "confluence", "engram", "folders", "github", "gitlab", "imap", "jira", "linear", "mcp", "mem0", "memory-jsonl", "notion", "pgvector", "postgres-schema", "qdrant", "rss", "sentry", "slack", "sqlite-schema", "sqlite-vec", "web"}
	if !slices.Equal(providers, want) {
		t.Fatalf("Providers() = %v, want %v", providers, want)
	}
	imapEntry, _ := registry.Lookup("imap")
	if imapEntry.Descriptor.DefaultPublish != domain.PublishLocalOnly {
		t.Fatalf("imap default publish = %q", imapEntry.Descriptor.DefaultPublish)
	}
	if got := SnapshotProviders(); !slices.Equal(got, []string{"github", "gitlab", "imap"}) {
		t.Fatalf("SnapshotProviders() = %v", got)
	}
}

func TestBuiltinBuildsNativeSources(t *testing.T) {
	deps := Deps{Credentials: SecretCredentials{Store: fakeSecrets{}}, Now: func() time.Time { return time.Unix(0, 0) }}
	sqlitePath := filepath.Join(t.TempDir(), "schema.db")
	if err := os.WriteFile(sqlitePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]domain.Connection{
		"github":          {ID: "gh", Provider: "github", Settings: map[string]string{"repos": "acme/widgets"}},
		"gitlab":          {ID: "gl", Provider: "gitlab", BaseURL: "https://gitlab.example.com/api/v4", Settings: map[string]string{"projects": "acme/api"}},
		"imap":            {ID: "mail", Provider: "imap", Account: "work", BaseURL: "imaps://imap.example.com", Settings: map[string]string{"username": "me"}},
		"folders":         {ID: "notes", Provider: "folders", Settings: map[string]string{"paths": t.TempDir()}},
		"jira":            {ID: "jira", Provider: "jira", BaseURL: "https://example.atlassian.net", Settings: map[string]string{"email": "me@example.test"}},
		"confluence":      {ID: "conf", Provider: "confluence", BaseURL: "https://example.atlassian.net/wiki", Settings: map[string]string{"email": "me@example.test"}},
		"linear":          {ID: "lin", Provider: "linear"},
		"slack":           {ID: "slack", Provider: "slack", Settings: map[string]string{"channels": "C0123456789"}},
		"notion":          {ID: "notion", Provider: "notion"},
		"sentry":          {ID: "sentry", Provider: "sentry", Settings: map[string]string{"org": "acme"}},
		"postgres-schema": {ID: "pg", Provider: "postgres-schema", Settings: map[string]string{"host": "db.example.test", "database": "app", "user": "brain_ro"}},
		"sqlite-schema":   {ID: "sq", Provider: "sqlite-schema", Settings: map[string]string{"path": sqlitePath}},
		"rss":             {ID: "rss", Provider: "rss", Settings: map[string]string{"urls": "https://example.test/feed.xml"}},
		"web":             {ID: "web", Provider: "web", Settings: map[string]string{"sitemaps": "https://example.test/sitemap.xml"}},
		"mcp":             {ID: "mcp", Provider: "mcp", Settings: map[string]string{"transport": "http", "url": "https://example.test/mcp"}},
		"memory-jsonl":    {ID: "mem", Provider: "memory-jsonl", Settings: map[string]string{"paths": t.TempDir()}},
		"chroma":          {ID: "chr", Provider: "chroma", Settings: map[string]string{"path": t.TempDir()}},
		"sqlite-vec":      {ID: "vec", Provider: "sqlite-vec", Settings: map[string]string{"path": sqlitePath, "table": "memories", "textcolumn": "body"}},
		"claude-memory":   {ID: "cm", Provider: "claude-memory", Settings: map[string]string{"paths": t.TempDir()}},
		"engram":          {ID: "eng", Provider: "engram", Settings: map[string]string{"path": sqlitePath}},
		"qdrant":          {ID: "qd", Provider: "qdrant", Settings: map[string]string{"collection": "memories"}},
		"pgvector":        {ID: "pv", Provider: "pgvector", Settings: map[string]string{"host": "db.example.test", "database": "app", "user": "brain_ro", "table": "memories", "idcolumn": "id", "textcolumn": "body"}},
		"mem0":            {ID: "m0", Provider: "mem0", Settings: map[string]string{"store": "qdrant"}},
	}
	for name, conn := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			source, err := Builtin().Build(conn, deps)

			// Assert
			if err != nil {
				t.Fatalf("Build() = %v", err)
			}
			_, legacy := source.(*LegacySource)
			if legacy || source.Descriptor().Provider != name || !source.Descriptor().Capabilities.Incremental {
				t.Fatalf("source = %T, want native incremental %s", source, name)
			}
		})
	}
}

// TestBuiltinMemoryProviders: the memory family declares the memory item
// kind, which is how `brain unify report` finds memory connections.
func TestBuiltinMemoryProviders(t *testing.T) {
	// Arrange
	registry := Builtin()

	// Act
	memory := registry.ProvidersEmitting(domain.ItemMemory)

	// Assert
	want := []string{"chroma", "claude-memory", "engram", "mem0", "memory-jsonl", "pgvector", "qdrant", "sqlite-vec"}
	if !slices.Equal(memory, want) {
		t.Fatalf("ProvidersEmitting(memory) = %v, want %v", memory, want)
	}
	if got := registry.ProvidersEmitting(domain.ItemIssue); len(got) != 0 {
		t.Fatalf("ProvidersEmitting(issue) = %v, want none declared", got)
	}
	entry, _ := registry.Lookup("mem0")
	entry.ItemKinds[0] = domain.ItemOther
	if again, _ := registry.Lookup("mem0"); again.ItemKinds[0] != domain.ItemMemory {
		t.Fatal("Lookup returned the registry's own item kind slice")
	}
	bad := Registration{Descriptor: GitHubDescriptor(), Factory: newNativeGitHub, ItemKinds: []domain.ItemKind{"nope"}}
	if err := NewRegistry().RegisterEntry(bad); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("RegisterEntry(unknown kind) = %v", err)
	}
}

// TestBuiltinBuildsMem0OverChroma: the mem0 preset accepts store=chroma.
func TestBuiltinBuildsMem0OverChroma(t *testing.T) {
	conn := domain.Connection{ID: "m0", Provider: "mem0", Settings: map[string]string{"store": "chroma", "path": t.TempDir()}}

	source, err := Builtin().Build(conn, Deps{})

	if err != nil || source.Descriptor().Provider != "mem0" {
		t.Fatalf("Build() = %v, %v", source, err)
	}
	missingPath := domain.Connection{ID: "m0", Provider: "mem0", Settings: map[string]string{"store": "chroma"}}
	if _, err := Builtin().Build(missingPath, Deps{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Build(no path) = %v", err)
	}
}

func TestBuiltinBuildValidatesSettingsAndDeps(t *testing.T) {
	// Arrange
	registry := Builtin()
	deps := Deps{Secrets: fakeSecrets{}, Sink: connectors.DiscardSink{}}
	missingRepos := domain.Connection{ID: "gh", Provider: "github"}
	secretInSettings := domain.Connection{ID: "gh", Provider: "github", Settings: map[string]string{"repos": "a/b", "token": "ghp_x"}}
	plainIMAP := domain.Connection{ID: "m", Provider: "imap", Account: "w", BaseURL: "imap://host", Settings: map[string]string{"username": "me"}}
	noSink := domain.Connection{ID: "gh", Provider: "github", Settings: map[string]string{"repos": "a/b"}}
	memoryDB := filepath.Join(t.TempDir(), "memory.db")
	if err := os.WriteFile(memoryDB, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	injectedTable := domain.Connection{ID: "vec", Provider: "sqlite-vec", Settings: map[string]string{"path": memoryDB, "table": "m; DROP TABLE m", "textcolumn": "body"}}
	relativeEngram := domain.Connection{ID: "eng", Provider: "engram", Settings: map[string]string{"path": "engram.db"}}

	// Act / Assert
	for name, tc := range map[string]struct {
		conn domain.Connection
		deps Deps
	}{
		"missing repos":      {missingRepos, deps},
		"secret in settings": {secretInSettings, deps},
		"plain imap":         {plainIMAP, deps},
		"no sink":            {noSink, Deps{Secrets: fakeSecrets{}}},
		"sqlite-vec inject":  {injectedTable, deps},
		"engram relative":    {relativeEngram, deps},
	} {
		if _, err := registry.Build(tc.conn, tc.deps); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: Build() = %v, want validation error", name, err)
		}
	}
}

type fakeConnector struct {
	run  domain.ConnectorRun
	err  error
	opts ports.ConnectorOptions
}

func (f *fakeConnector) Name() string { return "github" }
func (f *fakeConnector) Run(_ context.Context, opts ports.ConnectorOptions) (domain.ConnectorRun, error) {
	f.opts = opts
	return f.run, f.err
}

func TestLegacySourceRunsConnectorOncePerRead(t *testing.T) {
	// Arrange
	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	connector := &fakeConnector{run: domain.ConnectorRun{Source: "github", Status: domain.ConnectorPartial, Counts: map[string]int{"issues": 2}}}
	source, err := NewLegacySource(GitHubDescriptor(), connector)
	if err != nil {
		t.Fatal(err)
	}
	var _ ports.Source = source

	// Act
	batch, readErr := source.Read(context.Background(), ports.ReadRequest{
		Connection: domain.Connection{ID: "gh", Provider: "github"},
		Since:      &since,
		Limit:      7,
	})
	run, ok := source.LastRun()

	// Assert
	if readErr != nil {
		t.Fatalf("Read() = %v", readErr)
	}
	if batch.More || len(batch.Items) != 0 || len(batch.Checkpoints) != 0 {
		t.Fatalf("legacy batch = %+v, want empty final batch", batch)
	}
	if connector.opts.Limit != 7 || connector.opts.Since == nil || !connector.opts.Since.Equal(since) {
		t.Fatalf("options = %+v", connector.opts)
	}
	if !ok || run.Status != domain.ConnectorPartial || run.ConnectionID != "gh" || run.Counts["issues"] != 2 {
		t.Fatalf("LastRun = %+v, %v", run, ok)
	}
}

func TestLegacySourceReportsFailures(t *testing.T) {
	// Arrange
	failed := &fakeConnector{run: domain.ConnectorRun{Source: "github", Status: domain.ConnectorFailed, Error: "token rejected"}}
	broken := &fakeConnector{err: errors.New("boom")}
	failedSource, _ := NewLegacySource(GitHubDescriptor(), failed)
	brokenSource, _ := NewLegacySource(GitHubDescriptor(), broken)

	// Act
	_, failedErr := failedSource.Read(context.Background(), ports.ReadRequest{})
	_, brokenErr := brokenSource.Read(context.Background(), ports.ReadRequest{})
	checkErr := failedSource.Check(context.Background())

	// Assert
	if failedErr == nil || failedErr.Error() != "token rejected" {
		t.Fatalf("failed run error = %v", failedErr)
	}
	if brokenErr == nil || brokenErr.Error() != "boom" {
		t.Fatalf("connector error = %v", brokenErr)
	}
	if !errors.Is(checkErr, domain.ErrUnsupported) {
		t.Fatalf("Check() = %v", checkErr)
	}
}

func TestSecretCredentialsUsesConnectionNamespace(t *testing.T) {
	// Arrange
	credentials := SecretCredentials{Store: fakeSecrets{"conn/gitlab-work/token": "glpat-1", "gitlab/token": "legacy"}}

	// Act
	value, err := credentials.Get(context.Background(), "gitlab-work", "token")
	_, missing := credentials.Get(context.Background(), "gitlab-home", "token")
	_, invalid := credentials.Get(context.Background(), "gitlab-work", "../token")

	// Assert
	if err != nil || value != "glpat-1" {
		t.Fatalf("Get() = %q, %v", value, err)
	}
	if !errors.Is(missing, domain.ErrNotFound) || !errors.Is(invalid, domain.ErrValidation) {
		t.Fatalf("missing = %v, invalid = %v", missing, invalid)
	}
}
