package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/bootstrap"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// brain dataset in server mode (S6 §8): a build is a server job. The server
// reads only what the caller may read, applies user consent and the strict
// scrub, and keeps the files until the job expires; the CLI waits, fetches
// the archive through a single-use link and verifies it like a local build.

// datasetClient is the part of the server client the dataset commands use.
type datasetClient interface {
	CreateDatasetJob(ctx context.Context, request httpclient.DatasetJobCreate) (domain.DatasetJob, error)
	ListDatasetJobs(ctx context.Context, all bool, limit int) ([]domain.DatasetJob, error)
	GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error)
	CancelDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error)
	DeleteDatasetJob(ctx context.Context, id string) error
	CreateDatasetLink(ctx context.Context, id string) (httpclient.DatasetLink, error)
	DownloadDataset(ctx context.Context, link httpclient.DatasetLink, dst io.Writer) (int64, error)
	GetDatasetConsent(ctx context.Context) (httpclient.DatasetConsent, error)
	SetDatasetConsent(ctx context.Context, consent domain.DatasetConsent) (httpclient.DatasetConsent, error)
}

// newDatasetClient builds the server client; tests replace it.
var newDatasetClient = func(cfg config.BrainConfig) (datasetClient, error) {
	return bootstrap.NewServerClient(cfg)
}

// datasetPollInterval is how often wait asks for the job; tests shorten it.
var datasetPollInterval = 2 * time.Second

// datasetMaxArchiveEntry bounds one file of a downloaded archive (the
// server's own limit on a job's files is 1 GiB).
const datasetMaxArchiveEntry = 1 << 30

// datasetJobReport is the --json payload of the job commands.
type datasetJobReport struct {
	Job domain.DatasetJob `json:"job"`
	// Out and Inspect are set when the archive was downloaded.
	Out     string                 `json:"out,omitempty"`
	Inspect *dataset.InspectResult `json:"inspect,omitempty"`
}

func runServerDatasetBuild(ctx context.Context, cfg config.BrainConfig, f datasetBuildFlags, stdout, stderr io.Writer) (int, error) {
	var localOnly []string
	for name, set := range map[string]bool{"--queries": f.queries != "", "--include-failed": f.includeFailed,
		"--max-examples": f.maxExamples != 0, "--max-bytes": f.maxBytes != 0} {
		if set {
			localOnly = append(localOnly, name)
		}
	}
	slices.Sort(localOnly)
	if len(localOnly) > 0 {
		return 0, usageError(fmt.Errorf("%s: local and git mode only; a server job uses the server's recipes and limits", strings.Join(localOnly, ", ")))
	}
	filter, err := f.filter(time.Now())
	if err != nil {
		return 0, usageError(err)
	}
	filter.Projects = f.projects
	request := httpclient.DatasetJobCreate{Scope: domain.DatasetJobScope(strings.ToLower(strings.TrimSpace(f.scope))),
		Recipe: f.recipe, Format: domain.DatasetFormat(strings.ToLower(strings.TrimSpace(f.format))), Filter: filter,
		Seed: f.seed, ValidationPercent: &f.validationPercent, KeepRejected: f.keepRejected, DryRun: f.dryRun,
		Reason: strings.TrimSpace(f.reason)}
	if f.strictSet {
		request.Strict = &f.strict
	}
	out := ""
	if f.out != "" && !f.dryRun {
		if out, err = checkDatasetOut(cfg, f.out); err != nil {
			return 0, err
		}
	}
	client, err := newDatasetClient(cfg)
	if err != nil {
		return 0, err
	}
	job, err := client.CreateDatasetJob(ctx, request)
	if err != nil {
		return 0, err
	}
	if f.detach {
		return printDatasetJob(stdout, stderr, f.asJSON, datasetJobReport{Job: job}), nil
	}
	if !f.asJSON {
		fmt.Fprintf(stderr, "brain dataset build: queued server job %s; waiting (Ctrl+C stops waiting, the job goes on)\n", job.ID)
	}
	return finishDatasetJob(ctx, client, job.ID, out, f.asJSON, stdout, stderr)
}

