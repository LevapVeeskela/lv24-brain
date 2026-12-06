package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	sessionEventID = "ses-2026-12-06-claude-0123456789abcdef"
	// sessionEventFakeToken is an obviously fake value of the GitHub token
	// shape that internal/redact recognises.
	sessionEventFakeToken = "ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000"
	sessionEventPrompt    = "please refactor the parser module"
	sessionEventCommand   = "go test ./internal/parser/..."
	// sessionEventAppendBound is the in-process bound of one tool append on
	// a log that already holds 1,500 events. The spawned-binary 50 ms budget
	// of spec 6.3 is measured by WP4.
	sessionEventAppendBound = 25 * time.Millisecond
)

var sessionEventNow = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

type sessionEventFixture struct {
	dataDir string
	log     *fsstore.SessionLog
	uc      *app.SessionEvents
}

func newSessionEventFixture(t testing.TB, capture config.CaptureConfig) sessionEventFixture {
	t.Helper()
	dataDir := t.TempDir()
	log := fsstore.NewSessionLog(dataDir)
	clock := func() time.Time { return sessionEventNow }
	return sessionEventFixture{dataDir: dataDir, log: log, uc: app.NewSessionEvents(log, clock, capture, nil)}
}

func (f sessionEventFixture) rawLog(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.log.Dir(), sessionEventID+".jsonl"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	return string(raw)
}

func (f sessionEventFixture) record(t testing.TB, event domain.SessionEvent) {
	t.Helper()
	if err := f.uc.Record(context.Background(), sessionEventID, event); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

func sessionToolEvent(tool, target string, ok bool) domain.SessionEvent {
	return domain.SessionEvent{Kind: domain.SessionEventTool, Tool: tool, Target: target, OK: &ok,
		DurationMS: 8421, Output: "FAIL parser_test.go:12"}
}

func TestSessionEventRecordPerLevel(t *testing.T) {
	tests := []struct {
		level       domain.CaptureLevel
		wantPrompt  bool
		wantCommand bool
	}{
		{domain.CaptureMetadata, false, false},
		{domain.CapturePrompts, true, false},
		{domain.CaptureExcerpt, true, true},
		{domain.CaptureFull, true, true},
	}
	for _, tt := range tests {
		t.Run(string(tt.level), func(t *testing.T) {
			f := newSessionEventFixture(t, config.CaptureConfig{Level: tt.level})

			f.record(t, domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: sessionEventPrompt})
			f.record(t, sessionToolEvent("Bash", sessionEventCommand, false))
			raw := f.rawLog(t)

			if got := strings.Contains(raw, sessionEventPrompt); got != tt.wantPrompt {
				t.Errorf("prompt text present = %v, want %v\n%s", got, tt.wantPrompt, raw)
			}
			if got := strings.Contains(raw, sessionEventCommand); got != tt.wantCommand {
				t.Errorf("command present = %v, want %v\n%s", got, tt.wantCommand, raw)
			}
			if got := strings.Contains(raw, "FAIL parser_test.go"); got != tt.wantCommand {
				t.Errorf("failing output present = %v, want %v", got, tt.wantCommand)
			}
			for _, want := range []string{`"e":"prompt"`, `"e":"tool"`, `"tool":"Bash"`, `"ok":false`, `"ms":8421`,
				`"hash":"` + domain.SessionTextHash(sessionEventPrompt) + `"`,
				`"t":"2026-12-06T09:00:00Z"`} {
				if !strings.Contains(raw, want) {
					t.Errorf("log lacks %s\n%s", want, raw)
				}
			}
		})
	}
}

func TestSessionEventOffWritesNothing(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureOff})
	ctx := context.Background()

	err := f.uc.Record(ctx, sessionEventID, domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: sessionEventPrompt})
	toolErr := f.uc.Record(ctx, sessionEventID, sessionToolEvent("Bash", sessionEventCommand, true))

	if err != nil || toolErr != nil {
		t.Fatalf("Record at off: %v %v", err, toolErr)
	}
	entries, readErr := os.ReadDir(f.dataDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Errorf("level off created %d entries in the data directory", len(entries))
	}
}

