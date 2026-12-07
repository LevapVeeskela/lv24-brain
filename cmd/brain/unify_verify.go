package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/connectorbuild"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// runUnifyVerify runs `brain unify verify`. Exit 0: every check passed or
// does not apply; 1: a check failed; 2: usage error.
func runUnifyVerify(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("unify verify", stderr)
	source := flags.String("source", "", "the memory connection to verify (required)")
	project := flags.String("project", "", "project of the digest dry run and the sample (default: resolved like the report)")
	sample := flags.Int("sample", 0, "compare N promoted records with their memory text")
	seed := flags.Uint64("seed", app.DefaultVerifySeed, "seed of the sample order")
	fingerprint := flags.Bool("fingerprint", false, "print the store's file fingerprint and run no check")
	expect := flags.String("expect-fingerprint", "", "fail when the store's file fingerprint differs from this hex value")
	stage := flags.String("expect-stage", "", "fail unless the migration reached this stage: proposed (every memory has a proposal) "+
		"or promoted (and none is left pending)")
	asJSON := flags.Bool("json", false, "print JSON")
	cfgPath := configFlag(flags)
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return 2
	}
	if !expectArgs("unify verify", positional, 0, "no arguments", stderr) {
		return 2
	}
	if strings.TrimSpace(*source) == "" {
		fmt.Fprintln(stderr, "brain unify verify: --source <connection> is required")
		return 2
	}
	if value := strings.ToLower(strings.TrimSpace(*stage)); value != "" && value != app.VerifyStageProposed && value != app.VerifyStagePromoted {
		fmt.Fprintf(stderr, "brain unify verify: --expect-stage must be %s or %s\n", app.VerifyStageProposed, app.VerifyStagePromoted)
		return 2
	}
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return reportError(stderr, "unify verify", err)
	}
	if cfg.Mode == config.ModeServer {
		fmt.Fprintln(stderr, "brain unify verify: needs local or git mode; run it on the machine that owns the data dir")
		return 2
	}
	runtime, err := buildRuntime(cfg)
	if err != nil {
		return reportError(stderr, "unify verify", err)
	}
	defer func() { _ = runtime.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := runtime.App.UnifyVerify(ctx, app.UnifyVerifyOptions{
		ConnectionID: *source, ProjectID: *project, Sample: *sample, Seed: *seed,
		FingerprintOnly: *fingerprint, ExpectFingerprint: *expect, ExpectStage: *stage,
		MemoryProviders: connectorbuild.Builtin().ProvidersEmitting(domain.ItemMemory),
		Runs:            runtime.RunStore,
		Sources:         runtime.Sources,
	})
	if err != nil {
		if errors.Is(err, domain.ErrValidation) {
			fmt.Fprintf(stderr, "brain unify verify: %v\n", err)
			return 2
		}
		return reportError(stderr, "unify verify", err)
	}
	if *asJSON {
		if code := writeJSONReport(stdout, stderr, "unify verify", result); code != 0 {
			return code
		}
	} else {
		_, _ = io.WriteString(stdout, renderUnifyVerify(result))
	}
	if !result.Passed {
		return 1
	}
	return 0
}

// renderUnifyVerify is the text output: one row per check, then the
// mismatched record ids.
func renderUnifyVerify(result app.UnifyVerifyResult) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "brain unify verify — %s (%s)", result.ConnectionID, result.Provider)
	if result.ProjectID != "" {
		fmt.Fprintf(&b, ", project %s", result.ProjectID)
	}
	b.WriteString("\n")
	if result.Fingerprint != "" {
		fmt.Fprintf(&b, "fingerprint: %s\n", result.Fingerprint)
	}
	if len(result.Checks) == 0 {
		return b.String()
	}
	b.WriteString("\n")
	table := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "CHECK\tSTATUS\tNUMBERS\tDETAIL")
	for _, check := range result.Checks {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", check.ID, check.Status, formatVerifyNumbers(check.Numbers), check.Detail)
	}
	_ = table.Flush()
	for _, check := range result.Checks {
		if len(check.MismatchIDs) > 0 {
			fmt.Fprintf(&b, "\n%s: mismatched records: %s\n", check.ID, strings.Join(check.MismatchIDs, ", "))
		}
	}
	if hint := stageHint(result); hint != "" {
		b.WriteString("\n" + hint + "\n")
	}
	verdict := "\nresult: pass\n"
	if !result.Passed {
		verdict = "\nresult: fail\n"
	}
	b.WriteString(verdict)
	return b.String()
}

// stageHint names the proposal progress the digest check reports when no
// stage check ran, and the flag that turns it into a gate; empty otherwise.
func stageHint(result app.UnifyVerifyResult) string {
	var digest *app.UnifyVerifyCheck
	for index, check := range result.Checks {
		switch check.ID {
		case app.VerifyStage:
			return ""
		case app.VerifyDigestReconciles:
			digest = &result.Checks[index]
		}
	}
	if digest == nil || digest.Numbers["not_proposed"]+digest.Numbers["pending"] == 0 {
		return ""
	}
	return fmt.Sprintf("not finished: not_proposed=%d pending=%d; --expect-stage proposed|promoted turns this into a gate",
		digest.Numbers["not_proposed"], digest.Numbers["pending"])
}

func formatVerifyNumbers(numbers map[string]int) string {
	if len(numbers) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(numbers))
	for key := range numbers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for index, key := range keys {
		parts[index] = fmt.Sprintf("%s=%d", key, numbers[key])
	}
	return strings.Join(parts, " ")
}