// finishDatasetJob waits for a job and, when out is set, downloads it.
func finishDatasetJob(ctx context.Context, client datasetClient, id, out string, asJSON bool, stdout, stderr io.Writer) (int, error) {
	job, err := waitDatasetJob(ctx, client, id)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "brain dataset: stopped waiting; job %s goes on (brain dataset status %s, brain dataset cancel %s)\n", id, id, id)
		}
		return 0, err
	}
	report := datasetJobReport{Job: job}
	if job.Status != domain.DatasetJobSucceeded {
		printDatasetJob(stdout, stderr, asJSON, report)
		return 1, nil
	}
	if out != "" && !job.Request.DryRun {
		// A download that does not match the job or its manifest is an
		// error and leaves out untouched.
		result, err := downloadDatasetJob(ctx, client, job, out)
		if err != nil {
			return 0, fmt.Errorf("job %s: %w", job.ID, err)
		}
		report.Out, report.Inspect = out, &result
	}
	return printDatasetJob(stdout, stderr, asJSON, report), nil
}

func waitDatasetJob(ctx context.Context, client datasetClient, id string) (domain.DatasetJob, error) {
	ticker := time.NewTicker(datasetPollInterval)
	defer ticker.Stop()
	for {
		job, err := client.GetDatasetJob(ctx, id)
		if err != nil || job.Status.Terminal() {
			return job, err
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-ticker.C:
		}
	}
}

