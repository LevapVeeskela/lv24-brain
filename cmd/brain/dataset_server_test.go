package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/httpclient"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// brain dataset in server mode against a real in-memory server with its job
// runner. Synthetic data only.

type datasetServerFixture struct {
	cfgPath string
	clients map[string]*httpclient.Client
	tokens  map[string]string
	url     string
	// as selects the account newDatasetClient returns.
	as string
}

func newDatasetServerFixture(t *testing.T) *datasetServerFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	store := httpapi.NewMemoryStore()
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("c", 32)), AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour, TokenPrefix: "brain_",
		MaxBodyBytes: 1 << 20, PasswordParams: auth.Argon2Params{Memory: 8 * 1024, Iterations: 1, Parallelism: 1},
		Now: time.Now, DatasetDir: t.TempDir(),
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	done := make(chan struct{})
	go func() { defer close(done); api.RunDatasetJobs(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		server.Close()
		api.Close()
	})
	f := &datasetServerFixture{clients: map[string]*httpclient.Client{}, tokens: map[string]string{}, url: server.URL, as: "member"}
	f.cfgPath, _ = connectionConfig(t, config.ModeServer)
	for login, role := range map[string]domain.Role{"super": domain.RoleSuperadmin, "member": domain.RoleMember} {
		user, _, err := store.CreateUser(ctx, domain.User{Login: "cli-" + login, Role: role, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, hash, display, err := auth.GenerateToken("brain_", 32)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateAPIToken(ctx, httpapi.APITokenRecord{UserID: user.ID, Name: "cli", Role: role, Prefix: display,
			TokenHash: hash, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		f.tokens[login] = raw
		if f.clients[login], err = httpclient.New(httpclient.Config{BaseURL: server.URL, Token: raw, Timeout: 10 * time.Second}); err != nil {
			t.Fatal(err)
		}
	}
	previous, previousPoll := newDatasetClient, datasetPollInterval
	newDatasetClient = func(config.BrainConfig) (datasetClient, error) { return f.clients[f.as], nil }
	datasetPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { newDatasetClient, datasetPollInterval = previous, previousPoll })
	f.call(t, "super", http.MethodPut, "/v1/settings/"+domain.SettingDatasetsEnabled, map[string]any{"value": true})
	f.call(t, "super", http.MethodPost, "/v1/projects", map[string]any{"id": "alpha", "name": "alpha"})
	f.call(t, "member", http.MethodPost, "/v1/projects/alpha/decisions", map[string]any{"title": "Adopt delta queue design",
		"status": "accepted", "context": "The context of the delta queue design choice."})
	return f
}

func (f *datasetServerFixture) call(t *testing.T, as, method, path string, body any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, f.url+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.tokens[as])
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
	}
}

