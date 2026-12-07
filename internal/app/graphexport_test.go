package app_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/graphformat"
)

const (
	graphMachineID = "01jdxk2m3n4p5q6r7s8t9v0w1x"
	graphSharedID  = "note-2026-12-01-shared"
)

// graphFixture is a two-project brain written through the real use cases.
type graphFixture struct {
	app   *app.App
	store *fsstore.Store
	// ids of the demo records, session and takeaways.
	d1, d2, n1, a1, h1, idea, quarantined, session, takeaway string
	proposed, rejected, retired                              string
}

func newGraphApp(t *testing.T) (*app.App, *fsstore.Store) {
	t.Helper()
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	clock := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	return app.New(cfg, app.Dependencies{Store: store, Sessions: store, Takeaways: store, Now: func() time.Time {
		clock = clock.Add(time.Minute)
		return clock
	}}), store
}

// mustGraph unwraps a fixture write; a failed write panics, which fails the
// test with the stack of the fixture step.
func mustGraph[T any](value T, err error) T {
	if err != nil {
		panic(fmt.Sprintf("graph fixture: %v", err))
	}
	return value
}

func seedGraph(t *testing.T) graphFixture {
	t.Helper()
	ctx := context.Background()
	uc, store := newGraphApp(t)
	f := graphFixture{app: uc, store: store}
	mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "beta", ID: graphSharedID, Title: "Beta shared", Body: "beta body", CreateProject: true}))
	f.d1 = mustGraph(uc.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "Use fsstore", Status: domain.DecisionAccepted, CreateProject: true})).Decision.ID
	f.d2 = mustGraph(uc.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "Pick the sqlite index", Status: domain.DecisionAccepted,
		Relations: []domain.Relation{{Target: f.d1, Relation: domain.RelationDependsOn, Status: domain.RelationAccepted}}})).Decision.ID
	session := mustGraph(func() (domain.Session, error) {
		stored, _, err := store.CreateSession(ctx, domain.Session{ProjectID: "demo", Harness: "claude", NativeID: "native-1",
			Machine: "private-host", MachineID: graphMachineID, StartedAt: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
			Capture: domain.CaptureMetadata})
		return stored, err
	}())
	f.session = session.ID
	f.n1 = mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "Linking note",
		Body: "see [[" + f.d1 + "]] and [[beta/" + graphSharedID + "]] and [[decision-2026-01-01-gone]]",
		Tags: []string{"arch", "store"}, Provenance: domain.Provenance{Session: "native-1", Harness: "claude"},
		Relations: []domain.Relation{
			{Target: f.d2, Relation: domain.RelationRelatesTo, Status: domain.RelationPending},
			{Target: f.d1, Relation: domain.RelationContradicts, Status: domain.RelationRejected},
		}})).Note.ID
	f.a1 = mustGraph(uc.Attempt(ctx, app.AttemptInput{ProjectID: "demo", Title: "Try bolt", Reason: "too slow"})).Attempt.ID
	f.quarantined = mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "Agent guess", Body: "unreviewed",
		Provenance: domain.Provenance{Origin: domain.OriginAgent, Reviewed: false}})).Note.ID
	mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "demo", ID: graphSharedID, Title: "Demo shared", Body: "demo body"}))
	takeaway := mustGraph(domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: "demo", Polarity: domain.TakeawayNegative, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Trigger: "Running the store packages", Recommendation: "Run them serially with one database",
		Confidence: 0.8, Origin: domain.TakeawayOriginAgent, Session: "native-1", Harness: "claude",
		Evidence: []domain.TakeawayEvidence{
			{Kind: domain.TakeawayEvidenceAttempt, ID: f.a1},
			{Kind: domain.TakeawayEvidenceSession, ID: f.session},
			{Kind: domain.TakeawayEvidenceCommit, ID: "abcdef1"},
		},
	}, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)))
	f.takeaway = mustGraph(store.CreateTakeaway(ctx, takeaway)).ID
	setTakeawayStatus(uc, f.takeaway, domain.TakeawayAccepted)
	f.proposed = graphTakeaway(store, "Proposed lesson")
	f.rejected = graphTakeaway(store, "Rejected lesson")
	setTakeawayStatus(uc, f.rejected, domain.TakeawayRejected)
	f.retired = graphTakeaway(store, "Retired lesson")
	setTakeawayStatus(uc, f.retired, domain.TakeawayAccepted)
	setTakeawayStatus(uc, f.retired, domain.TakeawayRetired)
	f.h1 = mustGraph(uc.Handoff(ctx, app.HandoffInput{ProjectID: "demo", Summary: "Wrap up\nsecond line", NextAction: "ship"})).Handoff.ID
	// The idea links to d2 through the project alias "dm", carries a tag
	// that differs from the note's only in case, and has a typed relation.
	aliases := []string{"dm"}
	mustGraph(uc.SaveProject(ctx, app.ProjectInput{ID: "demo", Aliases: &aliases}))
	f.idea = mustGraph(uc.AddIdea(ctx, app.IdeaInput{ProjectID: "demo", Title: "Graph UI", Body: "builds on [[dm/" + f.d2 + "]]",
		Tags: []string{"Arch", "ui"}})).Idea.ID
	mustGraph(store.MutateIdea(ctx, f.idea, time.Time{}, func(idea *domain.Idea) error {
		idea.Relations = domain.RelationList{{Target: f.d1, Relation: domain.RelationDependsOn, Status: domain.RelationAccepted}}
		return nil
	}))
	return f
}

