package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

const (
	// syncOutboxBudget bounds `brain sync --outbox`. It stays below the
	// outbox's stale-claim age, so a running replay is never taken over.
	syncOutboxBudget         = 4 * time.Minute
	syncOutboxRequestTimeout = 30 * time.Second
)

// jsonSyncOutbox is the `brain sync --outbox --json` payload. Outbox is false
// in local and git mode, which have no outbox.
type jsonSyncOutbox struct {
	Mode        string `json:"mode"`
	Outbox      bool   `json:"outbox"`
	Sent        int    `json:"sent"`
	Left        int    `json:"left"`
	Rejected    int    `json:"rejected"`
	OtherServer int    `json:"other_server"`
	Corrupt     int    `json:"corrupt"`
	Busy        bool   `json:"busy"`
	StoppedBy   string `json:"stopped_by,omitempty"`
}

// runSyncOutbox implements `brain sync --outbox`: one explicit replay of the
// server-mode outbox. In local and git mode it reports that there is no
// outbox and exits 0.
func runSyncOutbox(cfgPath string, asJSON bool, stdout, stderr io.Writer) int {
	cfg, err := loadRequiredConfig(cfgPath)
	if err != nil {
		return reportError(stderr, "sync", err)
	}
	payload := jsonSyncOutbox{Mode: cfg.Mode}
	if cfg.Mode != config.ModeServer {
		if asJSON {
			return writeJSONReport(stdout, stderr, "sync", payload)
		}
		fmt.Fprintf(stdout, "no outbox in %s mode: writes go straight to the data directory\n", cfg.Mode)
		return 0
	}
	opts := sessionOptions{cfgPath: cfgPath}
	runtime, err := bootstrap.BuildWithOptions(cfg, sessionBuildOptions(opts))
	if err != nil {
		return reportError(stderr, "sync", err)
	}
	defer func() { _ = runtime.Close() }()
	if !runtime.App.OutboxEnabled() {
		return reportError(stderr, "sync", fmt.Errorf("the outbox needs a valid server_url and a per-user config directory: %w", domain.ErrUnsupported))
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncOutboxBudget)
	defer cancel()
	result, err := runtime.App.ReplayOutbox(ctx, app.OutboxReplayOptions{RequestTimeout: syncOutboxRequestTimeout})
	logReplay(opts, result, err)
	if err != nil {
		return reportError(stderr, "sync", err)
	}
	payload.Outbox = true
	payload.Sent, payload.Left, payload.Rejected = result.Sent, result.Left, len(result.Rejected)
	payload.OtherServer, payload.Corrupt, payload.Busy = result.OtherServer, len(result.Problems), result.Busy
	payload.StoppedBy = result.StoppedBy
	if asJSON {
		return writeJSONReport(stdout, stderr, "sync", payload)
	}
	printSyncOutbox(stdout, payload, result)
	return 0
}

func printSyncOutbox(stdout io.Writer, payload jsonSyncOutbox, result app.OutboxReplayResult) {
	if payload.Busy {
		fmt.Fprintln(stdout, "outbox: another replay is running; try again shortly")
		return
	}
	fmt.Fprintf(stdout, "outbox: sent %d, left %d, rejected %d\n", payload.Sent, payload.Left, payload.Rejected)
	if payload.StoppedBy != "" {
		fmt.Fprintf(stdout, "stopped by %s (%s); the remaining writes stay queued in order\n", payload.StoppedBy, app.OutboxFailureReason(payload.StoppedBy))
		if payload.StoppedBy == ports.OutboxClassAuth {
			fmt.Fprintln(stdout, "run brain login, then brain sync --outbox")
		}
	}
	for _, rejected := range result.Rejected {
		fmt.Fprintf(stdout, "rejected %s %s (%s): moved to outbox/rejected\n", rejected.Kind, rejected.ID, rejected.Class)
	}
	if payload.OtherServer > 0 {
		fmt.Fprintf(stdout, "%d entries belong to another server_url and were left alone\n", payload.OtherServer)
	}
	for _, problem := range result.Problems {
		fmt.Fprintf(stdout, "skipped %s: %s\n", problem.Name, problem.Reason)
	}
}
