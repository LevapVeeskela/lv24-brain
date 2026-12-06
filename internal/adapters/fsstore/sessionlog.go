package fsstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// SessionLogDir is the machine-local directory of session event logs,
// relative to the data directory. It lives under index/, which git ignores.
const SessionLogDir = "index/sessions"

const (
	sessionLogExt   = ".jsonl"
	sessionCountExt = ".count"
	// sessionLogReadLimit bounds one read of a log: the size limit plus room
	// for the few lines concurrent writers may add past it.
	sessionLogReadLimit = 2 * domain.MaxSessionLogBytes
)

// Event tokens of the counter file: one byte per appended event.
const (
	tokenStart    byte = 's'
	tokenPrompt   byte = 'p'
	tokenTool     byte = 't'
	tokenToolFail byte = 'f'
	tokenCompact  byte = 'c'
	tokenSubagent byte = 'a'
	tokenStop     byte = 'o'
	tokenEnd      byte = 'e'
)

// eventLineStart is how every encoded event line begins; the reader uses it
// to recover a whole line glued to the torn tail of a crashed write.
var eventLineStart = []byte(`{"t":`)

// SessionLog is the file adapter of ports.SessionEventLog. It needs only the
// data directory: it opens no store, no index and no lock, so a hook can
// append an event without starting the application.
//
// Each session has two files under index/sessions:
//   - <id>.jsonl, one JSON event per line, written while the session is under
//     domain.MaxSessionEvents events and domain.MaxSessionLogBytes bytes;
//   - <id>.count, one byte per event (its kind and, for tools, failure),
//     appended for every event, so counters keep growing past the limits.
//
// Both files are only ever appended with a single O_APPEND write per event,
// which the OS applies atomically, so concurrent processes never interleave
// bytes. The limit check reads two file sizes without a lock; concurrent
// writers may overshoot a limit by at most one line each.
type SessionLog struct {
	dir string
}

var _ ports.SessionEventLog = (*SessionLog)(nil)

// NewSessionLog returns the session event log under dataDir.
func NewSessionLog(dataDir string) *SessionLog {
	return &SessionLog{dir: filepath.Join(dataDir, filepath.FromSlash(SessionLogDir))}
}

// Dir returns the absolute directory of the session logs.
func (l *SessionLog) Dir() string {
	return l.dir
}

func (l *SessionLog) paths(sessionID string) (logPath, countPath string, err error) {
	if !domain.IsSessionID(sessionID) {
		return "", "", domain.NewValidationError("session.id", fmt.Sprintf("%q is not a session id", sessionID))
	}
	return filepath.Join(l.dir, sessionID+sessionLogExt), filepath.Join(l.dir, sessionID+sessionCountExt), nil
}

// AppendSessionEvent appends one event line (within the limits) and one
// counter token (always).
func (l *SessionLog) AppendSessionEvent(ctx context.Context, sessionID string, event domain.SessionEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	logPath, countPath, err := l.paths(sessionID)
	if err != nil {
		return err
	}
	if err := event.Validate(); err != nil {
		return err
	}
	line, err := encodeSessionEvent(event)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return fmt.Errorf("session log: create directory: %w", err)
	}
	prior, err := fileSize(countPath)
	if err != nil {
		return err
	}
	logSize, err := fileSize(logPath)
	if err != nil {
		return err
	}
	// The token goes first: a crash between the two writes loses detail,
	// never a count.
	if err := appendOnce(countPath, []byte{sessionEventToken(event)}); err != nil {
		return err
	}
	if prior >= domain.MaxSessionEvents || logSize+int64(len(line)) > domain.MaxSessionLogBytes {
		return nil
	}
	return appendOnce(logPath, line)
}

func encodeSessionEvent(event domain.SessionEvent) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(event); err != nil {
		return nil, fmt.Errorf("session log: encode event: %w", err)
	}
	return buf.Bytes(), nil
}

func sessionEventToken(event domain.SessionEvent) byte {
	switch event.Kind {
	case domain.SessionEventStart:
		return tokenStart
	case domain.SessionEventPrompt:
		return tokenPrompt
	case domain.SessionEventTool:
		if event.Failed() {
			return tokenToolFail
		}
		return tokenTool
	case domain.SessionEventCompact:
		return tokenCompact
	case domain.SessionEventSubagentStop:
		return tokenSubagent
	case domain.SessionEventStop:
		return tokenStop
	default:
		return tokenEnd
	}
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("session log: stat %s: %w", filepath.Base(path), err)
	}
	return info.Size(), nil
}

