package app_test

import (
	"context"
	"errors"
	"path/filepath"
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

// backlogFixture is a local brain with a Markdown store, a SQLite index, a
// proposal queue and a clock the test moves.
type backlogFixture struct {
	app   *app.App
	store *fsstore.Store
	clock time.Time
}

var (
	sessionOne = app.IdeaActor{Session: "sess-one", Harness: "claude"}
	sessionTwo = app.IdeaActor{Session: "sess-two", Harness: "codex"}
	owner      = app.IdeaActor{}
)

func newBacklogFixture(t *testing.T, tune ...func(*config.BrainConfig)) *backlogFixture {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1", "p2"} {
		if err := store.PutProject(context.Background(), domain.Project{ID: id, Name: id, Kind: domain.ProjectKindOther}); err != nil {
			t.Fatal(err)
		}
	}
	index, err := sqliteindex.Open(filepath.Join(dataDir, "index", "brain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = index.Close() })
	f := &backlogFixture{store: store, clock: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	cfg.MachineID = "test-machine"
	for _, apply := range tune {
		apply(&cfg)
	}
	f.app = app.New(cfg, app.Dependencies{
		Store: store, Index: index, Proposals: store,
		Now: func() time.Time { return f.clock },
	})
	return f
}

func (f *backlogFixture) add(t *testing.T, input app.IdeaInput) domain.Idea {
	t.Helper()
	if input.ProjectID == "" {
		input.ProjectID = "p1"
	}
	result, err := f.app.AddIdea(context.Background(), input)
	if err != nil {
		t.Fatalf("AddIdea: %v", err)
	}
	return result.Idea
}

func (f *backlogFixture) get(t *testing.T, id string) domain.Idea {
	t.Helper()
	idea, err := f.app.GetIdea(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return idea
}

// Acceptance 2: match finds a someday idea by its text and nothing for
// unrelated text.
func TestIdeaMatchFindsSomedayAndNothingForUnrelated(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	someday := f.add(t, app.IdeaInput{Title: "Rework the export filter for invoices", Status: domain.IdeaSomeday})
	f.add(t, app.IdeaInput{Title: "Rotate the signing key", Body: "Quarterly rotation."})
	f.add(t, app.IdeaInput{Title: "Rework the export filter in p2", ProjectID: "p2"})

	result, err := f.app.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: "p1", Text: someday.Title})
	if err != nil {
		t.Fatalf("MatchIdeas: %v", err)
	}
	if len(result.Matches) == 0 || result.Matches[0].Idea.ID != someday.ID {
		t.Fatalf("match = %+v, want %s first", result.Matches, someday.ID)
	}
	for _, match := range result.Matches {
		if match.Idea.ProjectID != "p1" {
			t.Fatalf("match left the project: %+v", match.Idea)
		}
	}
	unrelated, err := f.app.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: "p1", Text: "quantum gardening tulips"})
	if err != nil {
		t.Fatalf("MatchIdeas(unrelated): %v", err)
	}
	if len(unrelated.Matches) != 0 {
		t.Fatalf("unrelated text matched %+v", unrelated.Matches)
	}
}

func TestIdeaMatchCapsAndSkipsTerminal(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	for i := 0; i < 14; i++ {
		f.add(t, app.IdeaInput{Title: "Export filter variant " + string(rune('a'+i))})
	}
	done := f.add(t, app.IdeaInput{Title: "Export filter finished", Status: domain.IdeaDone})
	result, err := f.app.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: "p1", Text: "export filter", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Matches) != app.MaxIdeaMatchLimit {
		t.Fatalf("match returned %d, want the cap %d", len(result.Matches), app.MaxIdeaMatchLimit)
	}
	for _, match := range result.Matches {
		if match.Idea.ID == done.ID {
			t.Fatal("a done idea was matched")
		}
	}
	defaulted, _ := f.app.MatchIdeas(ctx, app.IdeaMatchOptions{ProjectID: "p1", Text: "export filter"})
	if len(defaulted.Matches) != app.DefaultIdeaMatchLimit {
		t.Fatalf("default cap = %d", len(defaulted.Matches))
	}
}

