package httpapi

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Server logs (S4 §10): the last structured log records of this process,
// kept by an in-memory ring (internal/server/logring.go) that redacts every
// record before it is stored or written. GET /v1/logs lists them, GET
// /v1/logs/stream follows them as server-sent events (bearer or the
// single-use ticket of POST /v1/events/ticket). Both need audit.read (admin);
// logs are operational records, not another user's private data, so reading
// them writes no access-audit row.

// LogEntry is one redacted log record. Attrs are flattened to strings
// ("group.key" for grouped attributes).
type LogEntry struct {
	Seq     int64             `json:"seq"`
	Time    time.Time         `json:"time"`
	Level   string            `json:"level"`
	Message string            `json:"msg"`
	Attrs   map[string]string `json:"attrs,omitempty"`
}

// LogFilter narrows a log listing: records at or above MinLevel, at or after
// Since, with a sequence above AfterSeq and (when BeforeSeq is set) below
// BeforeSeq, whose message or an attribute contains Query
// (case-insensitive). Limit keeps the newest records, or the oldest with
// Oldest (forward paging after AfterSeq).
type LogFilter struct {
	MinLevel  slog.Level
	Since     time.Time
	AfterSeq  int64
	BeforeSeq int64
	Query     string
	Limit     int
	Oldest    bool
}

// Matches reports whether entry passes the filter (Limit aside).
func (f LogFilter) Matches(entry LogEntry) bool {
	if logLevel(entry.Level) < f.MinLevel || entry.Seq <= f.AfterSeq {
		return false
	}
	if f.BeforeSeq > 0 && entry.Seq >= f.BeforeSeq {
		return false
	}
	if !f.Since.IsZero() && entry.Time.Before(f.Since) {
		return false
	}
	if f.Query == "" {
		return true
	}
	query := strings.ToLower(f.Query)
	if strings.Contains(strings.ToLower(entry.Message), query) {
		return true
	}
	for key, value := range entry.Attrs {
		if strings.Contains(strings.ToLower(key+"="+value), query) {
			return true
		}
	}
	return false
}

// LogSource is the log ring as the API reads it.
type LogSource interface {
	// Logs returns the newest matching records (the oldest with
	// filter.Oldest), oldest first.
	Logs(filter LogFilter) []LogEntry
	// Window returns the sequence of the oldest record still held and of
	// the newest record ever appended (0, 0 before the first record).
	// Records between a client's position and oldest were evicted.
	Window() (oldest, latest int64)
	// Epoch names the ring: a new one per process start, where sequences
	// begin again. Positions from another epoch mean nothing here.
	Epoch() string
	// Subscribe follows new records; dropped counts the records skipped
	// because the subscriber was slow. cancel ends the subscription and
	// closes entries.
	Subscribe() (entries <-chan LogEntry, dropped func() int64, cancel func())
}

// logStreamSlots bounds the concurrent log streams of one API: every stream
// holds a ring subscription and a goroutine, and log streams are an admin
// tool, so a few are enough.
type logStreamSlots struct{ open atomic.Int64 }

// acquire takes a slot; false when maxLogStreams are open.
func (s *logStreamSlots) acquire() bool {
	if s.open.Add(1) > maxLogStreams {
		s.open.Add(-1)
		return false
	}
	return true
}

func (s *logStreamSlots) release() { s.open.Add(-1) }

const (
	// maxLogStreams bounds the concurrent GET /v1/logs/stream connections;
	// past it the route answers 429 rate_limited with Retry-After.
	maxLogStreams       = 8
	logsUnavailableCode = "logs_unavailable"
	defaultLogLimit     = 500
	maximumLogLimit     = 5000
	maxLogQueryRunes    = 200
)

// authedCapStream registers a GET stream behind one capability that also
// accepts the single-use event-stream ticket (EventSource cannot send an
// Authorization header).
func (a *API) authedCapStream(pattern string, handler http.HandlerFunc, capability domain.Capability) {
	a.patterns = append(a.patterns, pattern)
	check := func(role domain.Role) bool { return role.Can(capability) }
	a.mux.Handle(pattern, a.withAuth(check, capability.Scope(), true, handler))
}

