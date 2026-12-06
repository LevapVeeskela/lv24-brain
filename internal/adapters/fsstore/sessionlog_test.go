package fsstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	testSessionID      = "ses-2026-12-06-claude-0123456789abcdef"
	otherSessionID     = "ses-2026-12-05-codex-fedcba9876543210"
	sessionHelperDir   = "BRAIN_TEST_SESSIONLOG_HELPER_DIR"
	sessionHelperCount = 100
)

var sessionLogNow = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

func toolEvent(ok bool) domain.SessionEvent {
	return domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventTool, Tool: "Bash", OK: &ok, DurationMS: 12}
}

func mustAppend(t *testing.T, log *SessionLog, id string, event domain.SessionEvent) {
	t.Helper()
	if err := log.AppendSessionEvent(context.Background(), id, event); err != nil {
		t.Fatalf("AppendSessionEvent: %v", err)
	}
}

func TestSessionLogAppendReadAndCount(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	events := []domain.SessionEvent{
		{At: sessionLogNow, Kind: domain.SessionEventStart},
		{At: sessionLogNow, Kind: domain.SessionEventPrompt, N: 1, Chars: 5, Hash: "sha256:00"},
		toolEvent(true),
		toolEvent(false),
		{At: sessionLogNow, Kind: domain.SessionEventCompact, Trigger: "auto"},
		{At: sessionLogNow, Kind: domain.SessionEventSubagentStop},
		{At: sessionLogNow, Kind: domain.SessionEventStop},
		{At: sessionLogNow, Kind: domain.SessionEventEnd},
	}

	for _, event := range events {
		mustAppend(t, log, testSessionID, event)
	}
	got, err := log.ReadSessionEvents(ctx, testSessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	counters, err := log.SessionEventCounters(ctx, testSessionID)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != len(events) || got[4].Trigger != "auto" || !got[3].Failed() {
		t.Fatalf("read %d events: %+v", len(got), got)
	}
	want := domain.SessionCounters{Prompts: 1, ToolCalls: 2, ToolErrors: 1, Compactions: 1, Subagents: 1}
	if counters != want {
		t.Errorf("counters = %+v, want %+v", counters, want)
	}
	tail, _ := log.ReadSessionEvents(ctx, testSessionID, 2)
	if len(tail) != 2 || tail[1].Kind != domain.SessionEventEnd {
		t.Errorf("limited read = %+v, want the last two events", tail)
	}
}

func TestSessionLogFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}
	log := NewSessionLog(t.TempDir())

	mustAppend(t, log, testSessionID, toolEvent(true))

	dirInfo, err := os.Stat(log.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %v, want 0700", dirInfo.Mode().Perm())
	}
	for _, ext := range []string{sessionLogExt, sessionCountExt} {
		info, err := os.Stat(filepath.Join(log.Dir(), testSessionID+ext))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", ext, info.Mode().Perm())
		}
	}
}

func TestSessionLogRejectsBadSessionIDs(t *testing.T) {
	ids := []string{
		"", "..", "../escape", "ses-2026-12-06-claude-0123456789abcdef/../x",
		`ses-2026-12-06-claude\0123456789abcdef`, "ses-2026-12-06-claude-0123456789ABCDEF",
		"ses-2026-13-06-claude-0123456789abcdef", "rec-2026-12-06-claude-0123456789abcdef",
		"ses-2026-12-06-cl/ude-0123456789abcdef",
	}
	dataDir := t.TempDir()
	log := NewSessionLog(dataDir)
	ctx := context.Background()
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			appendErr := log.AppendSessionEvent(ctx, id, toolEvent(true))
			_, readErr := log.ReadSessionEvents(ctx, id, 0)
			_, countErr := log.SessionEventCounters(ctx, id)
			deleteErr := log.DeleteSessionLog(ctx, id)

			for name, err := range map[string]error{"append": appendErr, "read": readErr, "count": countErr, "delete": deleteErr} {
				if !errors.Is(err, domain.ErrValidation) {
					t.Errorf("%s error = %v, want ErrValidation", name, err)
				}
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index")); !os.IsNotExist(err) {
		t.Errorf("rejected ids created index/: %v", err)
	}
}

