package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

type scriptedEmbedding struct {
	mu        sync.Mutex
	runs      int
	active    int
	maxActive int
	steps     []func(context.Context) (EmbeddingRunReport, error)
	done      chan int
}

func (s *scriptedEmbedding) RunEmbedding(ctx context.Context) (EmbeddingRunReport, error) {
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

func TestEmbeddingLoopRunsOnScheduleAndLogsCountersOnly(t *testing.T) {
	clock := &stepClock{requests: make(chan clockRequest, 4)}
	runner := &scriptedEmbedding{done: make(chan int, 4), steps: []func(context.Context) (EmbeddingRunReport, error){
		func(context.Context) (EmbeddingRunReport, error) {
			return EmbeddingRunReport{Scanned: 10, Embedded: 4, Foreign: 2, ReEmbedded: 1, Failed: 1, Pruned: 3, Remaining: intPtr(2)}, nil
		},
		func(context.Context) (EmbeddingRunReport, error) { panic("record text that must not be logged") },
		func(context.Context) (EmbeddingRunReport, error) { return EmbeddingRunReport{Busy: true}, nil },
		func(ctx context.Context) (EmbeddingRunReport, error) {
			<-ctx.Done()
			return EmbeddingRunReport{Stopped: "unavailable"}, errors.New("provider down token=abcdefgh12345678")
		},
	}}
	a := newTestAgent(t, t.TempDir(), &testConnections{}, runnerFunc(func(context.Context, app.RunConnectionOptions) (app.RunConnectionResult, error) {
		return app.RunConnectionResult{}, nil
	}), func(o *Options) { o.Clock, o.Embedding, o.LogMaxBytes = clock, runner, 1<<20 })
	ctx, cancel := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); a.embeddingLoop(ctx) }()

	var delays []time.Duration
	for range 3 {
		request := clock.next(t)
		delays = append(delays, request.delay)
		request.fire <- time.Now()
		<-runner.done
	}
	fourth := clock.next(t)
	fourth.fire <- time.Now()
	waitFor(t, func() bool { runner.mu.Lock(); defer runner.mu.Unlock(); return runner.active == 1 })
	cancel()
	<-runner.done
	select {
	case <-loopDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the loop did not stop on cancel")
	}

	if delays[0] != DefaultEmbeddingDelay || delays[1] != DefaultEmbeddingInterval || fourth.delay != DefaultEmbeddingInterval {
		t.Errorf("delays = %v, %s", delays, fourth.delay)
	}
	if runner.maxActive != 1 || runner.runs != 4 {
		t.Errorf("runs %d, max concurrent %d", runner.runs, runner.maxActive)
	}
	raw, err := os.ReadFile(a.logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	for _, want := range []string{
		"embedding run scanned=10 embedded=4 foreign=2 re_embedded=1 failed=1 held=0 backing_off=0 pruned=3 remaining=2",
		"pruned=0 remaining=unknown stop=unavailable",
		"embedding run panicked", "embedding run skipped", "stop=unavailable", "token=[redacted]",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "must not be logged") || strings.Contains(log, "abcdefgh12345678") {
		t.Errorf("log leaks text:\n%s", log)
	}
}

func intPtr(v int) *int { return &v }
