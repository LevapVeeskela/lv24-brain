// Package reflectworker is the opt-in background reflection worker (spec S2
// §6): it picks sessions of this machine that ended without a reflection,
// asks a language model for takeaways through ports.TextGenerator and stores
// them with the same submit use case the agents use, as origin worker.
//
// The worker never reviews, accepts or promotes a takeaway. It sends only
// redacted text, inside one JSON document, within the configured input
// budget, and never more than the daily call budget. Its reports, errors and
// log lines carry ids, codes and counters only.
package reflectworker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// DefaultLimit is how many sessions one run reflects on at most.
const DefaultLimit = 5

// UseCases are the application use cases the worker drives. *app.App
// implements them; tests replace them.
type UseCases interface {
	ReflectionCandidates(ctx context.Context, opts app.ReflectionCandidatesOptions) (app.ReflectionCandidateScan, error)
	PrepareReflection(ctx context.Context, opts app.ReflectionPackOptions) (app.ReflectionPack, error)
	GetSession(ctx context.Context, projectID, id string) (domain.Session, error)
	SubmitReflection(ctx context.Context, opts app.ReflectSubmitOptions) (app.ReflectSubmitResult, error)
}

// GeneratorFactory builds the provider adapter. The worker calls it once per
// run, and only when a session needs a call.
type GeneratorFactory func(ctx context.Context) (ports.TextGenerator, error)

// RunLock takes the run-level lock without waiting. It returns
// ErrAlreadyRunning while another run (the agent's loop or a foreground
// command) holds it.
type RunLock func() (release func() error, err error)

// ErrAlreadyRunning is returned when another reflection run holds the lock.
var ErrAlreadyRunning = errors.New("reflection worker: already running")

// ErrRefusingBackoff is returned by a pass that made no call because the
// provider refused requests in an earlier pass and the run-level backoff
// has not passed (Report.RetryAt says until when).
var ErrRefusingBackoff = errors.New("reflection worker: the provider refused requests in an earlier pass; waiting before the next call")

// DisabledError says why the worker is off.
type DisabledError struct{ Reason string }

func (e *DisabledError) Error() string { return "reflection worker is disabled: " + e.Reason }

// Options wires a Worker.
type Options struct {
	App        UseCases
	Reflection config.ReflectionConfig
	Generator  GeneratorFactory
	// Events is this machine's session event log.
	Events ports.SessionEventLog
	// Machine resolves this machine; nil reads machine.json.
	Machine app.SessionMachineResolver
	// StateDir is the private agent/ directory that holds StateFileName.
	StateDir string
	Lock     RunLock
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Limit caps the sessions of one run; zero or less is DefaultLimit.
	Limit int
	// RetryFailed picks sessions marked reflection_failed again and ignores
	// the state's settled sessions, per-session waits and the run-level
	// refusal backoff (the foreground command's --retry-failed, after a
	// person fixed the configuration). The daemon loop never sets it.
	RetryFailed bool
}

// Worker runs reflection passes. One Worker may run many passes; the lock
// keeps two processes from running at once.
type Worker struct {
	opts Options
}

// StopReason says why a run ended before every candidate was handled.
type StopReason string

const (
	StopBudgetExhausted      StopReason = "budget_exhausted"
	StopProviderUnavailable  StopReason = "provider_unavailable"
	StopProviderUnauthorized StopReason = "provider_unauthorized"
	StopProviderBlocked      StopReason = "provider_blocked"
	// StopProviderMisconfigured: 402 billing or 404 unknown model or path.
	StopProviderMisconfigured StopReason = "provider_misconfigured"
	// StopProviderRefusing: two candidates in a row were refused with a
	// 4xx, so the cause is likely the configuration, not the sessions; or
	// the run-level backoff after such a pass has not passed yet.
	StopProviderRefusing StopReason = "provider_refusing"
	StopAlreadyRunning   StopReason = "already_running"
	StopCanceled         StopReason = "canceled"
	StopError            StopReason = "error"
)

// Session results of a run.
const (
	ResultReflected = "reflected"
	ResultFailed    = "failed"
	ResultSkipped   = "skipped"
	ResultPending   = "pending"
	// ResultRefused is a session the provider refused with a 4xx that no
	// later answer in the run confirmed as session-specific; it is left
	// untouched and tried again on a later run.
	ResultRefused = "refused"
	// ResultError is a session whose handling failed with an error tied to
	// it (its log, its pack, its submit or its marker); the pass goes on.
	ResultError = "error"
)

// Error codes of a session with ResultError.
const (
	ErrorCodeEvents        = "events"
	ErrorCodePack          = "pack"
	ErrorCodeRequest       = "request"
	ErrorCodeSession       = "session"
	ErrorCodeSubmit        = "submit"
	ErrorCodeWrittenSubmit = "submit_after_write"
	ErrorCodeMarker        = "marker"
)