// logListResponse is the GET /v1/logs answer. Epoch names the ring (one
// per process start); OldestSeq and LatestSeq are its window when the
// answer was built; Missed counts the records after the requested after=
// that the ring already evicted (0 without after=, or when nothing is gone).
//
// Reset is true when the cursor (after= or before=) cannot be used here:
// its epoch= is not this ring's (the server restarted), or after= is beyond
// the newest record. The cursor is then ignored: items are the first page
// in its direction (the oldest records for after=, the newest for before=).
type logListResponse struct {
	Items     []LogEntry `json:"items"`
	Epoch     string     `json:"epoch"`
	OldestSeq int64      `json:"oldestSeq"`
	LatestSeq int64      `json:"latestSeq"`
	Missed    int64      `json:"missed"`
	Reset     bool       `json:"reset"`
}

// listLogs serves GET /v1/logs?level=&since=&q=&limit=&after=&before=&epoch=.
// before pages backwards (the newest records older than a sequence), after
// pages forwards (the oldest records newer than a sequence); epoch is the
// epoch the cursor came from.
func (a *API) listLogs(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Logs == nil {
		writeErrorCode(w, http.StatusServiceUnavailable, logsUnavailableCode, "this server keeps no log ring")
		return
	}
	filter, err := logFilterFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	cursor, err := logCursorFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	oldest, latest := a.cfg.Logs.Window()
	epoch := a.cfg.Logs.Epoch()
	positioned := cursor.afterSet || cursor.before > 0
	reset := positioned && ((cursor.epoch != "" && cursor.epoch != epoch) || cursor.after > latest)
	filter.Oldest = cursor.afterSet
	missed := int64(0)
	if !reset {
		filter.AfterSeq, filter.BeforeSeq = cursor.after, cursor.before
		if cursor.afterSet {
			missed = missedLogs(cursor.after, oldest)
		}
	}
	items := a.cfg.Logs.Logs(filter)
	writeJSON(w, http.StatusOK, logListResponse{Items: items, Epoch: epoch, OldestSeq: oldest, LatestSeq: latest,
		Missed: missed, Reset: reset})
}

// logCursor is the after=, before= and epoch= of GET /v1/logs and the
// after= and epoch= of GET /v1/logs/stream: sequences (0 when absent) and
// the epoch they came from ("" when absent: taken as this ring's).
// afterSet tells after=0 ("from the oldest record the ring keeps") from no
// after= at all (the newest records; on the stream, new records only).
type logCursor struct {
	after, before int64
	afterSet      bool
	epoch         string
}

// maxLogEpochBytes bounds the epoch= parameter.
const maxLogEpochBytes = 64

