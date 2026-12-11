package httpclient

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The dataset job client against a real in-memory server whose job runner
// runs in the background. Synthetic data only.

func newDatasetServer(t *testing.T) (member, other *Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	store := httpapi.NewMemoryStore()
	api, err := httpapi.New(httpapi.Config{
		Secret: []byte(strings.Repeat("d", 32)), AccessTTL: 5 * time.Minute, RefreshTTL: time.Hour, TokenPrefix: "brain_",
		MaxBodyBytes: 1 << 20, PasswordParams: storeTestArgon, Now: time.Now, DatasetDir: t.TempDir(),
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
	clientFor := func(login string, role domain.Role) *Client {
		user, _, err := store.CreateUser(ctx, domain.User{Login: login, Role: role, AuthSource: "local"}, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, hash, display, err := auth.GenerateToken("brain_", 32)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.CreateAPIToken(ctx, httpapi.APITokenRecord{
			UserID: user.ID, Name: "dataset", Role: role, Prefix: display, TokenHash: hash, CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		client, err := New(Config{BaseURL: server.URL, Token: raw, Timeout: 10 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	super := clientFor("dataset-super", domain.RoleSuperadmin)
	if err := super.do(ctx, http.MethodPut, "/v1/settings/"+domain.SettingDatasetsEnabled, nil, map[string]any{"value": true}, &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if err := super.do(ctx, http.MethodPost, "/v1/projects", nil, map[string]any{"id": "alpha", "name": "alpha"}, &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	member, other = clientFor("dataset-member", domain.RoleMember), clientFor("dataset-other", domain.RoleMember)
	if err := member.do(ctx, http.MethodPost, "/v1/projects/alpha/decisions", nil, map[string]any{
		"title": "Adopt bravo queue design", "status": "accepted", "context": "The context of the bravo queue design choice.",
	}, &map[string]any{}); err != nil {
		t.Fatal(err)
	}
	return member, other
}

func waitDatasetJob(t *testing.T, client *Client, id string) domain.DatasetJob {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		job, err := client.GetDatasetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status.Terminal() {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job still %s", job.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDatasetJobClientLifecycle(t *testing.T) {
	// Arrange
	member, other := newDatasetServer(t)
	ctx := context.Background()
	zero := 0
	// Act
	created, err := member.CreateDatasetJob(ctx, DatasetJobCreate{
		Recipe: "decision-rationale", ValidationPercent: &zero, Filter: domain.DatasetFilter{IncludeUnreviewed: true},
	})
	if err != nil || created.Status != domain.DatasetJobQueued {
		t.Fatalf("create = %+v, %v", created, err)
	}
	job := waitDatasetJob(t, member, created.ID)
	link, err := member.CreateDatasetLink(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	written, err := member.DownloadDataset(ctx, link, &archive)
	// Assert
	if err != nil || job.Status != domain.DatasetJobSucceeded || written != int64(archive.Len()) {
		t.Fatalf("download = %d, %v; job %+v", written, err, job)
	}
	reader, err := zip.NewReader(bytes.NewReader(archive.Bytes()), int64(archive.Len()))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range reader.File {
		found = found || file.Name == "manifest.json"
	}
	if !found {
		t.Fatal("archive lacks manifest.json")
	}
	// A second use of the link is not found, and the error hides the link.
	_, err = member.DownloadDataset(ctx, link, &bytes.Buffer{})
	if !errors.Is(err, domain.ErrNotFound) || strings.Contains(err.Error(), link.Link) {
		t.Fatalf("replay = %v", err)
	}
	// Another account sees nothing of the job.
	if _, err := other.GetDatasetJob(ctx, job.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other get = %v", err)
	}
	jobs, err := member.ListDatasetJobs(ctx, false, 0)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("list = %+v, %v", jobs, err)
	}
	if _, err := member.ListDatasetJobs(ctx, true, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("list all as member = %v", err)
	}
	if err := member.DeleteDatasetJob(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := member.GetDatasetJob(ctx, job.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get deleted = %v", err)
	}
}

func TestDatasetClientReasonConsentAndRefusals(t *testing.T) {
	member, _ := newDatasetServer(t)
	ctx := context.Background()
	// A member's org job is refused, with or without a reason header.
	for _, reason := range []string{"", "synthetic review"} {
		_, err := member.CreateDatasetJob(ctx, DatasetJobCreate{Scope: domain.DatasetJobScopeOrg, Recipe: "decision-rationale", Reason: reason})
		if !errors.Is(err, ErrForbidden) {
			t.Fatalf("org job with reason %q = %v", reason, err)
		}
	}
	if _, err := member.CreateDatasetJob(ctx, DatasetJobCreate{Recipe: "no-such-recipe"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad recipe = %v", err)
	}
	consent, err := member.GetDatasetConsent(ctx)
	if err != nil || consent.Consent != domain.DatasetConsentNone {
		t.Fatalf("consent = %+v, %v", consent, err)
	}
	if consent, err = member.SetDatasetConsent(ctx, domain.DatasetConsentOwn); err != nil || consent.Consent != domain.DatasetConsentOwn {
		t.Fatalf("set consent = %+v, %v", consent, err)
	}
	// Cancel a queued job before the runner reaches it, or see it finish.
	created, err := member.CreateDatasetJob(ctx, DatasetJobCreate{Recipe: "decision-rationale", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if cancelled, err := member.CancelDatasetJob(ctx, created.ID); err == nil {
		if cancelled.Status != domain.DatasetJobCancelled {
			t.Fatalf("cancelled = %+v", cancelled)
		}
	} else {
		var conflict *ConflictError
		if !errors.As(err, &conflict) {
			t.Fatalf("cancel = %v", err)
		}
	}
	for _, bad := range []string{"https://elsewhere.test/v1/datasets/x/download?link=dsl_x", "/v1/notes?link=x", "/v1/datasets/x/download"} {
		if _, err := member.DownloadDataset(ctx, DatasetLink{URL: bad}, &bytes.Buffer{}); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("link %q = %v", bad, err)
		}
	}
}
