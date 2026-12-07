package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Defaults of the reflection loop: the first run shortly after start, then a
// run every interval.
const (
	DefaultReflectionInterval = 15 * time.Minute
	DefaultReflectionDelay    = 2 * time.Minute
)

// ReflectionRunner runs one pass of the background reflection worker. The
// composition root adapts the worker; the daemon knows neither the worker
// nor any provider.
type ReflectionRunner interface {
	RunReflection(ctx context.Context) (ReflectionRunReport, error)
}

// ReflectionRunReport is what the agent logs about one pass: ids and
// counters only, never session or takeaway text.
type ReflectionRunReport struct {
	Candidates  int
	Reflected   int
	Created     int
	Reinforced  int
	Refused     int
	Failed      int
	Skipped     int
	Errors      int
	Settled     int
	Calls       int
	BudgetUsed  int
	BudgetLimit int
	StopReason  string
	SessionIDs  []string
}

// reflectionLoop runs the reflection worker until ctx ends: the first pass
// after ReflectionDelay, then one pass every ReflectionInterval after the
// previous pass finished. Passes run one at a time in this goroutine, so they
// never overlap; ctx is passed to the pass, so stopping the agent cancels it.
func (a *Agent) reflectionLoop(ctx context.Context) {
	delay := a.opts.ReflectionDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.clock.After(delay):
		}
		if ctx.Err() != nil {
			return
		}
		a.runReflection(ctx)
		delay = a.opts.ReflectionInterval
	}
}

// runReflection runs one pass and writes one log line. A panic in the pass
// is recovered and logged without its value.
func (a *Agent) runReflection(ctx context.Context) {
	defer func() {
		if recovered := recover(); recovered != nil {
			a.logger.Printf("reflection run panicked")
		}
	}()
	report, err := a.opts.Reflection.RunReflection(ctx)
	line := fmt.Sprintf("reflection run candidates=%d reflected=%d created=%d reinforced=%d refused=%d failed=%d "+
		"skipped=%d errors=%d settled=%d calls=%d budget=%d/%d", report.Candidates, report.Reflected, report.Created,
		report.Reinforced, report.Refused, report.Failed, report.Skipped, report.Errors, report.Settled, report.Calls,
		report.BudgetUsed, report.BudgetLimit)
	if report.StopReason != "" {
		line += " stop=" + report.StopReason
	}
	if len(report.SessionIDs) > 0 {
		line += " sessions=" + strings.Join(report.SessionIDs, ",")
	}
	if err != nil {
		line += " error=" + safeError(err)
	}
	a.logger.Print(line)
}

// logReflectionNotStarted writes the setup failure of the reflection worker
// to the agent log: one line with its code.
func (a *Agent) logReflectionNotStarted() {
	if code := strings.TrimSpace(a.opts.ReflectionNotStarted); code != "" {
		a.logger.Printf("reflection worker not started: %s", code)
	}
}

// ErrLockHeld is returned by TryLock while another process (or another
// handle in this process) holds the lock.
var ErrLockHeld = errors.New("daemon: the lock is held")

// TryLock takes the exclusive OS lock on path without waiting, creating the
// file when needed. The kernel releases it when the process exits. The
// returned function releases it.
func TryLock(path string) (func() error, error) {
	lock, err := acquireAgentLock(path)
	if errors.Is(err, errAgentLockBusy) {
		return nil, ErrLockHeld
	}
	if err != nil {
		return nil, fmt.Errorf("daemon: lock %s: %w", filepath.Base(path), err)
	}
	return lock.Close, nil
}

// StateDir creates, when needed, the private agent/ state directory of the
// data directory (owner-only, with an ignore file so nothing in it is ever
// committed) and returns its path. It is the directory New uses.
func StateDir(dataDir string) (string, error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("daemon: data directory is required")
	}
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return "", fmt.Errorf("daemon: resolve data directory: %w", err)
	}
	if _, err := os.Stat(root); err != nil {
		return "", fmt.Errorf("daemon: data directory: %w", err)
	}
	_, dir, err := prepareAgentDir(root)
	return dir, err
}
