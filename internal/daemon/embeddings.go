package daemon

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// Defaults of the embedding loop: the first pass a while after start, then a
// pass every interval.
const (
	DefaultEmbeddingInterval = 15 * time.Minute
	DefaultEmbeddingDelay    = 3 * time.Minute
)

// EmbeddingRunner runs one bounded "embed pending records" pass. The
// composition root adapts App.IndexVectors; the daemon knows no provider.
type EmbeddingRunner interface {
	RunEmbedding(ctx context.Context) (EmbeddingRunReport, error)
}

// EmbeddingRunReport is what the agent logs about one pass: counters only,
// never record text, vectors or the endpoint.
type EmbeddingRunReport struct {
	Scanned    int
	Embedded   int
	Foreign    int
	ReEmbedded int
	// Shortened counts records embedded from a shortened text; the log
	// line shows it only when it is above zero.
	Shortened  int
	Failed     int
	Held       int
	BackingOff int
	Pruned     int
	// Remaining is nil when the pass stopped before the active space was
	// known; the log says "unknown".
	Remaining *int
	// Stopped is the embedder error kind that ended the pass early.
	Stopped string
	// Busy reports that a manual run held the lock; nothing was done.
	Busy bool
}

// embeddingLoop runs the embedding pass until ctx ends: the first pass after
// EmbeddingDelay, then one pass every EmbeddingInterval after the previous
// pass finished. Passes run one at a time in this goroutine.
func (a *Agent) embeddingLoop(ctx context.Context) {
	delay := a.opts.EmbeddingDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.clock.After(delay):
		}
		if ctx.Err() != nil {
			return
		}
		a.runEmbedding(ctx)
		delay = a.opts.EmbeddingInterval
	}
}

// runEmbedding runs one pass and writes one log line. A panic in the pass is
// recovered and logged without its value.
func (a *Agent) runEmbedding(ctx context.Context) {
	defer func() {
		if recovered := recover(); recovered != nil {
			a.logger.Printf("embedding run panicked")
		}
	}()
	report, err := a.opts.Embedding.RunEmbedding(ctx)
	if report.Busy {
		a.logger.Printf("embedding run skipped: another run holds the lock")
		return
	}
	remaining := "unknown"
	if report.Remaining != nil {
		remaining = strconv.Itoa(*report.Remaining)
	}
	line := fmt.Sprintf("embedding run scanned=%d embedded=%d foreign=%d re_embedded=%d failed=%d held=%d backing_off=%d pruned=%d remaining=%s",
		report.Scanned, report.Embedded, report.Foreign, report.ReEmbedded, report.Failed, report.Held, report.BackingOff,
		report.Pruned, remaining)
	if report.Shortened > 0 {
		line += " shortened=" + strconv.Itoa(report.Shortened)
	}
	if report.Stopped != "" {
		line += " stop=" + report.Stopped
	}
	if err != nil {
		line += " error=" + safeError(err)
	}
	a.logger.Print(line)
}