func TestSessionLogRejectsUnknownKind(t *testing.T) {
	log := NewSessionLog(t.TempDir())

	err := log.AppendSessionEvent(context.Background(), testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: "teleport"})

	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("error = %v, want ErrValidation", err)
	}
}

func TestSessionLogEventLimitKeepsCounting(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	// Arrange: a log that already holds MaxSessionEvents-1 events.
	seedSessionLog(t, log, testSessionID, domain.MaxSessionEvents-1)

	for range 3 {
		mustAppend(t, log, testSessionID, toolEvent(false))
	}
	events, err := log.ReadSessionEvents(ctx, testSessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	counters, err := log.SessionEventCounters(ctx, testSessionID)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != domain.MaxSessionEvents {
		t.Errorf("stored %d events, want %d", len(events), domain.MaxSessionEvents)
	}
	if counters.ToolCalls != domain.MaxSessionEvents+2 || counters.ToolErrors != 3 {
		t.Errorf("counters = %+v, want %d tool calls and 3 errors", counters, domain.MaxSessionEvents+2)
	}
}

func TestSessionLogByteLimitKeepsCounting(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	mustAppend(t, log, testSessionID, toolEvent(true))
	logPath := filepath.Join(log.Dir(), testSessionID+sessionLogExt)
	padding := bytes.Repeat([]byte(" "), domain.MaxSessionLogBytes-200)
	padding = append(padding, '\n')
	appendRaw(t, logPath, padding)
	big := domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventPrompt, Text: strings.Repeat("x", 1000)}

	mustAppend(t, log, testSessionID, big)
	mustAppend(t, log, testSessionID, big)

	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > domain.MaxSessionLogBytes {
		t.Errorf("log grew to %d bytes, limit %d", info.Size(), domain.MaxSessionLogBytes)
	}
	counters, _ := log.SessionEventCounters(ctx, testSessionID)
	if counters.Prompts != 2 || counters.ToolCalls != 1 {
		t.Errorf("counters = %+v, want 2 prompts and 1 tool call", counters)
	}
}

func TestSessionLogMarkersDoNotCount(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	mustAppend(t, log, testSessionID, toolEvent(true))
	mustAppend(t, log, testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventReflectionAsked})
	mustAppend(t, log, testSessionID, domain.SessionEvent{
		At: sessionLogNow, Kind: domain.SessionEventTakeawayFeedback, Hash: domain.SessionTextHash("tk-1"),
	})
	mustAppend(t, log, testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventReflectionFailed})

	events, err := log.ReadSessionEvents(ctx, testSessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	counters, err := log.SessionEventCounters(ctx, testSessionID)
	if err != nil {
		t.Fatal(err)
	}

	if len(events) != 4 || events[1].Kind != domain.SessionEventReflectionAsked || events[2].Hash != domain.SessionTextHash("tk-1") ||
		events[3].Kind != domain.SessionEventReflectionFailed {
		t.Fatalf("read %+v", events)
	}
	if want := (domain.SessionCounters{ToolCalls: 1}); counters != want {
		t.Errorf("counters = %+v, want %+v", counters, want)
	}
}

func TestSessionLogMarkersPassTheEventAndByteLimits(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	seedSessionLog(t, log, testSessionID, domain.MaxSessionEvents)
	logPath := filepath.Join(log.Dir(), testSessionID+sessionLogExt)
	padding := append(bytes.Repeat([]byte(" "), domain.MaxSessionLogBytes), '\n')
	appendRaw(t, logPath, padding)

	mustAppend(t, log, testSessionID, toolEvent(true))
	mustAppend(t, log, testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventReflectionAsked})
	mustAppend(t, log, testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventReflectionFailed})
	events, err := log.ReadSessionEvents(ctx, testSessionID, 1<<30)
	if err != nil {
		t.Fatal(err)
	}

	if !domain.HasSessionMarker(events, domain.SessionEventReflectionAsked, "") ||
		!domain.HasSessionMarker(events, domain.SessionEventReflectionFailed, "") {
		t.Fatal("a marker past the hook event limits was dropped")
	}
	if len(events) != domain.MaxSessionEvents+2 {
		t.Errorf("stored %d events, want %d hook events and the two markers", len(events), domain.MaxSessionEvents)
	}
}