func logCursorFromQuery(r *http.Request) (logCursor, error) {
	var cursor logCursor
	for name, dst := range map[string]*int64{"after": &cursor.after, "before": &cursor.before} {
		raw := queryString(r, name)
		if raw == "" {
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if name == "after" && err == nil && value == 0 {
			cursor.afterSet = true
			continue
		}
		if err != nil || value < 1 {
			message := "must be a positive log sequence"
			if name == "after" {
				message = "must be 0 or a positive log sequence"
			}
			return cursor, domain.NewValidationError(name, message)
		}
		*dst = value
		cursor.afterSet = cursor.afterSet || name == "after"
	}
	if cursor.afterSet && cursor.before > 0 {
		return cursor, domain.NewValidationError("before", "cannot be combined with after")
	}
	cursor.epoch = queryString(r, "epoch")
	if !validLogEpoch(cursor.epoch) {
		return cursor, domain.NewValidationError("epoch", "must be the epoch of a log answer")
	}
	return cursor, nil
}

// validLogEpoch accepts "" or up to maxLogEpochBytes letters and digits.
func validLogEpoch(epoch string) bool {
	if len(epoch) > maxLogEpochBytes {
		return false
	}
	for _, c := range epoch {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// missedLogs counts the records after position that the ring evicted:
// those between position and the oldest record it still holds. Position 0
// is the start of the epoch, so every evicted record counts.
func missedLogs(position, oldest int64) int64 {
	if position < 0 || oldest == 0 || position >= oldest-1 {
		return 0
	}
	return oldest - 1 - position
}

func logFilterFromQuery(r *http.Request) (LogFilter, error) {
	filter := LogFilter{MinLevel: slog.LevelInfo, Limit: defaultLogLimit}
	if raw := queryString(r, "level"); raw != "" {
		level, ok := parseLogLevel(raw)
		if !ok {
			return filter, domain.NewValidationError("level", "must be debug, info, warn or error")
		}
		filter.MinLevel = level
	}
	if raw := queryString(r, "since"); raw != "" {
		since, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return filter, domain.NewValidationError("since", "must be an RFC 3339 time")
		}
		filter.Since = since.UTC()
	}
	filter.Query = queryString(r, "q")
	if utf8.RuneCountInString(filter.Query) > maxLogQueryRunes {
		return filter, domain.NewValidationError("q", "must be at most 200 characters")
	}
	if raw := queryString(r, "limit"); raw != "" {
		limit := queryInt(r, "limit")
		if limit < 1 || limit > maximumLogLimit {
			return filter, domain.NewValidationError("limit", "must be between 1 and 5000")
		}
		filter.Limit = limit
	}
	return filter, nil
}

// streamLogs serves GET /v1/logs/stream: first an "epoch" event (data
// {"epoch", "oldestSeq", "latestSeq"}), then an optional replay of the ring
// after the position (Last-Event-ID, else ?after= with ?epoch=), then new
// records as "log" events whose id is "<epoch>:<seq>", a "dropped" event
// with the count when records were skipped for a slow client, and
// heartbeats.
func (a *API) streamLogs(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Logs == nil {
		writeErrorCode(w, http.StatusServiceUnavailable, logsUnavailableCode, "this server keeps no log ring")
		return
	}
	filter, err := logFilterFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	cursor, err := logCursorFromQuery(r)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if cursor.before > 0 {
		a.writeError(w, r, domain.NewValidationError("before", "is not accepted by the stream"))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErrorCode(w, http.StatusInternalServerError, "internal", "streaming is not supported")
		return
	}
	if !a.logStreams.acquire() {
		w.Header().Set("Retry-After", strconv.FormatInt(int64(a.cfg.SSERetry.Seconds())+1, 10))
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", "too many open log streams")
		return
	}
	defer a.logStreams.release()
	entries, dropped, cancel := a.cfg.Logs.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprintf(w, "retry: %d\n\n", a.cfg.SSERetry.Milliseconds()); err != nil {
		return
	}
	epoch := a.cfg.Logs.Epoch()
	oldest, latest := a.cfg.Logs.Window()
	hello, _ := json.Marshal(map[string]any{"epoch": epoch, "oldestSeq": oldest, "latestSeq": latest})
	if _, err := fmt.Fprintf(w, "event: epoch\ndata: %s\n\n", hello); err != nil {
		return
	}
	lastSent := int64(0)
	if position := logStreamPosition(r, cursor); position.set {
		replayed, ok := a.replayLogs(w, filter, position, epoch)
		if !ok {
			return
		}
		lastSent = replayed
	}
	flusher.Flush()
	reported := int64(0)
	heartbeat, stopHeartbeat := a.newHeartbeat()
	defer stopHeartbeat()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-a.broker.done:
			return
		case entry, open := <-entries:
			if !open {
				return
			}
			if n := dropped(); n > reported {
				if _, err := fmt.Fprintf(w, "event: dropped\ndata: {\"count\":%d}\n\n", n-reported); err != nil {
					return
				}
				reported = n
			}
			if entry.Seq <= lastSent || !filter.Matches(entry) {
				continue
			}
			if writeLogEvent(w, epoch, entry) != nil {
				return
			}
			lastSent = entry.Seq
			flusher.Flush()
		case <-heartbeat:
			// A disabled or demoted admin, a revoked token or a logged-out
			// session ends the stream within one heartbeat.
			if !a.streamStillAuthorized(r) {
				return
			}
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// logPosition is a stream position: a sequence and the epoch it came from
// ("" for a bare sequence, taken as this ring's). set is false when the
// stream has no position (new records only); seq 0 with set is the start
// of the epoch: everything the ring keeps, then new records.
type logPosition struct {
	seq   int64
	epoch string
	set   bool
}

// logStreamPosition is where a log stream resumes: the Last-Event-ID header
// (EventSource sends it on its own reconnects: "<epoch>:<seq>", or a bare
// sequence from servers before the epoch) or else ?after= with ?epoch=.
// Without either the stream starts with new records only; after=0 replays
// everything the ring keeps first.
func logStreamPosition(r *http.Request, cursor logCursor) logPosition {
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		epoch, seq, found := strings.Cut(raw, ":")
		if !found {
			epoch, seq = "", raw
		}
		if after, err := strconv.ParseInt(seq, 10, 64); err == nil && after > 0 && validLogEpoch(epoch) {
			return logPosition{seq: after, epoch: epoch, set: true}
		}
	}
	return logPosition{seq: cursor.after, epoch: cursor.epoch, set: cursor.afterSet}
}

// replayLogs writes the records after position that match filter, oldest
// first and page by page, so a resumed stream has no gap the ring can
// still fill and no duplicate. When the ring already evicted records after
// position it first writes a "gap" event (data {"after", "oldestSeq",
// "missed"}). It returns the position the live part continues from.
//
// A position from another epoch, or beyond the newest record, means the
// sequences began again (the server restarted): a "reset" event (data
// {"after", "epoch", "oldestSeq", "latestSeq"}, epoch being this ring's) is
// written and the whole ring is replayed.
func (a *API) replayLogs(w http.ResponseWriter, filter LogFilter, at logPosition, epoch string) (int64, bool) {
	oldest, latest := a.cfg.Logs.Window()
	position := at.seq
	reset := (at.epoch != "" && at.epoch != epoch) || position > latest
	if reset {
		payload, _ := json.Marshal(map[string]any{"after": position, "epoch": epoch, "oldestSeq": oldest, "latestSeq": latest})
		if _, err := fmt.Fprintf(w, "event: reset\ndata: %s\n\n", payload); err != nil {
			return 0, false
		}
		position = 0
	}
	// After a reset the whole ring follows; the reset already says that
	// earlier records of the new epoch may be gone.
	if missed := missedLogs(position, oldest); missed > 0 && !reset {
		payload, _ := json.Marshal(map[string]int64{"after": position, "oldestSeq": oldest, "missed": missed})
		if _, err := fmt.Fprintf(w, "event: gap\ndata: %s\n\n", payload); err != nil {
			return 0, false
		}
	}
	lastSent := position
	for {
		page := filter
		page.AfterSeq, page.Limit, page.Oldest = lastSent, maximumLogLimit, true
		entries := a.cfg.Logs.Logs(page)
		for _, entry := range entries {
			if writeLogEvent(w, epoch, entry) != nil {
				return 0, false
			}
			lastSent = entry.Seq
		}
		if len(entries) < maximumLogLimit {
			break
		}
	}
	// Records that did not match the filter still advance the position, so
	// the live part does not resend what the replay skipped.
	return max(lastSent, position), true
}

// writeLogEvent writes one record; its id "<epoch>:<seq>" is what
// EventSource sends back as Last-Event-ID on a reconnect.
func writeLogEvent(w http.ResponseWriter, epoch string, entry LogEntry) error {
	payload, err := json.Marshal(entry)
	if err != nil {
		return nil
	}
	_, err = fmt.Fprintf(w, "id: %s:%d\nevent: log\ndata: %s\n\n", epoch, entry.Seq, payload)
	return err
}

// parseLogLevel reads debug, info, warn (warning) or error.
func parseLogLevel(raw string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}

// logLevel maps a stored level name ("INFO", "WARN+2", ...) back to a level.
func logLevel(name string) slog.Level {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return slog.LevelInfo
	}
	return level
}
