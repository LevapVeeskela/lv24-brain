package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Dataset jobs on a server (spec S6 §7, §8). A job is one dataset build the
// server runs for a user; the types here are what the store keeps and the API
// shows. The build itself is internal/app/dataset; the queue is
// internal/app/datasetjobs.

// DatasetConsent is a user's consent to dataset use of their data (S6 §7):
// none (the default), own (the user may build datasets from their own data)
// or org (a superadmin may also include the user's data in organisation
// datasets).
type DatasetConsent string

const (
	DatasetConsentNone DatasetConsent = "none"
	DatasetConsentOwn  DatasetConsent = "own"
	DatasetConsentOrg  DatasetConsent = "org"
)

// DatasetConsents returns every consent value; the users.dataset_consent
// CHECK constraint holds the same list (a test compares them).
func DatasetConsents() []DatasetConsent {
	return []DatasetConsent{DatasetConsentNone, DatasetConsentOwn, DatasetConsentOrg}
}

// Valid reports whether c is a known consent value.
func (c DatasetConsent) Valid() bool { return slices.Contains(DatasetConsents(), c) }

// AllowsOwn reports whether the user may build datasets from their own data.
func (c DatasetConsent) AllowsOwn() bool { return c == DatasetConsentOwn || c == DatasetConsentOrg }

// DatasetJobScope is whose data a job reads: the requester's own (me) or the
// organisation's (org, superadmin only).
type DatasetJobScope string

const (
	DatasetJobScopeMe  DatasetJobScope = "me"
	DatasetJobScopeOrg DatasetJobScope = "org"
)

// DatasetJobScopes returns every scope; the dataset_jobs CHECK holds the same
// list.
func DatasetJobScopes() []DatasetJobScope {
	return []DatasetJobScope{DatasetJobScopeMe, DatasetJobScopeOrg}
}

// Valid reports whether s is a known scope.
func (s DatasetJobScope) Valid() bool { return slices.Contains(DatasetJobScopes(), s) }

// DatasetJobStatus is the state of a job. queued -> running -> succeeded or
// failed; queued and running jobs can be cancelled. A job never stays running
// across a server restart: the queue marks it failed (interrupted) at start.
type DatasetJobStatus string

const (
	DatasetJobQueued    DatasetJobStatus = "queued"
	DatasetJobRunning   DatasetJobStatus = "running"
	DatasetJobSucceeded DatasetJobStatus = "succeeded"
	DatasetJobFailed    DatasetJobStatus = "failed"
	DatasetJobCancelled DatasetJobStatus = "cancelled"
)

// DatasetJobStatuses returns every status; the dataset_jobs CHECK holds the
// same list.
func DatasetJobStatuses() []DatasetJobStatus {
	return []DatasetJobStatus{DatasetJobQueued, DatasetJobRunning, DatasetJobSucceeded, DatasetJobFailed, DatasetJobCancelled}
}

// Valid reports whether s is a known status.
func (s DatasetJobStatus) Valid() bool { return slices.Contains(DatasetJobStatuses(), s) }

// Terminal reports whether a job in status s is finished.
func (s DatasetJobStatus) Terminal() bool {
	return s == DatasetJobSucceeded || s == DatasetJobFailed || s == DatasetJobCancelled
}

// Dataset job error codes, stored in DatasetJob.ErrorCode. They name the
// failure without record text.
const (
	DatasetJobErrInterrupted   = "interrupted"
	DatasetJobErrTimeout       = "timeout"
	DatasetJobErrTooLarge      = "too_large"
	DatasetJobErrConsent       = "consent"
	DatasetJobErrAudit         = "audit_unavailable"
	DatasetJobErrRequesterGone = "requester_gone"
	DatasetJobErrInvalid       = "invalid"
	DatasetJobErrForbidden     = "forbidden"
	DatasetJobErrDisabled      = "disabled"
	DatasetJobErrInternal      = "internal"
)

// DatasetJobRequest is what the requester asked for. It is stored with the
// job and re-validated when the job runs.
type DatasetJobRequest struct {
	Recipe            string        `json:"recipe"`
	Format            DatasetFormat `json:"format,omitempty"`
	Filter            DatasetFilter `json:"filter"`
	Seed              int64         `json:"seed"`
	ValidationPercent int           `json:"validationPercent"`
	// Strict is always true for an org job (S6 §6: strict is the server
	// default; other users' private records are always scrubbed strictly).
	Strict       bool `json:"strict"`
	KeepRejected bool `json:"keepRejected,omitempty"`
	DryRun       bool `json:"dryRun,omitempty"`
}