func TestIdeaMatchWithoutIndexIsEmptyWithNote(t *testing.T) {
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutProject(context.Background(), domain.Project{ID: "p1", Name: "p1", Kind: domain.ProjectKindOther}); err != nil {
		t.Fatal(err)
	}
	a := app.New(config.Default(), app.Dependencies{Store: store})
	if _, err := a.AddIdea(context.Background(), app.IdeaInput{ProjectID: "p1", Title: "Export filter"}); err != nil {
		t.Fatal(err)
	}
	result, err := a.MatchIdeas(context.Background(), app.IdeaMatchOptions{ProjectID: "p1", Text: "export filter"})
	if err != nil {
		t.Fatalf("MatchIdeas without an index must not fail: %v", err)
	}
	if len(result.Matches) != 0 || result.Note == "" {
		t.Fatalf("result = %+v, want empty with a note", result)
	}
}

// Acceptance 3: a second session is refused and told the holder; after the
// stale limit the start succeeds with and without take-over.
func TestIdeaStartClaimConflictAndStaleTakeOver(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Add the retry", Status: domain.IdeaSomeday})

	started, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne})
	if err != nil {
		t.Fatalf("StartIdea(one): %v", err)
	}
	claim := started.Idea.Claim
	if started.Idea.Status != domain.IdeaDoing || claim == nil || claim.Session != "sess-one" ||
		claim.Machine != "test-machine" || claim.From != domain.IdeaSomeday {
		t.Fatalf("started = %s %+v", started.Idea.Status, claim)
	}

	_, err = f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionTwo})
	var conflict *app.IdeaClaimConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), "sess-one") {
		t.Fatalf("StartIdea(two) = %v, want a conflict naming the holder", err)
	}

	taken, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionTwo, TakeOver: true})
	if err != nil || taken.Previous == nil || taken.Previous.Session != "sess-one" || taken.Idea.Claim.Session != "sess-two" {
		t.Fatalf("take-over = %+v, %v", taken, err)
	}
	if taken.Idea.Claim.From != domain.IdeaSomeday {
		t.Fatalf("take-over lost the original status: %+v", taken.Idea.Claim)
	}

	f.clock = f.clock.Add(domain.IdeaClaimStaleAfter)
	stale, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne})
	if err != nil || stale.Idea.Claim.Session != "sess-one" {
		t.Fatalf("start after the stale limit = %+v, %v", stale, err)
	}
}

func TestIdeaStartRefusesTerminal(t *testing.T) {
	f := newBacklogFixture(t)
	idea := f.add(t, app.IdeaInput{Title: "Finished thing", Status: domain.IdeaDone})
	if _, err := f.app.StartIdea(context.Background(), app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("start of a done idea = %v", err)
	}
}

func TestIdeaReleaseRules(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Rework the export filter", Status: domain.IdeaSomeday})
	if _, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: idea.ID, Actor: sessionOne}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("release of an unclaimed idea = %v", err)
	}
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: idea.ID, Actor: sessionTwo}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("release by another session = %v", err)
	}
	released, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: idea.ID, Actor: sessionOne})
	if err != nil || released.Status != domain.IdeaSomeday || released.Claim != nil {
		t.Fatalf("holder release = %s %+v %v", released.Status, released.Claim, err)
	}

	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(domain.IdeaClaimStaleAfter + time.Hour)
	if released, err := f.app.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: idea.ID, Actor: sessionTwo}); err != nil || released.Claim != nil {
		t.Fatalf("release of a stale claim by anyone = %+v %v", released.Claim, err)
	}
}

