package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var sessionEventTime = time.Date(2026, 12, 6, 9, 1, 2, 0, time.UTC)

func boolPtr(value bool) *bool { return &value }

func TestSessionEventValidate(t *testing.T) {
	tests := []struct {
		name    string
		event   SessionEvent
		wantErr bool
	}{
		{"prompt", SessionEvent{At: sessionEventTime, Kind: SessionEventPrompt}, false},
		{"tool", SessionEvent{At: sessionEventTime, Kind: SessionEventTool, Tool: "Bash"}, false},
		{"every other kind", SessionEvent{At: sessionEventTime, Kind: SessionEventSubagentStop}, false},
		{"unknown kind", SessionEvent{At: sessionEventTime, Kind: "teleport"}, true},
		{"empty kind", SessionEvent{At: sessionEventTime}, true},
		{"zero time", SessionEvent{Kind: SessionEventStop}, true},
		{"tool without name", SessionEvent{At: sessionEventTime, Kind: SessionEventTool, Tool: " "}, true},
		{"negative duration", SessionEvent{At: sessionEventTime, Kind: SessionEventTool, Tool: "Bash", DurationMS: -1}, true},
		{"negative ordinal", SessionEvent{At: sessionEventTime, Kind: SessionEventPrompt, N: -1}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.event.Validate()

			if tt.wantErr != (err != nil) {
				t.Fatalf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrValidation) {
				t.Errorf("error %v is not ErrValidation", err)
			}
		})
	}
}

func TestReduceSessionEventPrompt(t *testing.T) {
	prompt := SessionEvent{At: sessionEventTime, Kind: SessionEventPrompt, N: 1, Text: "fix the build", Tool: "stray"}
	wantHash := SessionTextHash("fix the build")
	tests := []struct {
		level    CaptureLevel
		wantOK   bool
		wantText string
	}{
		{CaptureOff, false, ""},
		{"bogus", false, ""},
		{CaptureMetadata, true, ""},
		{CapturePrompts, true, "fix the build"},
		{CaptureExcerpt, true, "fix the build"},
		{CaptureFull, true, "fix the build"},
	}
	for _, tt := range tests {
		t.Run(string(tt.level), func(t *testing.T) {
			got, ok := ReduceSessionEvent(prompt, tt.level, nil)

			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got.Text != tt.wantText || got.Hash != wantHash || got.Chars != 13 || got.N != 1 {
				t.Errorf("got %+v", got)
			}
			if got.Tool != "" {
				t.Errorf("tool field leaked onto a prompt event: %q", got.Tool)
			}
		})
	}
}

func TestReduceSessionEventTool(t *testing.T) {
	failing := SessionEvent{
		At: sessionEventTime, Kind: SessionEventTool, Tool: "Bash", Target: "go test ./...",
		OK: boolPtr(false), DurationMS: 8421, Output: "FAIL", Text: "stray",
	}
	tests := []struct {
		name       string
		level      CaptureLevel
		tools      []string
		event      SessionEvent
		wantOK     bool
		wantTarget string
		wantOutput string
	}{
		{"off", CaptureOff, nil, failing, false, "", ""},
		{"metadata", CaptureMetadata, nil, failing, true, "", ""},
		{"prompts", CapturePrompts, nil, failing, true, "", ""},
		{"excerpt all tools", CaptureExcerpt, nil, failing, true, "go test ./...", "FAIL"},
		{"full all tools", CaptureFull, nil, failing, true, "go test ./...", "FAIL"},
		{"excerpt listed", CaptureExcerpt, []string{"bash", "Edit"}, failing, true, "go test ./...", "FAIL"},
		{"excerpt not listed", CaptureExcerpt, []string{"Edit"}, failing, true, "", ""},
		{"excerpt success drops output", CaptureExcerpt, nil, withOK(failing, boolPtr(true)), true, "go test ./...", ""},
		{"excerpt unknown result drops output", CaptureExcerpt, nil, withOK(failing, nil), true, "go test ./...", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ReduceSessionEvent(tt.event, tt.level, tt.tools)

			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got.Target != tt.wantTarget || got.Output != tt.wantOutput {
				t.Errorf("target %q output %q, want %q %q", got.Target, got.Output, tt.wantTarget, tt.wantOutput)
			}
			if got.Tool != "Bash" || got.DurationMS != 8421 || got.Hash != SessionTextHash("go test ./...") || got.Chars != 13 {
				t.Errorf("metadata fields wrong: %+v", got)
			}
			if got.Text != "" {
				t.Errorf("text leaked onto a tool event: %q", got.Text)
			}
		})
	}
}

func withOK(event SessionEvent, ok *bool) SessionEvent {
	event.OK = ok
	return event
}

func TestReduceSessionEventCompactKeepsTrigger(t *testing.T) {
	event := SessionEvent{At: sessionEventTime, Kind: SessionEventCompact, Trigger: "auto", Text: "stray"}

	got, ok := ReduceSessionEvent(event, CaptureMetadata, nil)

	if !ok || got.Trigger != "auto" || got.Text != "" {
		t.Fatalf("got %+v ok %v", got, ok)
	}
}

func TestCapSessionEvent(t *testing.T) {
	event := SessionEvent{
		Text:    strings.Repeat("é", MaxSessionPromptBytes), // 2 bytes per rune
		Target:  strings.Repeat("t", MaxSessionTargetBytes+100),
		Output:  strings.Repeat("ж", MaxSessionOutputRunes+50),
		Tool:    "Ba\x00sh" + strings.Repeat("x", 200),
		Trigger: "auto\n",
	}

	got := CapSessionEvent(event)

	if len(got.Text) > MaxSessionPromptBytes || !utf8.ValidString(got.Text) {
		t.Errorf("text %d bytes, valid %v", len(got.Text), utf8.ValidString(got.Text))
	}
	if len(got.Target) != MaxSessionTargetBytes {
		t.Errorf("target %d bytes", len(got.Target))
	}
	if utf8.RuneCountInString(got.Output) != MaxSessionOutputRunes {
		t.Errorf("output %d runes", utf8.RuneCountInString(got.Output))
	}
	if len(got.Tool) > MaxSessionToolNameBytes || strings.ContainsRune(got.Tool, 0) {
		t.Errorf("tool %q", got.Tool)
	}
	if got.Trigger != "auto" {
		t.Errorf("trigger %q", got.Trigger)
	}
}

func TestTruncateSessionBytes(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"short", "abc", 10, "abc"},
		{"ascii cut", "abcdef", 3, "abc"},
		{"cut inside rune", "aé", 2, "a"},
		{"invalid input", "a\xffb", 10, "a�b"},
		{"invalid grows past cap", "\xff\xff", 2, ""},
		{"zero cap", "abc", 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TruncateSessionBytes(tt.in, tt.max)

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSessionTextHashMatchesWholeText(t *testing.T) {
	long := strings.Repeat("abc", 50000) // spans several hash chunks

	first, second := SessionTextHash(long), SessionTextHash(long+"x")

	if !strings.HasPrefix(first, "sha256:") || len(first) != len("sha256:")+64 || first == second {
		t.Fatalf("hash %q / %q", first, second)
	}
	if SessionTextHash("") != "" {
		t.Error("empty text must have no hash")
	}
}

func TestIsFileEditTool(t *testing.T) {
	for tool, want := range map[string]bool{"Edit": true, "write": true, "MultiEdit": true, "apply_patch": true, "Bash": false, "Read": false} {
		if got := IsFileEditTool(tool); got != want {
			t.Errorf("IsFileEditTool(%q) = %v", tool, got)
		}
	}
}
