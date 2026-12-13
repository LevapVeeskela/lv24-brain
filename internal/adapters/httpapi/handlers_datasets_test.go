package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Dataset jobs over the HTTP API (S6 §8). Fixtures are synthetic: users
// alice, bob, carol (members), vera (viewer), sam (superadmin); projects
// open and secret (restricted: alice, bob, vera are members).

type datasetFixture struct {
	wp6Fixture
	dir string
}

func newDatasetFixture(t *testing.T) datasetFixture {
	t.Helper()
	dir := t.TempDir()
	f := datasetFixture{wp6Fixture: newWP6Fixture(t, func(cfg *Config) { cfg.DatasetDir = dir }), dir: dir}
	f.putSetting(t, f.super, domain.SettingDatasetsEnabled, true, http.StatusOK)
	return f
}

// decision creates an accepted decision with a recognisable title and a
// context naming its owner.
func (f datasetFixture) decision(t *testing.T, owner, project, title, visibility string) string {
	t.Helper()
	return createdID(t, f.do(t, http.MethodPost, "/v1/projects/"+project+"/decisions", map[string]any{
		"title": title, "status": "accepted", "visibility": visibility,
		"context":      "Context written for " + title + " with enough words to keep.",
		"alternatives": []string{"keep the current approach", "replace it entirely"},
		"consequences": []string{"the team follows " + title},
	}, f.tokens[owner], http.StatusCreated))
}

func (f datasetFixture) createJob(t *testing.T, token string, body map[string]any, want int) domain.DatasetJob {
	t.Helper()
	return f.createJobWith(t, token, body, nil, want)
}