// downloadDatasetJob fetches the archive through a fresh single-use link,
// unpacks it into a private directory next to out and verifies it there:
// against the job row (total bytes and manifest from job.Result) and against
// its own manifest (dataset.Inspect). Only a dataset that passes both is
// moved to out; any mismatch or finding is an error and leaves nothing
// behind.
func downloadDatasetJob(ctx context.Context, client datasetClient, job domain.DatasetJob, out string) (dataset.InspectResult, error) {
	if job.Result == nil {
		return dataset.InspectResult{}, errors.New("dataset job: the server reported no result to verify the download against")
	}
	link, err := client.CreateDatasetLink(ctx, job.ID)
	if err != nil {
		return dataset.InspectResult{}, err
	}
	tmp, err := os.CreateTemp("", "brain-dataset-*.zip")
	if err != nil {
		return dataset.InspectResult{}, err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	capped := &cappedWriter{w: tmp, limit: datasetMaxArchive}
	size, err := client.DownloadDataset(ctx, link, capped)
	if capped.over {
		return dataset.InspectResult{}, fmt.Errorf("dataset archive: larger than %d bytes", int64(datasetMaxArchive))
	}
	if err != nil {
		return dataset.InspectResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return dataset.InspectResult{}, err
	}
	private, err := os.MkdirTemp(filepath.Dir(out), "."+filepath.Base(out)+".verify-*")
	if err != nil {
		return dataset.InspectResult{}, err
	}
	defer func() { _ = os.RemoveAll(private) }()
	staged := filepath.Join(private, "dataset")
	if err := unpackDataset(tmp, size, staged); err != nil {
		return dataset.InspectResult{}, err
	}
	result, err := verifyDownloadedDataset(ctx, staged, *job.Result)
	if err != nil {
		return result, err
	}
	return result, publishDataset(staged, out)
}

// datasetMaxArchive bounds a downloaded archive: the server's 1 GiB limit on
// a job's files plus room for the zip structure.
const datasetMaxArchive = datasetMaxArchiveEntry + 16<<20

// errDatasetMismatch: the download is not what the job row describes.
var errDatasetMismatch = errors.New("the download does not match the job")

// verifyDownloadedDataset compares the unpacked dataset at dir with the job
// result and runs dataset.Inspect. A mismatch or an integrity finding is an
// error.
func verifyDownloadedDataset(ctx context.Context, dir string, want domain.DatasetJobResult) (dataset.InspectResult, error) {
	total, err := datasetTreeBytes(dir)
	if err != nil {
		return dataset.InspectResult{}, err
	}
	if total != want.Bytes {
		return dataset.InspectResult{}, fmt.Errorf("%w: %d bytes, the job reports %d", errDatasetMismatch, total, want.Bytes)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return dataset.InspectResult{}, fmt.Errorf("%w: no manifest.json: %w", errDatasetMismatch, err)
	}
	if !sameJSON(manifest, want.Manifest) {
		return dataset.InspectResult{}, fmt.Errorf("%w: manifest.json differs from the job's manifest", errDatasetMismatch)
	}
	result, err := dataset.Inspect(ctx, datasetdir.Open(dir), dataset.InspectOptions{})
	if err != nil && !errors.Is(err, dataset.ErrIntegrity) {
		return result, err
	}
	if !result.OK() {
		return result, fmt.Errorf("%w: %d integrity finding(s)", dataset.ErrIntegrity, len(result.Findings))
	}
	return result, nil
}

// datasetTreeBytes is the total size of the regular files under dir.
func datasetTreeBytes(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}

// sameJSON reports whether two JSON documents hold the same value (the
// manifest file is indented, the job row holds it compact).
func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// publishDataset moves a verified dataset to out (absent or an empty
// directory, as checkDatasetOut and datasetdir require).
func publishDataset(staged, out string) error {
	if info, err := os.Lstat(out); err == nil && info.IsDir() {
		if err := os.Remove(out); err != nil {
			return fmt.Errorf("replace %s: %w", out, err)
		}
	}
	if err := os.Rename(staged, out); err != nil {
		return fmt.Errorf("publish %s: %w", out, err)
	}
	return nil
}

// cappedWriter fails once more than limit bytes were written.
type cappedWriter struct {
	w       io.Writer
	limit   int64
	written int64
	over    bool
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.written+int64(len(p)) > c.limit {
		c.over = true
		return 0, errors.New("dataset archive too large")
	}
	n, err := c.w.Write(p)
	c.written += int64(n)
	return n, err
}

func unpackDataset(archive io.ReaderAt, size int64, out string) error {
	reader, err := zip.NewReader(archive, size)
	if err != nil {
		return fmt.Errorf("dataset archive: %w", err)
	}
	var total uint64
	for _, file := range reader.File {
		total += file.UncompressedSize64
	}
	if total > datasetMaxArchiveEntry {
		return fmt.Errorf("dataset archive: its files are larger than %d bytes", datasetMaxArchiveEntry)
	}
	dir, err := datasetdir.Create(out)
	if err != nil {
		return err
	}
	for _, file := range reader.File {
		if err := unpackDatasetFile(dir, file); err != nil {
			_ = dir.Abort()
			return err
		}
	}
	if err := dir.Commit(); err != nil {
		_ = dir.Abort()
		return err
	}
	return nil
}

func unpackDatasetFile(dir *datasetdir.Dir, file *zip.File) error {
	if file.FileInfo().IsDir() {
		return nil
	}
	if file.UncompressedSize64 > datasetMaxArchiveEntry {
		return fmt.Errorf("dataset archive: %s is larger than %d bytes", file.Name, datasetMaxArchiveEntry)
	}
	src, err := file.Open()
	if err != nil {
		return fmt.Errorf("dataset archive: %s: %w", file.Name, err)
	}
	defer func() { _ = src.Close() }()
	dst, err := dir.Create(file.Name)
	if err != nil {
		return fmt.Errorf("dataset archive: %s: %w", file.Name, err)
	}
	written, err := io.Copy(dst, io.LimitReader(src, datasetMaxArchiveEntry+1))
	if err == nil && written > datasetMaxArchiveEntry {
		err = fmt.Errorf("larger than %d bytes", datasetMaxArchiveEntry)
	}
	if err != nil {
		_ = dst.Close()
		return fmt.Errorf("dataset archive: %s: %w", file.Name, err)
	}
	return dst.Close()
}

func printDatasetJob(stdout, stderr io.Writer, asJSON bool, report datasetJobReport) int {
	if asJSON {
		return writeJSONReport(stdout, stderr, "dataset", report)
	}
	job := report.Job
	fmt.Fprintf(stdout, "job: %s  %s  %s  scope=%s\n", job.ID, job.Status, job.Request.Recipe, job.Scope)
	fmt.Fprintf(stdout, "projects: %s\n", joinValues(job.Projects))
	if job.ErrorCode != "" {
		fmt.Fprintf(stdout, "error: %s %s\n", job.ErrorCode, job.ErrorMessage)
	}
	if r := job.Result; r != nil {
		fmt.Fprintf(stdout, "examples: %d (train %d, validation %d), rejected: %d, bytes: %d\n", r.Examples, r.Train, r.Validation, r.Rejected, r.Bytes)
	}
	if job.Request.DryRun && job.Status == domain.DatasetJobSucceeded {
		fmt.Fprintln(stdout, "dry run: nothing written")
	}
	fmt.Fprintf(stdout, "expires: %s\n", job.ExpiresAt.UTC().Format(time.RFC3339))
	if report.Out != "" {
		fmt.Fprintf(stdout, "written: %s\n", report.Out)
		if report.Inspect.OK() {
			fmt.Fprintln(stdout, "integrity: ok")
		} else {
			fmt.Fprintln(stdout, "integrity: FAILED")
		}
	}
	return 0
}

// datasetServerCommand parses a job subcommand: flags, the config and the
// positional arguments; it refuses outside server mode.
type datasetServerCommand struct {
	name       string
	client     datasetClient
	cfg        config.BrainConfig
	positional []string
	asJSON     bool
}

func parseDatasetServerCommand(name string, args []string, valueFlags map[string]bool, stderr io.Writer,
	define func(fs *flag.FlagSet)) (datasetServerCommand, int) {
	cmd := datasetServerCommand{name: name}
	fs := newFlagSet("dataset "+name, stderr)
	fs.BoolVar(&cmd.asJSON, "json", false, "print JSON")
	cfgPath := configFlag(fs)
	if define != nil {
		define(fs)
	}
	valueFlags["config"] = true
	flags, positional := splitValueFlags(args, valueFlags)
	if err := fs.Parse(flags); err != nil {
		return cmd, 2
	}
	cmd.positional = append(positional, fs.Args()...)
	cfg, err := loadRequiredConfig(*cfgPath)
	if err != nil {
		return cmd, reportError(stderr, "dataset "+name, err)
	}
	if cfg.Mode != config.ModeServer {
		fmt.Fprintf(stderr, "brain dataset %s: server mode only (dataset jobs run on a server; local builds use brain dataset build)\n", name)
		return cmd, 1
	}
	cmd.cfg = cfg
	if cmd.client, err = newDatasetClient(cfg); err != nil {
		return cmd, reportError(stderr, "dataset "+name, err)
	}
	return cmd, 0
}

// jobID returns the one positional job id.
func (c datasetServerCommand) jobID(stderr io.Writer) (string, bool) {
	if len(c.positional) != 1 || strings.TrimSpace(c.positional[0]) == "" {
		fmt.Fprintf(stderr, "brain dataset %s: expected one job id\n", c.name)
		return "", false
	}
	return strings.TrimSpace(c.positional[0]), true
}

func runDatasetJobs(args []string, stdout, stderr io.Writer) int {
	var all bool
	cmd, code := parseDatasetServerCommand("jobs", args, map[string]bool{}, stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&all, "all", false, "every user's jobs (superadmin)")
	})
	if code != 0 {
		return code
	}
	if len(cmd.positional) > 0 {
		fmt.Fprintf(stderr, "brain dataset jobs: unexpected arguments: %s\n", strings.Join(cmd.positional, " "))
		return 2
	}
	jobs, err := cmd.client.ListDatasetJobs(context.Background(), all, 0)
	if err != nil {
		return reportError(stderr, "dataset jobs", err)
	}
	if cmd.asJSON {
		if jobs == nil {
			jobs = []domain.DatasetJob{}
		}
		return writeJSONReport(stdout, stderr, "dataset jobs", jobs)
	}
	if len(jobs) == 0 {
		fmt.Fprintln(stdout, "no dataset jobs")
	}
	for _, job := range jobs {
		examples := "-"
		if job.Result != nil {
			examples = fmt.Sprint(job.Result.Examples)
		}
		fmt.Fprintf(stdout, "%s  %-9s  %s  scope=%s  examples=%s  created=%s\n", job.ID, job.Status, job.Request.Recipe, job.Scope,
			examples, job.CreatedAt.UTC().Format(time.RFC3339))
	}
	return 0
}