func TestSessionEventToolAllowList(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureExcerpt, Tools: []string{"Edit"}})

	f.record(t, sessionToolEvent("Bash", sessionEventCommand, false))
	f.record(t, sessionToolEvent("Edit", "internal/parser/parser.go", true))
	raw := f.rawLog(t)

	if strings.Contains(raw, sessionEventCommand) || strings.Contains(raw, "FAIL parser_test.go") {
		t.Errorf("detail of a tool off the list was stored:\n%s", raw)
	}
	if !strings.Contains(raw, "internal/parser/parser.go") {
		t.Errorf("target of a listed tool missing:\n%s", raw)
	}
}

func TestSessionEventPlantedTokenNeverStored(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureExcerpt})
	straddling := strings.Repeat("a", domain.MaxSessionTargetBytes-6) + " " + sessionEventFakeToken

	f.record(t, domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: "use token " + sessionEventFakeToken})
	f.record(t, sessionToolEvent("Bash", "curl -H 'x: "+sessionEventFakeToken+"' localhost", false))
	f.record(t, sessionToolEvent("Bash", straddling, true))
	failing := sessionToolEvent("Bash", "deploy", false)
	failing.Output = "error: bad credential " + sessionEventFakeToken
	f.record(t, failing)

	files, err := filepath.Glob(filepath.Join(f.log.Dir(), "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no session files: %v", err)
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "ghp_") || strings.Contains(string(raw), "FAKEFAKE") {
			t.Errorf("%s contains the planted token", filepath.Base(path))
		}
	}
	if !strings.Contains(f.rawLog(t), "[redacted]") {
		t.Error("expected a redaction marker in the log")
	}
}

// sessionEventStraddleText builds text whose start is a large fake private
// key block (which redaction shrinks by far more than the slack), then
// filler, then the fake token placed so its first 20 characters lie before
// cut and the rest after it. The 20-character head ("ghp_" plus 16) is too
// short for the token pattern, so only dropping the tail removes it.
func sessionEventStraddleText(blockBytes, cut int) string {
	block := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("QUJD", blockBytes/4) + "\n-----END PRIVATE KEY-----\n"
	const head = 20
	filler := strings.Repeat("f", cut-head-len(block))
	return block + filler + sessionEventFakeToken + strings.Repeat(" tail", 20)
}

func TestSessionEventStraddlingSecretAfterShrinkNeverStored(t *testing.T) {
	const slack = 8 << 10 // sessionRedactSlack
	tests := []struct {
		name    string
		level   domain.CaptureLevel
		event   func(text string) domain.SessionEvent
		cut     int
		block   int
		stored  func(domain.SessionEvent) string
		capSize int
	}{
		{
			name: "prompt", level: domain.CapturePrompts,
			event: func(text string) domain.SessionEvent {
				return domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: text}
			},
			cut: domain.MaxSessionPromptBytes + slack, block: 20 << 10,
			stored:  func(e domain.SessionEvent) string { return e.Text },
			capSize: domain.MaxSessionPromptBytes,
		},
		{
			name: "tool target", level: domain.CaptureExcerpt,
			event: func(text string) domain.SessionEvent {
				return sessionToolEvent("Bash", text, true)
			},
			cut: domain.MaxSessionTargetBytes + slack, block: 10 << 10,
			stored:  func(e domain.SessionEvent) string { return e.Target },
			capSize: domain.MaxSessionTargetBytes,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSessionEventFixture(t, config.CaptureConfig{Level: tt.level})
			text := sessionEventStraddleText(tt.block, tt.cut)

			f.record(t, tt.event(text))

			raw := f.rawLog(t)
			if prefix := sessionEventFakeToken[:12]; strings.Contains(raw, prefix) {
				t.Errorf("log holds the token prefix %q", prefix)
			}
			if strings.Contains(raw, "QUJDQUJD") {
				t.Error("log holds the private key body")
			}
			events, err := f.log.ReadSessionEvents(context.Background(), sessionEventID, 0)
			if err != nil || len(events) != 1 {
				t.Fatalf("read %d events: %v", len(events), err)
			}
			// The target case may store nothing: once the key block shrinks
			// by more than the slack, the dropped tail covers what is left.
			if got := len(tt.stored(events[0])); got > tt.capSize {
				t.Errorf("stored %d bytes, cap %d", got, tt.capSize)
			}
		})
	}
}

