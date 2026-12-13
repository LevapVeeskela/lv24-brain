package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Migration 0020 (dataset jobs, user dataset consent) and its store
// functions (S6 §7, §8). Synthetic ids and text only.

func TestMigration20UpgradeSchema19KeepsUsers(t *testing.T) {
	// Arrange: a schema-19 database with a user.
	store := newEmptyTestStore(t)
	ctx := testContext(t)
	migrateThrough(t, store, 19)
	created, _, err := store.CreateUser(ctx, domain.User{Login: "upgrade-user@example.test", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatalf("create schema-19 user: %v", err)
	}
	// Act
	result, err := store.Migrate(ctx)
	// Assert
	if err != nil || !slices.Equal(result.Applied, []int{20, 21, 22, 23}) || result.Version != SchemaVersion || SchemaVersion != 23 {
		t.Fatalf("migration result = %+v, %v; want 20 applied", result, err)
	}
	user, err := store.GetUser(ctx, created.ID)
	if err != nil || user.Login != "upgrade-user@example.test" {
		t.Fatalf("user after upgrade = %+v, %v", user, err)
	}
	if consent, err := store.GetDatasetConsent(ctx, created.ID); err != nil || consent != domain.DatasetConsentNone {
		t.Fatalf("consent = %q, %v; want none", consent, err)
	}
	for name, statement := range map[string]string{
		"consent value": `UPDATE users SET dataset_consent = 'everyone' WHERE id = '` + created.ID + `'`,
		"job scope": `INSERT INTO dataset_jobs (id, user_id, scope, status, recipe, request, created_at, expires_at)
			VALUES ('dsj_a', '` + created.ID + `', 'team', 'queued', 'r', '{}', now(), now())`,
		"job status": `INSERT INTO dataset_jobs (id, user_id, scope, status, recipe, request, created_at, expires_at)
			VALUES ('dsj_b', '` + created.ID + `', 'me', 'paused', 'r', '{}', now(), now())`,
		"job of an unknown user": `INSERT INTO dataset_jobs (id, user_id, scope, status, recipe, request, created_at, expires_at)
			VALUES ('dsj_c', 'user_missing', 'me', 'queued', 'r', '{}', now(), now())`,
	} {
		if _, err := store.pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	var indexes int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema()
		AND indexname IN ('dataset_jobs_user_idx', 'dataset_jobs_status_idx', 'dataset_jobs_expires_idx')`).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("indexes = %d, %v", indexes, err)
	}
	again, err := store.Migrate(ctx)
	if err != nil || len(again.Applied) != 0 {
		t.Fatalf("second Migrate = %+v, %v", again, err)
	}
	assertDatasetEnumChecks(t, store)
}

// assertDatasetEnumChecks compares the values of the dataset CHECKs with the
// domain lists, so neither side drifts.
func assertDatasetEnumChecks(t *testing.T, store *Store) {
	t.Helper()
	ctx := testContext(t)
	want := map[string][]string{
		"users_dataset_consent_check": stringsOf(domain.DatasetConsents()),
		"dataset_jobs_scope_check":    stringsOf(domain.DatasetJobScopes()),
		"dataset_jobs_status_check":   stringsOf(domain.DatasetJobStatuses()),
	}
	quoted := regexp.MustCompile(`'([^']*)'`)
	for name, values := range want {
		var definition string
		if err := store.pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1`, name).Scan(&definition); err != nil {
			t.Errorf("constraint %s: %v", name, err)
			continue
		}
		var got []string
		for _, match := range quoted.FindAllStringSubmatch(definition, -1) {
			got = append(got, match[1])
		}
		slices.Sort(got)
		expected := slices.Clone(values)
		slices.Sort(expected)
		if !slices.Equal(got, expected) {
			t.Errorf("constraint %s values = %v, domain = %v", name, got, expected)
		}
	}
}

func TestDatasetConsentStore(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	user, _, err := store.CreateUser(ctx, domain.User{Login: "consent-user@example.test", Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	// Act + Assert
	if err := store.SetDatasetConsent(ctx, user.ID, domain.DatasetConsentOrg); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetDatasetConsent(ctx, user.ID); got != domain.DatasetConsentOrg {
		t.Fatalf("consent = %q", got)
	}
	all, err := store.ListDatasetConsents(ctx)
	if err != nil || all[user.ID] != domain.DatasetConsentOrg {
		t.Fatalf("list = %v, %v", all, err)
	}
	if err := store.SetDatasetConsent(ctx, user.ID, "everyone"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("invalid consent: %v", err)
	}
	if err := store.SetDatasetConsent(ctx, "user_missing", domain.DatasetConsentOwn); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	if _, err := store.GetDatasetConsent(ctx, "user_missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing user: %v", err)
	}
}

func TestDatasetJobStore(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	base := time.Date(2026, 3, 4, 5, 0, 0, 0, time.UTC)
	userA := createDatasetTestUser(t, store, "dataset-a@example.test")
	userB := createDatasetTestUser(t, store, "dataset-b@example.test")
	newJob := func(id, user string, offset time.Duration) domain.DatasetJob {
		return domain.DatasetJob{
			ID: id, UserID: user, Scope: domain.DatasetJobScopeMe, Projects: []string{"p1", "p2"},
			Request: domain.DatasetJobRequest{Recipe: "decision-rationale", Format: "chat", Seed: 7, ValidationPercent: 10, Strict: true},
			Status:  domain.DatasetJobQueued, CreatedAt: base.Add(offset), ExpiresAt: base.Add(offset + 24*time.Hour),
		}
	}
	first, err := store.CreateDatasetJob(ctx, newJob("dsj_000000000000000000000001", userA, 0), domain.DatasetQueueLimits{})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := store.CreateDatasetJob(ctx, newJob("dsj_000000000000000000000002", userB, time.Minute), domain.DatasetQueueLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDatasetJob(ctx, newJob("dsj_000000000000000000000001", userA, 0), domain.DatasetQueueLimits{}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate id: %v", err)
	}
	if !slices.Equal(first.Projects, []string{"p1", "p2"}) || first.Request.Seed != 7 || !first.Request.Strict {
		t.Fatalf("created = %+v", first)
	}

	// Act + Assert: the queue is oldest first.
	next, err := store.NextQueuedDatasetJob(ctx)
	if err != nil || next.ID != first.ID {
		t.Fatalf("next = %+v, %v", next, err)
	}
	started := base.Add(2 * time.Minute)
	running, err := store.UpdateDatasetJob(ctx, first.ID, domain.DatasetJobUpdate{
		From: []domain.DatasetJobStatus{domain.DatasetJobQueued}, Status: domain.DatasetJobRunning, StartedAt: &started,
	})
	if err != nil || running.Status != domain.DatasetJobRunning || running.StartedAt == nil || !running.StartedAt.Equal(started) {
		t.Fatalf("claim = %+v, %v", running, err)
	}
	// A second claim loses the compare-and-set.
	if _, err := store.UpdateDatasetJob(ctx, first.ID, domain.DatasetJobUpdate{
		From: []domain.DatasetJobStatus{domain.DatasetJobQueued}, Status: domain.DatasetJobRunning,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second claim: %v", err)
	}
	finished := base.Add(3 * time.Minute)
	manifest := json.RawMessage(`{"counts":{"examples":3}}`)
	done, err := store.UpdateDatasetJob(ctx, first.ID, domain.DatasetJobUpdate{
		From: []domain.DatasetJobStatus{domain.DatasetJobRunning}, Status: domain.DatasetJobSucceeded, FinishedAt: &finished,
		Result: &domain.DatasetJobResult{Examples: 3, Train: 3, Bytes: 120, Manifest: manifest},
	})
	if err != nil || done.Result == nil || done.Result.Examples != 3 || done.StartedAt == nil || !done.FinishedAt.Equal(finished) {
		t.Fatalf("finish = %+v, %v", done, err)
	}
	if _, err := store.UpdateDatasetJob(ctx, "dsj_missing", domain.DatasetJobUpdate{Status: domain.DatasetJobFailed}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if _, err := store.UpdateDatasetJob(ctx, first.ID, domain.DatasetJobUpdate{Status: "paused"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("update invalid: %v", err)
	}

	// Listings: by user, by status, expired.
	mine, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{UserID: userA})
	if err != nil || len(mine) != 1 || mine[0].ID != first.ID {
		t.Fatalf("user A jobs = %+v, %v", mine, err)
	}
	queued, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{Statuses: []domain.DatasetJobStatus{domain.DatasetJobQueued}})
	if err != nil || len(queued) != 1 || queued[0].UserID != userB {
		t.Fatalf("queued = %+v, %v", queued, err)
	}
	expired, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{ExpiredBefore: base.Add(24*time.Hour + 30*time.Second)})
	if err != nil || len(expired) != 1 || expired[0].ID != first.ID {
		t.Fatalf("expired = %+v, %v", expired, err)
	}
	all, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{Limit: 1, Offset: 1})
	if err != nil || len(all) != 1 {
		t.Fatalf("paged = %+v, %v", all, err)
	}

	// Delete.
	if err := store.DeleteDatasetJob(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetDatasetJob(ctx, first.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get deleted: %v", err)
	}
	if err := store.DeleteDatasetJob(ctx, first.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func createDatasetTestUser(t *testing.T, store *Store, login string) string {
	t.Helper()
	user, _, err := store.CreateUser(testContext(t), domain.User{Login: login, Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatalf("create user %s: %v", login, err)
	}
	return user.ID
}

func newQueuedDatasetJob(id, userID string, created time.Time) domain.DatasetJob {
	return domain.DatasetJob{ID: id, UserID: userID, Scope: domain.DatasetJobScopeMe, Projects: []string{},
		Request: domain.DatasetJobRequest{Recipe: "decision-rationale"}, Status: domain.DatasetJobQueued,
		CreatedAt: created, ExpiresAt: created.Add(24 * time.Hour)}
}

func TestDatasetJobsFollowTheirUser(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	owner := createDatasetTestUser(t, store, "dataset-owner@example.test")
	other := createDatasetTestUser(t, store, "dataset-other@example.test")
	now := time.Date(2026, 3, 4, 5, 0, 0, 0, time.UTC)
	for i, userID := range []string{owner, owner, other} {
		id := fmt.Sprintf("dsj_%024x", i+1)
		if _, err := store.CreateDatasetJob(ctx, newQueuedDatasetJob(id, userID, now), domain.DatasetQueueLimits{}); err != nil {
			t.Fatal(err)
		}
	}
	// Act: deleting an account cascades to its jobs.
	if _, err := store.DeleteUser(ctx, owner, 0); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	// Assert
	left, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{})
	if err != nil || len(left) != 1 || left[0].UserID != other {
		t.Fatalf("jobs after the delete = %+v, %v", left, err)
	}
	if _, err := store.CreateDatasetJob(ctx, newQueuedDatasetJob("dsj_0000000000000000000000ff", owner, now),
		domain.DatasetQueueLimits{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("job of a deleted user: %v", err)
	}
}

func TestDatasetJobQueueLimitsAreAtomic(t *testing.T) {
	// Arrange
	store := newTestStore(t)
	ctx := testContext(t)
	userID := createDatasetTestUser(t, store, "dataset-racer@example.test")
	other := createDatasetTestUser(t, store, "dataset-bystander@example.test")
	now := time.Date(2026, 3, 4, 5, 0, 0, 0, time.UTC)
	limits := domain.DatasetQueueLimits{PerUser: 3, PerServer: 4}
	// Act: 20 parallel creates of one user.
	var wg sync.WaitGroup
	results := make([]error, 20)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = store.CreateDatasetJob(ctx, newQueuedDatasetJob(fmt.Sprintf("dsj_%024x", i+1), userID, now), limits)
		}(i)
	}
	wg.Wait()
	// Assert: exactly three got in, the rest were refused as full.
	created := 0
	for _, err := range results {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, domain.ErrDatasetQueueFull):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	open, err := store.ListDatasetJobs(ctx, domain.DatasetJobFilter{UserID: userID})
	if created != 3 || err != nil || len(open) != 3 {
		t.Fatalf("created = %d, stored = %d (%v); want 3", created, len(open), err)
	}
	// The server limit counts every user's open jobs; finished jobs do not
	// count.
	if _, err := store.CreateDatasetJob(ctx, newQueuedDatasetJob("dsj_0000000000000000000000a1", other, now), limits); err != nil {
		t.Fatalf("fourth open job of the server: %v", err)
	}
	if _, err := store.CreateDatasetJob(ctx, newQueuedDatasetJob("dsj_0000000000000000000000a2", other, now), limits); !errors.Is(err, domain.ErrDatasetQueueFull) {
		t.Fatalf("fifth open job of the server: %v", err)
	}
	finished := now.Add(time.Minute)
	if _, err := store.UpdateDatasetJob(ctx, open[0].ID, domain.DatasetJobUpdate{Status: domain.DatasetJobCancelled, FinishedAt: &finished}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateDatasetJob(ctx, newQueuedDatasetJob("dsj_0000000000000000000000a3", other, now), limits); err != nil {
		t.Fatalf("a finished job still counts: %v", err)
	}
}