func runDatasetStatus(args []string, stdout, stderr io.Writer) int {
	cmd, code := parseDatasetServerCommand("status", args, map[string]bool{}, stderr, nil)
	if code != 0 {
		return code
	}
	id, ok := cmd.jobID(stderr)
	if !ok {
		return 2
	}
	job, err := cmd.client.GetDatasetJob(context.Background(), id)
	if err != nil {
		return reportError(stderr, "dataset status", err)
	}
	return printDatasetJob(stdout, stderr, cmd.asJSON, datasetJobReport{Job: job})
}

// runDatasetWait waits for a job; with --out it also downloads it.
func runDatasetWait(args []string, stdout, stderr io.Writer) int {
	return runDatasetFetch("wait", false, args, stdout, stderr)
}

// runDatasetDownload downloads a succeeded job into --out (waiting first
// when the job is still open).
func runDatasetDownload(args []string, stdout, stderr io.Writer) int {
	return runDatasetFetch("download", true, args, stdout, stderr)
}

func runDatasetFetch(name string, needOut bool, args []string, stdout, stderr io.Writer) int {
	var out string
	cmd, code := parseDatasetServerCommand(name, args, map[string]bool{"out": true}, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&out, "out", "", "download into this new or empty directory and verify it")
	})
	if code != 0 {
		return code
	}
	id, ok := cmd.jobID(stderr)
	if !ok {
		return 2
	}
	if needOut && strings.TrimSpace(out) == "" {
		fmt.Fprintf(stderr, "brain dataset %s: --out is required\n", name)
		return 2
	}
	if out = strings.TrimSpace(out); out != "" {
		abs, err := checkDatasetOut(cmd.cfg, out)
		if err != nil {
			return reportError(stderr, "dataset "+name, err)
		}
		out = abs
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code, err := finishDatasetJob(ctx, cmd.client, id, out, cmd.asJSON, stdout, stderr)
	if err != nil {
		return reportError(stderr, "dataset "+name, err)
	}
	return code
}