// Acceptance 5: done by an agent needs its own claim and stays unconfirmed;
// confirm is refused for an agent session and works for the owner.
func TestIdeaDoneByAgentAndConfirm(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Add the retry"})

	_, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: sessionOne, Commit: "abc1234"})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("agent done on an unclaimed idea = %v", err)
	}
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionTwo}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: sessionOne}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("agent done on another session's claim = %v", err)
	}
	if _, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: sessionTwo, Commit: "xyz"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("done with a bad commit = %v", err)
	}
	done, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: sessionTwo, Commit: "ABCDEF12", Note: "shipped"})
	if err != nil {
		t.Fatalf("agent done on its claim: %v", err)
	}
	if done.Status != domain.IdeaDone || done.Claim != nil || done.Completion == nil ||
		done.Completion.By != domain.IdeaCompletedByAgent || done.Completion.Confirmed ||
		done.Completion.Commit != "abcdef12" || done.Completion.Session != "sess-two" || done.CompletionNote != "shipped" {
		t.Fatalf("agent completion = %s %+v note %q", done.Status, done.Completion, done.CompletionNote)
	}

	if _, err := f.app.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{idea.ID}, Actor: sessionTwo}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("confirm by an agent session = %v", err)
	}
	confirmed, err := f.app.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{idea.ID}, Actor: owner})
	if err != nil || len(confirmed.Changed) != 1 || !confirmed.Changed[0].Completion.Confirmed {
		t.Fatalf("owner confirm = %+v %v", confirmed, err)
	}
	again, err := f.app.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{idea.ID}, Actor: owner})
	if err != nil || len(again.Changed) != 0 || len(again.Skipped) != 1 {
		t.Fatalf("second confirm = %+v %v", again, err)
	}
}

func TestIdeaDoneByOwnerIsConfirmedAndReopenClears(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Owner task"})
	done, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: owner, Commit: "1234567"})
	if err != nil || done.Completion == nil || done.Completion.By != domain.IdeaCompletedByOwner || !done.Completion.Confirmed {
		t.Fatalf("owner done = %+v %v", done.Completion, err)
	}
	reopened, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: ideaStatus(domain.IdeaOpen)})
	if err != nil || reopened.Idea.Completion != nil || reopened.Idea.Claim != nil {
		t.Fatalf("reopen kept backlog keys: %+v %v", reopened.Idea, err)
	}
}

func TestIdeaStatusEditAwayFromDoingClearsClaim(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Claimed then parked"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	parked, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: ideaStatus(domain.IdeaSomeday)})
	if err != nil || parked.Idea.Claim != nil {
		t.Fatalf("status edit kept the claim: %+v %v", parked.Idea.Claim, err)
	}
}

// Acceptance 4: defer writes an unreviewed agent idea, the sixth of one
// session is refused and the same title twice gives one item with seen 2.
func TestIdeaDeferCapDuplicateAndProvenance(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "No session", Why: "x", Actor: owner}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("defer without a session = %v", err)
	}
	if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "No why", Actor: sessionOne}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("defer without why = %v", err)
	}

	first, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Cache the registry lookups", Why: "seen while profiling sync", Actor: sessionOne})
	if err != nil || first.Duplicate {
		t.Fatalf("DeferIdea: %+v %v", first, err)
	}
	idea := first.Idea
	if idea.Status != domain.IdeaSomeday || idea.Priority != domain.IdeaPriorityLow ||
		idea.Provenance.Origin != domain.OriginAgent || idea.Provenance.Reviewed ||
		idea.Deferred == nil || idea.Deferred.Seen != 1 || !idea.AwaitingAcceptance() {
		t.Fatalf("deferred idea = %+v", idea)
	}

	f.clock = f.clock.Add(time.Hour)
	again, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "cache the registry lookups!", Why: "again", Actor: sessionTwo})
	if err != nil || !again.Duplicate || again.Idea.ID != idea.ID || again.Idea.Deferred.Seen != 2 ||
		!again.Idea.Deferred.LastSeenAt.Equal(f.clock.Truncate(time.Second)) {
		t.Fatalf("duplicate defer = %+v %v", again, err)
	}
	list, _ := f.app.ListIdeas(ctx, app.IdeaListOptions{ProjectID: "p1", Statuses: []domain.IdeaStatus{domain.IdeaSomeday}})
	if len(list.Ideas) != 1 {
		t.Fatalf("duplicate created a second idea: %d", len(list.Ideas))
	}

	for i := 2; i <= app.MaxIdeaDefersPerSession; i++ {
		title := []string{"", "", "Split the doctor checks", "Document the merge driver", "Trim the hook budget", "Rename the outbox table"}[i]
		if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: title, Why: "later", Actor: sessionOne}); err != nil {
			t.Fatalf("defer %d: %v", i, err)
		}
	}
	if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p2", Title: "Sixth unrelated item", Why: "later", Actor: sessionOne}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("sixth defer of one session = %v", err)
	}
	if _, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p2", Title: "Another session item", Why: "later", Actor: sessionTwo}); err != nil {
		t.Fatalf("another session is not capped: %v", err)
	}

	withDue, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p2", Title: "Dated follow-up", Why: "later", DueDate: "2026-12-20", Priority: domain.IdeaPriorityHigh, Actor: sessionTwo})
	if err != nil || withDue.Idea.Status != domain.IdeaOpen || withDue.Idea.Priority != domain.IdeaPriorityHigh {
		t.Fatalf("defer with a due = %+v %v", withDue.Idea, err)
	}
}