// graphTakeaway stores a proposed demo takeaway.
func graphTakeaway(store *fsstore.Store, trigger string) string {
	takeaway := mustGraph(domain.NewTakeaway(domain.TakeawayDraft{
		ProjectID: "demo", Polarity: domain.TakeawayPositive, Category: domain.TakeawayTooling, Scope: domain.TakeawayScopeProject,
		Trigger: trigger, Recommendation: trigger + " applies", Confidence: 0.7, Origin: domain.TakeawayOriginAgent, Session: "native-other", Harness: "claude",
		Evidence: []domain.TakeawayEvidence{{Kind: domain.TakeawayEvidenceCommit, ID: "abcdef2"}},
	}, time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)))
	return mustGraph(store.CreateTakeaway(context.Background(), takeaway)).ID
}

func setTakeawayStatus(uc *app.App, id string, status domain.TakeawayStatus) {
	mustGraph(uc.SetTakeawayStatus(context.Background(), app.TakeawayStatusOptions{
		ProjectID: "demo", ID: id, Status: status, Reviewer: domain.TakeawayReviewerHuman}))
}

func nodeIDs(graph domain.KnowledgeGraph) []string {
	out := make([]string, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		out = append(out, node.ID)
	}
	return out
}

func edgeKeys(graph domain.KnowledgeGraph) []string {
	out := make([]string, 0, len(graph.Edges))
	for _, edge := range graph.Edges {
		out = append(out, edge.From+" "+edge.Type+" "+edge.To+" "+edge.Status)
	}
	slices.Sort(out)
	return out
}

func exportGraph(t *testing.T, uc *app.App, opts app.KnowledgeGraphOptions) domain.KnowledgeGraph {
	t.Helper()
	graph, err := uc.KnowledgeGraph(context.Background(), opts)
	if err != nil {
		t.Fatalf("KnowledgeGraph: %v", err)
	}
	return graph
}

func TestKnowledgeGraphExportsTheProjectGraph(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	// Act
	graph := exportGraph(t, f.app, app.KnowledgeGraphOptions{ProjectID: "demo"})
	// Assert
	wantNodes := []string{"project:demo", graphSharedID, f.n1, f.d1, f.d2, f.a1, f.h1, f.idea, f.session, f.takeaway, "tag:arch", "tag:store", "tag:ui"}
	slices.Sort(wantNodes[1:3])
	slices.Sort(wantNodes[3:5])
	if got := nodeIDs(graph); !slices.Equal(got, wantNodes) {
		t.Fatalf("nodes\n got %v\nwant %v", got, wantNodes)
	}
	in := func(id string) string { return id + " in_project project:demo accepted" }
	wantEdges := []string{
		in(f.d1), in(f.d2), in(f.n1), in(f.a1), in(f.h1), in(graphSharedID), in(f.session), in(f.takeaway), in(f.idea),
		f.idea + " depends_on " + f.d1 + " accepted",
		f.idea + " links " + f.d2 + " accepted",
		f.idea + " tagged tag:arch accepted",
		f.idea + " tagged tag:ui accepted",
		f.d2 + " depends_on " + f.d1 + " accepted",
		f.n1 + " relates_to " + f.d2 + " pending",
		f.n1 + " links " + f.d1 + " accepted",
		f.n1 + " written_in " + f.session + " accepted",
		f.n1 + " tagged tag:arch accepted",
		f.n1 + " tagged tag:store accepted",
		f.takeaway + " evidence " + f.a1 + " accepted",
		f.takeaway + " evidence " + f.session + " accepted",
		f.takeaway + " written_in " + f.session + " accepted",
	}
	slices.Sort(wantEdges)
	if got := edgeKeys(graph); !slices.Equal(got, wantEdges) {
		t.Fatalf("edges\n got %v\nwant %v", got, wantEdges)
	}
	// The cross-project link and the missing record are dangling; the
	// rejected relation, the commit evidence and the proposed, rejected and
	// retired takeaways are never candidates.
	if graph.Truncated || graph.Stats.Nodes != 13 || graph.Stats.Edges != 22 || graph.Stats.DanglingEdges != 2 ||
		graph.Stats.CutEdges != 0 || graph.Stats.UnavailableKinds != nil {
		t.Fatalf("stats %+v truncated %v", graph.Stats, graph.Truncated)
	}
	for _, node := range graph.Nodes {
		if node.Kind == domain.GraphNodeSession && (node.Label != "claude 2026-12-01" || strings.Contains(node.Label, "private-host")) {
			t.Fatalf("session label %q", node.Label)
		}
		if node.ID == f.h1 && node.Label != "Wrap up" {
			t.Fatalf("handoff label %q", node.Label)
		}
		if node.ID == "tag:arch" && node.Label != "Arch" {
			t.Fatalf("tag label %q: the smallest spelling wins", node.Label)
		}
		if node.TS.Nanosecond() != 0 {
			t.Fatalf("node %s ts %v is not whole seconds", node.ID, node.TS)
		}
		if node.ID == "project:demo" && node.Weight != 9 {
			t.Fatalf("project weight %d", node.Weight)
		}
	}
}

