package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
)

// brain export / brain import in server mode with a fake server client.
// Synthetic data only.

type fakeExchangeClient struct {
	exportErr   error
	exportOpts  httpclient.ExportOptions
	importOpts  httpclient.ImportOptions
	imported    []byte
	summary     exchange.ImportSummary
	importErr   error
	partialOnly bool
	// noTrailer reports the export unconfirmed, as behind a proxy that drops
	// response trailers.
	noTrailer bool
}

func (f *fakeExchangeClient) ExportArchive(_ context.Context, opts httpclient.ExportOptions, dst io.Writer) (httpclient.ExportResult, error) {
	f.exportOpts = opts
	writer, err := exchange.NewArchiveWriter(dst)
	if err != nil {
		return httpclient.ExportResult{}, err
	}
	note := exchange.NoteEntry(domain.Note{ID: "n1", ProjectID: "alpha", Title: "t", CreatedAt: time.Unix(1, 0).UTC()})
	if err := writer.WriteRecords([]exchange.RecordEntry{note}); err != nil {
		return httpclient.ExportResult{}, err
	}
	if f.partialOnly {
		return httpclient.ExportResult{}, f.exportErr
	}
	if err := writer.WriteProjects(nil); err != nil {
		return httpclient.ExportResult{}, err
	}
	_, err = writer.Close(exchange.NewManifest("test", "server", []string{"*"}, []string{"note"}, []string{"relation"}, time.Unix(1, 0)))
	return httpclient.ExportResult{Confirmed: !f.noTrailer, Records: 1}, err
}

func (f *fakeExchangeClient) ImportArchive(_ context.Context, opts httpclient.ImportOptions, archive io.Reader) (exchange.ImportSummary, error) {
	f.importOpts = opts
	f.imported, _ = io.ReadAll(archive)
	return f.summary, f.importErr
}

func useFakeExchangeClient(t *testing.T, fake *fakeExchangeClient) {
	t.Helper()
	previous := newExchangeClient
	newExchangeClient = func(config.BrainConfig) (exchangeClient, error) { return fake, nil }
	t.Cleanup(func() { newExchangeClient = previous })
}

