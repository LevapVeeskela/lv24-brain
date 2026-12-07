package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SessionEventKind is the internal name of one hook event of a session.
type SessionEventKind string

const (
	SessionEventStart        SessionEventKind = "start"
	SessionEventPrompt       SessionEventKind = "prompt"
	SessionEventTool         SessionEventKind = "tool"
	SessionEventCompact      SessionEventKind = "compact"
	SessionEventSubagentStop SessionEventKind = "subagent_stop"
	SessionEventStop         SessionEventKind = "stop"
	SessionEventEnd          SessionEventKind = "end"
)

// Marker kinds are written by brain itself, never mapped from a hook event.
// They record what this machine already did for a session (spec S2 §5, §11.5)
// and count neither as a prompt nor as a tool call.
const (
	// SessionEventReflectionAsked marks that the stop hook asked the agent to
	// reflect; a session is asked at most once.
	SessionEventReflectionAsked SessionEventKind = "reflection_asked"
	// SessionEventTakeawayFeedback marks one feedback vote of the session on
	// one takeaway; Hash is SessionTextHash of the takeaway id.
	SessionEventTakeawayFeedback SessionEventKind = "takeaway_feedback"
	// SessionEventReflectionFailed marks that the background reflection
	// worker gave up on the session (two unusable answers, or a request that
	// cannot fit the input budget); the worker never picks it again.
	SessionEventReflectionFailed SessionEventKind = "reflection_failed"
)

// Valid reports whether k is one of the seven hook event kinds or one of the
// three marker kinds.
func (k SessionEventKind) Valid() bool {
	return k.IsHookEvent() || k.IsMarker()
}

// IsHookEvent reports whether k is one of the seven kinds a harness hook
// produces (spec S1 §6.1).
func (k SessionEventKind) IsHookEvent() bool {
	switch k {
	case SessionEventStart, SessionEventPrompt, SessionEventTool, SessionEventCompact,
		SessionEventSubagentStop, SessionEventStop, SessionEventEnd:
		return true
	default:
		return false
	}
}

// IsMarker reports whether k is a marker kind written by brain itself.
func (k SessionEventKind) IsMarker() bool {
	return k == SessionEventReflectionAsked || k == SessionEventTakeawayFeedback || k == SessionEventReflectionFailed
}

// HasSessionMarker reports whether events hold a marker of kind; for a
// takeaway_feedback marker the hash must also equal SessionTextHash(target).
func HasSessionMarker(events []SessionEvent, kind SessionEventKind, target string) bool {
	hash := ""
	if kind == SessionEventTakeawayFeedback {
		hash = SessionTextHash(target)
	}
	for _, event := range events {
		if event.Kind == kind && (hash == "" || event.Hash == hash) {
			return true
		}
	}
	return false
}

const (
	// MaxSessionEvents bounds the detailed events of one session log; past it
	// only the counters grow.
	MaxSessionEvents = 2000
	// MaxSessionLogBytes bounds the size of one session log file.
	MaxSessionLogBytes = 2 << 20
	// MaxSessionPromptBytes caps the stored prompt text.
	MaxSessionPromptBytes = 64 << 10
	// MaxSessionTargetBytes caps the stored tool target (command or path).
	MaxSessionTargetBytes = 4 << 10
	// MaxSessionOutputRunes caps the stored excerpt of failing tool output.
	MaxSessionOutputRunes = 500
	// MaxSessionToolNameBytes caps a tool name.
	MaxSessionToolNameBytes = 128
	// MaxSessionTriggerBytes caps a compaction trigger.
	MaxSessionTriggerBytes = 64

	sessionEventHashPrefix = "sha256:"
)

// SessionEvent is one line of the machine-local session event log
// (index/sessions/<session-id>.jsonl). Which fields are set depends on the
// capture level; see ReduceSessionEvent.
type SessionEvent struct {
	At   time.Time        `json:"t"`
	Kind SessionEventKind `json:"e"`
	// N is an optional ordinal the harness supplies (for example the turn).
	N int `json:"n,omitempty"`
	// Chars and Hash describe the original prompt (prompt events) or tool
	// target (tool events) before redaction and truncation.
	Chars int    `json:"chars,omitempty"`
	Hash  string `json:"hash,omitempty"`
	// Text is the prompt text, kept from capture level prompts upward.
	Text string `json:"text,omitempty"`
	Tool string `json:"tool,omitempty"`
	// Target is the command line or file path of a tool call, kept from
	// capture level excerpt upward for tools on the allow-list.
	Target string `json:"target,omitempty"`
	// OK is the tool result; nil when the harness did not say.
	OK *bool `json:"ok,omitempty"`
	// DurationMS is the tool duration in milliseconds.
	DurationMS int64 `json:"ms,omitempty"`
	// Output is the start of failing tool output, kept like Target and only
	// when OK is false.
	Output  string `json:"out,omitempty"`
	Trigger string `json:"trigger,omitempty"`
}

// Failed reports whether the event is a tool call that reported failure.
func (e SessionEvent) Failed() bool {
	return e.Kind == SessionEventTool && e.OK != nil && !*e.OK
}

// Validate checks the shape of an event: a known kind, a time, non-negative
// numbers and a tool name on tool events. It does not check sizes; callers
// cap with CapSessionEvent.
func (e SessionEvent) Validate() error {
	if !e.Kind.Valid() {
		return NewValidationError("sessionEvent.e", fmt.Sprintf(
			"must be start, prompt, tool, compact, subagent_stop, stop, end, reflection_asked, takeaway_feedback or reflection_failed, got %q", e.Kind))
	}
	if e.Kind == SessionEventTakeawayFeedback && !strings.HasPrefix(e.Hash, sessionEventHashPrefix) {
		return NewValidationError("sessionEvent.hash", "is required on a takeaway_feedback event")
	}
	if e.At.IsZero() {
		return NewValidationError("sessionEvent.t", "is required")
	}
	if e.N < 0 || e.Chars < 0 || e.DurationMS < 0 {
		return NewValidationError("sessionEvent", "n, chars and ms must not be negative")
	}
	if e.Kind == SessionEventTool && strings.TrimSpace(e.Tool) == "" {
		return NewValidationError("sessionEvent.tool", "is required on a tool event")
	}
	return nil
}