func runDatasetCancel(args []string, stdout, stderr io.Writer) int {
	cmd, code := parseDatasetServerCommand("cancel", args, map[string]bool{}, stderr, nil)
	if code != 0 {
		return code
	}
	id, ok := cmd.jobID(stderr)
	if !ok {
		return 2
	}
	job, err := cmd.client.CancelDatasetJob(context.Background(), id)
	if err != nil {
		return reportError(stderr, "dataset cancel", err)
	}
	return printDatasetJob(stdout, stderr, cmd.asJSON, datasetJobReport{Job: job})
}

func runDatasetDelete(args []string, stdout, stderr io.Writer) int {
	cmd, code := parseDatasetServerCommand("delete", args, map[string]bool{}, stderr, nil)
	if code != 0 {
		return code
	}
	id, ok := cmd.jobID(stderr)
	if !ok {
		return 2
	}
	if err := cmd.client.DeleteDatasetJob(context.Background(), id); err != nil {
		return reportError(stderr, "dataset delete", err)
	}
	if cmd.asJSON {
		return writeJSONReport(stdout, stderr, "dataset delete", map[string]any{"deleted": id})
	}
	fmt.Fprintf(stdout, "deleted %s\n", id)
	return 0
}

// runDatasetConsent shows the caller's dataset consent or, with a value,
// sets it.
func runDatasetConsent(args []string, stdout, stderr io.Writer) int {
	cmd, code := parseDatasetServerCommand("consent", args, map[string]bool{}, stderr, nil)
	if code != 0 {
		return code
	}
	ctx := context.Background()
	var consent httpclient.DatasetConsent
	var err error
	switch len(cmd.positional) {
	case 0:
		consent, err = cmd.client.GetDatasetConsent(ctx)
	case 1:
		value := domain.DatasetConsent(strings.ToLower(strings.TrimSpace(cmd.positional[0])))
		if !value.Valid() {
			fmt.Fprintf(stderr, "brain dataset consent: want none, own or org, got %q\n", cmd.positional[0])
			return 2
		}
		consent, err = cmd.client.SetDatasetConsent(ctx, value)
	default:
		fmt.Fprintln(stderr, "brain dataset consent: expected at most one value (none, own or org)")
		return 2
	}
	if err != nil {
		return reportError(stderr, "dataset consent", err)
	}
	if cmd.asJSON {
		return writeJSONReport(stdout, stderr, "dataset consent", consent)
	}
	fmt.Fprintf(stdout, "dataset consent: %s\n", consent.Consent)
	if consent.RequireUserConsent != nil && !*consent.RequireUserConsent {
		fmt.Fprintln(stdout, "note: the server does not require user consent; a superadmin org job may include every user's data")
	}
	return 0
}