// DatasetJobResult is the outcome of a finished build: counts only, never
// record text.
type DatasetJobResult struct {
	Examples   int   `json:"examples"`
	Train      int   `json:"train"`
	Validation int   `json:"validation"`
	Rejected   int   `json:"rejected"`
	Bytes      int64 `json:"bytes"`
	// Manifest is the dataset manifest as written (counts, files, consent
	// basis by user id, scrub summary).
	Manifest json.RawMessage `json:"manifest,omitempty"`
}

// DatasetJob is one dataset job.
type DatasetJob struct {
	ID     string          `json:"id"`
	UserID string          `json:"userId"`
	Scope  DatasetJobScope `json:"scope"`
	// Projects are the projects the requester could read when the job was
	// created (the project ACL and a token's project allow-list); the job
	// reads no other.
	Projects []string          `json:"projects"`
	Request  DatasetJobRequest `json:"request"`
	// Reason is the X-Access-Reason given at creation (org jobs).
	Reason       string            `json:"reason,omitempty"`
	Status       DatasetJobStatus  `json:"status"`
	ErrorCode    string            `json:"errorCode,omitempty"`
	ErrorMessage string            `json:"errorMessage,omitempty"`
	Result       *DatasetJobResult `json:"result,omitempty"`
	CreatedAt    time.Time         `json:"createdAt"`
	StartedAt    *time.Time        `json:"startedAt,omitempty"`
	FinishedAt   *time.Time        `json:"finishedAt,omitempty"`
	ExpiresAt    time.Time         `json:"expiresAt"`
}

// Validate checks a job before it is stored.
func (j DatasetJob) Validate() error {
	switch {
	case strings.TrimSpace(j.ID) == "":
		return NewValidationError("datasetJob.id", "is required")
	case strings.TrimSpace(j.UserID) == "":
		return NewValidationError("datasetJob.userId", "is required")
	case !j.Scope.Valid():
		return NewValidationError("datasetJob.scope", fmt.Sprintf("must be one of %s", joinScopes()))
	case !j.Status.Valid():
		return NewValidationError("datasetJob.status", "is unknown")
	case strings.TrimSpace(j.Request.Recipe) == "":
		return NewValidationError("datasetJob.recipe", "is required")
	case j.CreatedAt.IsZero() || j.ExpiresAt.IsZero():
		return NewValidationError("datasetJob.createdAt", "and expiresAt are required")
	}
	return nil
}

func joinScopes() string {
	values := make([]string, 0, 2)
	for _, s := range DatasetJobScopes() {
		values = append(values, string(s))
	}
	return strings.Join(values, ", ")
}

// DatasetJobFilter narrows a job listing. Empty fields keep every value.
type DatasetJobFilter struct {
	UserID   string
	Statuses []DatasetJobStatus
	// ExpiredBefore keeps jobs whose ExpiresAt is before it (retention).
	ExpiredBefore time.Time
	// LiveAt keeps jobs whose ExpiresAt is after it (DatasetJob.Expired is
	// false): the listings hide jobs past retention before the sweep.
	LiveAt time.Time
	Limit  int
	Offset int
}

// DatasetJobUpdate changes a job in one compare-and-set step: From lists the
// statuses the job may be in (empty: any), the rest is written.
type DatasetJobUpdate struct {
	From         []DatasetJobStatus
	Status       DatasetJobStatus
	ErrorCode    string
	ErrorMessage string
	Result       *DatasetJobResult
	StartedAt    *time.Time
	FinishedAt   *time.Time
}

// Expired reports whether the job is past its retention at now: it is
// treated as gone (not shown, no download) even before the sweep removes it.
func (j DatasetJob) Expired(now time.Time) bool { return !now.Before(j.ExpiresAt) }

// DatasetQueueLimits bounds the open (queued or running) jobs when a job is
// created; the count and the insert are one atomic step. Zero means no bound.
type DatasetQueueLimits struct {
	PerUser   int
	PerServer int
}

// ErrDatasetQueueFull is returned when a new job would exceed
// DatasetQueueLimits.
var ErrDatasetQueueFull = errors.New("dataset job queue full")
