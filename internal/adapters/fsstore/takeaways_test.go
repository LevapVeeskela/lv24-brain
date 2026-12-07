package fsstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/takeawayfile"
)

var takeawayTime = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func takeawayTestID(n int) string {
	return fmt.Sprintf("tk-2026-12-06-run-tests-serially-01jd%022d", n)
}

// newTakeaway is a valid proposed takeaway of projectID ("" is global).
func newTakeaway(n int, projectID string) domain.Takeaway {
	scope := domain.TakeawayScopeProject
	if projectID == "" {
		scope = domain.TakeawayScopeGlobal
	}
	return domain.Takeaway{
		ID: takeawayTestID(n), ProjectID: projectID, Polarity: domain.TakeawayNegative,
		Category: domain.TakeawayTooling, Scope: scope, Status: domain.TakeawayProposed,
		Trigger:        "Running the Postgres integration packages in parallel",
		Recommendation: "Run them with -p 1; the packages share one database",
		Confidence:     0.8, Seen: 1, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence:  []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "def5678"}},
		CreatedAt: takeawayTime, UpdatedAt: takeawayTime,
		Body: "Two packages raced on the shared test database.",
	}
}

func newTakeawayStore(t *testing.T) (*Store, *sessionClock, string) {
	t.Helper()
	store := newTestStore(t)
	clock := &sessionClock{at: takeawayTime.Add(time.Hour)}
	store.now = clock.now
	return store, clock, seedProject(t, store).ID
}

func createTakeaway(t *testing.T, store *Store, takeaway domain.Takeaway) domain.Takeaway {
	t.Helper()
	stored, err := store.CreateTakeaway(context.Background(), takeaway)
	if err != nil {
		t.Fatalf("CreateTakeaway: %v", err)
	}
	return stored
}

func takeawayPath(store *Store, projectID, id string) string {
	if projectID == "" {
		return filepath.Join(store.Root(), "global", "takeaways", id+".md")
	}
	return filepath.Join(store.Root(), "projects", projectID, "takeaways", id+".md")
}

func writeTakeawayBytes(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func encodeTakeaway(t *testing.T, takeaway domain.Takeaway) []byte {
	t.Helper()
	raw, err := takeawayfile.Encode(takeaway)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return raw
}

func TestCreateAndGetTakeawayInProjectAndGlobal(t *testing.T) {
	store, _, projectID := newTakeawayStore(t)
	ctx := context.Background()
	cases := []struct {
		name      string
		projectID string
	}{
		{"project", projectID},
		{"global", ""},
	}
	for n, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			takeaway := newTakeaway(n+1, tc.projectID)

			// Act
			stored := createTakeaway(t, store, takeaway)
			byProject, projectErr := store.GetTakeaway(ctx, tc.projectID, takeaway.ID)
			anywhere, anywhereErr := store.GetTakeaway(ctx, "", takeaway.ID)

			// Assert
			if projectErr != nil || anywhereErr != nil {
				t.Fatalf("GetTakeaway = %v / %v", projectErr, anywhereErr)
			}
			if want := takeawayfile.Canonical(takeaway); !reflect.DeepEqual(stored, want) {
				t.Fatalf("stored =\n%+v\nwant\n%+v", stored, want)
			}
			if !reflect.DeepEqual(byProject, stored) || !reflect.DeepEqual(anywhere, stored) {
				t.Fatalf("Get differs from the created takeaway")
			}
			raw, err := os.ReadFile(takeawayPath(store, tc.projectID, takeaway.ID))
			if err != nil || string(raw) != string(encodeTakeaway(t, takeaway)) {
				t.Fatalf("file = %q, %v; want the codec bytes", raw, err)
			}
		})
	}
}

