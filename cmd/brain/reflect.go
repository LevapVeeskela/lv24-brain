package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ideasview"
	"github.com/levapveeskela/lv24-brain/internal/mcpserver"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/takeawaysview"
)

// `brain reflect prepare|submit|feedback`: the CLI equivalent of the MCP tool
// brain_reflect for agents without MCP (spec S2 §5). Agents run this command,
// so submit always passes origin agent; the origin is never read from input.

// reflectFileMaxBytes bounds a takeaways file or stdin.
const reflectFileMaxBytes = 1 << 20

// reflectionLocal is the machine-local wiring of the reflection use cases:
// the session pointer store and event log of the data directory (none in
// server mode) and the machine resolver of the session hooks.
type reflectionLocal struct {
	pointers ports.SessionPointerStore
	events   ports.SessionEventLog
}

// reflectionLocalOf binds the session log of cfg, like sessionHooksFor does.
func reflectionLocalOf(cfg config.BrainConfig) reflectionLocal {
	if cfg.Mode == config.ModeServer || strings.TrimSpace(cfg.DataDir) == "" {
		return reflectionLocal{}
	}
	log := fsstore.NewSessionLog(cfg.DataDir)
	return reflectionLocal{pointers: log, events: log}
}

// ref completes a session ref with this machine's pointers and resolver.
func (l reflectionLocal) ref(ref app.ReflectionSessionRef) app.ReflectionSessionRef {
	ref.Pointers = l.pointers
	ref.Machine = resolveSessionMachine
	return ref
}

// PrepareReflection implements mcpserver.ReflectBackend.
func (b mcpBackend) PrepareReflection(ctx context.Context, ref app.ReflectionSessionRef) (app.ReflectionPack, error) {
	local := reflectionLocalOf(b.cfg)
	return b.app.PrepareReflection(ctx, app.ReflectionPackOptions{ReflectionSessionRef: local.ref(ref), Events: local.events})
}

// SubmitReflection implements mcpserver.ReflectBackend. The origin is the
// one the tool set (agent).
func (b mcpBackend) SubmitReflection(ctx context.Context, opts app.ReflectSubmitOptions) (app.ReflectSubmitResult, error) {
	opts.ReflectionSessionRef = reflectionLocalOf(b.cfg).ref(opts.ReflectionSessionRef)
	return b.app.SubmitReflection(ctx, opts)
}

// TakeawayFeedback implements mcpserver.ReflectBackend; the event log bounds
// the votes of one session.
func (b mcpBackend) TakeawayFeedback(ctx context.Context, opts app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error) {
	local := reflectionLocalOf(b.cfg)
	opts.ReflectionSessionRef = local.ref(opts.ReflectionSessionRef)
	opts.Events = local.events
	return b.app.TakeawayFeedback(ctx, opts)
}

// ListTakeaways implements mcpserver.ReflectBackend.
func (b mcpBackend) ListTakeaways(ctx context.Context, opts app.TakeawayListOptions) (mcpserver.TakeawayList, error) {
	result, err := b.app.ListTakeaways(ctx, opts)
	if err != nil {
		return mcpserver.TakeawayList{}, err
	}
	return mcpserver.TakeawayList{Takeaways: result.Takeaways, Problems: ideasview.Problems(b.cfg.DataDir, result.Problems)}, nil
}

func runReflect(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printReflectUsage(stderr)
		return 2
	}
	action, rest := args[0], args[1:]
	switch action {
	case "help", "-h", "--help":
		printReflectUsage(stdout)
		return 0
	case "prepare":
		return runReflectPrepare(rest, stdout, stderr)
	case "submit":
		return runReflectSubmit(rest, stdin, stdout, stderr)
	case "feedback":
		return runReflectFeedback(rest, stdout, stderr)
	case "worker":
		return runReflectWorker(rest, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "brain reflect: unknown action %q\n\n", action)
		printReflectUsage(stderr)
		return 2
	}
}