func TestKnowledgeGraphIsDeterministic(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	var first, second bytes.Buffer
	// Act
	if err := graphformat.WriteJSON(&first, exportGraph(t, f.app, app.KnowledgeGraphOptions{})); err != nil {
		t.Fatal(err)
	}
	if err := graphformat.WriteJSON(&second, exportGraph(t, f.app, app.KnowledgeGraphOptions{})); err != nil {
		t.Fatal(err)
	}
	// Assert
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("two exports of the same data differ")
	}
}

func TestKnowledgeGraphAllProjectsQualifiesIDs(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	// Act
	graph := exportGraph(t, f.app, app.KnowledgeGraphOptions{})
	// Assert
	ids := nodeIDs(graph)
	for _, want := range []string{"project:beta", "project:demo", "beta/" + graphSharedID, "demo/" + graphSharedID, "demo/" + f.n1, "demo/" + f.session, "tag:arch"} {
		if !slices.Contains(ids, want) {
			t.Fatalf("missing node %s in %v", want, ids)
		}
	}
	edges := edgeKeys(graph)
	if !slices.Contains(edges, "demo/"+f.n1+" links beta/"+graphSharedID+" accepted") {
		t.Fatalf("cross-project link missing: %v", edges)
	}
	for _, node := range graph.Nodes {
		if node.Kind == domain.GraphNodeTag && node.Project != "" {
			t.Fatalf("shared tag node carries project %q", node.Project)
		}
	}
	allowed := exportGraph(t, f.app, app.KnowledgeGraphOptions{AllowedProjects: []string{"beta"}})
	if got := nodeIDs(allowed); !slices.Equal(got, []string{"project:beta", "beta/" + graphSharedID}) {
		t.Fatalf("allowlisted export %v", got)
	}
}

func TestKnowledgeGraphFilters(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	handoffAt := mustGraph(f.app.ListRecords(context.Background(), app.ListRecordsOptions{ProjectID: "demo", Kinds: []string{"handoff"}}))[0].CreatedAt
	cases := map[string]struct {
		opts app.KnowledgeGraphOptions
		want []string
	}{
		"decisions only":        {app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"decision"}}, sorted(f.d1, f.d2)},
		"decisions and project": {app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"project", "decision"}}, append([]string{"project:demo"}, sorted(f.d1, f.d2)...)},
		"since drops old records and unconnected tags": {app.KnowledgeGraphOptions{ProjectID: "demo",
			Kinds: []string{"project", "note", "decision", "attempt", "handoff", "tag"}, Since: handoffAt}, []string{"project:demo", f.h1}},
		"unreviewed included": {app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"note"}, IncludeUnreviewed: true},
			sorted(graphSharedID, f.n1, f.quarantined)},
		"accepted takeaways only": {app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"takeaway"}}, []string{f.takeaway}},
		"proposed takeaways with unreviewed": {app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"takeaway"}, IncludeUnreviewed: true},
			sorted(f.takeaway, f.proposed)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Act
			graph := exportGraph(t, f.app, tc.opts)
			// Assert
			if got := nodeIDs(graph); !slices.Equal(got, tc.want) {
				t.Fatalf("nodes %v, want %v", got, tc.want)
			}
		})
	}
	_, err := f.app.KnowledgeGraph(context.Background(), app.KnowledgeGraphOptions{Kinds: []string{"memo"}})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("memo kind: %v", err)
	}
}

