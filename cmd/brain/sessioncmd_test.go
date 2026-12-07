package main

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
	cliSessionMachine = "01jdxk2m3n4p5q6r7s8t9v0w1x"
	cliSessionText    = "planted session prompt kiwi"
)

// seedCLISessions stores an open alpha session (with one prompt event) and a
// closed beta session in the fixture's data directory.
func seedCLISessions(t *testing.T, f *ideaFixture) (domain.Session, domain.Session) {
	t.Helper()
	f.register("alpha")
	f.register("beta")
	store, err := fsstore.New(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	started := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	create := func(project, harness, native string, at time.Time) domain.Session {
		session, ok, err := store.CreateSession(ctx, domain.Session{ProjectID: project, Harness: harness, NativeID: native,
			Machine: "host-a", MachineID: cliSessionMachine, StartedAt: at, Capture: domain.CaptureMetadata,
			Summary: "summary of " + native, Counters: domain.SessionCounters{Prompts: 1, ToolCalls: 4}})
		if err != nil || !ok {
			t.Fatalf("CreateSession: %v %v", ok, err)
		}
		return session
	}
	alpha := create("alpha", "claude", "native-a", started)
	beta := create("beta", "codex", "native-b", started.Add(-2*time.Hour))
	beta, err = store.MutateSession(ctx, "beta", beta.ID, beta.UpdatedAt, func(s *domain.Session) error {
		s.Status, s.EndedAt, s.EndReason = domain.SessionClosed, started.Add(-time.Hour), "exit"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := fsstore.NewSessionLog(f.dataDir).AppendSessionEvent(ctx, alpha.ID, domain.SessionEvent{
		At: started, Kind: domain.SessionEventPrompt, N: 1, Chars: 27, Text: cliSessionText}); err != nil {
		t.Fatal(err)
	}
	return alpha, beta
}

func sessionRowIDs(t *testing.T, data map[string]any) []string {
	t.Helper()
	raw, ok := data["sessions"].([]any)
	if !ok {
		t.Fatalf("data.sessions is not a list: %#v", data)
	}
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func TestSessionListFiltersAndJSON(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, beta := seedCLISessions(t, f)

	all := ideaJSONData(t, ideaCLIOK(t, "session", "list", "--config", f.cfg, "--json"))
	claude := ideaJSONData(t, ideaCLIOK(t, "session", "list", "--config", f.cfg, "--json", "--harness", "claude"))
	closed := ideaJSONData(t, ideaCLIOK(t, "session", "list", "--config", f.cfg, "--json", "--status", "closed"))
	limited := ideaJSONData(t, ideaCLIOK(t, "session", "list", "--config", f.cfg, "--json", "--limit", "1"))
	text := ideaCLIOK(t, "session", "list", "--config", f.cfg, "--project", "alpha")

	if ids := sessionRowIDs(t, all); len(ids) != 2 || ids[0] != alpha.ID || ids[1] != beta.ID {
		t.Fatalf("list = %v, want newest first", ids)
	}
	if ids := sessionRowIDs(t, claude); len(ids) != 1 || ids[0] != alpha.ID {
		t.Fatalf("--harness claude = %v", ids)
	}
	if ids := sessionRowIDs(t, closed); len(ids) != 1 || ids[0] != beta.ID {
		t.Fatalf("--status closed = %v", ids)
	}
	if ids := sessionRowIDs(t, limited); len(ids) != 1 || limited["total"] != float64(2) {
		t.Fatalf("--limit 1 = %v", limited)
	}
	if !strings.Contains(text, alpha.ID) || strings.Contains(text, beta.ID) || strings.Contains(text, cliSessionText) {
		t.Fatalf("text list = %q", text)
	}
	for _, bad := range [][]string{{"--status", "running"}, {"--since", "soon"}, {"--limit", "-1"}, {"extra"}} {
		args := append([]string{"session", "list", "--config", f.cfg}, bad...)
		if code, _, _ := ideaCLI(t, args...); code == 0 {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestSessionShowAndEvents(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)

	plain := ideaCLIOK(t, "session", "show", alpha.ID, "--config", f.cfg)
	data := ideaJSONData(t, ideaCLIOK(t, "session", "show", alpha.ID, "--config", f.cfg, "--json"))
	withEvents := ideaJSONData(t, ideaCLIOK(t, "session", "show", alpha.ID, "--config", f.cfg, "--json", "--events"))

	if !strings.Contains(plain, "summary of native-a") || !strings.Contains(plain, "prompts 1, tool calls 4") ||
		strings.Contains(plain, cliSessionText) {
		t.Fatalf("show = %q", plain)
	}
	row := data["session"].(map[string]any)
	if row["id"] != alpha.ID || row["summary"] != "summary of native-a" {
		t.Fatalf("show --json = %v", data)
	}
	if _, has := data["events"]; has {
		t.Fatalf("show without --events printed events: %v", data)
	}
	events, ok := withEvents["events"].([]any)
	if !ok || len(events) != 1 || events[0].(map[string]any)["kind"] != "prompt" {
		t.Fatalf("show --events = %v", withEvents)
	}
	for _, bad := range []string{"..", "ses-2026-12-06-claude-../x", "not-a-session"} {
		if code, _, _ := ideaCLI(t, "session", "show", bad, "--config", f.cfg); code == 0 {
			t.Fatalf("id %q accepted", bad)
		}
	}
	code, _, stderr := ideaCLI(t, "session", "show", "ses-2026-12-06-claude-ffffffffffffffff", "--config", f.cfg)
	if code == 0 || !strings.Contains(stderr, "not found") {
		t.Fatalf("missing session = %d %q", code, stderr)
	}
}

func TestSessionPruneRemovesExpiredLogs(t *testing.T) {
	f := newIdeaFixture(t)
	alpha, _ := seedCLISessions(t, f)
	keep := ideaJSONData(t, ideaCLIOK(t, "session", "prune", "--config", f.cfg, "--json"))
	if keep["pruned"] != float64(0) {
		t.Fatalf("fresh log pruned: %v", keep)
	}
	old := time.Now().Add(-400 * 24 * time.Hour)
	dir := fsstore.NewSessionLog(f.dataDir).Dir()
	err := filepath.Walk(dir, func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}

	out := ideaCLIOK(t, "session", "prune", "--config", f.cfg)

	if !strings.HasPrefix(out, "pruned 1 session event log ") {
		t.Fatalf("prune = %q", out)
	}
	events := ideaJSONData(t, ideaCLIOK(t, "session", "show", alpha.ID, "--config", f.cfg, "--json", "--events"))
	if got, _ := events["events"].([]any); len(got) != 0 {
		t.Fatalf("events after prune = %v", got)
	}
}

func TestIndexPrintsTheSessionCount(t *testing.T) {
	f := newIdeaFixture(t)
	seedCLISessions(t, f)

	out := ideaCLIOK(t, "index", "--rebuild", "--config", f.cfg)

	if !strings.Contains(out, "\nsessions: 2\n") {
		t.Fatalf("index output = %q, want the session count", out)
	}
}
