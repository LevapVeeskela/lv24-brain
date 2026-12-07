package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const sessionQueryOtherMachine = "01jdxk2m3n4p5q6r7s8t9v0w2y"

// seedQuerySession creates one session and optionally closes it.
func seedQuerySession(t *testing.T, f *sessionIndexFixture, session domain.Session, closeIt bool) domain.Session {
	t.Helper()
	ctx := context.Background()
	stored, created, err := f.app.deps.Sessions.CreateSession(ctx, session)
	if err != nil || !created {
		t.Fatalf("CreateSession = %v, %v", created, err)
	}
	if !closeIt {
		return stored
	}
	closed, err := f.app.deps.Sessions.MutateSession(ctx, stored.ProjectID, stored.ID, time.Time{}, func(s *domain.Session) error {
		s.Status = domain.SessionClosed
		s.EndedAt = s.StartedAt.Add(time.Hour)
		s.EndReason = domain.SessionEndReason("exit")
		return nil
	})
	if err != nil {
		t.Fatalf("close session: %v", err)
	}
	return closed
}

func querySession(nativeID, harness, machine, machineID string, started time.Time) domain.Session {
	session := demoSession(nativeID)
	session.Harness, session.Machine, session.MachineID, session.StartedAt = harness, machine, machineID, started
	return session
}

func seedQueryFixture(t *testing.T) (*sessionIndexFixture, []domain.Session) {
	t.Helper()
	f := newSessionIndexFixture(t, nil)
	sessions := []domain.Session{
		seedQuerySession(t, f, querySession("n-1", "claude", "Host-A", sessionIndexMachine, sessionIndexClock.Add(-3*time.Hour)), true),
		seedQuerySession(t, f, querySession("n-2", "codex", "host-b", sessionQueryOtherMachine, sessionIndexClock.Add(-2*time.Hour)), false),
		seedQuerySession(t, f, querySession("n-3", "claude", "host-a", sessionIndexMachine, sessionIndexClock.Add(-time.Hour)), false),
	}
	return f, sessions
}

func sessionIDs(sessions []domain.Session) []string {
	ids := make([]string, 0, len(sessions))
	for _, session := range sessions {
		ids = append(ids, session.ID)
	}
	return ids
}

func TestListSessionsFiltersAndOrder(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()
	tests := []struct {
		name string
		opts SessionListOptions
		want []string
	}{
		{"all newest first", SessionListOptions{}, []string{seeded[2].ID, seeded[1].ID, seeded[0].ID}},
		{"project", SessionListOptions{ProjectID: "demo"}, []string{seeded[2].ID, seeded[1].ID, seeded[0].ID}},
		{"harness", SessionListOptions{Harness: "Claude"}, []string{seeded[2].ID, seeded[0].ID}},
		{"machine id", SessionListOptions{Machine: sessionQueryOtherMachine}, []string{seeded[1].ID}},
		{"machine label ignores case", SessionListOptions{Machine: "HOST-A"}, []string{seeded[2].ID, seeded[0].ID}},
		{"status", SessionListOptions{Status: domain.SessionClosed}, []string{seeded[0].ID}},
		{"since", SessionListOptions{Since: sessionIndexClock.Add(-150 * time.Minute)}, []string{seeded[2].ID, seeded[1].ID}},
		{"no match", SessionListOptions{Harness: "opencode"}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := f.app.ListSessions(ctx, tt.opts)

			if err != nil {
				t.Fatalf("ListSessions: %v", err)
			}
			if got := sessionIDs(result.Sessions); strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("ids = %v, want %v", got, tt.want)
			}
			if result.Total != len(tt.want) || result.NextCursor != "" {
				t.Fatalf("total = %d, next = %q", result.Total, result.NextCursor)
			}
		})
	}
}

