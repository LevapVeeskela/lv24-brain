package exchange

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	exchangeSessionMachine = "01jdxk2m3n4p5q6r7s8t9v0w1x"
	// exchangeEventText is prompt text in the event log; no bundle may hold it.
	exchangeEventText = "planted event prompt kiwi"
)

var sessionClock = time.Date(2026, time.December, 6, 9, 0, 0, 0, time.UTC)

// seedSessionSource stores one closed and one open session plus an event log
// line with prompt text, and returns the store and its data directory.
func seedSessionSource(t *testing.T, ctx context.Context) (*fsstore.Store, string, []domain.Session) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "src")
	src := newTestStore(t, dir)
	seedProject(t, ctx, src, "p1")
	var sessions []domain.Session
	for i, native := range []string{"native-closed", "native-open"} {
		created, ok, err := src.CreateSession(ctx, domain.Session{ProjectID: "p1", Harness: "claude", NativeID: native,
			Machine: "host-a", MachineID: exchangeSessionMachine, StartedAt: sessionClock.Add(time.Duration(i) * time.Hour),
			Capture: domain.CaptureMetadata, Summary: "summary " + native,
			Counters: domain.SessionCounters{Prompts: 2, ToolCalls: 5}})
		if err != nil || !ok {
			t.Fatalf("CreateSession(%s) = %v %v", native, ok, err)
		}
		sessions = append(sessions, created)
	}
	closed, err := src.MutateSession(ctx, "p1", sessions[0].ID, sessions[0].UpdatedAt, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, sessionClock.Add(30*time.Minute), "exit"
		s.Outcome, s.OutcomeNote = string(domain.SessionOutcomePartial), "Export landed; import is still open"
		return nil
	})
	if err != nil {
		t.Fatalf("MutateSession: %v", err)
	}
	sessions[0] = closed
	log := fsstore.NewSessionLog(dir)
	if err := log.AppendSessionEvent(ctx, sessions[0].ID, domain.SessionEvent{At: sessionClock,
		Kind: domain.SessionEventPrompt, Text: exchangeEventText}); err != nil {
		t.Fatalf("AppendSessionEvent: %v", err)
	}
	return src, dir, sessions
}

func bundleText(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		all.Write(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// Sessions are opt-in: a default export has none, --include-sessions adds the
// records and never the event log.
func TestExportSessionsIsOptInAndHoldsNoEvents(t *testing.T) {
	ctx := context.Background()
	src, _, sessions := seedSessionSource(t, ctx)

	plain := filepath.Join(t.TempDir(), "plain")
	if _, err := Export(ctx, src, ExportOptions{Out: plain}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	with := filepath.Join(t.TempDir(), "with")
	if _, err := Export(ctx, src, ExportOptions{Out: with, IncludeSessions: true}); err != nil {
		t.Fatalf("Export sessions: %v", err)
	}

	if text := bundleText(t, plain); strings.Contains(text, sessions[0].ID) {
		t.Fatal("a default export holds a session")
	}
	text := bundleText(t, with)
	for _, session := range sessions {
		if !strings.Contains(text, session.ID) {
			t.Fatalf("session %s missing from the bundle", session.ID)
		}
	}
	if strings.Contains(text, exchangeEventText) {
		t.Fatal("the bundle holds event log text")
	}
}

// A session bundle imports with status, end, counters and outcome intact (the
// open session has no outcome and no note), and a rerun
// is unchanged even though the store stamped new updated_at values.
func TestImportSessionsRoundTripsAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	src, _, sessions := seedSessionSource(t, ctx)
	bundle := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(ctx, src, ExportOptions{Out: bundle, IncludeSessions: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	dstDir := filepath.Join(t.TempDir(), "dst")
	dst := newTestStore(t, dstDir)

	report, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Created != 2 || report.Conflicts != 0 || report.Skipped != 0 {
		t.Fatalf("report = %+v, want 2 created", report)
	}
	assertAppliedRuns(t, dstDir, 1)
	for _, want := range sessions {
		got, err := dst.GetSession(ctx, "p1", want.ID)
		if err != nil {
			t.Fatalf("GetSession: %v", err)
		}
		if got.Status != want.Status || !got.EndedAt.Equal(want.EndedAt) || got.EndReason != want.EndReason ||
			got.Counters != want.Counters || got.Summary != want.Summary || got.MachineID != want.MachineID ||
			got.Outcome != want.Outcome || got.OutcomeNote != want.OutcomeNote {
			t.Fatalf("round trip = %+v, want %+v", got, want)
		}
	}
	events, err := fsstore.NewSessionLog(dstDir).ReadSessionEvents(ctx, sessions[0].ID, 10)
	if err == nil && len(events) > 0 {
		t.Fatalf("import wrote an event log: %v", events)
	}

	rerun, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil {
		t.Fatalf("rerun Import: %v", err)
	}
	if rerun.Created != 0 || rerun.Conflicts != 0 || rerun.Unchanged != 2 {
		t.Fatalf("rerun report = %+v, want 2 unchanged", rerun)
	}
}

// A different session already stored under the id, or the same harness
// session under another id, is a conflict and is not overwritten.
func TestImportSessionConflicts(t *testing.T) {
	ctx := context.Background()
	src, _, sessions := seedSessionSource(t, ctx)
	bundle := filepath.Join(t.TempDir(), "bundle")
	if _, err := Export(ctx, src, ExportOptions{Out: bundle, IncludeSessions: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))
	seedProject(t, ctx, dst, "p1")
	// Same harness session (key) as the open one, started another day: another id.
	other, _, err := dst.CreateSession(ctx, domain.Session{ProjectID: "p1", Harness: "claude", NativeID: "native-open",
		Machine: "host-a", MachineID: exchangeSessionMachine, StartedAt: sessionClock.Add(-48 * time.Hour),
		Capture: domain.CaptureMetadata})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if other.ID == sessions[1].ID {
		t.Fatal("fixture: the colliding session has the bundle id")
	}

	report, err := Import(ctx, dst, ImportOptions{From: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if report.Conflicts != 1 || report.Created != 1 {
		t.Fatalf("report = %+v, want 1 conflict and 1 created", report)
	}
	if _, err := dst.GetSession(ctx, "p1", sessions[1].ID); err == nil {
		t.Fatal("the colliding session was imported")
	}
}

// A bundle without sessions imports into a store as before.
func TestImportOlderBundleWithoutSessions(t *testing.T) {
	ctx := context.Background()
	bundle, _, _ := seedOptInSource(t, ctx)
	dst := newTestStore(t, filepath.Join(t.TempDir(), "dst"))

	report, err := Import(ctx, dst, ImportOptions{From: bundle, CreateProjects: true})
	if err != nil || report.Created != 4 || report.Conflicts != 0 {
		t.Fatalf("report = %+v, err %v", report, err)
	}
}