func (f datasetFixture) createJobWith(t *testing.T, token string, body map[string]any, headers map[string]string, want int) domain.DatasetJob {
	t.Helper()
	if _, ok := body["recipe"]; !ok {
		body["recipe"] = "decision-rationale"
	}
	if _, ok := body["filter"]; !ok {
		body["filter"] = map[string]any{"includeUnreviewed": true}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	got := exchangeCall(t, http.MethodPost, f.url+"/v1/datasets", token, raw, mergeHeaders(headers, map[string]string{"Content-Type": "application/json"}))
	if got.status != want {
		t.Fatalf("create job: status %d, want %d; body %s", got.status, want, got.body)
	}
	var job domain.DatasetJob
	if want == http.StatusAccepted {
		if err := json.Unmarshal(got.body, &job); err != nil {
			t.Fatal(err)
		}
	}
	return job
}

func mergeHeaders(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// runJobs runs the queue to its end in the test goroutine.
func (f datasetFixture) runJobs(t *testing.T) {
	t.Helper()
	for f.api.DatasetJobs().RunNext(context.Background()) {
	}
}

func (f datasetFixture) job(t *testing.T, token, id string) domain.DatasetJob {
	t.Helper()
	var job domain.DatasetJob
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets/"+id, nil, token, http.StatusOK), &job); err != nil {
		t.Fatal(err)
	}
	return job
}

// link mints a download link as token.
func (f datasetFixture) link(t *testing.T, token, id string) string {
	t.Helper()
	var body struct {
		URL  string `json:"url"`
		Link string `json:"link"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/datasets/"+id+"/download-link", nil, token, http.StatusCreated), &body); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(body.Link, datasetLinkPrefix) || !strings.HasSuffix(body.URL, body.Link) {
		t.Fatalf("link = %+v", body)
	}
	return body.URL
}

// download GETs a link URL, with an optional Authorization header.
func (f datasetFixture) download(t *testing.T, url, token string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.url+url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, payload
}

func unzipDataset(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	files := map[string]string{}
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[file.Name] = string(content)
	}
	return files
}

func datasetText(files map[string]string) string {
	return files["data/train.jsonl"] + files["data/validation.jsonl"]
}

type datasetManifest struct {
	Consent struct {
		Basis    string   `json:"basis"`
		Subjects []string `json:"subjects"`
	} `json:"consent"`
	Counts struct {
		Examples int `json:"examples"`
	} `json:"counts"`
	Scrub struct {
		Strict bool `json:"strict"`
	} `json:"scrub"`
}

func jobManifest(t *testing.T, job domain.DatasetJob) datasetManifest {
	t.Helper()
	if job.Result == nil {
		t.Fatalf("job has no result: %+v", job)
	}
	var m datasetManifest
	if err := json.Unmarshal(job.Result.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDatasetScopeMeHoldsOnlyTheCallersData(t *testing.T) {
	// Arrange: alice's own records (private and shared), bob's shared ones.
	f := newDatasetFixture(t)
	f.decision(t, "alice", "secret", "Adopt alpha queue design", "private")
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	f.decision(t, "bob", "open", "Adopt bravo index format", "project")
	f.decision(t, "bob", "secret", "Adopt bravo storage engine", "project")
	// Act: alice never set a consent; scope=me needs none (S6 §7).
	created := f.createJob(t, f.tokens["alice"], map[string]any{"scope": "me", "validationPercent": 0}, http.StatusAccepted)
	f.runJobs(t)
	// Assert
	job := f.job(t, f.tokens["alice"], created.ID)
	if job.Status != domain.DatasetJobSucceeded || job.Result.Examples != 2 {
		t.Fatalf("job = %+v", job)
	}
	m := jobManifest(t, job)
	if m.Consent.Basis != datasetBasisScopeMe || !slices.Equal(m.Consent.Subjects, []string{f.users["alice"].ID}) || !m.Scrub.Strict {
		t.Fatalf("manifest = %+v", m)
	}
	status, header, raw := f.download(t, f.link(t, f.tokens["alice"], job.ID), "")
	if status != http.StatusOK || header.Get("Content-Type") != "application/zip" ||
		!strings.Contains(header.Get("Content-Disposition"), "brain-dataset-decision-rationale-"+job.ID+".zip") {
		t.Fatalf("download = %d %v", status, header)
	}
	files := unzipDataset(t, raw)
	text := datasetText(files)
	if !strings.Contains(text, "alpha queue") || !strings.Contains(text, "alpha cache") || strings.Contains(text, "bravo") {
		t.Fatalf("dataset text = %s", text)
	}
	for _, name := range []string{"manifest.json", "scrub-report.json", "DATASET_CARD.md"} {
		if _, ok := files[name]; !ok {
			t.Fatalf("zip lacks %s: %v", name, slices.Collect(mapsKeys(files)))
		}
	}
	// Nothing about another user's records reached the access audit.
	if rows := f.allAccessAudit(t, ""); len(rows) != 0 {
		t.Fatalf("access audit = %+v", rows)
	}
}

func mapsKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestDatasetOrgJobFollowsUserConsent(t *testing.T) {
	// Arrange: alice consents to org, carol to own only, bob never.
	f := newDatasetFixture(t)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "own"}, f.tokens["carol"], http.StatusOK)
	f.decision(t, "alice", "secret", "Adopt alpha queue design", "private")
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	f.decision(t, "bob", "open", "Adopt bravo index format", "project")
	f.decision(t, "carol", "open", "Adopt charlie retry policy", "project")
	f.decision(t, "sam", "open", "Adopt sierra rollout plan", "project")
	// Act
	created := f.createJob(t, f.super, map[string]any{"scope": "org", "validationPercent": 0, "strict": false}, http.StatusAccepted)
	f.runJobs(t)
	// Assert: the superadmin's own and alice's records, nobody else's.
	job := f.job(t, f.super, created.ID)
	if job.Status != domain.DatasetJobSucceeded || job.Result.Examples != 3 || !job.Request.Strict {
		t.Fatalf("job = %+v", job)
	}
	m := jobManifest(t, job)
	if m.Consent.Basis != datasetBasisUserConsent || !m.Scrub.Strict ||
		!slices.Contains(m.Consent.Subjects, f.users["alice"].ID) || slices.Contains(m.Consent.Subjects, f.users["bob"].ID) {
		t.Fatalf("manifest = %+v", m)
	}
	text := datasetText(unzipDataset(t, f.downloadOK(t, f.super, job.ID)))
	if !strings.Contains(text, "alpha queue") || !strings.Contains(text, "sierra") || strings.Contains(text, "bravo") || strings.Contains(text, "charlie") {
		t.Fatalf("dataset text = %s", text)
	}
	// alice's private record was audited as a read, with the job named.
	rows := f.allAccessAudit(t, "")
	if len(rows) != 1 || rows[0].SubjectUserID != f.users["alice"].ID || rows[0].ActorID != f.users["sam"].ID ||
		rows[0].EntityKind != "decision" || rows[0].Route != datasetJobAuditRoute+" "+job.ID {
		t.Fatalf("access audit = %+v", rows)
	}

	// Act: with datasets.require_user_consent off every user is included.
	f.putSetting(t, f.super, domain.SettingDatasetsUserConsent, false, http.StatusOK)
	all := f.createJob(t, f.super, map[string]any{"scope": "org", "validationPercent": 0}, http.StatusAccepted)
	f.runJobs(t)
	// Assert
	job = f.job(t, f.super, all.ID)
	if job.Status != domain.DatasetJobSucceeded || job.Result.Examples != 5 || jobManifest(t, job).Consent.Basis != datasetBasisConsentOff {
		t.Fatalf("job = %+v", job)
	}
}

func (f datasetFixture) downloadOK(t *testing.T, token, id string) []byte {
	t.Helper()
	status, _, raw := f.download(t, f.link(t, token, id), "")
	if status != http.StatusOK {
		t.Fatalf("download = %d %s", status, raw)
	}
	return raw
}

func TestDatasetOrgJobFailsClosedWhenTheAuditSinkIsDown(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["alice"], http.StatusOK)
	f.decision(t, "alice", "secret", "Adopt alpha queue design", "private")
	created := f.createJob(t, f.super, map[string]any{"scope": "org"}, http.StatusAccepted)
	f.faults.failAudit.Store(true)
	// Act
	f.runJobs(t)
	// Assert: failed, and no file of it exists.
	job := f.job(t, f.super, created.ID)
	if job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrAudit {
		t.Fatalf("job = %+v", job)
	}
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("files left: %v", entries)
	}
}

func TestDatasetOrgJobNeedsAReasonWhenRequired(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.putSetting(t, f.super, domain.SettingRequireReason, true, http.StatusOK)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["alice"], http.StatusOK)
	f.decision(t, "alice", "secret", "Adopt alpha queue design", "private")
	// Act + Assert
	got := f.createJobWith(t, f.super, map[string]any{"scope": "org"}, nil, http.StatusBadRequest)
	_ = got
	created := f.createJobWith(t, f.super, map[string]any{"scope": "org"}, map[string]string{AccessReasonHeader: "synthetic review"}, http.StatusAccepted)
	f.runJobs(t)
	if job := f.job(t, f.super, created.ID); job.Status != domain.DatasetJobSucceeded || job.Reason != "synthetic review" {
		t.Fatalf("job = %+v", job)
	}
	rows := f.allAccessAudit(t, "")
	if len(rows) != 1 || rows[0].Reason != "synthetic review" {
		t.Fatalf("access audit = %+v", rows)
	}
}

func TestDatasetCreateRefusals(t *testing.T) {
	f := newDatasetFixture(t)
	cases := []struct {
		name  string
		token string
		body  map[string]any
		want  int
		code  string
	}{
		{"viewer", f.tokens["vera"], map[string]any{}, http.StatusForbidden, "forbidden"},
		{"member org", f.tokens["alice"], map[string]any{"scope": "org"}, http.StatusForbidden, "forbidden"},
		{"admin org", f.admin, map[string]any{"scope": "org"}, http.StatusForbidden, "forbidden"},
		{"bad scope", f.tokens["alice"], map[string]any{"scope": "everyone"}, http.StatusBadRequest, "invalid_argument"},
		{"bad recipe", f.tokens["alice"], map[string]any{"recipe": "no-such-recipe"}, http.StatusBadRequest, "invalid_argument"},
		{"bad format", f.tokens["alice"], map[string]any{"format": "dpo"}, http.StatusBadRequest, "invalid_argument"},
		{"bad kind", f.tokens["alice"], map[string]any{"filter": map[string]any{"kinds": []string{"memo"}}}, http.StatusBadRequest, "invalid_argument"},
		{"bad percent", f.tokens["alice"], map[string]any{"validationPercent": 101}, http.StatusBadRequest, "invalid_argument"},
		{"unknown field", f.tokens["alice"], map[string]any{"owner": "bob"}, http.StatusBadRequest, "invalid_argument"},
		{"unreadable project", f.tokens["carol"], map[string]any{"filter": map[string]any{"projects": []string{"secret"}}}, http.StatusNotFound, "not_found"},
		{"missing project", f.tokens["alice"], map[string]any{"filter": map[string]any{"projects": []string{"nope"}}}, http.StatusNotFound, "not_found"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(withRecipe(tc.body))
			got := exchangeCall(t, http.MethodPost, f.url+"/v1/datasets", tc.token, raw, map[string]string{"Content-Type": "application/json"})
			if got.status != tc.want || !strings.Contains(string(got.body), `"code":"`+tc.code+`"`) {
				t.Fatalf("status %d body %s, want %d %s", got.status, got.body, tc.want, tc.code)
			}
		})
	}
	t.Run("disabled", func(t *testing.T) {
		f.putSetting(t, f.super, domain.SettingDatasetsEnabled, false, http.StatusOK)
		defer f.putSetting(t, f.super, domain.SettingDatasetsEnabled, true, http.StatusOK)
		requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets", withRecipe(map[string]any{}), f.tokens["alice"], http.StatusForbidden), datasetsDisabledCode)
		f.do(t, http.MethodGet, "/v1/datasets", nil, f.tokens["alice"], http.StatusOK)
	})
	t.Run("too many open jobs", func(t *testing.T) {
		for range datasetUserOpenJobs {
			f.createJob(t, f.tokens["bob"], map[string]any{}, http.StatusAccepted)
		}
		requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets", withRecipe(map[string]any{}), f.tokens["bob"], http.StatusTooManyRequests), tooManyJobsCode)
	})
}

func withRecipe(body map[string]any) map[string]any {
	out := map[string]any{"recipe": "decision-rationale"}
	for k, v := range body {
		out[k] = v
	}
	return out
}

func TestDatasetsUnavailableWithoutADataDirectory(t *testing.T) {
	f := newWP6Fixture(t, nil)
	f.putSetting(t, f.super, domain.SettingDatasetsEnabled, true, http.StatusOK)
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets", withRecipe(map[string]any{}), f.tokens["alice"], http.StatusServiceUnavailable), datasetsUnavailableCode)
	if f.api.DatasetJobs() != nil {
		t.Fatal("a runner without a directory")
	}
	f.api.RunDatasetJobs(context.Background()) // returns at once
}

func TestDatasetProjectLimitedTokenFreezesItsProjects(t *testing.T) {
	// Arrange: a token of alice limited to project open.
	f := newDatasetFixture(t)
	limited := createLimitedToken(t, f.store, f.users["alice"].ID, domain.RoleMember, []string{"open"})
	f.decision(t, "alice", "secret", "Adopt alpha queue design", "private")
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	// Act
	created := f.createJob(t, limited, map[string]any{"validationPercent": 0}, http.StatusAccepted)
	f.runJobs(t)
	// Assert
	job := f.job(t, f.tokens["alice"], created.ID)
	if !slices.Equal(job.Projects, []string{"open"}) || job.Status != domain.DatasetJobSucceeded || job.Result.Examples != 1 {
		t.Fatalf("job = %+v", job)
	}
	f.createJob(t, limited, map[string]any{"filter": map[string]any{"projects": []string{"secret"}}}, http.StatusNotFound)
}

func createLimitedToken(t *testing.T, store *MemoryStore, userID string, role domain.Role, projects []string) string {
	t.Helper()
	raw, hash, display, err := auth.GenerateToken(testConfig().TokenPrefix, 32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAPIToken(context.Background(), APITokenRecord{
		UserID: userID, Name: "limited", Role: role, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC(), ProjectIDs: projects,
	}); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDatasetJobVisibility(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	created := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	f.runJobs(t)
	id := created.ID
	// Act + Assert: the owner and the superadmin see the job; nobody else.
	f.do(t, http.MethodGet, "/v1/datasets/"+id, nil, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/datasets/"+id, nil, f.super, http.StatusOK)
	for _, token := range []string{f.tokens["bob"], f.admin} {
		f.do(t, http.MethodGet, "/v1/datasets/"+id, nil, token, http.StatusNotFound)
		f.do(t, http.MethodPost, "/v1/datasets/"+id+"/cancel", nil, token, http.StatusNotFound)
		f.do(t, http.MethodPost, "/v1/datasets/"+id+"/download-link", nil, token, http.StatusNotFound)
		f.do(t, http.MethodDelete, "/v1/datasets/"+id, nil, token, http.StatusNotFound)
	}
	f.do(t, http.MethodGet, "/v1/datasets/"+id, nil, f.tokens["vera"], http.StatusForbidden)
	// The superadmin sees the job but cannot download another account's.
	f.do(t, http.MethodPost, "/v1/datasets/"+id+"/download-link", nil, f.super, http.StatusNotFound)
	// Listings: own jobs only; all=true for the superadmin.
	var list struct {
		Items []domain.DatasetJob `json:"items"`
	}
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets", nil, f.tokens["bob"], http.StatusOK), &list); err != nil || len(list.Items) != 0 {
		t.Fatalf("bob's list = %+v %v", list, err)
	}
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets?all=true", nil, f.super, http.StatusOK), &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("all = %+v %v", list, err)
	}
	f.do(t, http.MethodGet, "/v1/datasets?all=true", nil, f.tokens["alice"], http.StatusForbidden)
	f.do(t, http.MethodGet, "/v1/datasets/not-a-job-id", nil, f.tokens["alice"], http.StatusNotFound)
}

func TestDatasetDownloadLinks(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	f.decision(t, "bob", "open", "Adopt bravo index format", "project")
	mine := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	bobs := f.createJob(t, f.tokens["bob"], map[string]any{}, http.StatusAccepted)
	dry := f.createJob(t, f.tokens["alice"], map[string]any{"dryRun": true}, http.StatusAccepted)
	f.runJobs(t)
	t.Run("single use", func(t *testing.T) {
		url := f.link(t, f.tokens["alice"], mine.ID)
		if status, _, _ := f.download(t, url, ""); status != http.StatusOK {
			t.Fatalf("first use = %d", status)
		}
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("replay = %d", status)
		}
	})
	t.Run("another account's header", func(t *testing.T) {
		url := f.link(t, f.tokens["alice"], mine.ID)
		if status, _, _ := f.download(t, url, f.tokens["bob"]); status != http.StatusNotFound {
			t.Fatalf("bob = %d", status)
		}
		// The refused link was consumed.
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("after refusal = %d", status)
		}
	})
	t.Run("own header", func(t *testing.T) {
		if status, _, _ := f.download(t, f.link(t, f.tokens["alice"], mine.ID), f.tokens["alice"]); status != http.StatusOK {
			t.Fatalf("alice = %d", status)
		}
	})
	t.Run("another job", func(t *testing.T) {
		url := f.link(t, f.tokens["alice"], mine.ID)
		swapped := strings.Replace(url, mine.ID, bobs.ID, 1)
		if status, _, _ := f.download(t, swapped, ""); status != http.StatusNotFound {
			t.Fatalf("swapped = %d", status)
		}
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("after a swap = %d", status)
		}
	})
	t.Run("no or bad link", func(t *testing.T) {
		for _, url := range []string{"/v1/datasets/" + mine.ID + "/download", "/v1/datasets/" + mine.ID + "/download?link=dsl_x",
			"/v1/datasets/" + mine.ID + "/download?link=" + f.tokens["alice"]} {
			if status, _, _ := f.download(t, url, f.tokens["alice"]); status != http.StatusNotFound {
				t.Fatalf("%s = %d", url, status)
			}
		}
	})
	t.Run("revoked credential", func(t *testing.T) {
		token := createAPIToken(t, f.store, f.users["alice"].ID, domain.RoleMember)
		url := f.link(t, token, mine.ID)
		revokeTokenByRaw(t, f.store, f.users["alice"].ID, token)
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("revoked = %d", status)
		}
	})
	t.Run("dry run and unfinished jobs have no link", func(t *testing.T) {
		requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets/"+dry.ID+"/download-link", nil, f.tokens["alice"], http.StatusConflict), datasetNotReadyCode)
		queued := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
		requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets/"+queued.ID+"/download-link", nil, f.tokens["alice"], http.StatusConflict), datasetNotReadyCode)
	})
}

func revokeTokenByRaw(t *testing.T, store *MemoryStore, userID, raw string) {
	t.Helper()
	tokens, err := store.ListAPITokens(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		if strings.HasPrefix(raw, token.Prefix) {
			if err := store.RevokeAPIToken(context.Background(), token.ID, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("token not found")
}

func TestDatasetLinkExpiresAfterFifteenMinutes(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 0, 0, 0, time.UTC)
	links := newDownloadLinks(func() time.Time { return now })
	link, expires, err := links.issue(auth.Principal{User: domain.User{ID: "user_1"}}, nil, "dsj_000000000000000000000001")
	if err != nil || !expires.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("issue = %v %v", expires, err)
	}
	now = now.Add(15 * time.Minute)
	if _, ok := links.redeem(link, "dsj_000000000000000000000001"); ok {
		t.Fatal("an expired link was redeemed")
	}
	fresh, _, _ := links.issue(auth.Principal{User: domain.User{ID: "user_1"}}, nil, "dsj_000000000000000000000001")
	links.revokeJob("dsj_000000000000000000000001")
	if _, ok := links.redeem(fresh, "dsj_000000000000000000000001"); ok {
		t.Fatal("a link of a deleted job was redeemed")
	}
}

func TestDatasetCancelDeleteAndAuditEvents(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	queued := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	// Act: cancel before it runs; the runner then has nothing to do.
	var cancelled domain.DatasetJob
	if err := json.Unmarshal(f.do(t, http.MethodPost, "/v1/datasets/"+queued.ID+"/cancel", nil, f.tokens["alice"], http.StatusOK), &cancelled); err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != domain.DatasetJobCancelled || f.api.DatasetJobs().RunNext(context.Background()) {
		t.Fatalf("cancelled = %+v", cancelled)
	}
	f.do(t, http.MethodPost, "/v1/datasets/"+queued.ID+"/cancel", nil, f.tokens["alice"], http.StatusConflict)
	done := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	f.runJobs(t)
	f.downloadOK(t, f.tokens["alice"], done.ID)
	if _, err := os.Stat(filepath.Join(f.dir, done.ID, "manifest.json")); err != nil {
		t.Fatalf("job files: %v", err)
	}
	f.do(t, http.MethodDelete, "/v1/datasets/"+done.ID, nil, f.tokens["alice"], http.StatusNoContent)
	// Assert: files and row gone; every step audited with recipe and scope.
	if _, err := os.Stat(filepath.Join(f.dir, done.ID)); !os.IsNotExist(err) {
		t.Fatalf("files remain: %v", err)
	}
	f.do(t, http.MethodGet, "/v1/datasets/"+done.ID, nil, f.tokens["alice"], http.StatusNotFound)
	events := listAuditForTest(t, f.url, f.super, "?entityKind=dataset_job&limit=50")
	actions := map[string]int{}
	for _, event := range events {
		actions[event.Action]++
		if event.Detail["recipe"] != "decision-rationale" || event.Detail["scope"] != "me" || event.Actor != "alice" {
			t.Fatalf("event = %+v", event)
		}
	}
	if actions[AuditDatasetCreate] != 2 || actions[AuditDatasetCancel] != 1 || actions[AuditDatasetDownload] != 1 || actions[AuditDatasetDelete] != 1 {
		t.Fatalf("actions = %v", actions)
	}
	for _, event := range events {
		if event.Action == AuditDatasetDownload && event.Detail["examples"] != float64(1) {
			t.Fatalf("download event lacks counts: %+v", event)
		}
	}
}

func TestDatasetJobFailsWhenTheRequesterLosesAccess(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
	demoted := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	alice := f.users["alice"]
	alice.Role = domain.RoleViewer
	if _, _, err := f.store.UpdateUser(context.Background(), alice.User, alice.Revision); err != nil {
		t.Fatal(err)
	}
	// Act
	f.runJobs(t)
	// Assert
	job, err := f.store.GetDatasetJob(context.Background(), demoted.ID)
	if err != nil || job.Status != domain.DatasetJobFailed || job.ErrorCode != domain.DatasetJobErrForbidden {
		t.Fatalf("job = %+v %v", job, err)
	}
}

func TestDatasetConsentRoutes(t *testing.T) {
	f := newDatasetFixture(t)
	var got datasetConsentBody
	if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets/consent", nil, f.tokens["bob"], http.StatusOK), &got); err != nil ||
		got.Consent != domain.DatasetConsentNone || got.RequireUserConsent == nil || !*got.RequireUserConsent {
		t.Fatalf("default = %+v %v", got, err)
	}
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["bob"], http.StatusOK)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "all"}, f.tokens["bob"], http.StatusBadRequest)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["vera"], http.StatusForbidden)
	if consent, _ := f.store.GetDatasetConsent(context.Background(), f.users["bob"].ID); consent != domain.DatasetConsentOrg {
		t.Fatalf("stored = %s", consent)
	}
	events := listAuditForTest(t, f.url, f.super, "?action="+AuditDatasetConsent)
	if len(events) != 1 || events[0].Detail["from"] != "none" || events[0].Detail["to"] != "org" {
		t.Fatalf("events = %+v", events)
	}
}

func TestDatasetRoutesRefuseMachineTokens(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	f := newMachineFixtureWith(t, func(cfg *Config) { cfg.DatasetDir = dir })
	enrolled := f.enroll(t, "member", "01jdsmach0000000000000000a")
	// Act + Assert: every dataset route; the download is refused through its
	// link (a machine token cannot mint one).
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/v1/datasets"},
		{http.MethodGet, "/v1/datasets"},
		{http.MethodGet, "/v1/datasets/consent"},
		{http.MethodGet, "/v1/datasets/dsj_000000000000000000000001"},
		{http.MethodPost, "/v1/datasets/dsj_000000000000000000000001/download-link"},
	} {
		got := exchangeCall(t, route.method, f.ts.URL+route.path, enrolled.Token, []byte(`{"recipe":"decision-rationale"}`), map[string]string{"Content-Type": "application/json"})
		requireExchangeCode(t, got, http.StatusForbidden, machineTokenForbiddenCode)
	}
	// Write-scoped routes stop at the token scope or the handler.
	for _, route := range []struct{ method, path string }{
		{http.MethodPut, "/v1/datasets/consent"},
		{http.MethodPost, "/v1/datasets/dsj_000000000000000000000001/cancel"},
		{http.MethodDelete, "/v1/datasets/dsj_000000000000000000000001"},
	} {
		got := exchangeCall(t, route.method, f.ts.URL+route.path, enrolled.Token, []byte(`{"consent":"org"}`), map[string]string{"Content-Type": "application/json"})
		if got.status != http.StatusForbidden {
			t.Fatalf("%s %s = %d %s", route.method, route.path, got.status, got.body)
		}
	}
}

func TestOpenAPIDocumentsDatasetRoutes(t *testing.T) {
	ts, _, _ := newTestServer(t, nil)
	resp, payload := jsonRequest(t, http.MethodGet, ts.URL+"/openapi.json", nil, "")
	requireStatus(t, resp, payload, http.StatusOK)
	var spec struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(payload, &spec); err != nil {
		t.Fatal(err)
	}
	for path, methods := range map[string][]string{
		"/v1/datasets":                    {"get", "post"},
		"/v1/datasets/consent":            {"get", "put"},
		"/v1/datasets/{id}":               {"get", "delete"},
		"/v1/datasets/{id}/cancel":        {"post"},
		"/v1/datasets/{id}/download-link": {"post"},
		"/v1/datasets/{id}/download":      {"get"},
	} {
		for _, method := range methods {
			if _, ok := spec.Paths[path][method]; !ok {
				t.Errorf("openapi is missing %s %s", method, path)
			}
		}
	}
}

func createScopedToken(t *testing.T, store *MemoryStore, userID string, role domain.Role, scopes ...domain.TokenScope) string {
	t.Helper()
	raw, hash, display, err := auth.GenerateToken(testConfig().TokenPrefix, 32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateAPIToken(context.Background(), APITokenRecord{
		UserID: userID, Name: "scoped", Role: role, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC(), Scopes: scopes,
	}); err != nil {
		t.Fatal(err)
	}
	return raw
}

// succeededJob creates and runs a job of owner over the open project.
func (f datasetFixture) succeededJob(t *testing.T, owner string) domain.DatasetJob {
	t.Helper()
	f.decision(t, owner, "open", "Adopt "+owner+" cache layer", "project")
	created := f.createJob(t, f.tokens[owner], map[string]any{}, http.StatusAccepted)
	f.runJobs(t)
	if job := f.job(t, f.tokens[owner], created.ID); job.Status != domain.DatasetJobSucceeded {
		t.Fatalf("job = %+v", job)
	}
	return created
}

func TestDatasetReadScopeTokenCannotCreateJobsOrLinks(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	job := f.succeededJob(t, "alice")
	read := createScopedToken(t, f.store, f.users["alice"].ID, domain.RoleMember, domain.TokenScopeRead)
	write := createScopedToken(t, f.store, f.users["alice"].ID, domain.RoleMember, domain.TokenScopeWrite)
	id := job.ID
	// Act + Assert: create and download-link need write; reads stay read.
	for _, route := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPost, "/v1/datasets", withRecipe(map[string]any{}), http.StatusForbidden},
		{http.MethodPost, "/v1/datasets/" + id + "/download-link", nil, http.StatusForbidden},
		{http.MethodPost, "/v1/datasets/" + id + "/cancel", nil, http.StatusForbidden},
		{http.MethodDelete, "/v1/datasets/" + id, nil, http.StatusForbidden},
		{http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "own"}, http.StatusForbidden},
		{http.MethodGet, "/v1/datasets", nil, http.StatusOK},
		{http.MethodGet, "/v1/datasets/" + id, nil, http.StatusOK},
		{http.MethodGet, "/v1/datasets/consent", nil, http.StatusOK},
	} {
		body := f.do(t, route.method, route.path, route.body, read, route.want)
		if route.want == http.StatusForbidden {
			requireErrorCode(t, body, "insufficient_scope")
		}
	}
	// The download itself needs no token: a link minted with write works
	// with the read token's header too (same account).
	url := f.link(t, write, id)
	if status, _, _ := f.download(t, url, read); status != http.StatusOK {
		t.Fatalf("download with a read-scope header = %d", status)
	}
	f.createJob(t, write, map[string]any{}, http.StatusAccepted)
}

func TestDatasetLinkCaps(t *testing.T) {
	t.Run("one live link per job", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "alice")
		first := f.link(t, f.tokens["alice"], job.ID)
		second := f.link(t, f.tokens["alice"], job.ID)
		if status, _, _ := f.download(t, first, ""); status != http.StatusNotFound {
			t.Fatalf("older link = %d", status)
		}
		if status, _, _ := f.download(t, second, ""); status != http.StatusOK {
			t.Fatalf("newer link = %d", status)
		}
	})
	t.Run("per account cap", func(t *testing.T) {
		links := newDownloadLinks(time.Now)
		alice := auth.Principal{User: domain.User{ID: "user_alice"}}
		bob := auth.Principal{User: domain.User{ID: "user_bob"}}
		for i := range datasetUserLinkMax {
			if _, _, err := links.issue(alice, nil, fmt.Sprintf("dsj_%024x", i+1)); err != nil {
				t.Fatalf("link %d: %v", i, err)
			}
		}
		if _, _, err := links.issue(alice, nil, "dsj_0000000000000000000000ff"); !errors.Is(err, errTooManyDatasetLinks) {
			t.Fatalf("sixth link: %v", err)
		}
		// Re-minting for a job that already has a link replaces it.
		if _, _, err := links.issue(alice, nil, fmt.Sprintf("dsj_%024x", 1)); err != nil {
			t.Fatalf("re-mint: %v", err)
		}
		// Another account is not affected.
		if _, _, err := links.issue(bob, nil, "dsj_0000000000000000000000ff"); err != nil {
			t.Fatalf("bob: %v", err)
		}
	})
	t.Run("per account cap over HTTP", func(t *testing.T) {
		f := newDatasetFixture(t)
		f.decision(t, "alice", "open", "Adopt alpha cache layer", "project")
		for range datasetUserLinkMax + 1 {
			f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
			f.runJobs(t)
		}
		var list struct {
			Items []domain.DatasetJob `json:"items"`
		}
		if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets", nil, f.tokens["alice"], http.StatusOK), &list); err != nil {
			t.Fatal(err)
		}
		for _, job := range list.Items[:datasetUserLinkMax] {
			f.link(t, f.tokens["alice"], job.ID)
		}
		last := list.Items[datasetUserLinkMax].ID
		requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets/"+last+"/download-link", nil, f.tokens["alice"], http.StatusTooManyRequests), "rate_limited")
		bobs := f.succeededJob(t, "bob")
		f.link(t, f.tokens["bob"], bobs.ID)
	})
}

func TestDatasetDownloadHeadAndRange(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	job := f.succeededJob(t, "alice")
	url := f.link(t, f.tokens["alice"], job.ID)
	// Act: HEAD first.
	req, err := http.NewRequest(http.MethodHead, f.url+url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	// Assert: 405 with Allow: GET, no audit row, the link still works.
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet {
		t.Fatalf("HEAD = %d, Allow %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	if events := listAuditForTest(t, f.url, f.super, "?action="+AuditDatasetDownload); len(events) != 0 {
		t.Fatalf("HEAD wrote %d download rows", len(events))
	}
	if status, _, _ := f.download(t, url, ""); status != http.StatusOK {
		t.Fatalf("GET after HEAD = %d", status)
	}
	// A Range header is ignored: the full archive, 200, and the link is spent.
	full := f.downloadOK(t, f.tokens["alice"], job.ID)
	ranged := f.link(t, f.tokens["alice"], job.ID)
	req, err = http.NewRequest(http.MethodGet, f.url+ranged, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(body) != len(full) || resp.Header.Get("Accept-Ranges") != "none" {
		t.Fatalf("ranged GET = %d, %d bytes (full %d), Accept-Ranges %q, %v", resp.StatusCode, len(body), len(full), resp.Header.Get("Accept-Ranges"), err)
	}
	if status, _, _ := f.download(t, ranged, ""); status != http.StatusNotFound {
		t.Fatalf("ranged link reused = %d", status)
	}
}

// expireDatasetJob moves a job past its retention without the sweep.
func expireDatasetJob(t *testing.T, store *MemoryStore, id string) {
	t.Helper()
	store.mu.Lock()
	defer store.mu.Unlock()
	job, ok := store.datasetState().jobs[id]
	if !ok {
		t.Fatalf("no job %s", id)
	}
	job.ExpiresAt = time.Now().UTC().Add(-time.Minute)
	store.datasetState().jobs[id] = job
}

func TestDatasetDownloadRechecksAtRedeem(t *testing.T) {
	t.Run("job past retention", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "alice")
		url := f.link(t, f.tokens["alice"], job.ID)
		expireDatasetJob(t, f.store, job.ID)
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("download = %d", status)
		}
		f.do(t, http.MethodGet, "/v1/datasets/"+job.ID, nil, f.tokens["alice"], http.StatusNotFound)
		f.do(t, http.MethodPost, "/v1/datasets/"+job.ID+"/download-link", nil, f.tokens["alice"], http.StatusNotFound)
		var list struct {
			Items []domain.DatasetJob `json:"items"`
		}
		if err := json.Unmarshal(f.do(t, http.MethodGet, "/v1/datasets", nil, f.tokens["alice"], http.StatusOK), &list); err != nil || len(list.Items) != 0 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		// The owner may still delete it.
		f.do(t, http.MethodDelete, "/v1/datasets/"+job.ID, nil, f.tokens["alice"], http.StatusNoContent)
	})
	t.Run("datasets disabled", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "alice")
		url := f.link(t, f.tokens["alice"], job.ID)
		f.putSetting(t, f.super, domain.SettingDatasetsEnabled, false, http.StatusOK)
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("download while disabled = %d", status)
		}
		f.putSetting(t, f.super, domain.SettingDatasetsEnabled, true, http.StatusOK)
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("the refused link was not consumed: %d", status)
		}
	})
	t.Run("owner deleted", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "alice")
		url := f.link(t, f.tokens["alice"], job.ID)
		if _, err := f.store.DeleteUser(context.Background(), f.users["alice"].ID, 0); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("download = %d", status)
		}
	})
	t.Run("owner demoted", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "alice")
		url := f.link(t, f.tokens["alice"], job.ID)
		alice := f.users["alice"]
		alice.Role = domain.RoleViewer
		if _, _, err := f.store.UpdateUser(context.Background(), alice.User, alice.Revision); err != nil {
			t.Fatal(err)
		}
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("download = %d", status)
		}
	})
	t.Run("owner lost a project of the job", func(t *testing.T) {
		f := newDatasetFixture(t)
		job := f.succeededJob(t, "bob")
		if !slices.Contains(job.Projects, "secret") {
			t.Fatalf("projects = %v", job.Projects)
		}
		url := f.link(t, f.tokens["bob"], job.ID)
		f.do(t, http.MethodDelete, "/v1/projects/secret/members/bob", nil, f.admin, http.StatusNoContent)
		if status, _, _ := f.download(t, url, ""); status != http.StatusNotFound {
			t.Fatalf("download = %d", status)
		}
		f.do(t, http.MethodPost, "/v1/datasets/"+job.ID+"/download-link", nil, f.tokens["bob"], http.StatusNotFound)
	})
}

func TestDatasetsDisabledKeepsOwnerRoutes(t *testing.T) {
	// Arrange: a finished and a queued job, then the setting goes off.
	f := newDatasetFixture(t)
	done := f.succeededJob(t, "alice")
	queued := f.createJob(t, f.tokens["alice"], map[string]any{}, http.StatusAccepted)
	f.putSetting(t, f.super, domain.SettingDatasetsEnabled, false, http.StatusOK)
	// Act + Assert: create and download-link are refused ...
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets", withRecipe(map[string]any{}), f.tokens["alice"], http.StatusForbidden), datasetsDisabledCode)
	requireErrorCode(t, f.do(t, http.MethodPost, "/v1/datasets/"+done.ID+"/download-link", nil, f.tokens["alice"], http.StatusForbidden), datasetsDisabledCode)
	// ... the owner can still look, cancel, delete and withdraw consent.
	f.do(t, http.MethodGet, "/v1/datasets", nil, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/datasets?all=true", nil, f.super, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/datasets/"+done.ID, nil, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodPost, "/v1/datasets/"+queued.ID+"/cancel", nil, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodDelete, "/v1/datasets/"+done.ID, nil, f.tokens["alice"], http.StatusNoContent)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "org"}, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodPut, "/v1/datasets/consent", map[string]any{"consent": "none"}, f.tokens["alice"], http.StatusOK)
	f.do(t, http.MethodGet, "/v1/datasets/consent", nil, f.tokens["alice"], http.StatusOK)
}

func TestDatasetDeletedUserLeavesNoJobsOrFiles(t *testing.T) {
	// Arrange: alice has a finished job with files; the dataset directory
	// also holds a directory that is not a job.
	f := newDatasetFixture(t)
	job := f.succeededJob(t, "alice")
	kept := f.succeededJob(t, "bob")
	foreign := filepath.Join(f.dir, "not-a-job")
	if err := os.MkdirAll(foreign, 0o755); err != nil {
		t.Fatal(err)
	}
	// Act: the account goes; the sweep runs.
	if _, err := f.store.DeleteUser(context.Background(), f.users["alice"].ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetDatasetJob(context.Background(), job.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("row of a deleted user: %v", err)
	}
	f.api.DatasetJobs().Sweep(context.Background())
	// Assert
	if _, err := os.Stat(filepath.Join(f.dir, job.ID)); !os.IsNotExist(err) {
		t.Fatalf("files of a deleted user remain: %v", err)
	}
	for _, path := range []string{filepath.Join(f.dir, kept.ID, "manifest.json"), foreign} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed: %v", path, err)
		}
	}
}

func TestDatasetListAllIsAudited(t *testing.T) {
	f := newDatasetFixture(t)
	f.succeededJob(t, "alice")
	f.do(t, http.MethodGet, "/v1/datasets", nil, f.super, http.StatusOK)
	f.do(t, http.MethodGet, "/v1/datasets?all=true", nil, f.super, http.StatusOK)
	events := listAuditForTest(t, f.url, f.super, "?action="+AuditDatasetListAll)
	if len(events) != 1 || events[0].Actor != "sam" || events[0].Detail["count"] != float64(1) {
		t.Fatalf("events = %+v", events)
	}
}

func TestDatasetQueueLimitHoldsUnderParallelCreates(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	raw, err := json.Marshal(withRecipe(map[string]any{}))
	if err != nil {
		t.Fatal(err)
	}
	// Act: 20 parallel creates of one user.
	statuses := make([]int, 20)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			statuses[i] = exchangeCall(t, http.MethodPost, f.url+"/v1/datasets", f.tokens["bob"], raw,
				map[string]string{"Content-Type": "application/json"}).status
		}(i)
	}
	wg.Wait()
	// Assert
	accepted := 0
	for _, status := range statuses {
		switch status {
		case http.StatusAccepted:
			accepted++
		case http.StatusTooManyRequests:
		default:
			t.Fatalf("status %d", status)
		}
	}
	if accepted != datasetUserOpenJobs {
		t.Fatalf("accepted = %d, want %d", accepted, datasetUserOpenJobs)
	}
}

func TestDatasetLinkIsRedeemedOnceUnderParallelGets(t *testing.T) {
	// Arrange
	f := newDatasetFixture(t)
	job := f.succeededJob(t, "alice")
	url := f.link(t, f.tokens["alice"], job.ID)
	// Act: 8 parallel GETs of one link.
	statuses := make([]int, 8)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			resp, err := http.Get(f.url + url)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			statuses[i] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	// Assert: exactly one succeeded, one audit row.
	ok := 0
	for _, status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusNotFound:
		default:
			t.Fatalf("status %d", status)
		}
	}
	if ok != 1 {
		t.Fatalf("successful downloads = %d of %v", ok, statuses)
	}
	if events := listAuditForTest(t, f.url, f.super, "?action="+AuditDatasetDownload); len(events) != 1 {
		t.Fatalf("download rows = %d", len(events))
	}
}