func TestServerDatasetBuildDownloadsAndVerifies(t *testing.T) {
	// Arrange
	f := newDatasetServerFixture(t)
	out := filepath.Join(t.TempDir(), "ds")
	// Act
	code, stdout, stderr := runCLI(runDataset, "build", "--recipe", "decision-rationale", "--out", out, "--include-unreviewed",
		"--validation-percent", "0", "--config", f.cfgPath)
	// Assert
	if code != 0 || !strings.Contains(stdout, "succeeded") || !strings.Contains(stdout, "integrity: ok") || !strings.Contains(stdout, "examples: 1") {
		t.Fatalf("build: code %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(out, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCLI(runDataset, "inspect", out)
	if code != 0 || !strings.Contains(stdout, "integrity: ok") {
		t.Fatalf("inspect: %d %s %s", code, stdout, stderr)
	}
	// The job is listed; a second download needs a fresh link and works.
	code, stdout, _ = runCLI(runDataset, "jobs", "--json", "--config", f.cfgPath)
	jobs := connectionJSON[[]domain.DatasetJob](t, stdout)
	if code != 0 || len(jobs) != 1 || jobs[0].Status != domain.DatasetJobSucceeded {
		t.Fatalf("jobs = %+v", jobs)
	}
	again := filepath.Join(t.TempDir(), "again")
	if code, stdout, stderr = runCLI(runDataset, "download", jobs[0].ID, "--out", again, "--config", f.cfgPath); code != 0 || !strings.Contains(stdout, "integrity: ok") {
		t.Fatalf("download: %d %s %s", code, stdout, stderr)
	}
	// A non-empty --out is refused before anything is fetched.
	if code, _, stderr = runCLI(runDataset, "download", jobs[0].ID, "--out", again, "--config", f.cfgPath); code != 1 || !strings.Contains(stderr, "empty") {
		t.Fatalf("non-empty out: %d %s", code, stderr)
	}
	if code, stdout, _ = runCLI(runDataset, "delete", jobs[0].ID, "--config", f.cfgPath); code != 0 || !strings.Contains(stdout, "deleted") {
		t.Fatalf("delete: %d %s", code, stdout)
	}
	if code, _, _ = runCLI(runDataset, "status", jobs[0].ID, "--config", f.cfgPath); code == 0 {
		t.Fatal("status of a deleted job succeeded")
	}
}

func TestServerDatasetDetachWaitCancelAndConsent(t *testing.T) {
	f := newDatasetServerFixture(t)
	// --detach returns the queued job.
	code, stdout, stderr := runCLI(runDataset, "build", "--recipe", "decision-rationale", "--detach", "--dry-run", "--include-unreviewed",
		"--json", "--config", f.cfgPath)
	if code != 0 {
		t.Fatalf("detach: %d %s", code, stderr)
	}
	report := connectionJSON[datasetJobReport](t, stdout)
	if !strings.HasPrefix(report.Job.ID, "dsj_") || !report.Job.Request.DryRun || !report.Job.Request.Strict {
		t.Fatalf("report = %+v", report)
	}
	if code, stdout, stderr = runCLI(runDataset, "wait", report.Job.ID, "--config", f.cfgPath); code != 0 || !strings.Contains(stdout, "dry run: nothing written") {
		t.Fatalf("wait: %d %s %s", code, stdout, stderr)
	}
	// Cancel of a finished job is a conflict.
	if code, _, _ = runCLI(runDataset, "cancel", report.Job.ID, "--config", f.cfgPath); code == 0 {
		t.Fatal("cancel of a finished job succeeded")
	}
	// Consent: show, set, refuse a bad value.
	if code, stdout, _ = runCLI(runDataset, "consent", "--config", f.cfgPath); code != 0 || !strings.Contains(stdout, "dataset consent: none") {
		t.Fatalf("consent: %d %s", code, stdout)
	}
	if code, stdout, _ = runCLI(runDataset, "consent", "org", "--config", f.cfgPath); code != 0 || !strings.Contains(stdout, "dataset consent: org") {
		t.Fatalf("set consent: %d %s", code, stdout)
	}
	if code, _, _ = runCLI(runDataset, "consent", "all", "--config", f.cfgPath); code != 2 {
		t.Fatalf("bad consent: %d", code)
	}
	// A member's org job is refused by the server.
	if code, _, stderr = runCLI(runDataset, "build", "--recipe", "decision-rationale", "--scope", "org", "--detach", "--config", f.cfgPath); code == 0 {
		t.Fatalf("member org job: %d %s", code, stderr)
	}
	// The superadmin's org job takes the consenting member's records.
	f.as = "super"
	out := filepath.Join(t.TempDir(), "org")
	code, stdout, stderr = runCLI(runDataset, "build", "--recipe", "decision-rationale", "--scope", "org", "--reason", "synthetic review",
		"--include-unreviewed", "--validation-percent", "0", "--out", out, "--json", "--config", f.cfgPath)
	if code != 0 {
		t.Fatalf("org build: %d %s", code, stderr)
	}
	org := connectionJSON[datasetJobReport](t, stdout)
	if org.Job.Scope != domain.DatasetJobScopeOrg || org.Job.Reason != "synthetic review" || org.Job.Result.Examples != 1 || org.Inspect == nil || !org.Inspect.OK() {
		t.Fatalf("org = %+v", org)
	}
	var manifest struct {
		Consent struct {
			Basis string `json:"basis"`
		} `json:"consent"`
	}
	if err := json.Unmarshal(org.Job.Result.Manifest, &manifest); err != nil || manifest.Consent.Basis != "server-user-consent" {
		t.Fatalf("manifest consent = %+v %v", manifest, err)
	}
}

func TestServerDatasetRefusals(t *testing.T) {
	f := newDatasetServerFixture(t)
	for _, args := range [][]string{
		{"build", "--recipe", "decision-rationale", "--detach", "--max-examples", "5"},
		{"build", "--recipe", "decision-rationale", "--detach", "--max-bytes", "5"},
		{"build", "--recipe", "retrieval-triplets", "--detach", "--queries", "q.json"},
		{"status"},
		{"status", "a", "b"},
		{"download", "dsj_000000000000000000000001"},
	} {
		code, _, stderr := runCLI(runDataset, append(args, "--config", f.cfgPath)...)
		if code != 2 {
			t.Fatalf("%v: code %d %s", args, code, stderr)
		}
	}
	// Job commands refuse outside server mode.
	localCfg, _ := connectionConfig(t, config.ModeLocal)
	for _, sub := range []string{"jobs", "status", "wait", "cancel", "delete", "consent"} {
		code, _, stderr := runCLI(runDataset, sub, "dsj_000000000000000000000001", "--config", localCfg)
		if sub == "jobs" || sub == "consent" {
			code, _, stderr = runCLI(runDataset, sub, "--config", localCfg)
		}
		if code != 1 || !strings.Contains(stderr, "server mode only") {
			t.Fatalf("%s in local mode: %d %s", sub, code, stderr)
		}
	}
	// --scope, --reason and --detach are server-only flags.
	code, _, stderr := runCLI(runDataset, "build", "--recipe", "decision-rationale", "--detach", "--config", localCfg)
	if code != 2 || !strings.Contains(stderr, "server mode only") {
		t.Fatalf("local --detach: %d %s", code, stderr)
	}
}

// tamperingDatasetClient alters what the server sends, as a broken proxy
// or a changed job row would.
type tamperingDatasetClient struct {
	datasetClient
	archive func([]byte) []byte
	job     func(domain.DatasetJob) domain.DatasetJob
}

func (c tamperingDatasetClient) GetDatasetJob(ctx context.Context, id string) (domain.DatasetJob, error) {
	job, err := c.datasetClient.GetDatasetJob(ctx, id)
	if err == nil && c.job != nil && job.Status == domain.DatasetJobSucceeded {
		job = c.job(job)
	}
	return job, err
}

func (c tamperingDatasetClient) DownloadDataset(ctx context.Context, link httpclient.DatasetLink, dst io.Writer) (int64, error) {
	var buf bytes.Buffer
	if _, err := c.datasetClient.DownloadDataset(ctx, link, &buf); err != nil {
		return 0, err
	}
	raw := buf.Bytes()
	if c.archive != nil {
		raw = c.archive(raw)
	}
	n, err := dst.Write(raw)
	return int64(n), err
}

// rewriteZipEntry returns the archive with name's content passed through
// change.
func rewriteZipEntry(t *testing.T, raw []byte, name string, change func([]byte) []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, file := range reader.File {
		src, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(src)
		_ = src.Close()
		if err != nil {
			t.Fatal(err)
		}
		if file.Name == name {
			content = change(content)
		}
		dst, err := writer.Create(file.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dst.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestServerDatasetDownloadRefusesATamperedArchive(t *testing.T) {
	f := newDatasetServerFixture(t)
	upstream := f.clients["member"]
	flipByte := func(content []byte) []byte {
		changed := bytes.Clone(content)
		i := bytes.IndexByte(changed, 'd')
		changed[i] = 'D'
		return changed
	}
	for name, client := range map[string]tamperingDatasetClient{
		"tampered bytes": {datasetClient: upstream, archive: func(raw []byte) []byte {
			return rewriteZipEntry(t, raw, "data/train.jsonl", flipByte)
		}},
		"wrong manifest": {datasetClient: upstream, job: func(job domain.DatasetJob) domain.DatasetJob {
			result := *job.Result
			result.Manifest = json.RawMessage(`{"format":"chat","counts":{"examples":99}}`)
			job.Result = &result
			return job
		}},
		"wrong total bytes": {datasetClient: upstream, job: func(job domain.DatasetJob) domain.DatasetJob {
			result := *job.Result
			result.Bytes++
			job.Result = &result
			return job
		}},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			previous := newDatasetClient
			newDatasetClient = func(config.BrainConfig) (datasetClient, error) { return client, nil }
			t.Cleanup(func() { newDatasetClient = previous })
			parent := t.TempDir()
			out := filepath.Join(parent, "ds")
			// Act
			code, stdout, stderr := runCLI(runDataset, "build", "--recipe", "decision-rationale", "--out", out, "--include-unreviewed",
				"--validation-percent", "0", "--config", f.cfgPath)
			// Assert: non-zero, and nothing is left next to out.
			if code == 0 || strings.Contains(stdout, "integrity: ok") {
				t.Fatalf("code %d\nstdout %s\nstderr %s", code, stdout, stderr)
			}
			if !strings.Contains(stderr, "does not match") && !strings.Contains(stderr, "integrity") {
				t.Fatalf("stderr %s", stderr)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 0 {
				t.Fatalf("left behind: %v, %v", entries, err)
			}
		})
	}
}