func printReflectUsage(w io.Writer) {
	fmt.Fprint(w, `Reflect on a work session: turn it into takeaways (agents without MCP).

Usage:
  brain reflect <action> [flags]

Actions:
  prepare   Print the reflection pack of a session (--session, --harness)
  submit    Store takeaways and the session outcome from a JSON file (--file path|-)
  feedback  Report that a takeaway helped (--helpful) or misled (--unhelpful) (--session, --harness)
  worker    Run one pass of the background reflection worker now (reflection.mode worker or both;
            --limit N, --dry-run, --retry-failed, --json)

Takeaways are stored as proposed with origin agent; a person reviews them with
brain takeaway accept|reject. See docs/reflection.md for the file format.
`)
}

// reflectSessionFlags are the session pair of a reflect action.
type reflectSessionFlags struct {
	session *string
	harness *string
	project *string
}

func addReflectSessionFlags(fs *flag.FlagSet) reflectSessionFlags {
	return reflectSessionFlags{
		session: fs.String("session", "", "session id printed by the session-start context, or a brain session id ses-…"),
		harness: fs.String("harness", "", "harness of the session, for example claude or codex"),
		project: fs.String("project", "", "project id, alias or checkout path (default: the working directory)"),
	}
}

// reflectApp loads the instance and resolves the project of a reflect call;
// the use cases require a resolved project id.
func reflectApp(cfgPath, project string, stderr io.Writer, command string) (config.BrainConfig, *app.App, string, func(), int) {
	cfg, application, closeApp, code := newIdeaApp(cfgPath, stderr, command)
	if code != 0 {
		return cfg, nil, "", nil, code
	}
	resolved, err := resolveTarget(context.Background(), application, project, "", stderr)
	if err != nil {
		closeApp()
		return cfg, nil, "", nil, reportReflectError(stderr, command, cfg.DataDir, err)
	}
	return cfg, application, resolved.Project.ID, closeApp, 0
}

func runReflectPrepare(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("reflect prepare", stderr)
	pair := addReflectSessionFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("reflect prepare", positional, 0, "no arguments", stderr) ||
		!requireReflectPair("reflect prepare", *pair.session, *pair.harness, stderr) {
		return 2
	}
	cfg, application, projectID, closeApp, code := reflectApp(*cfgPath, *pair.project, stderr, "reflect prepare")
	if code != 0 {
		return code
	}
	defer closeApp()
	local := reflectionLocalOf(cfg)
	pack, err := application.PrepareReflection(context.Background(), app.ReflectionPackOptions{
		ReflectionSessionRef: local.ref(app.ReflectionSessionRef{
			ProjectID: projectID, SessionID: strings.TrimSpace(*pair.session), Harness: strings.TrimSpace(*pair.harness),
		}),
		Events: local.events,
	})
	if err != nil {
		return reportReflectError(stderr, "reflect prepare", cfg.DataDir, err)
	}
	if *asJSON {
		return writeJSONReport(stdout, stderr, "reflect prepare", jsonReflectPack{ProjectID: projectID, Pack: pack})
	}
	fmt.Fprintln(stdout, takeawaysview.PackText(projectID, pack,
		"Next: brain reflect submit --file takeaways.json --session <id> --harness <name>"))
	return 0
}

// jsonReflectPack is the `reflect prepare --json` payload.
type jsonReflectPack struct {
	ProjectID string             `json:"project_id"`
	Pack      app.ReflectionPack `json:"pack"`
}

// reflectFile is the takeaways file of `brain reflect submit`. Unknown fields
// are refused, so origin, reviewer, status or counters cannot be smuggled in.
type reflectFile struct {
	SessionID string                `json:"session_id"`
	Harness   string                `json:"harness"`
	Outcome   string                `json:"outcome"`
	Note      string                `json:"note"`
	Model     string                `json:"model"`
	Takeaways []takeawaysview.Draft `json:"takeaways"`
}