// SessionReport is what one run did with one session: ids and counters only.
type SessionReport struct {
	SessionID  string `json:"session_id"`
	ProjectID  string `json:"project_id"`
	Result     string `json:"result"`
	Calls      int    `json:"provider_calls"`
	Created    int    `json:"created"`
	Reinforced int    `json:"reinforced"`
	Refused    int    `json:"refused"`
	// OutcomeStored is false for a reflected session whose outcome was not
	// written; the worker then settles it so it is not picked again.
	OutcomeStored bool `json:"outcome_stored"`
	// Error is the code of a ResultError session (or of a marker that could
	// not be appended to a settled session); never a message.
	Error string `json:"error,omitempty"`
}

// Report is the result of one run.
type Report struct {
	Candidates int `json:"candidates"`
	Reflected  int `json:"reflected"`
	Created    int `json:"created"`
	Reinforced int `json:"reinforced"`
	Refused    int `json:"refused"`
	Failed     int `json:"failed"`
	Skipped    int `json:"skipped"`
	Errors     int `json:"errors"`
	// RefusedSessions are sessions refused with a 4xx and put off.
	RefusedSessions int `json:"refused_sessions"`
	// Settled counts sessions settled without a call: nothing to reflect
	// on, or already marked.
	Settled     int        `json:"settled"`
	Calls       int        `json:"provider_calls"`
	BudgetUsed  int        `json:"budget_used"`
	BudgetLimit int        `json:"budget_limit"`
	StopReason  StopReason `json:"stop_reason,omitempty"`
	// RetryAt is when the run-level refusal backoff ends.
	RetryAt  time.Time       `json:"retry_at,omitzero"`
	Sessions []SessionReport `json:"sessions"`
}

// Plan is the result of a dry run.
type Plan struct {
	Candidates  []app.ReflectionCandidate `json:"candidates"`
	BudgetUsed  int                       `json:"budget_used"`
	BudgetLimit int                       `json:"budget_limit"`
	// RefusingUntil is the run-level refusal backoff, when one is running.
	RefusingUntil time.Time `json:"refusing_until,omitzero"`
}

// New validates the options.
func New(opts Options) (*Worker, error) {
	if opts.App == nil || opts.Events == nil || opts.Generator == nil || opts.Lock == nil {
		return nil, errors.New("reflection worker: use cases, event log, generator and lock are required")
	}
	if strings.TrimSpace(opts.StateDir) == "" {
		return nil, errors.New("reflection worker: the state directory is required")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Limit <= 0 {
		opts.Limit = DefaultLimit
	}
	return &Worker{opts: opts}, nil
}

// Enabled reports whether the reflection block turns the worker on: mode
// worker or both, with a provider block. The error says why not.
func Enabled(reflection config.ReflectionConfig) error {
	mode := reflection.EffectiveMode()
	if mode != config.ReflectionModeWorker && mode != config.ReflectionModeBoth {
		return &DisabledError{Reason: fmt.Sprintf("reflection.mode is %s; set worker or both", mode)}
	}
	if reflection.Provider == nil {
		return &DisabledError{Reason: "reflection.provider is not configured"}
	}
	return nil
}

func (w *Worker) statePath() string {
	return filepath.Join(w.opts.StateDir, StateFileName)
}

func (w *Worker) budgetLimit() int {
	return w.opts.Reflection.Provider.EffectiveDailyBudgetCalls()
}

// DryRun lists the candidates of the next run and the budget used today. It
// takes no lock, makes no provider call and writes nothing.
func (w *Worker) DryRun(ctx context.Context) (Plan, error) {
	if err := Enabled(w.opts.Reflection); err != nil {
		return Plan{}, err
	}
	current, err := loadState(w.statePath(), w.opts.Now())
	if err != nil {
		return Plan{}, err
	}
	scan, err := w.scan(ctx, current)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Candidates: scan.Candidates, BudgetUsed: current.Calls, BudgetLimit: w.budgetLimit()}
	if until := current.Refusing.Until; !w.opts.RetryFailed && until.After(w.opts.Now()) {
		plan.RefusingUntil = until
	}
	return plan, nil
}

// scan lists the candidates. The state's settled and put-off sessions are
// skipped before their log is read, unless RetryFailed.
func (w *Worker) scan(ctx context.Context, current state) (app.ReflectionCandidateScan, error) {
	now := w.opts.Now()
	opts := app.ReflectionCandidatesOptions{
		Events: w.opts.Events, Machine: w.opts.Machine, Now: now, Limit: w.opts.Limit,
		IncludeFailed: w.opts.RetryFailed,
	}
	if !w.opts.RetryFailed {
		opts.Skip = func(id string) bool { return current.skip(id, now) }
	}
	return w.opts.App.ReflectionCandidates(ctx, opts)
}