// captureRank orders the capture levels; an invalid level ranks as off.
func captureRank(level CaptureLevel) int {
	switch level {
	case CaptureMetadata:
		return 1
	case CapturePrompts:
		return 2
	case CaptureExcerpt, CaptureFull:
		return 3
	default:
		return 0
	}
}

// SessionToolAllowed reports whether tool detail may be stored for tool under
// the allow-list: an empty list allows every tool; names compare without case.
func SessionToolAllowed(tool string, allow []string) bool {
	if len(allow) == 0 {
		return true
	}
	for _, name := range allow {
		if strings.EqualFold(strings.TrimSpace(name), tool) {
			return true
		}
	}
	return false
}

// fileEditTools are the tool names, compared without case, whose target is a
// file the tool changed.
var fileEditTools = []string{"Edit", "MultiEdit", "Write", "NotebookEdit", "apply_patch", "patch"}

// IsFileEditTool reports whether tool edits the file named by its target.
func IsFileEditTool(tool string) bool {
	for _, name := range fileEditTools {
		if strings.EqualFold(name, tool) {
			return true
		}
	}
	return false
}

// SessionTextHash returns "sha256:<hex>" of text, or "" for empty text.
func SessionTextHash(text string) string {
	if text == "" {
		return ""
	}
	// Hash in bounded chunks: the input is untrusted and may be large, so no
	// full-size copy is made.
	const chunk = 32 << 10
	digest := sha256.New()
	var buf [chunk]byte
	for start := 0; start < len(text); start += chunk {
		n := copy(buf[:], text[start:min(len(text), start+chunk)])
		_, _ = digest.Write(buf[:n])
	}
	return sessionEventHashPrefix + hex.EncodeToString(digest.Sum(nil))
}

// ReduceSessionEvent returns what of event may be stored at level with the
// tool allow-list, and false when nothing may be stored (level off or
// invalid). Chars and Hash are computed from the original prompt or target,
// before any redaction or truncation:
//
//   - metadata: kind, time, ordinal, tool name, ok flag, duration, trigger,
//     sizes and hashes;
//   - prompts: adds the prompt text;
//   - excerpt and full: add the tool target and, for a failing tool, its
//     output, only for tools on the allow-list.
//
// Marker kinds keep only their kind, time and (takeaway_feedback) hash.
//
// Fields that do not belong to the event kind are dropped. The result is not
// redacted or capped; callers redact every string, then CapSessionEvent.
func ReduceSessionEvent(event SessionEvent, level CaptureLevel, tools []string) (SessionEvent, bool) {
	rank := captureRank(level)
	if rank == 0 {
		return SessionEvent{}, false
	}
	out := SessionEvent{At: event.At, Kind: event.Kind, N: event.N}
	switch event.Kind {
	case SessionEventPrompt:
		out.Chars = utf8.RuneCountInString(event.Text)
		out.Hash = SessionTextHash(event.Text)
		if rank >= captureRank(CapturePrompts) {
			out.Text = event.Text
		}
	case SessionEventTool:
		out.Tool = event.Tool
		out.OK = cloneBool(event.OK)
		out.DurationMS = event.DurationMS
		out.Chars = utf8.RuneCountInString(event.Target)
		out.Hash = SessionTextHash(event.Target)
		if rank >= captureRank(CaptureExcerpt) && SessionToolAllowed(event.Tool, tools) {
			out.Target = event.Target
			if event.Failed() {
				out.Output = event.Output
			}
		}
	case SessionEventCompact:
		out.Trigger = event.Trigger
	case SessionEventTakeawayFeedback:
		// The takeaway id is kept as its hash only, at every level.
		out.Hash = event.Hash
	}
	return out, true
}

// CapSessionEvent truncates every string field to its cap at a rune
// boundary, replaces invalid UTF-8 and strips control characters from the
// single-line fields (tool name and trigger).
func CapSessionEvent(event SessionEvent) SessionEvent {
	event.Text = TruncateSessionBytes(event.Text, MaxSessionPromptBytes)
	event.Target = TruncateSessionBytes(event.Target, MaxSessionTargetBytes)
	event.Output = truncateRunes(strings.ToValidUTF8(event.Output, "�"), MaxSessionOutputRunes)
	event.Tool = singleLine(event.Tool, MaxSessionToolNameBytes)
	event.Trigger = singleLine(event.Trigger, MaxSessionTriggerBytes)
	return event
}

// TruncateSessionBytes returns valid UTF-8 of at most maxBytes bytes, cut at a
// rune boundary. It only slices when the input is already valid and short.
func TruncateSessionBytes(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	if utf8.ValidString(text) {
		return text
	}
	// Each invalid run becomes a 3-byte replacement rune, which may grow the
	// text; trim whole runes until it fits again.
	text = strings.ToValidUTF8(text, "�")
	for len(text) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(text)
		text = text[:len(text)-size]
	}
	return text
}

func truncateRunes(text string, maxRunes int) string {
	count := 0
	for i := range text {
		if count == maxRunes {
			return text[:i]
		}
		count++
	}
	return text
}

func singleLine(text string, maxBytes int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(TruncateSessionBytes(text, maxBytes), ""))
	return strings.TrimSpace(text)
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
