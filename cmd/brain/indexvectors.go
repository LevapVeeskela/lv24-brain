package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/daemon"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// vectorsLockFile is the run lock of the embedding sidecar in the data
// directory's agent/ folder: `brain index --vectors` and the agent's
// embedding loop never run at once. It is separate from the lexical index
// repair lock, so a long embedding run never blocks search-time repair.
const vectorsLockFile = "vectors.lock"

// agentEmbeddingLimit bounds the records of one background pass.
const agentEmbeddingLimit = 500

// vectorRunLock takes the sidecar run lock; nil for a dry run, which
// creates no file.
func vectorRunLock(cfg config.BrainConfig, dryRun bool) func() (func() error, error) {
	if dryRun {
		return nil
	}
	return func() (func() error, error) {
		dir, err := daemon.StateDir(cfg.DataDir)
		if err != nil {
			return nil, err
		}
		release, err := daemon.TryLock(filepath.Join(dir, vectorsLockFile))
		if errors.Is(err, daemon.ErrLockHeld) {
			return nil, app.ErrVectorRunBusy
		}
		return release, err
	}
}

// runIndexVectorsInterruptible runs runIndexVectors under a context that
// Ctrl-C or SIGTERM cancels, as `brain agent` and `brain sync --watch` do:
// the run stops between batches and every committed batch stays.
func runIndexVectorsInterruptible(cfg config.BrainConfig, application *app.App, limit int,
	dryRun, retryFailed, asJSON bool, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runIndexVectors(ctx, cfg, application, limit, dryRun, retryFailed, asJSON, stdout, stderr)
}

// runIndexVectors is `brain index --vectors`: progress on stderr, the summary
// (text or --json) on stdout.
func runIndexVectors(ctx context.Context, cfg config.BrainConfig, application *app.App, limit int,
	dryRun, retryFailed, asJSON bool, stdout, stderr io.Writer) int {
	if limit < 0 {
		fmt.Fprintln(stderr, "brain index: --limit must not be negative")
		return 2
	}
	opts := app.IndexVectorsOptions{Limit: limit, DryRun: dryRun, RetryFailed: retryFailed, Lock: vectorRunLock(cfg, dryRun)}
	if !dryRun {
		opts.Progress = func(p app.VectorProgress) {
			fmt.Fprintf(stderr, "brain index: vectors %d/%d\n", p.Done, p.Total)
		}
	}
	result, err := application.IndexVectors(ctx, opts)
	if err != nil && result.Stopped == "" {
		// Disabled, server mode, busy lock, cancellation or a store failure:
		// no summary, the error says what to do.
		return reportError(stderr, "index", err)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(stderr, "brain index: warning: %s\n", warning)
	}
	if asJSON {
		if code := writeJSONReport(stdout, stderr, "index", jsonIndexVectors(result)); code != 0 {
			return code
		}
	} else {
		printIndexVectors(stdout, result)
	}
	if err != nil {
		fmt.Fprintf(stderr, "brain index: stopped: %s\n", safeMessage(err))
		return 1
	}
	return 0
}

func printIndexVectors(w io.Writer, result app.IndexVectorsResult) {
	if result.Space.IsZero() {
		fmt.Fprintln(w, "space: unknown")
	} else {
		fmt.Fprintf(w, "space: %s dim=%d %s normalised=%t\n", result.Space.Model, result.Space.Dim, result.Space.Metric,
			result.Space.Normalised)
	}
	fmt.Fprintf(w, "scanned: %d\n", result.Scanned)
	fmt.Fprintf(w, "already: %d\n", result.Already)
	fmt.Fprintf(w, "embedded: %d\n", result.Embedded)
	fmt.Fprintf(w, "foreign: %d\n", result.Foreign)
	fmt.Fprintf(w, "re-embedded: %d\n", result.ReEmbedded)
	if result.Shortened > 0 {
		fmt.Fprintf(w, "shortened: %d\n", result.Shortened)
	}
	fmt.Fprintf(w, "failed: %d\n", result.Failed)
	fmt.Fprintf(w, "held: %d\n", result.Held)
	fmt.Fprintf(w, "backing off: %d\n", result.BackingOff)
	fmt.Fprintf(w, "pruned: %d\n", result.Pruned)
	fmt.Fprintf(w, "remaining: %s\n", remainingText(result.Remaining))
	for _, source := range result.Sources {
		space := "unknown"
		if !source.Space.IsZero() {
			space = fmt.Sprintf("%s dim=%d %s normalised=%t", source.Space.Model, source.Space.Dim, source.Space.Metric,
				source.Space.Normalised)
		}
		fmt.Fprintf(w, "source %s: %s (%s)\n", source.ConnectionID, source.Status, space)
	}
	if result.Stopped != "" {
		fmt.Fprintf(w, "stopped: %s\n", result.Stopped)
	}
	if result.DryRun {
		fmt.Fprintln(w, "dry run: nothing was sent or written")
	}
}

