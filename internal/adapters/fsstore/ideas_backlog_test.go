package fsstore

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/markdown"
	"github.com/levapveeskela/lv24-brain/internal/mergedriver"
)

// ideaFrontmatterV032 is a verbatim copy of the idea frontmatter of engine
// 0.32.0 (`git show v0.32.0:internal/adapters/fsstore/ideas.go`). The embedded
// frontmatter types and markdown.Parse are unchanged since that tag, so a
// decode into this struct is exactly the decode 0.32.0 performs before it
// builds the idea. Do not add the backlog keys here.
type ideaFrontmatterV032 struct {
	markdown.Frontmatter  `yaml:",inline"`
	provenanceFrontmatter `yaml:",inline"`
	validityFrontmatter   `yaml:",inline"`
	relationsFrontmatter  `yaml:",inline"`
	mergeFrontmatter      `yaml:",inline"`
	reviewFrontmatter     `yaml:",inline"`
	taxonomyFrontmatter   `yaml:",inline"`
	ID                    string                 `yaml:"id,omitempty"`
	Title                 string                 `yaml:"title,omitempty"`
	Status                domain.IdeaStatus      `yaml:"status,omitempty"`
	Priority              domain.IdeaPriority    `yaml:"priority,omitempty"`
	DueAt                 string                 `yaml:"due_at,omitempty"`
	DueDate               string                 `yaml:"due_date,omitempty"`
	RemindBeforeMinutes   *int                   `yaml:"remind_before_minutes,omitempty"`
	Tags                  []string               `yaml:"tags,omitempty"`
	Source                *ideaSourceFrontmatter `yaml:"source,omitempty"`
	CompletedAt           string                 `yaml:"completed_at,omitempty"`
	CompletionNote        string                 `yaml:"completion_note,omitempty"`
	CreatedAt             time.Time              `yaml:"created_at,omitempty"`
}

func backlogIdea(projectID string) domain.Idea {
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	return domain.Idea{
		ID:         ideaID("2026-12-10", "rework-export-filter"),
		ProjectID:  projectID,
		Title:      "Rework the export filter",
		Body:       "Body line.",
		Status:     domain.IdeaDone,
		Priority:   domain.IdeaPriorityLow,
		Claim:      &domain.IdeaClaim{Session: "sess-1", Harness: "claude", Machine: "host-a", At: at, From: domain.IdeaSomeday},
		Completion: &domain.IdeaCompletion{Session: "sess-1", Harness: "claude", Commit: "abcdef1234", By: domain.IdeaCompletedByAgent},
		Deferred:   &domain.IdeaDeferred{Session: "sess-0", Harness: "codex", Why: "noticed while fixing sync", Seen: 2, LastSeenAt: at},
		Provenance: domain.Provenance{Origin: domain.OriginAgent, Session: "sess-0", Harness: "codex"},
		CreatedAt:  at,
	}
}

func TestIdeaBacklogKeysRoundTrip(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	idea := backlogIdea(project.ID)
	if _, err := store.AppendIdea(ctx, idea); err != nil {
		t.Fatalf("AppendIdea: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(store.Root(), "projects", project.ID, "ideas", idea.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"claim:", "completion:", "deferred:", "confirmed: false", "seen: 2", "from: someday", "commit: abcdef1234"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("idea file lacks %q:\n%s", want, raw)
		}
	}
	got := readIdea(t, store, idea.ID)
	if !reflect.DeepEqual(got.Claim, idea.Claim) || !reflect.DeepEqual(got.Completion, idea.Completion) ||
		!reflect.DeepEqual(got.Deferred, idea.Deferred) {
		t.Fatalf("round trip: claim %+v completion %+v deferred %+v", got.Claim, got.Completion, got.Deferred)
	}

	// A mutation that clears the keys removes them from the file.
	if _, err := store.MutateIdea(ctx, idea.ID, time.Time{}, func(stored *domain.Idea) error {
		stored.Claim, stored.Completion, stored.Deferred = nil, nil, nil
		return nil
	}); err != nil {
		t.Fatalf("MutateIdea: %v", err)
	}
	raw, _ = os.ReadFile(filepath.Join(store.Root(), "projects", project.ID, "ideas", idea.ID+".md"))
	for _, absent := range []string{"claim:", "completion:", "deferred:"} {
		if strings.Contains(string(raw), absent) {
			t.Fatalf("cleared key %q still written:\n%s", absent, raw)
		}
	}
}