func TestSessionEventUntruncatedTokenAtEndRedactedNotShortened(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureExcerpt})
	target := strings.Repeat("x", 3000) + " " + sessionEventFakeToken

	f.record(t, domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: "short prompt " + sessionEventFakeToken})
	f.record(t, sessionToolEvent("Bash", target, true))
	events, err := f.log.ReadSessionEvents(context.Background(), sessionEventID, 0)

	if err != nil || len(events) != 2 {
		t.Fatalf("read %d events: %v", len(events), err)
	}
	if events[0].Text != "short prompt [redacted]" {
		t.Errorf("prompt = %q", events[0].Text)
	}
	if want := strings.Repeat("x", 3000) + " [redacted]"; events[1].Target != want {
		t.Errorf("target is %d bytes, want %d", len(events[1].Target), len(want))
	}
}

func TestSessionEventCapsOversizeInput(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureFull})
	prompt := strings.Repeat("p", 3*domain.MaxSessionPromptBytes)
	tool := sessionToolEvent("Bash", strings.Repeat("c", 3*domain.MaxSessionTargetBytes), false)
	tool.Output = strings.Repeat("o", 5000)

	f.record(t, domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: prompt})
	f.record(t, tool)
	events, err := f.log.ReadSessionEvents(context.Background(), sessionEventID, 0)

	if err != nil || len(events) != 2 {
		t.Fatalf("read %d events: %v", len(events), err)
	}
	if len(events[0].Text) != domain.MaxSessionPromptBytes || events[0].Chars != len(prompt) ||
		events[0].Hash != domain.SessionTextHash(prompt) {
		t.Errorf("prompt: %d bytes, chars %d, hash of original %v",
			len(events[0].Text), events[0].Chars, events[0].Hash == domain.SessionTextHash(prompt))
	}
	if len(events[1].Target) != domain.MaxSessionTargetBytes || len(events[1].Output) != domain.MaxSessionOutputRunes {
		t.Errorf("tool: target %d bytes, output %d runes", len(events[1].Target), len(events[1].Output))
	}
}

func TestSessionEventRejectsBadInput(t *testing.T) {
	tests := []struct {
		name  string
		id    string
		event domain.SessionEvent
	}{
		{"unknown kind", sessionEventID, domain.SessionEvent{Kind: "teleport"}},
		{"tool without name", sessionEventID, domain.SessionEvent{Kind: domain.SessionEventTool}},
		{"traversal id", "../../etc/passwd", domain.SessionEvent{Kind: domain.SessionEventStop}},
		{"separator id", "ses-2026-12-06-claude/0123456789abcdef", domain.SessionEvent{Kind: domain.SessionEventStop}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureFull})

			err := f.uc.Record(context.Background(), tt.id, tt.event)

			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("error = %v, want ErrValidation", err)
			}
			if _, statErr := os.Stat(filepath.Join(f.dataDir, "index")); !os.IsNotExist(statErr) {
				t.Errorf("rejected input created index/: %v", statErr)
			}
		})
	}
}