func TestListSessionsPages(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()

	first, err := f.app.ListSessions(ctx, SessionListOptions{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.app.ListSessions(ctx, SessionListOptions{Limit: 2, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}

	if len(first.Sessions) != 2 || first.Total != 3 || first.NextCursor != "2" {
		t.Fatalf("first page = %v total %d next %q", sessionIDs(first.Sessions), first.Total, first.NextCursor)
	}
	if got := sessionIDs(second.Sessions); len(got) != 1 || got[0] != seeded[0].ID || second.NextCursor != "" {
		t.Fatalf("second page = %v next %q", got, second.NextCursor)
	}
	if _, err := f.app.ListSessions(ctx, SessionListOptions{Cursor: "x"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad cursor err = %v", err)
	}
}

func TestListSessionsRejectsBadFilters(t *testing.T) {
	f := newSessionIndexFixture(t, nil)
	ctx := context.Background()
	for name, opts := range map[string]SessionListOptions{
		"status":  {Status: "running"},
		"harness": {Harness: "../x"},
		"project": {ProjectID: "missing"},
	} {
		if _, err := f.app.ListSessions(ctx, opts); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	empty, err := f.app.ListSessions(ctx, SessionListOptions{})
	if err != nil || len(empty.Sessions) != 0 || empty.Total != 0 {
		t.Fatalf("empty list = %+v, %v", empty, err)
	}
}

func TestGetSessionValidatesIDs(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()

	got, err := f.app.GetSession(ctx, "", seeded[1].ID)
	if err != nil || got.ID != seeded[1].ID || got.Harness != "codex" {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}
	if _, err := f.app.GetSession(ctx, "demo", "ses-2026-12-06-claude-ffffffffffffffff"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown id err = %v", err)
	}
	for _, bad := range []string{"..", "ses-2026-12-06-claude-../x", `ses-2026-12-06-claude-3fa9c1d2e4b5a601\..`, "a/b", ""} {
		if _, err := f.app.GetSession(ctx, "", bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("GetSession(%q) err = %v, want validation", bad, err)
		}
	}
}

func TestCurrentSessionIsLatestOpenOnThisMachine(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()

	current, found, err := f.app.CurrentSession(ctx, "demo", strings.ToUpper(sessionIndexMachine))
	if err != nil || !found || current.ID != seeded[2].ID {
		t.Fatalf("current = %s %v %v, want %s", current.ID, found, err, seeded[2].ID)
	}
	other, found, err := f.app.CurrentSession(ctx, "demo", sessionQueryOtherMachine)
	if err != nil || !found || other.ID != seeded[1].ID {
		t.Fatalf("other machine = %s %v %v", other.ID, found, err)
	}
	if _, found, err := f.app.CurrentSession(ctx, "demo", ""); err != nil || found {
		t.Fatalf("no machine id = %v %v", found, err)
	}
	if _, _, err := f.app.CurrentSession(ctx, "", sessionIndexMachine); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("no project err = %v", err)
	}

	f.app.deps.Now = func() time.Time { return time.Now().Add(72 * time.Hour) }
	if _, found, err := f.app.CurrentSession(ctx, "demo", sessionIndexMachine); err != nil || found {
		t.Fatalf("an abandoned open session is current: %v %v", found, err)
	}
}

func TestReadSessionEventsAtMetadataHoldsNoText(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()
	log := fsstore.NewSessionLog(f.app.cfg.DataDir)
	events := NewSessionEvents(log, func() time.Time { return sessionIndexClock }, config.CaptureConfig{Level: domain.CaptureMetadata}, nil)
	const prompt, command = "kiwi secret plan for the rollout", "go test ./kiwi/..."
	ok := false
	for _, event := range []domain.SessionEvent{
		{Kind: domain.SessionEventPrompt, Text: prompt},
		{Kind: domain.SessionEventTool, Tool: "Bash", Target: command, OK: &ok, Output: "FAIL kiwi"},
	} {
		if err := events.Record(ctx, seeded[2].ID, event); err != nil {
			t.Fatal(err)
		}
	}

	result, err := f.app.ReadSessionEvents(ctx, log, SessionEventsOptions{ID: seeded[2].ID})

	if err != nil || result.Session.ID != seeded[2].ID || len(result.Events) != 2 {
		t.Fatalf("ReadSessionEvents = %+v, %v", result, err)
	}
	for _, event := range result.Events {
		if event.Text != "" || event.Target != "" || event.Output != "" {
			t.Fatalf("metadata event carries text: %+v", event)
		}
	}
	last, err := f.app.ReadSessionEvents(ctx, log, SessionEventsOptions{ID: seeded[2].ID, Limit: 1})
	if err != nil || len(last.Events) != 1 || last.Events[0].Kind != domain.SessionEventTool {
		t.Fatalf("limit 1 = %+v, %v", last.Events, err)
	}
	empty, err := f.app.ReadSessionEvents(ctx, log, SessionEventsOptions{ID: seeded[0].ID})
	if err != nil || empty.Events == nil || len(empty.Events) != 0 {
		t.Fatalf("no log = %+v, %v", empty.Events, err)
	}
	if _, err := f.app.ReadSessionEvents(ctx, log, SessionEventsOptions{ID: "ses-2026-12-06-claude-ffffffffffffffff"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown session err = %v", err)
	}
}

func TestPruneSessionEventsUsesRetention(t *testing.T) {
	f, seeded := seedQueryFixture(t)
	ctx := context.Background()
	log := fsstore.NewSessionLog(f.app.cfg.DataDir)
	events := NewSessionEvents(log, nil, config.CaptureConfig{Level: domain.CaptureMetadata}, nil)
	if err := events.Record(ctx, seeded[0].ID, domain.SessionEvent{Kind: domain.SessionEventStop}); err != nil {
		t.Fatal(err)
	}
	stale := sessionIndexClock.Add(-40 * 24 * time.Hour)
	for _, ext := range []string{".jsonl", ".count"} {
		if err := os.Chtimes(filepath.Join(log.Dir(), seeded[0].ID+ext), stale, stale); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := f.app.PruneSessionEvents(ctx, log)

	if err != nil || removed != 1 {
		t.Fatalf("PruneSessionEvents = %d, %v", removed, err)
	}
	if _, err := f.app.GetSession(ctx, "", seeded[0].ID); err != nil {
		t.Fatalf("prune removed the record: %v", err)
	}
}

func TestSessionQueriesAreUnsupportedInServerMode(t *testing.T) {
	cfg := config.Default()
	cfg.Mode = config.ModeServer
	application := New(cfg, Dependencies{})
	ctx := context.Background()
	log := fsstore.NewSessionLog(t.TempDir())
	_, listErr := application.ListSessions(ctx, SessionListOptions{})
	_, getErr := application.GetSession(ctx, "", "ses-2026-12-06-claude-ffffffffffffffff")
	_, _, currentErr := application.CurrentSession(ctx, "demo", sessionIndexMachine)
	_, eventsErr := application.ReadSessionEvents(ctx, log, SessionEventsOptions{ID: "ses-2026-12-06-claude-ffffffffffffffff"})
	_, pruneErr := application.PruneSessionEvents(ctx, log)
	for name, err := range map[string]error{"list": listErr, "get": getErr, "current": currentErr, "events": eventsErr, "prune": pruneErr} {
		if !errors.Is(err, domain.ErrUnsupported) {
			t.Errorf("%s err = %v, want ErrUnsupported", name, err)
		}
	}
}

func TestDoctorSessionsReportsCountsAndProblemFiles(t *testing.T) {
	f := newSessionIndexFixture(t, nil)
	ctx := context.Background()
	seedQuerySession(t, f, demoSession("doctor-open"), false)

	healthy := f.app.doctorSessions(ctx)

	if healthy.Status != doctorOK || !strings.Contains(healthy.Message, "1 session (1 open)") {
		t.Fatalf("healthy check = %+v", healthy)
	}
	broken := filepath.Join(f.store.Root(), "projects", "demo", "sessions", "ses-2026-12-06-claude-ffffffffffffffff.md")
	if err := os.WriteFile(broken, []byte("---\nid: ses-2026-12-06-claude-ffffffffffffffff\n<<<<<<< HEAD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	warned := f.app.doctorSessions(ctx)
	if warned.Status != doctorWarn || warned.Code != "session-problems" || !strings.Contains(warned.Message, "1 problem file is skipped") {
		t.Fatalf("check with a problem file = %+v", warned)
	}

	cfg := config.Default()
	cfg.Mode = config.ModeServer
	server := New(cfg, Dependencies{}).doctorSessions(ctx)
	if server.Status != doctorOK || !strings.Contains(server.Message, "server mode") {
		t.Fatalf("server check = %+v", server)
	}
}
