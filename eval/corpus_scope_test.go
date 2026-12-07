package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/sqliteindex"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// baitIDs are the ids of the extra curated records baitCorpus writes.
type baitIDs struct {
	idea, memo, takeaway string
}

// baitCorpus is syntheticCorpus plus a project state, an idea, a memo and a
// takeaway (curated kinds the live index holds) and bait the corpus run must
// neither touch nor index: a .git directory, brain.yaml, a mail dump, a file
// under dumps/ and a raw item. The dump and the item carry the unique word
// xylophone.
func baitCorpus(t *testing.T) (string, baitIDs) {
	t.Helper()
	ctx := context.Background()
	dir := syntheticCorpus(t)
	store, err := fsstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	if _, err := store.PutState(ctx, domain.State{ProjectID: "alpha", Goal: "Ship the zeppelin release", UpdatedAt: created}); err != nil {
		t.Fatal(err)
	}
	ideaID, err := domain.NewIdeaID(created, "harmonica-idea")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendIdea(ctx, domain.Idea{ID: ideaID, ProjectID: "alpha", Title: "Harmonica onboarding idea",
		Status: domain.IdeaOpen, Priority: domain.IdeaPriorityNormal, CreatedAt: created}); err != nil {
		t.Fatal(err)
	}
	memo, err := store.AppendMemo(ctx, domain.Memo{ProjectID: "alpha", Body: "Call about the ocarina invoice",
		Author: domain.MemoAuthorHuman, Source: domain.MemoSourceCLI})
	if err != nil {
		t.Fatal(err)
	}
	takeawayID, err := domain.NewTakeawayID(created, "Run the kazoo tests serially")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTakeaway(ctx, domain.Takeaway{
		ID: takeawayID, ProjectID: "alpha", Polarity: domain.TakeawayNegative,
		Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject, Status: domain.TakeawayProposed,
		Trigger: "Running the kazoo tests in parallel", Recommendation: "Run the kazoo tests serially",
		Confidence: 0.8, Seen: 1, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "test",
		Evidence:  []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abc1234"}},
		CreatedAt: created, UpdatedAt: created, Body: "The kazoo tests share one fixture.",
	}); err != nil {
		t.Fatal(err)
	}
	item := domain.Item{
		Ref:  domain.ItemRef{ConnectionID: "mailbox", ExternalID: "msg-1"},
		Kind: domain.ItemIssue, Title: "xylophone order", Body: "The xylophone arrives Monday.",
		CreatedAt: created, UpdatedAt: created, ObservedAt: created, ProjectID: "alpha",
	}.WithHash()
	if _, err := store.Items().Upsert(ctx, item); err != nil {
		t.Fatal(err)
	}
	writeBait(t, filepath.Join(dir, "mail", "2026", "xylophone.md"), "---\nproject_id: alpha\n---\nxylophone receipt\n")
	writeBait(t, filepath.Join(dir, "dumps", "xylophone.md"), "xylophone dump\n")
	writeBait(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeBait(t, filepath.Join(dir, "brain.yaml"), "mode: local\n")
	return dir, baitIDs{idea: ideaID, memo: memo.ID, takeaway: takeawayID}
}

func writeBait(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestBaitCorpusIsRealBait proves the dump and the raw item of baitCorpus are
// what a live reindex over the full store indexes. It runs on its own copy,
// because the full store takes a lock file in the data directory.
func TestBaitCorpusIsRealBait(t *testing.T) {
	dir, _ := baitCorpus(t)
	store, err := fsstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	index, err := sqliteindex.Open(filepath.Join(t.TempDir(), "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = index.Close() }()
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = t.TempDir()
	live := app.New(cfg, app.Dependencies{Store: store, Index: index, Sessions: store, Takeaways: store})
	result, err := live.Reindex(context.Background(), app.IndexOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if result.Dumps == 0 || result.Items == 0 || result.Ideas != 1 || result.Memos != 1 || result.Takeaways != 1 || result.States != 1 {
		t.Fatalf("live reindex = %+v", result)
	}
}

func TestRunCorpusIndexesTheLiveCuratedKindsAndNoBait(t *testing.T) {
	for _, hybrid := range []bool{false, true} {
		t.Run(map[bool]string{false: "lexical", true: "hybrid"}[hybrid], func(t *testing.T) {
			// Arrange
			dir, ids := baitCorpus(t)
			before := treeDigest(t, dir)
			file := mustTasks(t, `{"version":1,"queries":[
				{"id":"idea","project":"alpha","query":"harmonica onboarding","expected_id":"`+ids.idea+`"},
				{"id":"memo","project":"alpha","query":"ocarina invoice","expected_id":"`+ids.memo+`"},
				{"id":"takeaway","project":"alpha","query":"kazoo tests","expected_id":"`+ids.takeaway+`"},
				{"id":"state","project":"alpha","query":"zeppelin release","expected_id":"state:alpha"},
				{"id":"bait","project":"alpha","query":"xylophone","expected_id":"note-alpha-theme"}]}`)

			// Act
			report, err := RunCorpus(context.Background(), dir, file, CorpusOptions{RunOptions: RunOptions{Hybrid: hybrid}})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			// 6 records + state + idea + memo + takeaway; no dump, no item.
			if report.Run.RecordsIndexed != 10 || !reflect.DeepEqual(report.Run.IndexedKinds, CorpusIndexedKinds) {
				t.Fatalf("run = %+v", report.Run)
			}
			if report.Tasks[3].FirstExpectedRank != 1 {
				t.Fatalf("state task = %+v", report.Tasks[3])
			}
			if hits := report.Tasks[4].Hits; len(hits) != 0 {
				t.Fatalf("bait query found %v", hits)
			}
			if after := treeDigest(t, dir); !reflect.DeepEqual(before, after) {
				t.Fatalf("the corpus changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestRunCorpusRejectsAStateOfAnotherProject(t *testing.T) {
	dir, _ := baitCorpus(t)
	file := mustTasks(t, `{"version":1,"queries":[{"id":"s","project":"beta","query":"zeppelin","expected_id":"state:alpha"}]}`)
	_, err := RunCorpus(context.Background(), dir, file, CorpusOptions{})
	var labels *LabelError
	if !errors.As(err, &labels) || labels.Problems[0].ID != "state:alpha" {
		t.Fatalf("err = %v", err)
	}
}

func TestRunCorpusReportsAFailedRemoval(t *testing.T) {
	// Arrange
	dir := syntheticCorpus(t)
	root := t.TempDir()
	removeWorkDir = func(string) error { return errors.New("injected") }
	defer func() { removeWorkDir = os.RemoveAll }()

	// Act
	report, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks), CorpusOptions{TempRoot: root})

	// Assert
	var cleanup *CleanupError
	if !errors.As(err, &cleanup) || !strings.HasPrefix(cleanup.Dir, root) || report.TasksRun != 5 {
		t.Fatalf("err = %v, report tasks %d", err, report.TasksRun)
	}
	if !strings.Contains(err.Error(), "could not remove") {
		t.Fatalf("message = %q", err)
	}
}

// failingEmbedder returns hash-v1's space but fails every embedding request.
type failingEmbedder struct {
	ports.Embedder
}

func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Message: "injected"}
}

func TestRunCorpusRemovesTheWorkDirectoryAfterAnEmbedderFailure(t *testing.T) {
	dir := syntheticCorpus(t)
	root := t.TempDir()
	_, err := RunCorpus(context.Background(), dir, mustTasks(t, syntheticTasks), CorpusOptions{
		TempRoot: root, RunOptions: RunOptions{Hybrid: true, Embedder: failingEmbedder{Embedder: NewHashEmbedder(HashEmbedderDim)}},
	})
	if err == nil {
		t.Fatal("a failing embedder succeeded")
	}
	requireEmptyDir(t, root)
}

func TestRunCorpusProjectWithoutTasksIsAUsageError(t *testing.T) {
	_, err := RunCorpus(context.Background(), syntheticCorpus(t), mustTasks(t, syntheticTasks), CorpusOptions{Project: "gamma"})
	if !errors.Is(err, ErrNoProjectTasks) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseTasksStripsAByteOrderMark(t *testing.T) {
	raw := "\xEF\xBB\xBF" + `{"version":1,"queries":[{"project":"p","query":"q","expected_id":"note-a"}]}`
	bom, err := ParseTasks([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	plain := mustTasks(t, raw[3:])
	if bom.Digest != plain.Digest {
		t.Fatal("the byte-order mark changes the digest")
	}
}

// TestReadOnlyStoreCapabilities proves the corpus view reads ideas, memos,
// sessions and takeaways but offers none of the capabilities through which
// a reindex would write next to the records or read raw items or dumps, and
// that every write fails.
func TestReadOnlyStoreCapabilities(t *testing.T) {
	var store any = readOnlyStore{}
	forbidden := map[string]bool{
		"index-repair lock": implements[interface {
			TryLockIndexRepair(context.Context) (func(), bool, error)
		}](store),
		"dumps":         implements[ports.DumpLister](store),
		"raw items":     implements[app.ItemZone](store),
		"record editor": implements[ports.RecordEditor](store),
		"sync lock":     implements[ports.SyncLocker](store),
		"state updater": implements[ports.StateUpdater](store),
	}
	for name, present := range forbidden {
		if present {
			t.Errorf("the corpus view exposes %s", name)
		}
	}
	if !implements[ports.IdeaStore](store) || !implements[ports.MemoStore](store) {
		t.Error("the corpus view does not read ideas and memos")
	}
	ctx := context.Background()
	view, sessions, takeaways := readOnlyStore{}, readOnlySessions{}, readOnlyTakeaways{}
	writes := map[string]error{
		"AppendNote":     second(view.AppendNote(ctx, domain.Note{})),
		"PutProject":     view.PutProject(ctx, domain.Project{}),
		"AppendIdea":     second(view.AppendIdea(ctx, domain.Idea{})),
		"UpdateIdea":     view.UpdateIdea(ctx, domain.Idea{}),
		"MutateIdea":     second(view.MutateIdea(ctx, "", time.Time{}, nil)),
		"TrashIdea":      view.TrashIdea(ctx, "", ""),
		"AppendMemo":     second(view.AppendMemo(ctx, domain.Memo{})),
		"MutateMemo":     second(view.MutateMemo(ctx, "", time.Time{}, nil)),
		"TrashMemo":      view.TrashMemo(ctx, "", ""),
		"MutateSession":  second(sessions.MutateSession(ctx, "", "", time.Time{}, nil)),
		"CreateTakeaway": second(takeaways.CreateTakeaway(ctx, domain.Takeaway{})),
		"MutateTakeaway": second(takeaways.MutateTakeaway(ctx, "", "", time.Time{}, nil)),
	}
	if _, _, err := sessions.CreateSession(ctx, domain.Session{}); !errors.Is(err, errCorpusReadOnly) {
		t.Errorf("CreateSession err = %v", err)
	}
	for name, err := range writes {
		if !errors.Is(err, errCorpusReadOnly) {
			t.Errorf("%s err = %v", name, err)
		}
	}
}

func implements[T any](value any) bool {
	_, ok := value.(T)
	return ok
}

func second[T any](_ T, err error) error { return err }