// A marker past the read limit is refused, never dropped silently, and
// writes neither a line nor a counter token.
func TestSessionLogMarkerPastTheReadLimitIsAnError(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	mustAppend(t, log, testSessionID, toolEvent(true))
	logPath := filepath.Join(log.Dir(), testSessionID+sessionLogExt)
	appendRaw(t, logPath, append(bytes.Repeat([]byte(" "), sessionLogReadLimit), '\n'))
	countBefore, _ := os.ReadFile(filepath.Join(log.Dir(), testSessionID+sessionCountExt))

	err := log.AppendSessionEvent(ctx, testSessionID, domain.SessionEvent{At: sessionLogNow, Kind: domain.SessionEventReflectionAsked})

	if !errors.Is(err, ErrSessionMarkerDoesNotFit) {
		t.Fatalf("error = %v, want ErrSessionMarkerDoesNotFit", err)
	}
	countAfter, _ := os.ReadFile(filepath.Join(log.Dir(), testSessionID+sessionCountExt))
	if !bytes.Equal(countBefore, countAfter) {
		t.Errorf("counter file changed: %q -> %q", countBefore, countAfter)
	}
	// A hook event past the limits still only loses its detail.
	if err := log.AppendSessionEvent(ctx, testSessionID, toolEvent(true)); err != nil {
		t.Errorf("hook event past the limits = %v, want nil", err)
	}
}

func TestSessionLogSkipsTornLines(t *testing.T) {
	tests := []struct {
		name string
		tail string
		want int
	}{
		{"torn last line", `{"t":"2026-12-06T09:0`, 2},
		{"garbage line", "not json\n", 2},
		{"invalid kind", `{"t":"2026-12-06T09:00:00Z","e":"teleport"}` + "\n", 2},
		{"whole line glued to a torn one", `{"t":"2026-12-06T09:0{"t":"2026-12-06T09:00:00Z","e":"stop"}` + "\n", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := NewSessionLog(t.TempDir())
			mustAppend(t, log, testSessionID, toolEvent(true))
			mustAppend(t, log, testSessionID, toolEvent(false))
			appendRaw(t, filepath.Join(log.Dir(), testSessionID+sessionLogExt), []byte(tt.tail))

			events, err := log.ReadSessionEvents(context.Background(), testSessionID, 0)

			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(events) != tt.want {
				t.Errorf("read %d events, want %d", len(events), tt.want)
			}
		})
	}
}

func TestSessionLogMissingSessionIsEmpty(t *testing.T) {
	dataDir := t.TempDir()
	log := NewSessionLog(dataDir)
	ctx := context.Background()

	events, readErr := log.ReadSessionEvents(ctx, testSessionID, 0)
	counters, countErr := log.SessionEventCounters(ctx, testSessionID)
	removed, pruneErr := log.PruneSessionLogs(ctx, sessionLogNow)

	if readErr != nil || countErr != nil || pruneErr != nil {
		t.Fatalf("errors: %v %v %v", readErr, countErr, pruneErr)
	}
	if len(events) != 0 || counters != (domain.SessionCounters{}) || removed != 0 {
		t.Errorf("got %v %+v %d", events, counters, removed)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "index")); !os.IsNotExist(err) {
		t.Errorf("reads created index/: %v", err)
	}
}