func sorted(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

func TestKnowledgeGraphCapRanksByDegree(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	// Act
	graph := exportGraph(t, f.app, app.KnowledgeGraphOptions{ProjectID: "demo", MaxNodes: 3})
	// Assert: the project (9 edges), the linking note (6), then the idea (5)
	// ahead of the takeaway, the session and d1 (4 each). Edges to the cut
	// nodes are counted in cut_edges.
	if got := nodeIDs(graph); !slices.Equal(got, []string{"project:demo", f.n1, f.idea}) {
		t.Fatalf("nodes %v", got)
	}
	if !graph.Truncated || graph.Stats.TotalNodes != 13 || graph.Stats.Nodes != 3 || graph.Stats.Edges != 2 || graph.Stats.CutEdges != 20 {
		t.Fatalf("truncated %v stats %+v", graph.Truncated, graph.Stats)
	}
}

func TestKnowledgeGraphSupersededRecords(t *testing.T) {
	// Arrange
	ctx := context.Background()
	uc, _ := newGraphApp(t)
	old := mustGraph(uc.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "Old way", Status: domain.DecisionAccepted, CreateProject: true})).Decision.ID
	replacement := mustGraph(uc.Decision(ctx, app.DecisionInput{ProjectID: "demo", Title: "New way", Status: domain.DecisionAccepted})).Decision.ID
	mustGraph(uc.Supersede(ctx, "demo", old, replacement))
	// Act
	current := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"decision"}})
	archive := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"decision"}, IncludeSuperseded: true})
	// Assert
	if got := nodeIDs(current); !slices.Equal(got, []string{replacement}) {
		t.Fatalf("current %v", got)
	}
	if got := edgeKeys(archive); !slices.Equal(got, []string{replacement + " supersedes " + old + " accepted"}) {
		t.Fatalf("archive edges %v (nodes %v)", got, nodeIDs(archive))
	}
}

func TestKnowledgeGraphResolvesAliasLinksAcrossProjects(t *testing.T) {
	// Arrange
	f := seedGraph(t)
	ctx := context.Background()
	beta := mustGraph(f.app.Note(ctx, app.NoteInput{ProjectID: "beta", Title: "Points home", Body: "see [[DM/" + f.d1 + "]]"})).Note.ID
	// Act
	graph := exportGraph(t, f.app, app.KnowledgeGraphOptions{})
	// Assert
	edges := edgeKeys(graph)
	for _, want := range []string{
		"beta/" + beta + " links demo/" + f.d1 + " accepted",
		"demo/" + f.idea + " links demo/" + f.d2 + " accepted",
	} {
		if !slices.Contains(edges, want) {
			t.Fatalf("missing %q in %v", want, edges)
		}
	}
}

func TestKnowledgeGraphEdgeCapFollowsTheNodeLimit(t *testing.T) {
	// Arrange: one hub note linking to 30 notes gives 61 edges.
	ctx := context.Background()
	uc, _ := newGraphApp(t)
	var body strings.Builder
	for i := range 30 {
		id := mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "demo", Title: fmt.Sprintf("Leaf %02d", i), Body: "leaf", CreateProject: true})).Note.ID
		body.WriteString("[[" + id + "]] ")
	}
	mustGraph(uc.Note(ctx, app.NoteInput{ProjectID: "demo", Title: "Hub", Body: body.String()}))
	// Act
	capped := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo", MaxNodes: 10})
	open := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo"})
	// Assert
	if !capped.Truncated || capped.Stats.Nodes != 10 || capped.Stats.Edges > domain.GraphEdgeCap(10) ||
		capped.Stats.Edges+capped.Stats.CutEdges != open.Stats.Edges {
		t.Fatalf("capped %+v, open %+v", capped.Stats, open.Stats)
	}
	if open.Truncated || open.Stats.Edges != 61 || open.Stats.CutEdges != 0 {
		t.Fatalf("open %+v", open.Stats)
	}
}

func TestKnowledgeGraphReportsUnavailableKinds(t *testing.T) {
	// Arrange: a brain without session and takeaway stores (server mode).
	store, err := fsstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	uc := app.New(cfg, app.Dependencies{Store: store})
	mustGraph(uc.Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: "Only note", Body: "x", CreateProject: true}))
	// Act
	all := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo"})
	notes := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"note", "session"}})
	plain := exportGraph(t, uc, app.KnowledgeGraphOptions{ProjectID: "demo", Kinds: []string{"note"}})
	// Assert
	if !slices.Equal(all.Stats.UnavailableKinds, []string{"session", "takeaway"}) ||
		!slices.Equal(notes.Stats.UnavailableKinds, []string{"session"}) || plain.Stats.UnavailableKinds != nil {
		t.Fatalf("unavailable: all %v, notes %v, plain %v", all.Stats.UnavailableKinds, notes.Stats.UnavailableKinds, plain.Stats.UnavailableKinds)
	}
}