func TestIdeaDeferDoesNotBumpOwnerIdeaOrDoneIdea(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	ownerIdea := f.add(t, app.IdeaInput{Title: "Rotate the signing key"})
	dup, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Rotate the signing key", Why: "x", Actor: sessionOne})
	if err != nil || !dup.Duplicate || dup.Idea.ID != ownerIdea.ID || dup.Idea.Deferred != nil {
		t.Fatalf("defer of the owner's idea = %+v %v", dup, err)
	}
	f.add(t, app.IdeaInput{Title: "Old finished work", Status: domain.IdeaDone})
	fresh, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Old finished work", Why: "regressed", Actor: sessionOne})
	if err != nil || fresh.Duplicate {
		t.Fatalf("a done idea must not block a new one: %+v %v", fresh, err)
	}
}

func TestIdeaAcceptRefusedForAgentAndAllForOwner(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	a, _ := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "First deferred item", Why: "x", Actor: sessionOne})
	b, _ := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Second deferred item text", Why: "y", Actor: sessionOne})
	if _, err := f.app.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{All: true, ProjectID: "p1", Actor: sessionOne}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("accept by an agent session = %v", err)
	}
	if _, err := f.app.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{All: true, Actor: owner}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("accept --all without a project = %v", err)
	}
	result, err := f.app.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{All: true, ProjectID: "p1", Actor: owner})
	if err != nil || len(result.Changed) != 2 {
		t.Fatalf("accept --all = %+v %v", result, err)
	}
	for _, id := range []string{a.Idea.ID, b.Idea.ID} {
		if idea := f.get(t, id); idea.AwaitingAcceptance() || !idea.Provenance.Reviewed {
			t.Fatalf("accepted idea %s still unreviewed", id)
		}
	}
}

func backlogPlanFixture(t *testing.T) (*backlogFixture, map[string]domain.Idea) {
	t.Helper()
	f := newBacklogFixture(t)
	ctx := context.Background()
	ids := map[string]domain.Idea{}
	ids["work"] = f.add(t, app.IdeaInput{Title: "Rework the export filter"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: ids["work"].ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	ids["stuck"] = f.add(t, app.IdeaInput{Title: "Abandoned migration"})
	f.clock = f.clock.Add(-4 * 24 * time.Hour)
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: ids["stuck"].ID, Actor: sessionTwo}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(4*24*time.Hour + 2*time.Hour)
	ids["today"] = f.add(t, app.IdeaInput{Title: "Rotate the key", DueDate: f.clock.In(time.Local).Format(domain.IdeaDateLayout)})
	ids["high"] = f.add(t, app.IdeaInput{Title: "Add the retry", Priority: domain.IdeaPriorityHigh})
	f.add(t, app.IdeaInput{Title: "Plain next one"})
	f.add(t, app.IdeaInput{Title: "Plain next two"})
	f.add(t, app.IdeaInput{Title: "Parked thing", Status: domain.IdeaSomeday})
	deferred, err := f.app.DeferIdea(ctx, app.IdeaDeferInput{ProjectID: "p1", Title: "Split the doctor checks", Why: "noticed", Actor: sessionOne})
	if err != nil {
		t.Fatal(err)
	}
	ids["deferred"] = deferred.Idea
	ids["agentdone"] = f.add(t, app.IdeaInput{Title: "Agent finished item"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: ids["agentdone"].ID, Actor: sessionOne}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: ids["agentdone"].ID, Actor: sessionOne, Commit: "abc1234"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "p1", Title: "Proposed from the inbox"}); err != nil {
		t.Fatal(err)
	}
	next, active := "ship the plan view", []string{"backlog"}
	if _, err := f.app.SetState(ctx, app.StateInput{ProjectID: "p1", NextAction: &next, Active: &active}); err != nil {
		t.Fatal(err)
	}
	return f, ids
}