func runReflectSubmit(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := newFlagSet("reflect submit", stderr)
	file := fs.String("file", "", "takeaways JSON file, or - for stdin (required)")
	pair := addReflectSessionFlags(fs)
	outcome := fs.String("outcome", "", "session outcome: success, partial, failed or abandoned (overrides the file)")
	note := fs.String("note", "", "one-line outcome note (overrides the file)")
	model := fs.String("model", "", "model name of the producer (overrides the file)")
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("reflect submit", positional, 0, "no arguments; pass --file path|-", stderr) {
		return 2
	}
	input, err := readReflectFile(*file, stdin)
	if err != nil {
		fmt.Fprintf(stderr, "brain reflect submit: %v\n", err)
		return 2
	}
	input.override(*pair.session, *pair.harness, *outcome, *note, *model)
	if !requireReflectPair("reflect submit", input.SessionID, input.Harness, stderr) {
		return 2
	}
	cfg, application, projectID, closeApp, code := reflectApp(*cfgPath, *pair.project, stderr, "reflect submit")
	if code != 0 {
		return code
	}
	defer closeApp()
	result, err := application.SubmitReflection(context.Background(), app.ReflectSubmitOptions{
		ReflectionSessionRef: reflectionLocalOf(cfg).ref(app.ReflectionSessionRef{
			ProjectID: projectID, SessionID: input.SessionID, Harness: input.Harness,
		}),
		Outcome:     domain.SessionOutcome(input.Outcome),
		OutcomeNote: input.Note,
		Takeaways:   takeawaysview.Submissions(input.Takeaways),
		// Trusted: agents run this command, so it always submits as agent.
		Origin: domain.TakeawayOriginAgent,
		Model:  input.Model,
	})
	if err != nil && !takeawaysview.SubmitComplete(result, len(input.Takeaways)) {
		return reportReflectError(stderr, "reflect submit", cfg.DataDir, err)
	}
	return printReflectSubmit(stdout, stderr, result, err, *asJSON)
}

// printReflectSubmit prints the items. A complete submit with an error
// (index or outcome write) is a warning; every item refused is exit 1.
func printReflectSubmit(stdout, stderr io.Writer, result app.ReflectSubmitResult, warning error, asJSON bool) int {
	out := takeawaysview.SubmitOf(result)
	if warning != nil {
		out.Warning = "the takeaways are stored but a later step failed: " + warning.Error()
		fmt.Fprintf(stderr, "brain reflect submit: warning: %s\n", out.Warning)
	}
	code := 0
	if len(out.Items) > 0 && out.Refused == len(out.Items) {
		code = 1
	}
	if asJSON {
		if written := writeJSONReport(stdout, stderr, "reflect submit", out); written != 0 {
			return written
		}
		return code
	}
	fmt.Fprintf(stdout, "reflection of %s: %d created, %d reinforced, %d refused\n", out.SessionID,
		out.Created, out.Reinforced, out.Refused)
	for _, line := range out.Lines() {
		if !strings.HasPrefix(line, "warning: ") {
			fmt.Fprintln(stdout, line)
		}
	}
	return code
}

// readReflectFile reads and strictly decodes the takeaways file.
func readReflectFile(path string, stdin io.Reader) (reflectFile, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return reflectFile{}, errors.New("--file is required (a path, or - for stdin)")
	}
	var source io.Reader = stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return reflectFile{}, fmt.Errorf("--file: %w", err)
		}
		defer func() { _ = file.Close() }()
		source = file
	}
	data, err := io.ReadAll(io.LimitReader(source, reflectFileMaxBytes+1))
	if err != nil {
		return reflectFile{}, fmt.Errorf("read --file: %w", err)
	}
	if len(data) > reflectFileMaxBytes {
		return reflectFile{}, fmt.Errorf("--file is larger than %d bytes", reflectFileMaxBytes)
	}
	return decodeReflectFile(data)
}