func TestCreateTakeawayFillsTimesAndRefuses(t *testing.T) {
	store, clock, projectID := newTakeawayStore(t)
	ctx := context.Background()

	// A zero time is the store clock.
	fresh := newTakeaway(1, projectID)
	fresh.CreatedAt, fresh.UpdatedAt = time.Time{}, time.Time{}
	stored := createTakeaway(t, store, fresh)
	if !stored.CreatedAt.Equal(clock.at) || !stored.UpdatedAt.Equal(clock.at) {
		t.Fatalf("times = %v / %v, want the store clock %v", stored.CreatedAt, stored.UpdatedAt, clock.at)
	}

	cases := []struct {
		name  string
		input domain.Takeaway
		check func(error) bool
	}{
		{"existing id", newTakeaway(1, projectID), func(err error) bool { return errors.Is(err, domain.ErrConflict) }},
		{"unregistered project", newTakeaway(2, "unknown"), func(err error) bool { return errors.Is(err, domain.ErrNotFound) }},
		{"invalid takeaway", func() domain.Takeaway {
			takeaway := newTakeaway(3, projectID)
			takeaway.Polarity = "neutral"
			return takeaway
		}(), func(err error) bool {
			code, ok := domain.TakeawayErrorCodeOf(err)
			return ok && code == domain.TakeawayCodeUnknownPolarity
		}},
		{"escaping project id", func() domain.Takeaway {
			takeaway := newTakeaway(4, "../escape")
			return takeaway
		}(), func(err error) bool { return errors.Is(err, domain.ErrValidation) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := store.CreateTakeaway(ctx, tc.input)

			// Assert
			if !tc.check(err) {
				t.Fatalf("CreateTakeaway err = %v", err)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(store.Root(), "projects", "unknown")); !os.IsNotExist(err) {
		t.Fatalf("a refused create left a directory behind: %v", err)
	}
}

func TestGetTakeawayErrors(t *testing.T) {
	store, _, projectID := newTakeawayStore(t)
	ctx := context.Background()
	duplicate := newTakeaway(1, projectID)
	createTakeaway(t, store, duplicate)
	globalCopy := duplicate
	globalCopy.ProjectID, globalCopy.Scope = "", domain.TakeawayScopeGlobal
	writeTakeawayBytes(t, takeawayPath(store, "", duplicate.ID), encodeTakeaway(t, globalCopy))
	wrongKind := newTakeaway(2, projectID)
	writeTakeawayBytes(t, takeawayPath(store, projectID, wrongKind.ID),
		[]byte(strings.Replace(string(encodeTakeaway(t, wrongKind)), "kind: takeaway", "kind: note", 1)))
	empty := takeawayTestID(3)
	writeTakeawayBytes(t, takeawayPath(store, projectID, empty), nil)

	cases := []struct {
		name      string
		projectID string
		id        string
		check     func(error) bool
	}{
		{"bad id", "", "not-a-takeaway", func(err error) bool {
			code, ok := domain.TakeawayErrorCodeOf(err)
			return ok && code == domain.TakeawayCodeInvalidID
		}},
		{"missing", projectID, takeawayTestID(9), func(err error) bool { return errors.Is(err, domain.ErrNotFound) }},
		{"missing anywhere", "", takeawayTestID(9), func(err error) bool { return errors.Is(err, domain.ErrNotFound) }},
		{"in two places", "", duplicate.ID, func(err error) bool {
			return errors.Is(err, domain.ErrConflict) && strings.Contains(err.Error(), "global, project "+projectID)
		}},
		{"unregistered project", "unknown", duplicate.ID, func(err error) bool { return errors.Is(err, domain.ErrNotFound) }},
		{"wrong kind", projectID, wrongKind.ID, isProblem},
		{"empty file", projectID, empty, isProblem},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := store.GetTakeaway(ctx, tc.projectID, tc.id)

			// Assert
			if !tc.check(err) {
				t.Fatalf("GetTakeaway err = %v", err)
			}
		})
	}
}

func isProblem(err error) bool {
	var problem *domain.ProblemError
	return errors.As(err, &problem) && problem.Kind == ports.RecordTakeaway
}

// A file whose project_id or file name does not match its place is a problem,
// never served as a takeaway of that place.
func TestReadTakeawayRefusesMisplacedFiles(t *testing.T) {
	store, _, projectID := newTakeawayStore(t)
	ctx := context.Background()
	global := newTakeaway(1, "")
	writeTakeawayBytes(t, takeawayPath(store, projectID, global.ID), encodeTakeaway(t, global))
	project := newTakeaway(2, projectID)
	writeTakeawayBytes(t, takeawayPath(store, "", project.ID), encodeTakeaway(t, project))
	renamed := newTakeaway(3, projectID)
	writeTakeawayBytes(t, takeawayPath(store, projectID, takeawayTestID(4)), encodeTakeaway(t, renamed))

	cases := []struct {
		name, projectID, id, reason string
	}{
		{"global file in a project", projectID, global.ID, "does not belong"},
		{"project file in global", "", project.ID, "does not belong"},
		{"renamed file", projectID, takeawayTestID(4), "does not match id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.GetTakeaway(ctx, tc.projectID, tc.id)
			var problem *domain.ProblemError
			if !errors.As(err, &problem) || !strings.Contains(problem.Reason, tc.reason) {
				t.Fatalf("GetTakeaway err = %v, want a problem mentioning %q", err, tc.reason)
			}
		})
	}
}

