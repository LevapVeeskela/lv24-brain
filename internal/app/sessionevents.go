package app

import (
	"context"
	"fmt"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// sessionRedactSlack is how far past a cap text is kept for redaction, and
// how much of the redacted tail is dropped again when the input was cut. A
// secret that straddles the pre-redaction cut is only half present and not
// recognised; redaction keeps order, so that half always lies in the last
// sessionRedactSlack bytes of the redacted text as long as the secret is
// shorter than the slack. Most internal/redact shapes are short (provider
// tokens of 20-100 characters); the open-ended ones (JWT, bearer and
// key=value values, URL credentials) are bounded in practice by HTTP header
// limits of 8 KiB, which sets the value. A private key block cut before its
// END line is redacted whole by the ingest patterns regardless.
const sessionRedactSlack = 8 << 10

// SessionRedactor replaces secrets in text and reports how many it found.
type SessionRedactor func(text string) (string, int)

// SessionEvents records hook events into the machine-local session event log.
// It is independent of App: building it needs only the log adapter, a clock,
// the capture settings and a redactor, so the per-prompt and per-tool hook
// path opens no record store and no index.
type SessionEvents struct {
	log     ports.SessionEventLog
	now     func() time.Time
	capture config.CaptureConfig
	redact  SessionRedactor
}

// NewSessionEvents builds the use case. A nil clock uses time.Now and a nil
// redactor uses RedactIngest; the capture settings are resolved with
// Effective.
func NewSessionEvents(log ports.SessionEventLog, now func() time.Time, capture config.CaptureConfig,
	redactor SessionRedactor) *SessionEvents {
	if now == nil {
		now = time.Now
	}
	if redactor == nil {
		redactor = RedactIngest
	}
	return &SessionEvents{log: log, now: now, capture: capture.Effective(), redact: redactor}
}

// Level returns the effective capture level.
func (s *SessionEvents) Level() domain.CaptureLevel {
	return s.capture.Level
}

// Record reduces event to what the capture level allows, redacts every
// string, caps the sizes and appends it. At level off it writes nothing and
// creates no file or directory. A zero event time is set from the clock.
func (s *SessionEvents) Record(ctx context.Context, sessionID string, event domain.SessionEvent) error {
	if !s.capture.Level.RecordsSession() {
		return nil
	}
	if !domain.IsSessionID(sessionID) {
		return domain.NewValidationError("session.id", fmt.Sprintf("%q is not a session id", sessionID))
	}
	if event.At.IsZero() {
		event.At = s.now().UTC()
	}
	if err := event.Validate(); err != nil {
		return err
	}
	stored, ok := domain.ReduceSessionEvent(event, s.capture.Level, s.capture.Tools)
	if !ok {
		return nil
	}
	stored = domain.CapSessionEvent(s.redactEvent(stored))
	if err := s.log.AppendSessionEvent(ctx, sessionID, stored); err != nil {
		return fmt.Errorf("record session event %s: %w", stored.Kind, err)
	}
	return nil
}

// redactEvent redacts every string field. Long text is first cut to its cap
// plus a slack, so redaction never runs on unbounded hook input.
func (s *SessionEvents) redactEvent(event domain.SessionEvent) domain.SessionEvent {
	event.Text = s.redactBounded(event.Text, domain.MaxSessionPromptBytes)
	event.Target = s.redactBounded(event.Target, domain.MaxSessionTargetBytes)
	event.Output = s.redactBounded(event.Output, domain.MaxSessionOutputRunes*4)
	event.Tool = s.redactBounded(event.Tool, domain.MaxSessionToolNameBytes)
	event.Trigger = s.redactBounded(event.Trigger, domain.MaxSessionTriggerBytes)
	return event
}

func (s *SessionEvents) redactBounded(text string, capBytes int) string {
	if text == "" {
		return text
	}
	limit := capBytes + sessionRedactSlack
	truncated := len(text) > limit
	text = domain.TruncateSessionBytes(text, limit)
	redacted, _ := s.redact(text)
	if !truncated {
		// Redacted whole: nothing can be a cut secret.
		return redacted
	}
	// The input was cut: drop the tail that may hold a half secret the
	// redactor could not recognise. CapSessionEvent then applies the cap.
	return dropRedactedTail(redacted, sessionRedactSlack)
}

// dropRedactedTail removes the last n bytes of text, cut on a rune boundary
// so that no partial rune remains.
func dropRedactedTail(text string, n int) string {
	if len(text) <= n {
		return ""
	}
	return domain.TruncateSessionBytes(text, len(text)-n)
}

// Counters returns the event counters of a session. FilesTouched is the
// number of distinct targets of file-editing tools in the stored events; it
// stays zero below capture level excerpt, where targets are not stored.
// RecordsWritten is left zero for the caller to fill.
func (s *SessionEvents) Counters(ctx context.Context, sessionID string) (domain.SessionCounters, error) {
	counters, err := s.log.SessionEventCounters(ctx, sessionID)
	if err != nil {
		return domain.SessionCounters{}, fmt.Errorf("read session counters: %w", err)
	}
	counters.FilesTouched = 0
	counters.RecordsWritten = 0
	if s.capture.Level != domain.CaptureExcerpt && s.capture.Level != domain.CaptureFull {
		return counters, nil
	}
	events, err := s.log.ReadSessionEvents(ctx, sessionID, domain.MaxSessionEvents)
	if err != nil {
		return domain.SessionCounters{}, fmt.Errorf("read session events: %w", err)
	}
	counters.FilesTouched = countFilesTouched(events)
	return counters, nil
}

func countFilesTouched(events []domain.SessionEvent) int {
	targets := map[string]struct{}{}
	for _, event := range events {
		if event.Kind == domain.SessionEventTool && event.Target != "" && domain.IsFileEditTool(event.Tool) {
			targets[event.Target] = struct{}{}
		}
	}
	return len(targets)
}

// Prune removes session event logs not modified within the retention and
// reports how many sessions were removed.
func (s *SessionEvents) Prune(ctx context.Context) (int, error) {
	cutoff := s.now().Add(-time.Duration(s.capture.RetentionDays) * 24 * time.Hour)
	removed, err := s.log.PruneSessionLogs(ctx, cutoff)
	if err != nil {
		return removed, fmt.Errorf("prune session event logs: %w", err)
	}
	return removed, nil
}