// Run makes one pass: it takes the lock, picks the candidates and reflects
// on each until the list, the daily budget or a provider-wide error ends it.
// An error tied to one session never ends the pass. A provider-wide or
// store-wide stop returns the report with the error. The lock is released
// even when the pass panics.
func (w *Worker) Run(ctx context.Context) (report Report, err error) {
	if err := Enabled(w.opts.Reflection); err != nil {
		return Report{}, err
	}
	release, lockErr := w.opts.Lock()
	if lockErr != nil {
		if errors.Is(lockErr, ErrAlreadyRunning) {
			return Report{StopReason: StopAlreadyRunning, Sessions: []SessionReport{}}, lockErr
		}
		return Report{StopReason: StopError, Sessions: []SessionReport{}}, fmt.Errorf("reflection worker: lock: %w", lockErr)
	}
	defer func() {
		if releaseErr := release(); releaseErr != nil && err == nil {
			err = fmt.Errorf("reflection worker: release the lock: %w", releaseErr)
		}
	}()
	r := &run{worker: w, report: Report{BudgetLimit: w.budgetLimit(), Sessions: []SessionReport{}}}
	err = r.execute(ctx)
	r.report.count()
	r.report.BudgetUsed = r.state.Calls
	return r.report, err
}

// run is the state of one pass.
type run struct {
	worker    *Worker
	report    Report
	state     state
	generator ports.TextGenerator
	// unconfirmed are the indexes in report.Sessions of sessions refused
	// with a 4xx that no later answer of this run confirmed yet.
	unconfirmed []int
}

func (r *run) execute(ctx context.Context) error {
	opts := r.worker.opts
	loaded, err := loadState(r.worker.statePath(), opts.Now())
	if err != nil {
		r.report.StopReason = StopError
		return err
	}
	r.state = loaded
	if until := r.state.Refusing.Until; !opts.RetryFailed && until.After(opts.Now()) {
		r.report.StopReason, r.report.RetryAt = StopProviderRefusing, until
		return fmt.Errorf("%w (until %s)", ErrRefusingBackoff, until.UTC().Format(time.RFC3339))
	}
	scan, err := r.worker.scan(ctx, r.state)
	if err != nil {
		r.report.StopReason = StopError
		return err
	}
	if err := r.settleScanned(ctx, scan); err != nil {
		r.report.StopReason = StopError
		return err
	}
	r.report.Candidates = len(scan.Candidates)
	stop, err := r.reflectAll(ctx, scan.Candidates)
	r.report.StopReason = stop
	if stop == StopProviderRefusing {
		return errors.Join(err, r.backOffRun())
	}
	if refusalErr := r.backOffRefusals(ctx); refusalErr != nil {
		if stop == "" {
			r.report.StopReason = StopError
		}
		return errors.Join(err, refusalErr)
	}
	return err
}

// reflectAll handles the candidates in order until one stops the pass.
func (r *run) reflectAll(ctx context.Context, candidates []app.ReflectionCandidate) (StopReason, error) {
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return StopCanceled, ctx.Err()
		}
		session, stop, err := r.reflectOn(ctx, candidate)
		r.add(session)
		if session.Result == ResultRefused {
			r.unconfirmed = append(r.unconfirmed, len(r.report.Sessions)-1)
		}
		if stop != "" || err != nil {
			return stop, err
		}
	}
	return "", nil
}

// settleScanned records what the scan found without a call: sessions with
// nothing to reflect on and marked sessions are settled, unreadable logs
// count as an error of their session. Only a state write stops the pass.
func (r *run) settleScanned(ctx context.Context, scan app.ReflectionCandidateScan) error {
	now := r.worker.opts.Now().UTC()
	for _, list := range [][]app.ReflectionCandidate{scan.NothingToReflect, scan.Marked} {
		for _, candidate := range list {
			r.state.Sessions[candidate.SessionID] = sessionState{Settled: true, At: now}
			r.report.Settled++
		}
	}
	if r.report.Settled > 0 {
		if err := r.save(); err != nil {
			return err
		}
	}
	for _, candidate := range scan.Unreadable {
		report := SessionReport{SessionID: candidate.SessionID, ProjectID: candidate.ProjectID}
		report, stop, err := r.sessionError(ctx, report, ErrorCodeEvents)
		r.add(report)
		if stop != "" {
			return err
		}
	}
	return nil
}

// add appends one session to the report.
func (r *run) add(session SessionReport) {
	if session.SessionID == "" {
		return
	}
	r.report.Sessions = append(r.report.Sessions, session)
}

// count totals the sessions of the report.
func (report *Report) count() {
	for _, session := range report.Sessions {
		report.Calls += session.Calls
		report.Created += session.Created
		report.Reinforced += session.Reinforced
		report.Refused += session.Refused
		switch session.Result {
		case ResultReflected:
			report.Reflected++
		case ResultFailed:
			report.Failed++
		case ResultSkipped:
			report.Skipped++
		case ResultRefused:
			report.RefusedSessions++
		case ResultError:
			report.Errors++
		}
	}
}