func TestSessionEventCounters(t *testing.T) {
	tests := []struct {
		level     domain.CaptureLevel
		wantFiles int
	}{
		{domain.CaptureMetadata, 0},
		{domain.CapturePrompts, 0},
		{domain.CaptureExcerpt, 2},
		{domain.CaptureFull, 2},
	}
	for _, tt := range tests {
		t.Run(string(tt.level), func(t *testing.T) {
			f := newSessionEventFixture(t, config.CaptureConfig{Level: tt.level})
			for _, event := range []domain.SessionEvent{
				{Kind: domain.SessionEventStart},
				{Kind: domain.SessionEventPrompt, Text: "one"},
				{Kind: domain.SessionEventPrompt, Text: "two"},
				sessionToolEvent("Edit", "a.go", true),
				sessionToolEvent("Write", "b.go", true),
				sessionToolEvent("Edit", "a.go", true),
				sessionToolEvent("Bash", "go vet", false),
				{Kind: domain.SessionEventCompact, Trigger: "auto"},
				{Kind: domain.SessionEventSubagentStop},
				{Kind: domain.SessionEventStop},
			} {
				f.record(t, event)
			}

			got, err := f.uc.Counters(context.Background(), sessionEventID)

			if err != nil {
				t.Fatal(err)
			}
			want := domain.SessionCounters{Prompts: 2, ToolCalls: 4, ToolErrors: 1, FilesTouched: tt.wantFiles,
				Compactions: 1, Subagents: 1}
			if got != want {
				t.Errorf("counters = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSessionEventPruneUsesRetention(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureMetadata, RetentionDays: 7})
	const oldID = "ses-2026-11-20-claude-00000000000000ab"
	f.record(t, domain.SessionEvent{Kind: domain.SessionEventStop})
	if err := f.uc.Record(context.Background(), oldID, domain.SessionEvent{Kind: domain.SessionEventStop}); err != nil {
		t.Fatal(err)
	}
	stale := sessionEventNow.Add(-8 * 24 * time.Hour)
	for _, ext := range []string{".jsonl", ".count"} {
		if err := os.Chtimes(filepath.Join(f.log.Dir(), oldID+ext), stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	// The fixture clock is fixed in the past; keep the fresh session inside
	// the retention relative to it.
	for _, ext := range []string{".jsonl", ".count"} {
		if err := os.Chtimes(filepath.Join(f.log.Dir(), sessionEventID+ext), sessionEventNow, sessionEventNow); err != nil {
			t.Fatal(err)
		}
	}

	removed, err := f.uc.Prune(context.Background())

	if err != nil || removed != 1 {
		t.Fatalf("Prune = %d, %v; want 1", removed, err)
	}
	names, _ := filepath.Glob(filepath.Join(f.log.Dir(), "*"))
	for _, name := range names {
		if strings.Contains(name, oldID) {
			t.Errorf("stale file %s survived", filepath.Base(name))
		}
	}
}

func TestSessionEventNeedsNoStore(t *testing.T) {
	// The fast path: only the data directory and capture settings. Nothing
	// but index/sessions may appear.
	f := newSessionEventFixture(t, config.CaptureConfig{})

	f.record(t, sessionToolEvent("Bash", sessionEventCommand, true))

	entries, err := os.ReadDir(f.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{"index"}) {
		t.Errorf("data directory holds %v, want only index", names)
	}
	if f.uc.Level() != domain.CaptureMetadata {
		t.Errorf("default level = %q", f.uc.Level())
	}
}

func seedSessionEvents(t testing.TB, f sessionEventFixture, n int) {
	t.Helper()
	for range n {
		f.record(t, sessionToolEvent("Bash", sessionEventCommand, true))
	}
}

func TestSessionEventToolAppendFastOnLargeLog(t *testing.T) {
	f := newSessionEventFixture(t, config.CaptureConfig{Level: domain.CaptureExcerpt})
	seedSessionEvents(t, f, 1500)
	const samples = 41
	durations := make([]time.Duration, 0, samples)

	for range samples {
		start := time.Now()
		f.record(t, sessionToolEvent("Bash", sessionEventCommand, true))
		durations = append(durations, time.Since(start))
	}

	slices.Sort(durations)
	if median := durations[samples/2]; median > sessionEventAppendBound {
		t.Errorf("median tool append %v exceeds %v (sorted: %v)", median, sessionEventAppendBound, durations)
	}
}

func BenchmarkSessionEventToolAppend(b *testing.B) {
	f := newSessionEventFixture(b, config.CaptureConfig{Level: domain.CaptureExcerpt})
	seedSessionEvents(b, f, 1500)
	event := sessionToolEvent("Bash", sessionEventCommand, true)
	ctx := context.Background()

	for b.Loop() {
		if err := f.uc.Record(ctx, sessionEventID, event); err != nil {
			b.Fatal(err)
		}
	}
}
