package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const sessionHookMachine = "01jdxk2m3n4p5q6r7s8t9v0w2y"

// fakeSessionGit is a repository whose HEAD moves when head changes.
type fakeSessionGit struct {
	head    string
	commits int
}

func (g *fakeSessionGit) Head(context.Context, string) (string, string, bool) {
	return "feat/x", g.head, g.head != ""
}

func (g *fakeSessionGit) CommitsSince(context.Context, string, string) (int, bool) {
	return g.commits, true
}

func (g *fakeSessionGit) Context(context.Context, string) string { return "branch=feat/x" }

type sessionHookFixture struct {
	app     *App
	store   *fsstore.Store
	log     *fsstore.SessionLog
	hooks   *SessionHooks
	git     *fakeSessionGit
	dataDir string
	now     time.Time
}

func newSessionHookFixture(t *testing.T, level domain.CaptureLevel, withSessions bool) *sessionHookFixture {
	t.Helper()
	dataDir := t.TempDir()
	store, err := fsstore.New(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	f := &sessionHookFixture{store: store, dataDir: dataDir, now: time.Now().UTC().Truncate(time.Second),
		git: &fakeSessionGit{head: "aaaa1111"}}
	if err := store.PutProject(context.Background(), domain.Project{ID: "demo", Name: "Demo",
		Kind: domain.ProjectKindOther, CreatedAt: f.now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Mode = config.ModeLocal
	cfg.DataDir = dataDir
	cfg.Capture = config.CaptureConfig{Level: level}
	deps := Dependencies{Store: store, Now: func() time.Time { return f.now }}
	if withSessions {
		deps.Sessions = store
	}
	f.app = New(cfg, deps)
	f.log = fsstore.NewSessionLog(dataDir)
	f.hooks = f.app.SessionHooks(SessionHookDeps{
		Events:   NewSessionEvents(f.log, func() time.Time { return f.now }, cfg.Capture, nil),
		Pointers: f.log,
		Machine: func(string) (domain.Machine, error) {
			return domain.Machine{ID: sessionHookMachine, Name: "test-host", OS: "linux", Arch: "amd64"}, nil
		},
		Git: f.git,
	})
	return f
}

func hookRef(native string) SessionRef {
	return SessionRef{Harness: "claude", NativeID: native, ProjectID: "demo", GitDir: "unused"}
}

func TestSessionHooksStartIsIdempotent(t *testing.T) {
	f := newSessionHookFixture(t, domain.CaptureMetadata, true)
	ctx := context.Background()
	first, err := f.hooks.Start(ctx, hookRef("n1"))
	if err != nil || !first.Recorded || !first.Created {
		t.Fatalf("first start = %+v, %v", first, err)
	}
	second, err := f.hooks.Start(ctx, hookRef("n1"))
	if err != nil || !second.Recorded || second.Created || second.Session.ID != first.Session.ID {
		t.Fatalf("second start = %+v, %v", second, err)
	}
	if first.MachineLabel != "test-host" || first.Session.Git.HeadStart != "aaaa1111" {
		t.Errorf("start result = %+v", first)
	}
	pointer, err := f.log.ReadSessionPointer(ctx, "claude", "n1")
	if err != nil || pointer.SessionID != first.Session.ID || pointer.ProjectID != "demo" {
		t.Errorf("pointer = %+v, %v", pointer, err)
	}
	other, err := f.hooks.Start(ctx, hookRef("n2"))
	if err != nil || other.PreviousID != first.Session.ID {
		t.Errorf("previous session = %q, %v", other.PreviousID, err)
	}
}

func TestSessionHooksAbandonStaleOpenSession(t *testing.T) {
	f := newSessionHookFixture(t, domain.CaptureMetadata, true)
	ctx := context.Background()
	stale, err := f.hooks.Start(ctx, hookRef("old"))
	if err != nil {
		t.Fatal(err)
	}
	// The store stamps updated_at with the wall clock; the app clock moves
	// past it. Exactly 24 h is not abandoned, a second more is.
	updated := stale.Session.UpdatedAt
	f.now = updated.Add(domain.SessionAbandonAfter)
	if result, err := f.hooks.Start(ctx, hookRef("new")); err != nil || result.Abandoned != 0 {
		t.Fatalf("at 24 h: %+v, %v", result, err)
	}
	f.now = f.now.Add(25 * time.Hour)
	result, err := f.hooks.Start(ctx, hookRef("newer"))
	if err != nil || result.Abandoned != 2 {
		t.Fatalf("after 24 h: abandoned %d, %v", result.Abandoned, err)
	}
	got, err := f.store.GetSession(ctx, "demo", stale.Session.ID)
	if err != nil || got.Status != domain.SessionAbandoned || got.EndReason != domain.SessionEndUnknown {
		t.Errorf("stale session = %+v, %v", got, err)
	}
}

func TestSessionHooksOffAndServerModeWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name         string
		level        domain.CaptureLevel
		withSessions bool
	}{
		{"capture off", domain.CaptureOff, true},
		{"server mode", domain.CaptureMetadata, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionHookFixture(t, tc.level, tc.withSessions)
			ctx := context.Background()
			start, err := f.hooks.Start(ctx, hookRef("n1"))
			if err != nil || start.Recorded {
				t.Fatalf("start = %+v, %v", start, err)
			}
			if _, recorded, err := f.hooks.Stop(ctx, hookRef("n1")); err != nil || recorded {
				t.Fatalf("stop = %v, %v", recorded, err)
			}
			if result, err := f.hooks.Compact(ctx, hookRef("n1"), SessionCompactInput{Trigger: "auto"}); err != nil || result.Recorded {
				t.Fatalf("compact = %+v, %v", result, err)
			}
			if _, recorded, err := f.hooks.End(ctx, hookRef("n1"), SessionEndInput{}); err != nil || recorded {
				t.Fatalf("end = %v, %v", recorded, err)
			}
			for _, dir := range []string{"index/sessions", "projects/demo/sessions", "projects/demo/handoffs"} {
				if entries, _ := os.ReadDir(filepath.Join(f.dataDir, filepath.FromSlash(dir))); len(entries) != 0 {
					t.Errorf("%s holds %d entries", dir, len(entries))
				}
			}
		})
	}
}