func TestIdeaBacklogMalformedInstantIsProblem(t *testing.T) {
	store := newTestStore(t)
	project := seedProject(t, store)
	idea := backlogIdea(project.ID)
	if _, err := store.AppendIdea(context.Background(), idea); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root(), "projects", project.ID, "ideas", idea.ID+".md")
	raw, _ := os.ReadFile(path)
	broken := strings.Replace(string(raw), "\n    at: \"2026-12-10T09:30:00Z\"", "\n    at: yesterday", 1)
	broken = strings.Replace(broken, "\n    at: 2026-12-10T09:30:00Z", "\n    at: yesterday", 1)
	if broken == string(raw) {
		t.Fatalf("fixture did not contain the claim instant:\n%s", raw)
	}
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetIdea(context.Background(), idea.ID); err == nil || !strings.Contains(err.Error(), "idea.claim.at") {
		t.Fatalf("GetIdea = %v, want a problem naming idea.claim.at", err)
	}
}

// TestIdeaBacklogKeysReadByV032Rules is acceptance item 7 (first half): an
// idea file carrying claim, completion and deferred decodes under the 0.32.0
// rules without an error and into exactly the struct the same file without
// the new keys decodes into, so 0.32.0 reads it as an ordinary idea.
func TestIdeaBacklogKeysReadByV032Rules(t *testing.T) {
	store := newTestStore(t)
	project := seedProject(t, store)
	idea := backlogIdea(project.ID)
	if _, err := store.AppendIdea(context.Background(), idea); err != nil {
		t.Fatal(err)
	}
	withKeys, err := os.ReadFile(filepath.Join(store.Root(), "projects", project.ID, "ideas", idea.ID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	stripped := stripTopLevelKeys(string(withKeys), "claim", "completion", "deferred")
	if stripped == string(withKeys) {
		t.Fatal("fixture carries no backlog keys")
	}

	var legacy, legacyStripped ideaFrontmatterV032
	legacyBody, err := markdown.Parse(withKeys, &legacy)
	if err != nil {
		t.Fatalf("0.32.0 decode of a file with backlog keys: %v", err)
	}
	strippedBody, err := markdown.Parse([]byte(stripped), &legacyStripped)
	if err != nil {
		t.Fatalf("0.32.0 decode of the stripped file: %v", err)
	}
	if !reflect.DeepEqual(legacy, legacyStripped) || legacyBody != strippedBody {
		t.Fatalf("0.32.0 decode differs with the backlog keys:\n%+v\n%+v", legacy, legacyStripped)
	}
	if legacy.SchemaVersion != SchemaVersion || legacy.Status != domain.IdeaDone || legacy.ID != idea.ID {
		t.Fatalf("0.32.0 decode lost fields: %+v", legacy)
	}
}

// stripTopLevelKeys removes top-level frontmatter keys and their indented
// blocks from a rendered record.
func stripTopLevelKeys(text string, keys ...string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	skipping := false
	for _, line := range lines {
		if skipping && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			continue
		}
		skipping = false
		for _, key := range keys {
			if strings.HasPrefix(line, key+":") {
				skipping = true
			}
		}
		if !skipping {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// TestIdeaMergeDriverOutputReadsBack merges two stored versions of one idea
// (two machines claimed it) and reads the merged file with this engine: the
// driver output is a valid idea that keeps the newer claim and the deferred
// marker.
func TestIdeaMergeDriverOutputReadsBack(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	project := seedProject(t, store)
	idea := backlogIdea(project.ID)
	idea.Status, idea.Claim, idea.Completion = domain.IdeaOpen, nil, nil
	if _, err := store.AppendIdea(ctx, idea); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root(), "projects", project.ID, "ideas", idea.ID+".md")
	base, _ := os.ReadFile(path)
	claimAs := func(session string, at time.Time) []byte {
		if _, err := store.MutateIdea(ctx, idea.ID, time.Time{}, func(stored *domain.Idea) error {
			stored.Status = domain.IdeaDoing
			stored.Claim = &domain.IdeaClaim{Session: session, Harness: "claude", At: at, From: domain.IdeaOpen}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(path)
		if err := os.WriteFile(path, base, 0o644); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	older := claimAs("sess-a", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
	newer := claimAs("sess-b", time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))
	result, err := mergedriver.MergeIdeas(base, older, newer, mergedriver.Options{ValidateIdea: ValidateIdeaFile})
	if err != nil {
		t.Fatalf("MergeIdeas: %v", err)
	}
	if err := os.WriteFile(path, result.Merged, 0o644); err != nil {
		t.Fatal(err)
	}
	got := readIdea(t, store, idea.ID)
	if got.LiveClaim() == nil || got.Claim.Session != "sess-b" || got.Deferred == nil || got.Deferred.Seen != 2 {
		t.Fatalf("merged idea: status %s claim %+v deferred %+v", got.Status, got.Claim, got.Deferred)
	}
}