func TestSessionLogConcurrentGoroutines(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	const writers, each = 8, 40
	var wg sync.WaitGroup
	errs := make(chan error, writers*each)

	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				if err := log.AppendSessionEvent(context.Background(), testSessionID, toolEvent(i%2 == 0)); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("append: %v", err)
	}
	assertSessionLogTotals(t, log, writers*each, writers*each/2)
}

// TestSessionLogHelperProcess is the child of TestSessionLogConcurrentProcesses;
// it does nothing unless the parent set the helper environment variable.
func TestSessionLogHelperProcess(t *testing.T) {
	dataDir := os.Getenv(sessionHelperDir)
	if dataDir == "" {
		t.Skip("helper process only")
	}
	log := NewSessionLog(dataDir)
	for i := range sessionHelperCount {
		if err := log.AppendSessionEvent(context.Background(), testSessionID, toolEvent(i%2 == 0)); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
}

func TestSessionLogConcurrentProcesses(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns child processes")
	}
	dataDir := t.TempDir()
	log := NewSessionLog(dataDir)
	const children = 2
	cmds := make([]*exec.Cmd, children)
	outputs := make([]*bytes.Buffer, children)
	for i := range cmds {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSessionLogHelperProcess$", "-test.count=1")
		cmd.Env = append(os.Environ(), sessionHelperDir+"="+dataDir)
		outputs[i] = &bytes.Buffer{}
		cmd.Stdout, cmd.Stderr = outputs[i], outputs[i]
		if err := cmd.Start(); err != nil {
			t.Fatalf("start child: %v", err)
		}
		cmds[i] = cmd
	}

	for i := range sessionHelperCount {
		mustAppend(t, log, testSessionID, toolEvent(i%2 == 0))
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child %d: %v\n%s", i, err, outputs[i])
		}
	}

	total := (children + 1) * sessionHelperCount
	assertSessionLogTotals(t, log, total, total/2)
}

func assertSessionLogTotals(t *testing.T, log *SessionLog, calls, errorsWant int) {
	t.Helper()
	ctx := context.Background()
	counters, err := log.SessionEventCounters(ctx, testSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if counters.ToolCalls != calls || counters.ToolErrors != errorsWant {
		t.Errorf("counters = %+v, want %d calls and %d errors", counters, calls, errorsWant)
	}
	raw, err := os.ReadFile(filepath.Join(log.Dir(), testSessionID+sessionLogExt))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
	if len(lines) != calls {
		t.Fatalf("log has %d lines, want %d", len(lines), calls)
	}
	for i, line := range lines {
		if _, ok := parseSessionEvent(line); !ok {
			t.Fatalf("line %d is corrupt: %q", i+1, line)
		}
	}
}

func TestSessionLogPruneByAge(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	const countOnlyID = "ses-2026-11-01-opencode-00000000000000aa"
	mustAppend(t, log, testSessionID, toolEvent(true))
	mustAppend(t, log, otherSessionID, toolEvent(true))
	mustAppend(t, log, countOnlyID, toolEvent(true))
	if err := os.Remove(filepath.Join(log.Dir(), countOnlyID+sessionLogExt)); err != nil {
		t.Fatal(err)
	}
	stranger := filepath.Join(log.Dir(), "notes.txt")
	writeSessionFile(t, stranger, "keep")
	old := sessionLogNow.Add(-40 * 24 * time.Hour)
	for _, path := range []string{
		filepath.Join(log.Dir(), otherSessionID+sessionLogExt),
		filepath.Join(log.Dir(), otherSessionID+sessionCountExt),
		filepath.Join(log.Dir(), countOnlyID+sessionCountExt),
		stranger,
	} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := sessionLogNow.Add(-30 * 24 * time.Hour)
	recent := sessionLogNow.Add(-time.Hour)
	for _, ext := range []string{sessionLogExt, sessionCountExt} {
		if err := os.Chtimes(filepath.Join(log.Dir(), testSessionID+ext), recent, recent); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := log.PruneSessionLogs(ctx, cutoff)

	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Errorf("removed %d sessions, want 2", removed)
	}
	assertExists(t, filepath.Join(log.Dir(), testSessionID+sessionLogExt), true)
	assertExists(t, filepath.Join(log.Dir(), testSessionID+sessionCountExt), true)
	assertExists(t, filepath.Join(log.Dir(), otherSessionID+sessionLogExt), false)
	assertExists(t, filepath.Join(log.Dir(), otherSessionID+sessionCountExt), false)
	assertExists(t, filepath.Join(log.Dir(), countOnlyID+sessionCountExt), false)
	assertExists(t, stranger, true)
}

func TestSessionLogPruneKeepsSessionWithFreshCounterFile(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	mustAppend(t, log, testSessionID, toolEvent(true))
	old := sessionLogNow.Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(log.Dir(), testSessionID+sessionLogExt), old, old); err != nil {
		t.Fatal(err)
	}
	fresh := sessionLogNow
	if err := os.Chtimes(filepath.Join(log.Dir(), testSessionID+sessionCountExt), fresh, fresh); err != nil {
		t.Fatal(err)
	}

	removed, err := log.PruneSessionLogs(context.Background(), sessionLogNow.Add(-30*24*time.Hour))

	if err != nil || removed != 0 {
		t.Fatalf("removed %d, err %v; a session with a fresh file must stay", removed, err)
	}
}