// Acceptance 6: brain plan shows every section from a fixture.
func TestIdeaPlanSectionsAndText(t *testing.T) {
	f, ids := backlogPlanFixture(t)
	plan, err := f.app.IdeaPlan(context.Background(), app.IdeaPlanOptions{ProjectID: "p1"})
	if err != nil {
		t.Fatalf("IdeaPlan: %v", err)
	}
	if len(plan.InWork) != 2 || plan.NextCount != 4 || len(plan.Next) != 3 || plan.Later != 2 ||
		len(plan.FromAgents) != 1 || len(plan.Unconfirmed) != 1 || plan.InboxIdeaProposals != 1 ||
		len(plan.Stuck) != 1 || plan.Stuck[0].ID != ids["stuck"].ID || plan.NextAction != "ship the plan view" {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Next[0].ID != ids["today"].ID {
		t.Fatalf("next order = %s first, want the item due today", plan.Next[0].Title)
	}
	text := app.RenderIdeaPlan(plan, f.clock)
	for _, want := range []string{
		"p1 — backlog",
		"In work (2)      ▶ Abandoned migration · codex · 4 d · " + ids["stuck"].ID,
		"▶ Rework the export filter · claude · 2 h · " + ids["work"].ID,
		"Next (4)         ! due today — Rotate the key · " + ids["today"].ID,
		"high — Add the retry · " + ids["high"].ID,
		"+1 more: brain idea list --status open",
		"Later (2)        brain idea list --status someday",
		"From agents (1)  to accept or drop: brain idea accept --all --project p1 · brain idea review",
		"Done by agents, unconfirmed (1)   brain idea confirm --all --project p1",
		"Inbox            1 idea proposals · brain promote",
		"State            next: ship the plan view · active: backlog (brain state get)",
		"Stuck            1 claim older than 3 days: " + ids["stuck"].ID + " (brain idea release <id>)",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("plan text lacks %q:\n%s", want, text)
		}
	}
}

func TestIdeaReviewBacklogSections(t *testing.T) {
	f, ids := backlogPlanFixture(t)
	f.clock = f.clock.Add(time.Duration(app.IdeaDeferredDropDays+1) * 24 * time.Hour)
	review, err := f.app.ReviewIdeas(context.Background(), app.IdeaReviewOptions{ProjectID: "p1"})
	if err != nil {
		t.Fatalf("ReviewIdeas: %v", err)
	}
	if len(review.FromAgents) != 1 || review.FromAgents[0].ID != ids["deferred"].ID ||
		len(review.DropCandidates) != 1 || len(review.Unconfirmed) != 1 || review.Unconfirmed[0].ID != ids["agentdone"].ID ||
		len(review.StuckClaims) != 2 {
		t.Fatalf("review backlog sections = from %d drop %d unconfirmed %d stuck %d",
			len(review.FromAgents), len(review.DropCandidates), len(review.Unconfirmed), len(review.StuckClaims))
	}
	if f.get(t, ids["deferred"].ID).Status != domain.IdeaSomeday {
		t.Fatal("review changed a status")
	}
}

// noIdeaStore hides the idea methods of a real store, like the server store.
type noIdeaStore struct{ ports.Store }

