package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// stepClock hands every After request to the test, which fires it.
type stepClock struct {
	requests chan clockRequest
}

type clockRequest struct {
	delay time.Duration
	fire  chan time.Time
}

func (c *stepClock) Now() time.Time { return time.Now() }

func (c *stepClock) After(d time.Duration) <-chan time.Time {
	fire := make(chan time.Time, 1)
	c.requests <- clockRequest{delay: d, fire: fire}
	return fire
}

func (c *stepClock) next(t *testing.T) clockRequest {
	t.Helper()
	select {
	case request := <-c.requests:
		return request
	case <-time.After(3 * time.Second):
		t.Fatal("the loop asked for no timer")
		return clockRequest{}
	}
}

// scriptedReflection runs one step per pass and tracks overlap.
type scriptedReflection struct {
	mu        sync.Mutex
	runs      int
	active    int
	maxActive int
	steps     []func(context.Context) (ReflectionRunReport, error)
	done      chan int
}

func (s *scriptedReflection) RunReflection(ctx context.Context) (ReflectionRunReport, error) {
	s.mu.Lock()
	s.active++
	s.maxActive = max(s.maxActive, s.active)
	step := s.steps[min(s.runs, len(s.steps)-1)]
	s.runs++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		runs := s.runs
		s.mu.Unlock()
		s.done <- runs
	}()
	return step(ctx)
}

func TestReflectionLoopRunsOnScheduleWithoutOverlapAndStops(t *testing.T) {
	clock := &stepClock{requests: make(chan clockRequest, 4)}
	runner := &scriptedReflection{done: make(chan int, 4), steps: []func(context.Context) (ReflectionRunReport, error){
		func(context.Context) (ReflectionRunReport, error) {
			return ReflectionRunReport{Candidates: 3, Reflected: 2, Failed: 1, Calls: 4, BudgetUsed: 4, BudgetLimit: 50,
				SessionIDs: []string{"ses-a", "ses-b"}}, nil
		},
		func(context.Context) (ReflectionRunReport, error) { panic("provider text that must not be logged") },
		func(ctx context.Context) (ReflectionRunReport, error) {
			<-ctx.Done()
			return ReflectionRunReport{StopReason: "canceled"}, errors.New("stopped: secret=abcdefgh12345678")
		},
	}}
	dir := t.TempDir()
	a := newTestAgent(t, dir, &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}), func(o *Options) { o.Clock, o.Reflection, o.LogMaxBytes = clock, runner, 1<<20 })
	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); a.reflectionLoop(ctx) }()

	first := clock.next(t)
	first.fire <- time.Now()
	<-runner.done
	second := clock.next(t)
	second.fire <- time.Now()
	<-runner.done
	third := clock.next(t)
	third.fire <- time.Now()
	waitFor(t, func() bool { runner.mu.Lock(); defer runner.mu.Unlock(); return runner.active == 1 })
	cancel()
	<-runner.done
	select {
	case <-loopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the loop did not stop on cancel")
	}

	if first.delay != DefaultReflectionDelay || second.delay != DefaultReflectionInterval || third.delay != DefaultReflectionInterval {
		t.Errorf("delays = %s, %s, %s", first.delay, second.delay, third.delay)
	}
	if runner.maxActive != 1 || runner.runs != 3 {
		t.Errorf("runs %d, max concurrent %d", runner.runs, runner.maxActive)
	}
	raw, err := os.ReadFile(a.logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	for _, want := range []string{
		"reflection run candidates=3 reflected=2 created=0 reinforced=0 refused=0 failed=1 skipped=0 errors=0 settled=0 calls=4 budget=4/50 sessions=ses-a,ses-b",
		"reflection run panicked", "stop=canceled", "error=stopped: secret=[redacted]",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "must not be logged") || strings.Contains(log, "abcdefgh12345678") {
		t.Errorf("log leaks text:\n%s", log)
	}
}

func TestReflectionLoopStopsBeforeTheFirstRun(t *testing.T) {
	clock := &stepClock{requests: make(chan clockRequest, 1)}
	runner := &scriptedReflection{done: make(chan int, 1), steps: []func(context.Context) (ReflectionRunReport, error){
		func(context.Context) (ReflectionRunReport, error) { return ReflectionRunReport{}, nil },
	}}
	a := newTestAgent(t, t.TempDir(), &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}), func(o *Options) {
		o.Clock, o.Reflection, o.ReflectionDelay, o.ReflectionInterval = clock, runner, time.Second, time.Hour
	})
	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); a.reflectionLoop(ctx) }()

	request := clock.next(t)
	cancel()
	<-loopDone

	if request.delay != time.Second || runner.runs != 0 {
		t.Errorf("delay %s, runs %d; want the configured delay and no run", request.delay, runner.runs)
	}
}

func TestTryLockRefusesASecondHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reflection.lock")

	release, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	_, second := TryLock(path)
	if releaseErr := release(); releaseErr != nil {
		t.Fatal(releaseErr)
	}
	again, third := TryLock(path)

	if !errors.Is(second, ErrLockHeld) {
		t.Errorf("second TryLock = %v, want ErrLockHeld", second)
	}
	if third != nil {
		t.Fatalf("TryLock after release = %v", third)
	}
	_ = again()
}

func TestStateDirCreatesThePrivateIgnoredDirectory(t *testing.T) {
	data := t.TempDir()

	dir, err := StateDir(data)

	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(dir) != "agent" {
		t.Errorf("dir = %s", dir)
	}
	ignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || string(ignore) != agentIgnoreContent {
		t.Errorf("ignore file = %q, %v", ignore, err)
	}
	if _, err := StateDir(filepath.Join(data, "missing")); err == nil {
		t.Error("a missing data directory was created")
	}
}

// A reflection worker that could not be set up is logged once with its code.
func TestReflectionNotStartedIsLogged(t *testing.T) {
	dir := t.TempDir()
	a := newTestAgent(t, dir, &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}), func(o *Options) { o.ReflectionNotStarted, o.LogMaxBytes = "state_dir", 1<<20 })
	quiet := newTestAgent(t, t.TempDir(), &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}))

	a.logReflectionNotStarted()
	quiet.logReflectionNotStarted()

	raw, err := os.ReadFile(a.logPath)
	if err != nil || !strings.Contains(string(raw), "reflection worker not started: state_dir") {
		t.Errorf("log = %q, %v", raw, err)
	}
	if raw, _ := os.ReadFile(quiet.logPath); strings.Contains(string(raw), "reflection worker") {
		t.Errorf("a worker that is off was logged: %q", raw)
	}
}