func TestSessionHooksEndClosesTheRecord(t *testing.T) {
	f := newSessionHookFixture(t, domain.CaptureMetadata, true)
	ctx := context.Background()
	if _, err := f.hooks.Start(ctx, hookRef("n1")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Attributed", Body: "x",
		Provenance: domain.Provenance{Session: "n1", Harness: "claude"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Note(ctx, NoteInput{ProjectID: "demo", Title: "Other session", Body: "y",
		Provenance: domain.Provenance{Session: "n9", Harness: "claude"}}); err != nil {
		t.Fatal(err)
	}
	f.git.head, f.git.commits = "bbbb2222", 3
	f.now = f.now.Add(time.Hour)
	summary := "Done.\n======= not a conflict\nkept line"
	closed, recorded, err := f.hooks.End(ctx, hookRef("n1"), SessionEndInput{Reason: domain.SessionEndClear, Summary: summary})
	if err != nil || !recorded {
		t.Fatalf("end = %v, %v", recorded, err)
	}
	if closed.Status != domain.SessionClosed || closed.EndReason != domain.SessionEndClear || closed.EndedAt.IsZero() {
		t.Errorf("closed = %+v", closed)
	}
	if closed.Counters.RecordsWritten != 1 || closed.Git.HeadEnd != "bbbb2222" || closed.Git.Commits != 3 {
		t.Errorf("counters/git = %+v %+v", closed.Counters, closed.Git)
	}
	if closed.Summary != "Done.\nkept line" {
		t.Errorf("summary = %q", closed.Summary)
	}
	// A second end keeps the closed status.
	again, _, err := f.hooks.End(ctx, hookRef("n1"), SessionEndInput{Reason: domain.SessionEndExit})
	if err != nil || again.EndReason != domain.SessionEndClear {
		t.Errorf("second end = %+v, %v", again, err)
	}
}

func TestSessionHooksLazyStartOnStopAndCompactRefire(t *testing.T) {
	f := newSessionHookFixture(t, domain.CaptureMetadata, true)
	ctx := context.Background()
	session, recorded, err := f.hooks.Stop(ctx, hookRef("late"))
	if err != nil || !recorded || session.Status != domain.SessionOpen {
		t.Fatalf("lazy stop = %+v, %v, %v", session, recorded, err)
	}
	first, err := f.hooks.Compact(ctx, hookRef("late"), SessionCompactInput{Trigger: "manual", LastAssistantText: "Working."})
	if err != nil || first.Checkpoint == "" || first.Refire {
		t.Fatalf("compact = %+v, %v", first, err)
	}
	second, err := f.hooks.Compact(ctx, hookRef("late"), SessionCompactInput{Trigger: "manual"})
	if err != nil || !second.Refire {
		t.Fatalf("refire = %+v, %v", second, err)
	}
	f.now = f.now.Add(2 * compactRefireWindow)
	third, err := f.hooks.Compact(ctx, hookRef("late"), SessionCompactInput{Trigger: "auto", LastAssistantText: "Later."})
	if err != nil || third.Refire || third.Checkpoint == first.Checkpoint {
		t.Fatalf("next compaction = %+v, %v", third, err)
	}
	stored, err := f.store.GetSession(ctx, "demo", session.ID)
	if err != nil || stored.Counters.Compactions != 2 {
		t.Errorf("compactions = %d, %v", stored.Counters.Compactions, err)
	}
}

func TestSessionHarnessSlugAndConflictMarkers(t *testing.T) {
	for input, want := range map[string]string{
		"claude": "claude", "Claude Code": "claude-code", "  codex ": "codex", "--x--": "x", "9lives": "", "": "",
	} {
		got, ok := SessionHarnessSlug(input)
		if ok != (want != "") || (ok && got != want) {
			t.Errorf("SessionHarnessSlug(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	text := "a\n<<<<<<< HEAD\nb\n|||||||\n>>>>>>> x\n=======\nc"
	if got := DropConflictMarkerLines(text); got != "a\nb\nc" {
		t.Errorf("DropConflictMarkerLines = %q", got)
	}
	if !IsCheckpointHandoff(CheckpointHandoffPrefix+"compaction 1") || IsCheckpointHandoff("[auto] x") {
		t.Error("IsCheckpointHandoff misclassifies")
	}
	if strings.TrimSpace(CheckpointHandoffPrefix) != "[checkpoint]" {
		t.Error("checkpoint prefix changed")
	}
}