// appendOnce writes data with one write call on an O_APPEND handle.
func appendOnce(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("session log: open %s: %w", filepath.Base(path), err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("session log: append %s: %w", filepath.Base(path), err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("session log: close %s: %w", filepath.Base(path), err)
	}
	return nil
}

// ReadSessionEvents returns the valid events of a session; torn or invalid
// lines are skipped.
func (l *SessionLog) ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	logPath, _, err := l.paths(sessionID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = domain.MaxSessionEvents
	}
	file, err := os.Open(logPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("session log: open %s: %w", filepath.Base(logPath), err)
	}
	defer func() { _ = file.Close() }()
	raw, err := io.ReadAll(io.LimitReader(file, sessionLogReadLimit))
	if err != nil {
		return nil, fmt.Errorf("session log: read %s: %w", filepath.Base(logPath), err)
	}
	var events []domain.SessionEvent
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if event, ok := decodeSessionEvent(line); ok {
			events = append(events, event)
		}
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// decodeSessionEvent parses one line. A line that fails is retried from its
// last event start, which recovers a whole event appended after a torn one.
func decodeSessionEvent(line []byte) (domain.SessionEvent, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return domain.SessionEvent{}, false
	}
	if event, ok := parseSessionEvent(line); ok {
		return event, true
	}
	if at := bytes.LastIndex(line, eventLineStart); at > 0 {
		return parseSessionEvent(line[at:])
	}
	return domain.SessionEvent{}, false
}

func parseSessionEvent(line []byte) (domain.SessionEvent, bool) {
	var event domain.SessionEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return domain.SessionEvent{}, false
	}
	if event.Validate() != nil {
		return domain.SessionEvent{}, false
	}
	return event, true
}

// SessionEventCounters counts the tokens of the counter file.
func (l *SessionLog) SessionEventCounters(ctx context.Context, sessionID string) (domain.SessionCounters, error) {
	if err := ctx.Err(); err != nil {
		return domain.SessionCounters{}, err
	}
	_, countPath, err := l.paths(sessionID)
	if err != nil {
		return domain.SessionCounters{}, err
	}
	file, err := os.Open(countPath)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.SessionCounters{}, nil
	}
	if err != nil {
		return domain.SessionCounters{}, fmt.Errorf("session log: open %s: %w", filepath.Base(countPath), err)
	}
	defer func() { _ = file.Close() }()
	var counters domain.SessionCounters
	reader := bufio.NewReaderSize(file, 32<<10)
	for {
		token, err := reader.ReadByte()
		if errors.Is(err, io.EOF) {
			return counters, nil
		}
		if err != nil {
			return domain.SessionCounters{}, fmt.Errorf("session log: read %s: %w", filepath.Base(countPath), err)
		}
		countSessionToken(&counters, token)
	}
}

func countSessionToken(counters *domain.SessionCounters, token byte) {
	switch token {
	case tokenPrompt:
		counters.Prompts++
	case tokenTool:
		counters.ToolCalls++
	case tokenToolFail:
		counters.ToolCalls++
		counters.ToolErrors++
	case tokenCompact:
		counters.Compactions++
	case tokenSubagent:
		counters.Subagents++
	}
}

// PruneSessionLogs removes both files of every session whose newest file is
// older than cutoff. It only lists index/sessions itself, refuses a symlinked
// directory and never follows or removes the target of a symlink.
func (l *SessionLog) PruneSessionLogs(ctx context.Context, cutoff time.Time) (int, error) {
	info, err := os.Lstat(l.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("session log: stat directory: %w", err)
	}
	if !info.IsDir() {
		return 0, fmt.Errorf("session log: %s is not a plain directory", SessionLogDir)
	}
	newest, err := l.sessionModTimes(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	for id, modTime := range newest {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !modTime.Before(cutoff) {
			continue
		}
		if err := l.DeleteSessionLog(ctx, id); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// sessionModTimes maps each session id with a regular log or counter file to
// the newest modification time of its files.
func (l *SessionLog) sessionModTimes(ctx context.Context) (map[string]time.Time, error) {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return nil, fmt.Errorf("session log: list directory: %w", err)
	}
	newest := map[string]time.Time{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.Type().IsRegular() {
			continue
		}
		id, ok := sessionLogFileID(entry.Name())
		if !ok {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if current, seen := newest[id]; !seen || info.ModTime().After(current) {
			newest[id] = info.ModTime()
		}
	}
	return newest, nil
}

func sessionLogFileID(name string) (string, bool) {
	for _, ext := range []string{sessionLogExt, sessionCountExt} {
		if id, ok := strings.CutSuffix(name, ext); ok && domain.IsSessionID(id) {
			return id, true
		}
	}
	return "", false
}

// DeleteSessionLog removes the log and counter file of one session.
func (l *SessionLog) DeleteSessionLog(ctx context.Context, sessionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	logPath, countPath, err := l.paths(sessionID)
	if err != nil {
		return err
	}
	for _, path := range []string{logPath, countPath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("session log: remove %s: %w", filepath.Base(path), err)
		}
	}
	return nil
}