// decodeReflectFile refuses unknown fields and trailing data.
func decodeReflectFile(data []byte) (reflectFile, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var input reflectFile
	if err := decoder.Decode(&input); err != nil {
		return reflectFile{}, fmt.Errorf("takeaways file: %w", err)
	}
	if decoder.More() {
		return reflectFile{}, errors.New("takeaways file: unexpected data after the object")
	}
	return input, nil
}

// override applies the flags that were given over the file values.
func (f *reflectFile) override(session, harness, outcome, note, model string) {
	set := func(dst *string, value string) {
		if strings.TrimSpace(value) != "" {
			*dst = value
		}
	}
	set(&f.SessionID, session)
	set(&f.Harness, harness)
	set(&f.Outcome, outcome)
	set(&f.Note, note)
	set(&f.Model, model)
	f.SessionID, f.Harness, f.Outcome = strings.TrimSpace(f.SessionID), strings.TrimSpace(f.Harness), strings.TrimSpace(f.Outcome)
}

func requireReflectPair(command, session, harness string, stderr io.Writer) bool {
	if strings.TrimSpace(session) == "" || strings.TrimSpace(harness) == "" {
		fmt.Fprintf(stderr, "brain %s: --session and --harness are required\n", command)
		return false
	}
	return true
}

func runReflectFeedback(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("reflect feedback", stderr)
	helpful := fs.Bool("helpful", false, "the takeaway helped")
	unhelpful := fs.Bool("unhelpful", false, "the takeaway misled")
	pair := addReflectSessionFlags(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	cfgPath := configFlag(fs)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if !expectArgs("reflect feedback", positional, 1, "<takeaway-id>", stderr) {
		return 2
	}
	if *helpful == *unhelpful {
		fmt.Fprintln(stderr, "brain reflect feedback: pass exactly one of --helpful or --unhelpful")
		return 2
	}
	// An agent votes as its session: the per-session vote bound needs the pair.
	if !requireReflectPair("reflect feedback", *pair.session, *pair.harness, stderr) {
		return 2
	}
	cfg, application, projectID, closeApp, code := reflectApp(*cfgPath, *pair.project, stderr, "reflect feedback")
	if code != 0 {
		return code
	}
	defer closeApp()
	local := reflectionLocalOf(cfg)
	result, err := application.TakeawayFeedback(context.Background(), app.TakeawayFeedbackOptions{
		ReflectionSessionRef: local.ref(app.ReflectionSessionRef{
			ProjectID: projectID, SessionID: strings.TrimSpace(*pair.session), Harness: strings.TrimSpace(*pair.harness),
		}),
		ID: positional[0], Helpful: *helpful, Events: local.events,
	})
	if err != nil {
		return reportReflectError(stderr, "reflect feedback", cfg.DataDir, err)
	}
	out := takeawaysview.FeedbackOf(result)
	if *asJSON {
		return writeJSONReport(stdout, stderr, "reflect feedback", out)
	}
	fmt.Fprintf(stdout, "takeaway %s: helpful up %d, down %d\n", out.ID, out.Helpful.Up, out.Helpful.Down)
	return 0
}

// reportReflectError prints a reflection or takeaway error with its stable
// code first. A validation error (including every coded refusal) exits 2; a
// problem file and every other failure exit 1.
func reportReflectError(stderr io.Writer, command, dataDir string, err error) int {
	if code, message, ok := takeawaysview.CodedMessage(err); ok {
		fmt.Fprintf(stderr, "brain %s: %s: %s\n", command, code, message)
		return 2
	}
	var problem *domain.ProblemError
	if errors.As(err, &problem) {
		return reportIdeaError(stderr, command, dataDir, err)
	}
	if errors.Is(err, domain.ErrValidation) {
		fmt.Fprintf(stderr, "brain %s: %v\n", command, err)
		return 2
	}
	return reportError(stderr, command, err)
}
