package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/llm"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/daemon"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/reflectworker"
)

// Wiring of the background reflection worker (spec S2 §6, WP6b). This is
// the only file of cmd/brain that references the text generator port, the
// llm adapters or the worker: `brain reflect worker` runs one pass in the
// foreground, and reflectionRunnerFor hands the same pass to the agent loop.

// reflectionLockFile is the run-level lock in the data directory's agent/
// folder: the agent loop and a foreground pass never run at once.
const reflectionLockFile = "reflection.lock"

// reflectGeneratorFactory builds the provider adapter from the reflection
// block. Tests replace it with a stub; the default resolves the credential
// from the secret store and builds the llm adapter.
var reflectGeneratorFactory = func(ctx context.Context, provider config.ReflectionProviderConfig,
	secrets ports.SecretStore) (ports.TextGenerator, error) {
	key, err := llm.ResolveAPIKey(ctx, secrets, provider.APIKey)
	if err != nil {
		return nil, err
	}
	return llm.New(llm.Config{
		Kind: string(provider.Kind), BaseURL: provider.BaseURL, Model: provider.Model,
		APIKey: key, AllowRemote: provider.AllowRemote,
	})
}

// reflectWorkerNow is the worker clock; tests move it past the grace period.
var reflectWorkerNow = time.Now

// reflectWorkerSetup is what the worker needs from the instance.
type reflectWorkerSetup struct {
	cfg         config.BrainConfig
	app         *app.App
	secrets     ports.SecretStore
	limit       int
	retryFailed bool
	// dryRun leaves the agent/ state directory as it is; otherwise it is
	// created with its ignore file.
	dryRun bool
}

// newReflectWorker builds the worker. A dry run creates nothing: the state
// directory is only read.
func newReflectWorker(setup reflectWorkerSetup) (*reflectworker.Worker, error) {
	cfg := setup.cfg
	stateDir := filepath.Join(cfg.DataDir, "agent")
	if !setup.dryRun {
		dir, err := daemon.StateDir(cfg.DataDir)
		if err != nil {
			return nil, &workerSetupError{code: "state_dir", err: err}
		}
		stateDir = dir
	}
	provider := config.ReflectionProviderConfig{}
	if cfg.Reflection.Provider != nil {
		provider = *cfg.Reflection.Provider
	}
	worker, err := reflectworker.New(reflectworker.Options{
		App: setup.app, Reflection: cfg.Reflection, Events: fsstore.NewSessionLog(cfg.DataDir),
		Generator: func(ctx context.Context) (ports.TextGenerator, error) {
			return reflectGeneratorFactory(ctx, provider, setup.secrets)
		},
		Machine:  localSessionMachine,
		StateDir: stateDir,
		Lock: func() (func() error, error) {
			release, err := daemon.TryLock(filepath.Join(stateDir, reflectionLockFile))
			if errors.Is(err, daemon.ErrLockHeld) {
				return nil, reflectworker.ErrAlreadyRunning
			}
			return release, err
		},
		Now: reflectWorkerNow, Limit: setup.limit, RetryFailed: setup.retryFailed,
	})
	if err != nil {
		return nil, &workerSetupError{code: "options", err: err}
	}
	return worker, nil
}

// workerSetupError is a worker that could not be built; code names the step
// for the agent log.
type workerSetupError struct {
	code string
	err  error
}

func (e *workerSetupError) Error() string { return e.err.Error() }
func (e *workerSetupError) Unwrap() error { return e.err }

// setupCode is the agent-log code of a setup failure.
func setupCode(err error) string {
	var setupErr *workerSetupError
	if errors.As(err, &setupErr) {
		return setupErr.code
	}
	return "setup"
}

// localSessionMachine resolves this machine without minting an identity: a
// machine that never recorded a session has no id and so no candidates.
func localSessionMachine(string) (domain.Machine, error) {
	id, err := localMachineID()
	return domain.Machine{ID: id}, err
}

// reflectionRunnerFor returns the agent's reflection loop runner, or nil when
// the worker is off (reflection.mode is not worker or both, no provider, or
// server mode). The provider is built at each pass, so a credential added
// later is picked up without a restart. A worker that is on but cannot be
// set up returns nil and the code for the agent log (notStarted), after a
// warning on stderr.
func reflectionRunnerFor(cfg config.BrainConfig, application *app.App, secrets ports.SecretStore,
	stderr io.Writer) (runner daemon.ReflectionRunner, notStarted string) {
	if cfg.Mode == config.ModeServer || reflectworker.Enabled(cfg.Reflection) != nil {
		return nil, ""
	}
	worker, err := newReflectWorker(reflectWorkerSetup{cfg: cfg, app: application, secrets: secrets})
	if err != nil {
		fmt.Fprintf(stderr, "brain agent: reflection worker not started: %s\n", safeMessage(err))
		return nil, setupCode(err)
	}
	return reflectionRunner{worker: worker}, ""
}

// reflectionRunner adapts the worker to the daemon's interface.
type reflectionRunner struct{ worker *reflectworker.Worker }