// Read repair is in memory: the stored file keeps its bytes until a write.
func TestReadTakeawayRepairsInMemoryOnly(t *testing.T) {
	// Arrange
	store, _, projectID := newTakeawayStore(t)
	takeaway := newTakeaway(1, projectID)
	takeaway.ReinforcedBy = []string{"native-2", "native-3"}
	raw := []byte(strings.Replace(string(encodeTakeaway(t, takeaway)), "seen: 3\n", "seen: 1\n", 1))
	path := takeawayPath(store, projectID, takeaway.ID)
	writeTakeawayBytes(t, path, raw)

	// Act
	got, err := store.GetTakeaway(context.Background(), projectID, takeaway.ID)

	// Assert
	if err != nil || got.Seen != 3 {
		t.Fatalf("GetTakeaway = seen %d, %v; want the floor 3", got.Seen, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(raw) {
		t.Fatal("a read rewrote the file")
	}
}

func TestReadTakeawayAcceptsCRLF(t *testing.T) {
	store, _, projectID := newTakeawayStore(t)
	takeaway := newTakeaway(1, projectID)
	crlf := strings.ReplaceAll(string(encodeTakeaway(t, takeaway)), "\n", "\r\n")
	writeTakeawayBytes(t, takeawayPath(store, projectID, takeaway.ID), []byte(crlf))

	got, err := store.GetTakeaway(context.Background(), projectID, takeaway.ID)

	if err != nil || !reflect.DeepEqual(got, takeawayfile.Canonical(takeaway)) {
		t.Fatalf("GetTakeaway of a CRLF file = %+v, %v", got, err)
	}
}

func TestMutateTakeawayCompareAndSwapAndRevision(t *testing.T) {
	// Arrange
	store, clock, projectID := newTakeawayStore(t)
	ctx := context.Background()
	stored := createTakeaway(t, store, newTakeaway(1, projectID))
	clock.at = stored.UpdatedAt // a write in the same second still moves the revision

	// Act
	reinforced, err := store.MutateTakeaway(ctx, "", stored.ID, stored.UpdatedAt, func(t *domain.Takeaway) error {
		next, _, reinforceErr := domain.ReinforceTakeaway(*t, "native-2", nil, t.UpdatedAt)
		*t = next
		return reinforceErr
	})
	_, staleErr := store.MutateTakeaway(ctx, projectID, stored.ID, stored.UpdatedAt, func(*domain.Takeaway) error { return nil })
	later := reinforced.UpdatedAt.Add(time.Hour)
	explicit, explicitErr := store.MutateTakeaway(ctx, projectID, stored.ID, time.Time{}, func(t *domain.Takeaway) error {
		t.Helpful.Up++
		t.UpdatedAt = later
		return nil
	})

	// Assert
	if err != nil || reinforced.Seen != 2 || !reflect.DeepEqual(reinforced.ReinforcedBy, []string{"native-2"}) {
		t.Fatalf("reinforce = %+v, %v", reinforced, err)
	}
	if !reinforced.UpdatedAt.Equal(stored.UpdatedAt.Add(time.Second)) {
		t.Fatalf("updated_at = %v, want one second past %v", reinforced.UpdatedAt, stored.UpdatedAt)
	}
	var conflict *domain.RevisionConflictError
	if !errors.As(staleErr, &conflict) {
		t.Fatalf("stale MutateTakeaway err = %v, want a revision conflict", staleErr)
	}
	if explicitErr != nil || !explicit.UpdatedAt.Equal(later) || explicit.Helpful.Up != 1 {
		t.Fatalf("explicit updated_at = %+v, %v; want %v kept", explicit, explicitErr, later)
	}
	if got, _ := store.GetTakeaway(ctx, projectID, stored.ID); !reflect.DeepEqual(got, explicit) {
		t.Fatalf("stored = %+v, want %+v", got, explicit)
	}
}

func TestMutateTakeawayRefusals(t *testing.T) {
	store, _, projectID := newTakeawayStore(t)
	ctx := context.Background()
	stored := createTakeaway(t, store, newTakeaway(1, projectID))
	before, err := os.ReadFile(takeawayPath(store, projectID, stored.ID))
	if err != nil {
		t.Fatal(err)
	}
	errMutate := errors.New("mutate failed")
	cases := []struct {
		name   string
		mutate func(*domain.Takeaway) error
		check  func(error) bool
	}{
		{"id", func(t *domain.Takeaway) error { t.ID = takeawayTestID(2); return nil }, isValidation("takeaway.id")},
		{"project", func(t *domain.Takeaway) error { t.ProjectID = "other"; return nil }, isValidation("takeaway.projectId")},
		{"scope", func(t *domain.Takeaway) error { t.Scope = domain.TakeawayScopeHarness; return nil }, isValidation("takeaway.scope")},
		{"origin", func(t *domain.Takeaway) error { t.Origin = domain.TakeawayOriginHuman; return nil }, isValidation("takeaway.origin")},
		{"session", func(t *domain.Takeaway) error { t.Session = "native-9"; return nil }, isValidation("takeaway.session")},
		{"harness", func(t *domain.Takeaway) error { t.Harness = "codex"; return nil }, isValidation("takeaway.harness")},
		{"created_at", func(t *domain.Takeaway) error { t.CreatedAt = t.CreatedAt.Add(-time.Hour); return nil }, isValidation("takeaway.createdAt")},
		{"transition", func(t *domain.Takeaway) error { t.Status = domain.TakeawayRetired; return nil }, isCode(domain.TakeawayCodeInvalidTransition)},
		{"invalid result", func(t *domain.Takeaway) error { t.Evidence = nil; return nil }, isCode(domain.TakeawayCodeMissingEvidence)},
		{"mutate error", func(*domain.Takeaway) error { return errMutate }, func(err error) bool { return err == errMutate }},
		{"missing", nil, func(err error) bool { return errors.Is(err, domain.ErrValidation) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := store.MutateTakeaway(ctx, projectID, stored.ID, time.Time{}, tc.mutate)

			// Assert
			if !tc.check(err) {
				t.Fatalf("MutateTakeaway err = %v", err)
			}
			if !reflect.DeepEqual(got, domain.Takeaway{}) {
				t.Fatalf("refused mutate returned %+v, want zero", got)
			}
			if after, _ := os.ReadFile(takeawayPath(store, projectID, stored.ID)); string(after) != string(before) {
				t.Fatal("a refused mutate changed the file")
			}
		})
	}
	if _, err := store.MutateTakeaway(ctx, projectID, takeawayTestID(9), time.Time{}, func(*domain.Takeaway) error { return nil }); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("MutateTakeaway of a missing id err = %v, want ErrNotFound", err)
	}
}

func isValidation(field string) func(error) bool {
	return func(err error) bool {
		var validation *domain.ValidationError
		return errors.As(err, &validation) && validation.Field == field
	}
}

func isCode(code domain.TakeawayErrorCode) func(error) bool {
	return func(err error) bool {
		got, ok := domain.TakeawayErrorCodeOf(err)
		return ok && got == code
	}
}

func TestListTakeawaysFiltersOrderAndProblems(t *testing.T) {
	// Arrange
	store, _, projectID := newTakeawayStore(t)
	ctx := context.Background()
	older := newTakeaway(1, projectID)
	newer := newTakeaway(2, projectID)
	newer.UpdatedAt = takeawayTime.Add(time.Minute)
	newer.Polarity = domain.TakeawayPositive
	sameTime := newTakeaway(3, projectID)
	sameTime.UpdatedAt = newer.UpdatedAt
	global := newTakeaway(4, "")
	for _, takeaway := range []domain.Takeaway{older, newer, sameTime, global} {
		createTakeaway(t, store, takeaway)
	}
	orphan := newTakeaway(5, "orphan")
	writeTakeawayBytes(t, takeawayPath(store, "orphan", orphan.ID), encodeTakeaway(t, orphan))
	broken := takeawayPath(store, projectID, takeawayTestID(6))
	brokenBytes := []byte("---\nkind: takeaway\nschema_version: 9\n---\n")
	writeTakeawayBytes(t, broken, brokenBytes)

	cases := []struct {
		name     string
		filter   ports.TakeawayFilter
		want     []string
		problems int
	}{
		{"everything", ports.TakeawayFilter{}, []string{newer.ID, sameTime.ID, older.ID, global.ID, orphan.ID}, 1},
		{"project only", ports.TakeawayFilter{ProjectID: projectID}, []string{newer.ID, sameTime.ID, older.ID}, 1},
		{"project and global", ports.TakeawayFilter{ProjectID: projectID, IncludeGlobal: true},
			[]string{newer.ID, sameTime.ID, older.ID, global.ID}, 1},
		{"global only", ports.TakeawayFilter{Scope: domain.TakeawayScopeGlobal}, []string{global.ID}, 0},
		{"polarity", ports.TakeawayFilter{Polarity: domain.TakeawayPositive}, []string{newer.ID}, 1},
		{"status", ports.TakeawayFilter{Status: domain.TakeawayAccepted}, []string{}, 1},
		{"limit", ports.TakeawayFilter{ProjectID: projectID, Limit: 2}, []string{newer.ID, sameTime.ID}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, problems, err := store.ListTakeaways(ctx, tc.filter)

			// Assert
			if err != nil {
				t.Fatalf("ListTakeaways: %v", err)
			}
			ids := make([]string, 0, len(got))
			for _, takeaway := range got {
				ids = append(ids, takeaway.ID)
			}
			if !reflect.DeepEqual(ids, tc.want) {
				t.Fatalf("ids = %v, want %v", ids, tc.want)
			}
			if len(problems) != tc.problems {
				t.Fatalf("problems = %+v, want %d", problems, tc.problems)
			}
			if tc.problems > 0 && (problems[0].Path != broken || !strings.Contains(problems[0].Reason, "newer engine")) {
				t.Fatalf("problem = %+v", problems[0])
			}
		})
	}
	if after, _ := os.ReadFile(broken); string(after) != string(brokenBytes) {
		t.Fatal("a problem file was rewritten")
	}
	if _, _, err := store.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: "unknown"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ListTakeaways of an unregistered project err = %v, want ErrNotFound", err)
	}
}