func TestSessionLogPruneDoesNotFollowSymlinks(t *testing.T) {
	dataDir := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, testSessionID+sessionLogExt)
	writeSessionFile(t, target, "{}\n")
	old := sessionLogNow.Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(target, old, old); err != nil {
		t.Fatal(err)
	}
	log := NewSessionLog(dataDir)
	if err := os.MkdirAll(log.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(log.Dir(), testSessionID+sessionLogExt)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	removed, err := log.PruneSessionLogs(context.Background(), sessionLogNow)

	if err != nil || removed != 0 {
		t.Fatalf("removed %d, err %v", removed, err)
	}
	assertExists(t, target, true)
}

func TestSessionLogPruneRefusesSymlinkedDirectory(t *testing.T) {
	dataDir := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, testSessionID+sessionCountExt)
	writeSessionFile(t, victim, "t")
	old := sessionLogNow.Add(-40 * 24 * time.Hour)
	if err := os.Chtimes(victim, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "index"), 0o700); err != nil {
		t.Fatal(err)
	}
	log := NewSessionLog(dataDir)
	if err := os.Symlink(outside, log.Dir()); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := log.PruneSessionLogs(context.Background(), sessionLogNow)

	if err == nil {
		t.Error("prune through a symlinked directory must fail")
	}
	assertExists(t, victim, true)
}

func TestSessionLogDelete(t *testing.T) {
	log := NewSessionLog(t.TempDir())
	ctx := context.Background()
	mustAppend(t, log, testSessionID, toolEvent(true))

	if err := log.DeleteSessionLog(ctx, testSessionID); err != nil {
		t.Fatal(err)
	}
	if err := log.DeleteSessionLog(ctx, testSessionID); err != nil {
		t.Fatalf("second delete: %v", err)
	}

	assertExists(t, filepath.Join(log.Dir(), testSessionID+sessionLogExt), false)
	assertExists(t, filepath.Join(log.Dir(), testSessionID+sessionCountExt), false)
}

// seedSessionLog writes n tool events straight to both files.
func seedSessionLog(t *testing.T, log *SessionLog, id string, n int) {
	t.Helper()
	line, err := encodeSessionEvent(toolEvent(true))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(log.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	writeSessionFile(t, filepath.Join(log.Dir(), id+sessionLogExt), strings.Repeat(string(line), n))
	writeSessionFile(t, filepath.Join(log.Dir(), id+sessionCountExt), strings.Repeat(string(tokenTool), n))
}

func writeSessionFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendRaw(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := appendOnce(path, data); err != nil {
		t.Fatal(err)
	}
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Lstat(path)
	if got := err == nil; got != want {
		t.Errorf("%s exists = %v, want %v (%v)", filepath.Base(path), got, want, err)
	}
}