// remainingText prints the remaining count, or "unknown" when the run
// stopped before the active space was known.
func remainingText(remaining *int) string {
	if remaining == nil {
		return "unknown"
	}
	return strconv.Itoa(*remaining)
}

// jsonVectorSpace is a space in --json output; null when unknown.
type jsonVectorSpace struct {
	Model      string `json:"model"`
	Dim        int    `json:"dim"`
	Metric     string `json:"metric"`
	Normalised bool   `json:"normalised"`
}

func toJSONSpace(space domain.VectorSpace) *jsonVectorSpace {
	if space.IsZero() {
		return nil
	}
	return &jsonVectorSpace{Model: space.Model, Dim: space.Dim, Metric: string(space.Metric), Normalised: space.Normalised}
}

type jsonVectorSource struct {
	ConnectionID string           `json:"connection_id"`
	Status       string           `json:"status"`
	Space        *jsonVectorSpace `json:"space"`
}

type jsonIndexVectorsResult struct {
	Space      *jsonVectorSpace   `json:"space"`
	DryRun     bool               `json:"dry_run"`
	Scanned    int                `json:"scanned"`
	Already    int                `json:"already"`
	Embedded   int                `json:"embedded"`
	Foreign    int                `json:"foreign"`
	ReEmbedded int                `json:"re_embedded"`
	Shortened  int                `json:"shortened"`
	Failed     int                `json:"failed"`
	Held       int                `json:"held"`
	BackingOff int                `json:"backing_off"`
	Pruned     int                `json:"pruned"`
	Remaining  *int               `json:"remaining,omitempty"`
	Sources    []jsonVectorSource `json:"sources"`
	Stopped    string             `json:"stopped,omitempty"`
	Warnings   []string           `json:"warnings"`
}

func jsonIndexVectors(result app.IndexVectorsResult) jsonIndexVectorsResult {
	out := jsonIndexVectorsResult{
		Space: toJSONSpace(result.Space), DryRun: result.DryRun, Scanned: result.Scanned, Already: result.Already,
		Embedded: result.Embedded, Foreign: result.Foreign, ReEmbedded: result.ReEmbedded, Shortened: result.Shortened,
		Failed: result.Failed, Held: result.Held, BackingOff: result.BackingOff, Pruned: result.Pruned, Remaining: result.Remaining,
		Stopped: result.Stopped, Sources: []jsonVectorSource{}, Warnings: append([]string{}, result.Warnings...),
	}
	for _, source := range result.Sources {
		out.Sources = append(out.Sources, jsonVectorSource{ConnectionID: source.ConnectionID, Status: source.Status,
			Space: toJSONSpace(source.Space)})
	}
	return out
}

// embeddingRunner adapts App.IndexVectors to the agent's embedding loop: a
// bounded pass under the shared run lock.
type embeddingRunner struct {
	cfg config.BrainConfig
	app *app.App
}

func (r embeddingRunner) RunEmbedding(ctx context.Context) (daemon.EmbeddingRunReport, error) {
	result, err := r.app.IndexVectors(ctx, app.IndexVectorsOptions{Limit: agentEmbeddingLimit, Lock: vectorRunLock(r.cfg, false)})
	if errors.Is(err, app.ErrVectorRunBusy) {
		return daemon.EmbeddingRunReport{Busy: true}, nil
	}
	return daemon.EmbeddingRunReport{
		Scanned: result.Scanned, Embedded: result.Embedded, Foreign: result.Foreign, ReEmbedded: result.ReEmbedded,
		Shortened: result.Shortened, Failed: result.Failed, Held: result.Held, BackingOff: result.BackingOff, Pruned: result.Pruned,
		Remaining: result.Remaining, Stopped: result.Stopped,
	}, err
}

// embeddingRunnerFor returns the agent's embedding runner, or nil when
// embeddings are off or the instance runs in server mode.
func embeddingRunnerFor(cfg config.BrainConfig, application *app.App) daemon.EmbeddingRunner {
	if !cfg.Embeddings.Enabled || cfg.Mode == config.ModeServer || application == nil ||
		strings.TrimSpace(cfg.DataDir) == "" {
		return nil
	}
	return embeddingRunner{cfg: cfg, app: application}
}