func (r reflectionRunner) RunReflection(ctx context.Context) (daemon.ReflectionRunReport, error) {
	report, err := r.worker.Run(ctx)
	ids := make([]string, 0, len(report.Sessions))
	for _, session := range report.Sessions {
		ids = append(ids, session.SessionID)
	}
	return daemon.ReflectionRunReport{
		Candidates: report.Candidates, Reflected: report.Reflected, Created: report.Created,
		Reinforced: report.Reinforced, Refused: report.Refused, Failed: report.Failed, Skipped: report.Skipped,
		Errors: report.Errors, Settled: report.Settled,
		Calls: report.Calls, BudgetUsed: report.BudgetUsed, BudgetLimit: report.BudgetLimit,
		StopReason: string(report.StopReason), SessionIDs: ids,
	}, err
}

func safeMessage(err error) string {
	message, _ := app.RedactIngest(err.Error())
	return strings.ReplaceAll(message, "\n", " ")
}

// jsonWorkerPlan is the `reflect worker --dry-run --json` payload.
type jsonWorkerPlan struct {
	DryRun bool `json:"dry_run"`
	reflectworker.Plan
}

// jsonWorkerRun is the `reflect worker --json` payload.
type jsonWorkerRun struct {
	reflectworker.Report
	Error string `json:"error,omitempty"`
}

func runReflectWorker(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("reflect worker", stderr)
	limit := fs.Int("limit", reflectworker.DefaultLimit, "sessions to reflect on in this pass")
	dryRun := fs.Bool("dry-run", false, "list the candidates; no provider call and no write")
	retryFailed := fs.Bool("retry-failed", false, "also pick sessions marked reflection_failed (after fixing the provider)")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("reflect worker", positional, 0, "no arguments", stderr) {
		return 2
	}
	if *limit < 1 {
		fmt.Fprintln(stderr, "brain reflect worker: --limit must be at least 1")
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "reflect worker", err)
	}
	if cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain reflect worker: requires local or git mode")
		return 2
	}
	if err := reflectworker.Enabled(cfg.Reflection); err != nil {
		fmt.Fprintf(stderr, "brain reflect worker: %v\n", err)
		return 2
	}
	runtime, err := bootstrap.Build(cfg)
	if err != nil {
		return reportError(stderr, "reflect worker", err)
	}
	defer func() { _ = runtime.Close() }()
	worker, err := newReflectWorker(reflectWorkerSetup{cfg: cfg, app: runtime.App, secrets: runtime.Secrets,
		limit: *limit, retryFailed: *retryFailed, dryRun: *dryRun})
	if err != nil {
		return reportError(stderr, "reflect worker", err)
	}
	if *dryRun {
		return printWorkerPlan(worker, stdout, stderr, *asJSON)
	}
	report, runErr := worker.Run(context.Background())
	return printWorkerRun(stdout, stderr, report, runErr, *asJSON)
}

func printWorkerPlan(worker *reflectworker.Worker, stdout, stderr io.Writer, asJSON bool) int {
	plan, err := worker.DryRun(context.Background())
	if err != nil {
		return reportError(stderr, "reflect worker", err)
	}
	if asJSON {
		return writeJSONReport(stdout, stderr, "reflect worker", jsonWorkerPlan{DryRun: true, Plan: plan})
	}
	fmt.Fprintf(stdout, "reflection worker (dry run): %d candidates, budget used %d/%d today\n",
		len(plan.Candidates), plan.BudgetUsed, plan.BudgetLimit)
	if !plan.RefusingUntil.IsZero() {
		fmt.Fprintf(stdout, "provider refusing: no call before %s (--retry-failed overrides)\n",
			plan.RefusingUntil.UTC().Format(time.RFC3339))
	}
	for _, candidate := range plan.Candidates {
		fmt.Fprintf(stdout, "- %s project=%s harness=%s ended_at=%s tool_calls=%d\n", candidate.SessionID,
			candidate.ProjectID, candidate.Harness, candidate.EndedAt.UTC().Format(time.RFC3339), candidate.ToolCalls)
	}
	return 0
}

// printWorkerRun prints the report. Exit 1 when the pass stopped on an
// error (a provider refusal, the lock, a runtime failure), 0 otherwise.
func printWorkerRun(stdout, stderr io.Writer, report reflectworker.Report, runErr error, asJSON bool) int {
	code := 0
	message := ""
	if runErr != nil {
		code, message = 1, safeMessage(runErr)
		if errors.Is(runErr, reflectworker.ErrAlreadyRunning) {
			message = "another reflection pass is already running"
		}
		fmt.Fprintf(stderr, "brain reflect worker: %s\n", message)
	}
	if asJSON {
		if written := writeJSONReport(stdout, stderr, "reflect worker", jsonWorkerRun{Report: report, Error: message}); written != 0 {
			return written
		}
		return code
	}
	fmt.Fprintf(stdout, "reflection worker: %d candidates, %d reflected, %d failed (marked), %d skipped, %d errors, "+
		"%d refused (put off), %d settled without a call\n", report.Candidates, report.Reflected, report.Failed,
		report.Skipped, report.Errors, report.RefusedSessions, report.Settled)
	fmt.Fprintf(stdout, "takeaways: %d created, %d reinforced, %d refused\n", report.Created, report.Reinforced, report.Refused)
	fmt.Fprintf(stdout, "provider calls: %d (budget used %d/%d today)\n", report.Calls, report.BudgetUsed, report.BudgetLimit)
	if report.StopReason != "" {
		fmt.Fprintf(stdout, "stopped: %s\n", report.StopReason)
	}
	if !report.RetryAt.IsZero() {
		fmt.Fprintf(stdout, "next call after: %s\n", report.RetryAt.UTC().Format(time.RFC3339))
	}
	return code
}
