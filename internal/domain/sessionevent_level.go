package domain

import (
	"strings"
	"unicode/utf8"
)

// Capture levels on the wire (S4 §6.2). The client uploads an event only at
// the level the server policy allows; the server refuses an event that
// carries more. Both sides use the S1 §5 definition of what a level may hold:
// metadata keeps sizes and hashes, prompts adds the prompt text, excerpt and
// full add the tool target and the failing output.

// SessionEventWithinLevel reports whether event carries nothing above level.
// Level off (or an invalid level) allows no event at all.
func SessionEventWithinLevel(event SessionEvent, level CaptureLevel) bool {
	rank := captureRank(level)
	if rank == 0 {
		return false
	}
	if event.Text != "" && rank < captureRank(CapturePrompts) {
		return false
	}
	if (event.Target != "" || event.Output != "") && rank < captureRank(CaptureExcerpt) {
		return false
	}
	return true
}

// LimitSessionEvent drops the fields of an already reduced event that level
// does not allow, keeping the sizes and hashes computed from the original
// (unlike ReduceSessionEvent, which recomputes them from the text it keeps).
// The second result is false at level off.
func LimitSessionEvent(event SessionEvent, level CaptureLevel) (SessionEvent, bool) {
	rank := captureRank(level)
	if rank == 0 {
		return SessionEvent{}, false
	}
	if rank < captureRank(CapturePrompts) {
		event.Text = ""
	}
	if rank < captureRank(CaptureExcerpt) {
		event.Target, event.Output = "", ""
	}
	return event, true
}

// SessionEventFitsCaps reports whether every string field of event is within
// the S1 §4.3 caps, which the server enforces instead of truncating silently.
func SessionEventFitsCaps(event SessionEvent) bool {
	return len(event.Text) <= MaxSessionPromptBytes &&
		len(event.Target) <= MaxSessionTargetBytes &&
		utf8.RuneCountInString(event.Output) <= MaxSessionOutputRunes &&
		len(event.Tool) <= MaxSessionToolNameBytes &&
		len(event.Trigger) <= MaxSessionTriggerBytes &&
		len(event.Hash) <= len(sessionEventHashPrefix)+64
}

// ValidateSessionEventUpload rejects kind-mismatched metadata fields and
// malformed hashes so free-form text cannot be smuggled past capture levels.
func ValidateSessionEventUpload(event SessionEvent) error {
	if event.Hash != "" {
		switch event.Kind {
		case SessionEventPrompt, SessionEventTool, SessionEventTakeawayFeedback:
		default:
			return NewValidationError("sessionEvent.hash", "is only allowed on prompt, tool or takeaway_feedback events")
		}
		if !IsValidSessionEventHash(event.Hash) {
			return NewValidationError("sessionEvent.hash", "must be sha256: followed by 64 lowercase hex characters")
		}
	}
	if event.Tool != "" && event.Kind != SessionEventTool {
		return NewValidationError("sessionEvent.tool", "is only allowed on tool events")
	}
	if event.Trigger != "" && event.Kind != SessionEventCompact {
		return NewValidationError("sessionEvent.trigger", "is only allowed on compact events")
	}
	return nil
}

// IsValidSessionEventHash reports whether hash is "sha256:" followed by 64
// lowercase hex characters (71 bytes total).
func IsValidSessionEventHash(hash string) bool {
	return len(hash) == len(sessionEventHashPrefix)+64 &&
		strings.HasPrefix(hash, sessionEventHashPrefix) &&
		isLowerHex(hash[len(sessionEventHashPrefix):])
}