func runCLI(run func([]string, io.Writer, io.Writer) int, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestServerExportWritesAVerifiedArchive(t *testing.T) {
	// Arrange
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	fake := &fakeExchangeClient{}
	useFakeExchangeClient(t, fake)
	out := filepath.Join(t.TempDir(), "export.zip")
	// Act
	code, stdout, stderr := runCLI(runExport, "--config", cfgPath, "--out", out, "--scope", "org", "--reason", "synthetic",
		"--project", "alpha", "--since", "2026-01-02T03:04:05Z", "--include-sessions")
	// Assert
	if code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "exported 1 records") || !strings.Contains(stdout, "relation") {
		t.Fatalf("stdout = %s", stdout)
	}
	opts := fake.exportOpts
	if opts.Scope != "org" || opts.Reason != "synthetic" || opts.ProjectID != "alpha" || !opts.IncludeSessions || opts.Since.IsZero() {
		t.Fatalf("options = %+v", opts)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exchange.ReadArchive(bytes.NewReader(raw), int64(len(raw)), exchange.DefaultArchiveLimits()); err != nil {
		t.Fatalf("written archive: %v", err)
	}
}

func TestServerExportFailureLeavesNoFile(t *testing.T) {
	// Arrange
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	useFakeExchangeClient(t, &fakeExchangeClient{partialOnly: true, exportErr: httpclient.ErrExportIncomplete})
	dir := t.TempDir()
	out := filepath.Join(dir, "export.zip")
	// Act
	code, _, stderr := runCLI(runExport, "--config", cfgPath, "--out", out)
	// Assert
	if code != 1 || !strings.Contains(stderr, "export incomplete") {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("left files: %v", entries)
	}
}

func TestServerExportWithoutTrailerReliesOnVerification(t *testing.T) {
	// Behind a proxy that drops trailers: a complete archive is accepted, a
	// cut one (no error reported) is refused by the archive check.
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	dir := t.TempDir()
	out := filepath.Join(dir, "export.zip")
	useFakeExchangeClient(t, &fakeExchangeClient{noTrailer: true})
	if code, _, stderr := runCLI(runExport, "--config", cfgPath, "--out", out); code != 0 {
		t.Fatalf("complete, unconfirmed: code = %d, stderr = %s", code, stderr)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	useFakeExchangeClient(t, &fakeExchangeClient{noTrailer: true, partialOnly: true})
	code, _, stderr := runCLI(runExport, "--config", cfgPath, "--out", out)
	if code != 1 || !strings.Contains(stderr, "does not verify") {
		t.Fatalf("cut, unconfirmed: code = %d, stderr = %s", code, stderr)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left files: %v", entries)
	}
}

func TestServerExportRefusesLocalOnlyFlags(t *testing.T) {
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	useFakeExchangeClient(t, &fakeExchangeClient{})
	out := filepath.Join(t.TempDir(), "export.zip")
	for _, args := range [][]string{
		{"--include-ideas"}, {"--include-memos"}, {"--scrub"},
	} {
		code, _, stderr := runCLI(runExport, append([]string{"--config", cfgPath, "--out", out}, args...)...)
		if code != 2 || !strings.Contains(stderr, args[0]) || !strings.Contains(stderr, "server mode") {
			t.Fatalf("%v: code = %d, stderr = %s", args, code, stderr)
		}
	}
	code, _, stderr := runCLI(runExport, "--config", cfgPath, "--out", filepath.Join(t.TempDir(), "dir"))
	if code != 2 || !strings.Contains(stderr, ".zip") {
		t.Fatalf("directory out: code = %d, stderr = %s", code, stderr)
	}
	code, _, stderr = runCLI(runExport, "--config", cfgPath, "--out", out, "--since", "last week")
	if code != 2 || !strings.Contains(stderr, "RFC 3339") {
		t.Fatalf("bad since: code = %d, stderr = %s", code, stderr)
	}
}

func TestLocalExportRefusesServerOnlyFlags(t *testing.T) {
	cfgPath, _ := connectionConfig(t, config.ModeLocal)
	code, _, stderr := runCLI(runExport, "--config", cfgPath, "--out", filepath.Join(t.TempDir(), "x.zip"), "--scope", "org")
	if code != 2 || !strings.Contains(stderr, "only in server mode") {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	code, _, stderr = runCLI(runImport, "--config", cfgPath, "--from", "x.zip", "--visibility", "org")
	if code != 2 || !strings.Contains(stderr, "only in server mode") {
		t.Fatalf("import: code = %d, stderr = %s", code, stderr)
	}
}

func TestServerImportUploadsAndPrintsTheSummary(t *testing.T) {
	// Arrange
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	fake := &fakeExchangeClient{summary: exchange.ImportSummary{
		DryRun: true, Complete: true, Visibility: "private",
		Kinds:  map[string]*exchange.ImportCounts{"note": {Created: 2, Refused: 1}},
		Totals: exchange.ImportCounts{Created: 2, Refused: 1},
		Items:  []exchange.ImportItem{{Kind: "note", ID: "x", ProjectID: "p", Action: exchange.ActionRefused, Reason: exchange.ReasonProjectMissing}},
	}}
	useFakeExchangeClient(t, fake)
	archive := filepath.Join(t.TempDir(), "in.zip")
	if err := os.WriteFile(archive, []byte("synthetic zip bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Act
	code, stdout, stderr := runCLI(runImport, "--config", cfgPath, "--from", archive, "--dry-run", "--create-projects", "--visibility", "project")
	// Assert
	if code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, stderr)
	}
	if string(fake.imported) != "synthetic zip bytes" || !fake.importOpts.DryRun || !fake.importOpts.CreateProjects || fake.importOpts.Visibility != "project" {
		t.Fatalf("upload = %q, %+v", fake.imported, fake.importOpts)
	}
	for _, want := range []string{"dry run", "created 2", "refused 1", "note: created 2", "refused project_missing: 1"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout lacks %q:\n%s", want, stdout)
		}
	}
}

func TestServerImportRefusesDirectoriesAndReportsIncomplete(t *testing.T) {
	cfgPath, _ := connectionConfig(t, config.ModeServer)
	fake := &fakeExchangeClient{importErr: &httpclient.ImportIncompleteError{Message: "stopped", Summary: exchange.ImportSummary{Totals: exchange.ImportCounts{Created: 4}}}}
	useFakeExchangeClient(t, fake)
	dir := t.TempDir()
	code, _, stderr := runCLI(runImport, "--config", cfgPath, "--from", dir)
	if code != 2 || !strings.Contains(stderr, ".zip") {
		t.Fatalf("directory: code = %d, stderr = %s", code, stderr)
	}
	archive := filepath.Join(dir, "in.zip")
	if err := os.WriteFile(archive, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCLI(runImport, "--config", cfgPath, "--from", archive)
	if code != 1 || !strings.Contains(stdout, "created 4") || !strings.Contains(stderr, "run the same import again") {
		t.Fatalf("incomplete: code = %d, stdout = %s, stderr = %s", code, stdout, stderr)
	}
}