// Acceptance 9 (app half): every backlog action answers ErrUnsupported on a
// store without ideas (server mode).
func TestIdeaBacklogActionsUnsupportedWithoutIdeaStore(t *testing.T) {
	inner, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(config.Default(), app.Dependencies{Store: noIdeaStore{inner}})
	ctx := context.Background()
	checks := map[string]error{}
	_, checks["match"] = a.MatchIdeas(ctx, app.IdeaMatchOptions{Text: "x"})
	_, checks["start"] = a.StartIdea(ctx, app.IdeaStartInput{ID: "idea-x"})
	_, checks["release"] = a.ReleaseIdea(ctx, app.IdeaReleaseInput{ID: "idea-x"})
	_, checks["done"] = a.CompleteIdea(ctx, app.IdeaCompleteInput{ID: "idea-x"})
	_, checks["defer"] = a.DeferIdea(ctx, app.IdeaDeferInput{Title: "x", Why: "y", Actor: sessionOne})
	_, checks["confirm"] = a.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{"idea-x"}})
	_, checks["accept"] = a.AcceptIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{"idea-x"}})
	_, checks["plan"] = a.IdeaPlan(ctx, app.IdeaPlanOptions{})
	for action, err := range checks {
		if !errors.Is(err, domain.ErrUnsupported) {
			t.Fatalf("%s without an idea store = %v, want ErrUnsupported", action, err)
		}
	}
}

// A guarded update names what it does: drop, reopen and move, not "update".
func TestIdeaClaimConflictNamesTheAction(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	idea := f.add(t, app.IdeaInput{Title: "Claimed work"})
	if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
		t.Fatalf("StartIdea: %v", err)
	}
	for _, tc := range []struct {
		status domain.IdeaStatus
		want   string
	}{
		{domain.IdeaDropped, "only the holder or the owner may drop it"},
		{domain.IdeaOpen, "only the holder or the owner may reopen it"},
	} {
		status := tc.status
		_, err := f.app.UpdateIdea(ctx, app.IdeaUpdateInput{ID: idea.ID, Status: &status, Actor: sessionTwo})
		var conflict *app.IdeaClaimConflictError
		if !errors.As(err, &conflict) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("UpdateIdea(%s) = %v, want %q", status, err, tc.want)
		}
	}
}

// A bulk confirm is not all-or-nothing: an idea of a protected project is
// skipped as "protected" and the ids after it are still changed; --all over a
// protected project is refused before anything is written.
func TestIdeaOwnerBatchSkipsProtectedIdeas(t *testing.T) {
	f := newBacklogFixture(t)
	ctx := context.Background()
	agentDone := func(project, title string) domain.Idea {
		idea := f.add(t, app.IdeaInput{ProjectID: project, Title: title})
		if _, err := f.app.StartIdea(ctx, app.IdeaStartInput{ID: idea.ID, Actor: sessionOne}); err != nil {
			t.Fatal(err)
		}
		done, err := f.app.CompleteIdea(ctx, app.IdeaCompleteInput{ID: idea.ID, Actor: sessionOne})
		if err != nil || !done.AwaitingConfirmation() {
			t.Fatalf("CompleteIdea: %v", err)
		}
		return done
	}
	a, b, c := agentDone("p1", "First"), agentDone("p2", "Protected"), agentDone("p1", "Third")
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.MachineID = "test-machine"
	cfg.Limits.ProtectedProjects = []string{"p2"}
	protected := app.New(cfg, app.Dependencies{Store: f.store, Now: func() time.Time { return f.clock }})

	result, err := protected.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{a.ID, b.ID, c.ID}})
	if err != nil || len(result.Changed) != 2 || len(result.Skipped) != 1 ||
		result.Skipped[0].ID != b.ID || result.Skipped[0].Reason != "protected" {
		t.Fatalf("ConfirmIdeas = %+v, %v", result, err)
	}
	if got, _ := f.app.GetIdea(ctx, b.ID); got.Completion.Confirmed {
		t.Fatal("the protected idea was confirmed")
	}
	only, err := protected.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{IDs: []string{b.ID}})
	if err != nil || len(only.Changed) != 0 || len(only.Skipped) != 1 {
		t.Fatalf("only protected = %+v, %v", only, err)
	}
	if _, err := protected.ConfirmIdeas(ctx, app.IdeaOwnerBatchInput{All: true, ProjectID: "p2"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("--all over a protected project = %v", err)
	}
}
