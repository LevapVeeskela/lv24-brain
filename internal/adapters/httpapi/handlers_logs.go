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
// Since, with a sequence above AfterSeq, whose message or an attribute
// contains Query (case-insensitive). Limit keeps the newest records.
type LogFilter struct {
	MinLevel slog.Level
	Since    time.Time
	AfterSeq int64
	Query    string
	Limit    int
}

// Matches reports whether entry passes the filter (Limit aside).
func (f LogFilter) Matches(entry LogEntry) bool {
	if logLevel(entry.Level) < f.MinLevel || entry.Seq <= f.AfterSeq {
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
	// Logs returns the newest matching records, oldest first.
	Logs(filter LogFilter) []LogEntry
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

// listLogs serves GET /v1/logs?level=&since=&q=&limit=.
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
	writeJSON(w, http.StatusOK, map[string]any{"items": a.cfg.Logs.Logs(filter)})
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

// streamLogs serves GET /v1/logs/stream: an optional replay of the ring after
// Last-Event-ID (the seq of the last record received), then new records as
// "log" events, a "dropped" event with the count when records were skipped
// for a slow client, and heartbeats.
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
	lastSent := int64(0)
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		if after, err := strconv.ParseInt(raw, 10, 64); err == nil && after > 0 {
			replay := filter
			replay.AfterSeq, replay.Limit = after, maximumLogLimit
			for _, entry := range a.cfg.Logs.Logs(replay) {
				if writeLogEvent(w, entry) != nil {
					return
				}
				lastSent = entry.Seq
			}
		}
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
			if writeLogEvent(w, entry) != nil {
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

func writeLogEvent(w http.ResponseWriter, entry LogEntry) error {
	payload, err := json.Marshal(entry)
	if err != nil {
		return nil
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: log\ndata: %s\n\n", entry.Seq, payload)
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
