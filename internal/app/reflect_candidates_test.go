package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// candidateFixture is project demo with sessions of this machine and the
// machine-local event log of the data directory.
type candidateFixture struct {
	*sessionIndexFixture
	log *fsstore.SessionLog
}

func newCandidateFixture(t *testing.T) *candidateFixture {
	t.Helper()
	base := newSessionIndexFixture(t, nil)
	minTools := 3
	base.app.cfg.Reflection = config.ReflectionConfig{Mode: config.ReflectionModeWorker, MinToolCalls: &minTools}
	return &candidateFixture{sessionIndexFixture: base, log: fsstore.NewSessionLog(base.app.cfg.DataDir)}
}

// session stores a session of the demo machine, applies change and writes
// one tool event to its log unless noLog.
func (f *candidateFixture) session(t *testing.T, nativeID string, noLog bool, change func(*domain.Session)) domain.Session {
	t.Helper()
	ctx := context.Background()
	draft := demoSession(nativeID)
	draft.Capture = domain.CaptureExcerpt
	created, _, err := f.store.CreateSession(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := f.store.MutateSession(ctx, "demo", created.ID, time.Time{}, func(s *domain.Session) error {
		s.Status, s.EndReason, s.EndedAt = domain.SessionClosed, domain.SessionEndExit, sessionIndexClock.Add(time.Hour)
		s.Counters.ToolCalls = 5
		if change != nil {
			change(s)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !noLog {
		ok := true
		if err := f.log.AppendSessionEvent(ctx, stored.ID, domain.SessionEvent{
			At: sessionIndexClock, Kind: domain.SessionEventTool, Tool: "Bash", OK: &ok,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return stored
}

func (f *candidateFixture) candidates(t *testing.T, now time.Time, limit int) []string {
	t.Helper()
	return candidateIDs(f.scan(t, ReflectionCandidatesOptions{Now: now, Limit: limit}).Candidates)
}

// scan runs the scan with the fixture's log and machine unless opts names
// its own.
func (f *candidateFixture) scan(t *testing.T, opts ReflectionCandidatesOptions) ReflectionCandidateScan {
	t.Helper()
	if opts.Events == nil {
		opts.Events = f.log
	}
	if opts.Machine == nil {
		opts.Machine = packMachine
	}
	got, err := f.app.ReflectionCandidates(context.Background(), opts)
	if err != nil {
		t.Fatalf("ReflectionCandidates: %v", err)
	}
	return got
}

func candidateIDs(candidates []ReflectionCandidate) []string {
	ids := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		ids = append(ids, candidate.SessionID)
	}
	return ids
}

func TestReflectionCandidatesGating(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	eligible := f.session(t, "eligible", false, nil)
	earlier := f.session(t, "earlier", false, func(s *domain.Session) { s.EndedAt = end.Add(-time.Minute) })
	f.session(t, "metadata-only", false, func(s *domain.Session) { s.Capture = domain.CaptureMetadata })
	f.session(t, "prompts-only", false, func(s *domain.Session) { s.Capture = domain.CapturePrompts })
	f.session(t, "few-tools", false, func(s *domain.Session) { s.Counters.ToolCalls = 2 })
	f.session(t, "has-outcome", false, func(s *domain.Session) { s.Outcome = string(domain.SessionOutcomeSuccess) })
	noLog := f.session(t, "no-log", true, nil)
	f.session(t, "late-end", false, func(s *domain.Session) { s.EndedAt = end.Add(5 * time.Minute) })
	open := demoSession("still-open")
	open.Capture = domain.CaptureFull
	if _, _, err := f.store.CreateSession(context.Background(), open); err != nil {
		t.Fatal(err)
	}
	full := f.session(t, "full", false, func(s *domain.Session) { s.Capture = domain.CaptureFull })
	failed := f.session(t, "failed-before", false, nil)
	if err := f.log.AppendSessionEvent(context.Background(), failed.ID, domain.SessionEvent{
		At: end, Kind: domain.SessionEventReflectionFailed,
	}); err != nil {
		t.Fatal(err)
	}
	markersOnly := f.session(t, "markers-only", true, nil)
	if err := f.log.AppendSessionEvent(context.Background(), markersOnly.ID, domain.SessionEvent{
		At: end, Kind: domain.SessionEventReflectionAsked,
	}); err != nil {
		t.Fatal(err)
	}

	scan := f.scan(t, ReflectionCandidatesOptions{Now: end.Add(ReflectionWorkerGrace)})

	want := []string{earlier.ID, eligible.ID, full.ID}
	slices.Sort(want[1:]) // the same end time: by id
	if got := candidateIDs(scan.Candidates); !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
	nothing := candidateIDs(scan.NothingToReflect)
	slices.Sort(nothing)
	wantNothing := []string{noLog.ID, markersOnly.ID}
	slices.Sort(wantNothing)
	if !slices.Equal(nothing, wantNothing) {
		t.Errorf("nothing to reflect = %v, want %v", nothing, wantNothing)
	}
	if got := candidateIDs(scan.Marked); !slices.Equal(got, []string{failed.ID}) {
		t.Errorf("marked = %v, want %v", got, failed.ID)
	}
}

func TestReflectionCandidatesSkipAnotherMachineAndUnregisteredProject(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	mine := f.session(t, "mine", false, nil)
	other := demoSession("theirs")
	other.MachineID, other.Capture = "01jdxk2m3n4p5q6r7s8t9v0w1z", domain.CaptureExcerpt
	created, _, err := f.store.CreateSession(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.MutateSession(context.Background(), "demo", created.ID, time.Time{}, func(s *domain.Session) error {
		s.Status, s.EndReason, s.EndedAt, s.Counters.ToolCalls = domain.SessionClosed, domain.SessionEndExit, end, 9
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ok := true
	if err := f.log.AppendSessionEvent(context.Background(), created.ID, domain.SessionEvent{
		At: end, Kind: domain.SessionEventTool, Tool: "Bash", OK: &ok,
	}); err != nil {
		t.Fatal(err)
	}

	got := f.candidates(t, end.Add(time.Hour), 0)

	if !slices.Equal(got, []string{mine.ID}) {
		t.Fatalf("candidates = %v, want only this machine's %s", got, mine.ID)
	}
}

func TestReflectionCandidatesGracePeriodAndLimit(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	first := f.session(t, "first", false, func(s *domain.Session) { s.EndedAt = end.Add(-2 * time.Minute) })
	second := f.session(t, "second", false, func(s *domain.Session) { s.EndedAt = end.Add(-time.Minute) })
	f.session(t, "third", false, nil)

	inGrace := f.candidates(t, end.Add(ReflectionWorkerGrace-time.Second), 0)
	limited := f.candidates(t, end.Add(time.Hour), 2)

	if !slices.Equal(inGrace, []string{first.ID, second.ID}) {
		t.Errorf("inside the grace period = %v, want the two older sessions", inGrace)
	}
	if !slices.Equal(limited, []string{first.ID, second.ID}) {
		t.Errorf("limited = %v, want the two oldest", limited)
	}
}

func TestReflectionCandidatesWithoutMachineOrLog(t *testing.T) {
	f := newCandidateFixture(t)
	f.session(t, "any", false, nil)

	none := f.scan(t, ReflectionCandidatesOptions{
		Machine: func(string) (domain.Machine, error) { return domain.Machine{}, nil },
		Now:     sessionIndexClock.Add(48 * time.Hour),
	})
	_, noLogErr := f.app.ReflectionCandidates(context.Background(), ReflectionCandidatesOptions{Machine: packMachine})

	if len(none.Candidates) != 0 || none.LogsRead != 0 {
		t.Errorf("a machine without an id: %+v; want none", none)
	}
	if noLogErr == nil {
		t.Error("no event log was accepted")
	}
}

func TestReflectionCandidatesIncludeFailedOnRequest(t *testing.T) {
	f := newCandidateFixture(t)
	failed := f.session(t, "failed-before", false, nil)
	if err := f.log.AppendSessionEvent(context.Background(), failed.ID, domain.SessionEvent{
		At: sessionIndexClock, Kind: domain.SessionEventReflectionFailed,
	}); err != nil {
		t.Fatal(err)
	}
	now := sessionIndexClock.Add(48 * time.Hour)

	skipped := f.candidates(t, now, 0)
	retried := f.scan(t, ReflectionCandidatesOptions{Now: now, IncludeFailed: true}).Candidates

	if len(skipped) != 0 {
		t.Errorf("a marked session was picked: %v", skipped)
	}
	if len(retried) != 1 || retried[0].SessionID != failed.ID {
		t.Errorf("with IncludeFailed = %v; want the marked session", retried)
	}
}

// countingLog counts the event logs read and fails the reads of the ids in
// broken.
type countingLog struct {
	ports.SessionEventLog
	reads  int
	broken map[string]bool
}

func (l *countingLog) ReadSessionEvents(ctx context.Context, sessionID string, limit int) ([]domain.SessionEvent, error) {
	l.reads++
	if l.broken[sessionID] {
		return nil, errors.New("unreadable log")
	}
	return l.SessionEventLog.ReadSessionEvents(ctx, sessionID, limit)
}

// One unreadable log is reported and skipped; it never fails the scan.
func TestReflectionCandidatesUnreadableLogDoesNotStopTheScan(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	broken := f.session(t, "broken", false, func(s *domain.Session) { s.EndedAt = end.Add(-time.Minute) })
	later := f.session(t, "later", false, nil)
	log := &countingLog{SessionEventLog: f.log, broken: map[string]bool{broken.ID: true}}

	scan := f.scan(t, ReflectionCandidatesOptions{Events: log, Now: end.Add(time.Hour)})

	if got := candidateIDs(scan.Candidates); !slices.Equal(got, []string{later.ID}) {
		t.Errorf("candidates = %v, want %s", got, later.ID)
	}
	if got := candidateIDs(scan.Unreadable); !slices.Equal(got, []string{broken.ID}) {
		t.Errorf("unreadable = %v, want %s", got, broken.ID)
	}
}

// A session that ended more than ReflectionWorkerMaxAge ago is never a
// candidate, not even with IncludeFailed.
func TestReflectionCandidatesMaximumAge(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	old := f.session(t, "old", false, nil)
	now := end.Add(ReflectionWorkerMaxAge + time.Minute)

	plain := f.scan(t, ReflectionCandidatesOptions{Now: now})
	retried := f.scan(t, ReflectionCandidatesOptions{Now: now, IncludeFailed: true})
	inside := f.scan(t, ReflectionCandidatesOptions{Now: end.Add(ReflectionWorkerMaxAge - time.Minute)})

	if len(plain.Candidates)+len(retried.Candidates) != 0 || plain.LogsRead+retried.LogsRead != 0 {
		t.Errorf("an old session was scanned: %+v %+v", plain, retried)
	}
	if got := candidateIDs(inside.Candidates); !slices.Equal(got, []string{old.ID}) {
		t.Errorf("inside the window = %v, want %s", got, old.ID)
	}
}

// With 200 old or settled sessions and one fresh candidate, a scan reads
// exactly one event log.
func TestReflectionCandidatesReadsOnlyTheLogsItNeeds(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	now := end.Add(ReflectionWorkerMaxAge + time.Hour)
	settled := map[string]bool{}
	for i := range 200 {
		native := fmt.Sprintf("bulk-%03d", i)
		if i%2 == 0 {
			// Ended more than the maximum age before now.
			f.session(t, native, true, nil)
			continue
		}
		session := f.session(t, native, true, func(s *domain.Session) { s.EndedAt = end.Add(2 * time.Hour) })
		settled[session.ID] = true
	}
	fresh := f.session(t, "fresh", false, func(s *domain.Session) { s.EndedAt = end.Add(3 * time.Hour) })
	log := &countingLog{SessionEventLog: f.log}

	scan := f.scan(t, ReflectionCandidatesOptions{Events: log, Now: now, Limit: 5,
		Skip: func(id string) bool { return settled[id] }})

	if got := candidateIDs(scan.Candidates); !slices.Equal(got, []string{fresh.ID}) {
		t.Fatalf("candidates = %v, want %s", got, fresh.ID)
	}
	if log.reads != 1 || scan.LogsRead != 1 {
		t.Errorf("logs read = %d (scan %d), want 1", log.reads, scan.LogsRead)
	}
}

// The scan stops reading logs once Limit candidates are found.
func TestReflectionCandidatesStopsAtTheLimit(t *testing.T) {
	f := newCandidateFixture(t)
	end := sessionIndexClock.Add(time.Hour)
	first := f.session(t, "first", false, func(s *domain.Session) { s.EndedAt = end.Add(-time.Minute) })
	f.session(t, "second", false, nil)
	log := &countingLog{SessionEventLog: f.log}

	scan := f.scan(t, ReflectionCandidatesOptions{Events: log, Now: end.Add(time.Hour), Limit: 1})

	if got := candidateIDs(scan.Candidates); !slices.Equal(got, []string{first.ID}) || log.reads != 1 {
		t.Errorf("candidates = %v after %d reads, want %s after 1", got, log.reads, first.ID)
	}
}
