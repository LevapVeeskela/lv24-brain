package reflectworker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// StateFileName is the machine-local state of the worker in the data
// directory's git-ignored agent/ folder: the daily call budget, the run-level
// refusal backoff and one record per session the worker has dealt with.
const StateFileName = "reflection.json"

const (
	stateVersion = 1
	// stateRetention drops a session record this long after its last
	// change. It exceeds app.ReflectionWorkerMaxAge with a margin, so a
	// record is never dropped while its session can still be a candidate.
	stateRetention = 30 * 24 * time.Hour
	stateDayLayout = "2006-01-02"
)

// Per-session caps and the backoff schedule.
const (
	// maxAnswersPerSession is how many answered provider calls one session
	// gets, across runs: the first and one retry.
	maxAnswersPerSession = 2
	// maxErrorsPerSession is how many passes may end with an error tied to
	// one session (its log, its pack, its submit) before it is settled.
	maxErrorsPerSession = 3
	// maxRefusalsPerSession is how many unconfirmed 4xx refusals one session
	// gets before it is settled.
	maxRefusalsPerSession = 5
	// backoffBase and backoffCap shape the refusal backoff: the n-th
	// refusal waits min(backoffBase * 2^(n-1), backoffCap).
	backoffBase = time.Hour
	backoffCap  = 24 * time.Hour
)

// state is the content of StateFileName.
type state struct {
	Version int `json:"version"`
	// Day is the latest UTC date Calls was counted on.
	Day   string `json:"day"`
	Calls int    `json:"calls"`
	// Refusing is the run-level backoff after a pass stopped with
	// provider_refusing; the first answered call of any session resets it.
	Refusing runBackoff `json:"refusing,omitzero"`
	// Sessions are the sessions the worker dealt with and did not reflect
	// on (yet), by session id.
	Sessions map[string]sessionState `json:"sessions,omitempty"`
}

// runBackoff is the run-level refusal backoff.
type runBackoff struct {
	Count int       `json:"count"`
	Until time.Time `json:"until,omitzero"`
}

// sessionState is the worker's record of one session.
type sessionState struct {
	// Failures counts unusable answers (maxAnswersPerSession).
	Failures int `json:"failures,omitempty"`
	// Refusals counts unconfirmed 4xx refusals (maxRefusalsPerSession).
	Refusals int `json:"refusals,omitempty"`
	// Errors counts passes that ended with an error tied to the session
	// (maxErrorsPerSession).
	Errors int `json:"errors,omitempty"`
	// NextTry puts the session off until then (the refusal backoff).
	NextTry time.Time `json:"next_try,omitzero"`
	// Settled sessions are never picked again (except by --retry-failed):
	// failed, refused for good, nothing to reflect on, or written but not
	// completed.
	Settled bool `json:"settled,omitempty"`
	// At is the last change, for pruning.
	At time.Time `json:"at"`
}

// skip reports a session the scan must not read: settled, or put off.
func (s state) skip(id string, now time.Time) bool {
	entry, ok := s.Sessions[id]
	return ok && (entry.Settled || entry.NextTry.After(now))
}

// backoffDelay is the wait after the n-th refusal (n >= 1).
func backoffDelay(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > 6 { // 2^5 hours already exceeds the cap
		return backoffCap
	}
	return min(backoffBase<<(n-1), backoffCap)
}

// errBrokenState is the message of every invalid state file.
var errBrokenState = fmt.Errorf("reflection worker: %s is not a valid state file; remove it to reset the daily budget", StateFileName)

// loadState reads the state; a missing file is a fresh state. An invalid
// file is an error: the worker fails closed rather than lose the budget
// count. A later UTC day starts a new count; an earlier one (the clock moved
// back) keeps the stored day and count. Times in the future are clamped:
// record times to now, waits to the longest backoff from now. Records older
// than stateRetention are dropped.
func loadState(path string, now time.Time) (state, error) {
	now = now.UTC()
	today := now.Format(stateDayLayout)
	fresh := state{Version: stateVersion, Day: today, Sessions: map[string]sessionState{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fresh, nil
	}
	if err != nil {
		return state{}, fmt.Errorf("reflection worker: read %s: %w", StateFileName, err)
	}
	var loaded state
	if err := json.Unmarshal(raw, &loaded); err != nil || !loaded.valid() {
		return state{}, errBrokenState
	}
	if loaded.Day < today {
		loaded.Day, loaded.Calls = today, 0
	}
	latestWait := now.Add(backoffCap)
	if loaded.Refusing.Until.After(latestWait) {
		loaded.Refusing.Until = latestWait
	}
	if loaded.Sessions == nil {
		loaded.Sessions = map[string]sessionState{}
	}
	for id, entry := range loaded.Sessions {
		if entry.At.After(now) {
			entry.At = now
		}
		if entry.NextTry.After(latestWait) {
			entry.NextTry = latestWait
		}
		if now.Sub(entry.At) > stateRetention {
			delete(loaded.Sessions, id)
			continue
		}
		loaded.Sessions[id] = entry
	}
	return loaded, nil
}

// valid checks the decoded file: the version, the day and no negative count.
func (s state) valid() bool {
	if s.Version != stateVersion || s.Calls < 0 || s.Refusing.Count < 0 {
		return false
	}
	if day, err := time.Parse(stateDayLayout, s.Day); err != nil || day.Format(stateDayLayout) != s.Day {
		return false
	}
	for id, entry := range s.Sessions {
		if id == "" || entry.Failures < 0 || entry.Refusals < 0 || entry.Errors < 0 {
			return false
		}
	}
	return true
}

// saveState writes the state atomically: a temporary file in the same
// directory, synced, then renamed over the old one.
func saveState(path string, value state) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("reflection worker: encode %s: %w", StateFileName, err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("reflection worker: create the state directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".reflection-*.tmp")
	if err != nil {
		return fmt.Errorf("reflection worker: write %s: %w", StateFileName, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	_, writeErr := tmp.Write(append(raw, '\n'))
	syncErr := tmp.Sync()
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return fmt.Errorf("reflection worker: write %s: %w", StateFileName, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("reflection worker: replace %s: %w", StateFileName, err)
	}
	return nil
}
