package httpapi

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Dataset job routes (S6 §8). Every route refuses machine-bound tokens:
// datasets are a user action, never a hook's (S6 §9).
//
//	POST   /v1/datasets                       create a job (scope=me: datasets.own; scope=org: datasets.run)
//	GET    /v1/datasets                       the caller's jobs (all=true: every job, datasets.run)
//	GET    /v1/datasets/{id}                  status and manifest
//	POST   /v1/datasets/{id}/cancel           stop a queued or running job
//	DELETE /v1/datasets/{id}                  delete the job and its files
//	POST   /v1/datasets/{id}/download-link    mint a single-use link (job owner only)
//	GET    /v1/datasets/{id}/download?link=   the zip (the link is the credential)
//	GET    /v1/datasets/consent               the caller's dataset consent
//	PUT    /v1/datasets/consent               set it

// Audit actions of dataset jobs.
const (
	AuditDatasetCreate   = "dataset.create"
	AuditDatasetCancel   = "dataset.cancel"
	AuditDatasetDownload = "dataset.download"
	AuditDatasetDelete   = "dataset.delete"
	AuditDatasetConsent  = "dataset.consent"
	AuditDatasetListAll  = "dataset.list_all"
)

// Limits of the job queue.
const (
	// datasetUserOpenJobs bounds the queued and running jobs of one user,
	// datasetOpenJobs those of the server.
	datasetUserOpenJobs = 3
	datasetOpenJobs     = 50
	datasetsListMax     = 200
	tooManyJobsCode     = "too_many_jobs"
	datasetNotReadyCode = "dataset_not_ready"
)

var openJobStatuses = []domain.DatasetJobStatus{domain.DatasetJobQueued, domain.DatasetJobRunning}

// datasetsReachable answers 403 for a machine-bound token and 503 when the
// server has no dataset directory. It returns false after writing the
// response. The routes that let an owner look at, cancel or delete jobs and
// withdraw consent need only this, so they keep working while
// datasets.enabled is off.
func (a *API) datasetsReachable(w http.ResponseWriter, r *http.Request) bool {
	if MachineFromContext(r.Context()) != "" {
		writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode,
			"a machine-bound token cannot use dataset jobs; use a login session or an API token that is not bound to a machine")
		return false
	}
	if a.datasets.runner == nil {
		writeErrorCode(w, http.StatusServiceUnavailable, datasetsUnavailableCode,
			"dataset jobs need a server data directory (BRAIN_DATA_DIR)")
		return false
	}
	return true
}

// datasetsAvailable adds datasets.enabled to datasetsReachable: creating a
// job, minting a link and downloading are refused with 403
// datasets_disabled when the setting is off.
func (a *API) datasetsAvailable(w http.ResponseWriter, r *http.Request) bool {
	if !a.datasetsReachable(w, r) {
		return false
	}
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	if !values.Bool(domain.SettingDatasetsEnabled) {
		writeErrorCode(w, http.StatusForbidden, datasetsDisabledCode,
			"dataset jobs are disabled on this server (setting datasets.enabled)")
		return false
	}
	return true
}

// requireDatasetWriteScope refuses a token without the write scope: a job
// spends the server's CPU and disk and a download link is a new credential,
// so creating either needs write even though datasets.own is a read-scope
// capability (listing, reading a job and the consent stay read).
func requireDatasetWriteScope(w http.ResponseWriter, r *http.Request) bool {
	if grantFrom(r.Context()).allowsScope(domain.TokenScopeWrite) {
		return true
	}
	writeErrorCode(w, http.StatusForbidden, "insufficient_scope", "api token lacks the write scope")
	return false
}

// datasetCreateRequest is the body of POST /v1/datasets.
type datasetCreateRequest struct {
	Scope             domain.DatasetJobScope `json:"scope"`
	Recipe            string                 `json:"recipe"`
	Format            domain.DatasetFormat   `json:"format,omitempty"`
	Filter            domain.DatasetFilter   `json:"filter"`
	Seed              int64                  `json:"seed"`
	ValidationPercent *int                   `json:"validationPercent,omitempty"`
	// Strict defaults to true; an org job is always strict.
	Strict       *bool `json:"strict,omitempty"`
	KeepRejected bool  `json:"keepRejected,omitempty"`
	DryRun       bool  `json:"dryRun,omitempty"`
}

// defaultValidationPercent matches the CLI default.
const defaultValidationPercent = 10

func (a *API) createDatasetJob(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsAvailable(w, r) || !requireDatasetWriteScope(w, r) {
		return
	}
	principal, _ := principalFrom(r.Context())
	var body datasetCreateRequest
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if body.Scope == "" {
		body.Scope = domain.DatasetJobScopeMe
	}
	if !body.Scope.Valid() {
		a.writeError(w, r, domain.NewValidationError("scope", "must be me or org"))
		return
	}
	if !requireCapability(w, r, datasetScopeCapability(body.Scope), "an organisation dataset needs the superadmin role") {
		return
	}
	request, err := datasetRequest(body)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	reason := accessReason(r)
	if body.Scope == domain.DatasetJobScopeOrg && reason == "" {
		values, err := a.settingValues(r.Context())
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		if values.Bool(domain.SettingRequireReason) {
			writePrivateReadRefusal(w, errAccessReasonRequired)
			return
		}
	}
	projects, ok := a.datasetProjects(w, r, request.Filter.Projects)
	if !ok {
		return
	}
	job, err := a.newDatasetJob(r, principal.User.ID, body.Scope, request, projects, reason)
	if errors.Is(err, domain.ErrDatasetQueueFull) {
		writeErrorCode(w, http.StatusTooManyRequests, tooManyJobsCode,
			fmt.Sprintf("too many open dataset jobs (at most %d per user and %d per server); wait or cancel one", datasetUserOpenJobs, datasetOpenJobs))
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{Action: AuditDatasetCreate, EntityKind: "dataset_job", EntityID: job.ID,
		Detail: map[string]any{"recipe": job.Request.Recipe, "scope": string(job.Scope), "projects": len(job.Projects),
			"dryRun": job.Request.DryRun}})
	a.datasets.runner.Wake()
	writeJSON(w, http.StatusAccepted, job)
}

// datasetRequest validates the options of a new job against the recipe.
func datasetRequest(body datasetCreateRequest) (domain.DatasetJobRequest, error) {
	recipe, err := recipes.Registry().Get(strings.TrimSpace(body.Recipe))
	if err != nil {
		return domain.DatasetJobRequest{}, domain.NewValidationError("recipe", err.Error())
	}
	format := body.Format
	if format != "" && (!format.Valid() || !format.Supports(recipe.Shape())) {
		return domain.DatasetJobRequest{}, domain.NewValidationError("format",
			fmt.Sprintf("format %q cannot render %s examples of %s (use %v)", format, recipe.Shape(), recipe.Name(), domain.DatasetFormatsFor(recipe.Shape())))
	}
	filter := body.Filter.Normalized()
	if err := filter.Validate(); err != nil {
		return domain.DatasetJobRequest{}, err
	}
	percent := defaultValidationPercent
	if body.ValidationPercent != nil {
		percent = *body.ValidationPercent
	}
	if percent < 0 || percent > 100 {
		return domain.DatasetJobRequest{}, domain.NewValidationError("validationPercent", "must be between 0 and 100")
	}
	strict := body.Strict == nil || *body.Strict || body.Scope == domain.DatasetJobScopeOrg
	return domain.DatasetJobRequest{Recipe: recipe.Name(), Format: format, Filter: filter, Seed: body.Seed,
		ValidationPercent: percent, Strict: strict, KeepRejected: body.KeepRejected, DryRun: body.DryRun}, nil
}

// datasetProjects freezes the projects a new job may read: those the
// caller (with its token's allow-list) can read now, narrowed to named
// (404 when a named one is not readable).
func (a *API) datasetProjects(w http.ResponseWriter, r *http.Request, named []string) ([]string, bool) {
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return nil, false
	}
	all, err := a.store.ListProjects(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return nil, false
	}
	readable := make([]string, 0, len(all))
	for _, p := range all {
		if view.project(p.ID).level >= levelRead {
			readable = append(readable, p.ID)
		}
	}
	slices.Sort(readable)
	if len(named) == 0 {
		return readable, true
	}
	for _, id := range named {
		if !slices.Contains(readable, id) {
			writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
			return nil, false
		}
	}
	return slices.Clone(named), true
}

func (a *API) newDatasetJob(r *http.Request, userID string, scope domain.DatasetJobScope, request domain.DatasetJobRequest,
	projects []string, reason string) (domain.DatasetJob, error) {
	id, err := auth.RandomID(datasetJobIDPrefix)
	if err != nil {
		return domain.DatasetJob{}, err
	}
	values, err := a.settingValues(r.Context())
	if err != nil {
		return domain.DatasetJob{}, err
	}
	now := a.cfg.Now().UTC()
	return a.store.CreateDatasetJob(r.Context(), domain.DatasetJob{
		ID: id, UserID: userID, Scope: scope, Projects: projects, Request: request, Reason: reason,
		Status: domain.DatasetJobQueued, CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(values.Int(domain.SettingDatasetsRetentionDays)) * 24 * time.Hour),
	}, domain.DatasetQueueLimits{PerUser: datasetUserOpenJobs, PerServer: datasetOpenJobs})
}

// listDatasetJobs serves GET /v1/datasets: the caller's jobs, or every job
// with all=true for a holder of datasets.run. Jobs past retention are hidden.
// all=true shows other users' job metadata (subjects, filters), so it is a
// dataset.list_all security audit row.
func (a *API) listDatasetJobs(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsReachable(w, r) {
		return
	}
	principal, _ := principalFrom(r.Context())
	filter := domain.DatasetJobFilter{UserID: principal.User.ID, LiveAt: a.cfg.Now().UTC()}
	all := queryString(r, "all") == "true"
	if all {
		if !requireCapability(w, r, domain.CapRunDatasetJobs, "listing every dataset job needs the superadmin role") {
			return
		}
		filter.UserID = ""
	}
	limit, offset := limitOffset(r)
	filter.Limit, filter.Offset = min(max(limit, 0), datasetsListMax), max(offset, 0)
	if filter.Limit == 0 {
		filter.Limit = datasetsListMax
	}
	jobs, err := a.store.ListDatasetJobs(r.Context(), filter)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if all {
		a.audit(r, "", SecurityEvent{Action: AuditDatasetListAll, EntityKind: "dataset_job",
			Detail: map[string]any{"count": len(jobs), "limit": filter.Limit, "offset": filter.Offset}})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": jobs})
}

// datasetJob loads the job of the path for the caller: its owner, or a
// holder of datasets.run. Anything else is 404 (no existence leak), and so is
// a job past retention (the hourly sweep has not removed it yet).
func (a *API) datasetJob(w http.ResponseWriter, r *http.Request) (domain.DatasetJob, bool) {
	job, ok := a.datasetJobAnyAge(w, r)
	if ok && job.Expired(a.cfg.Now()) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return domain.DatasetJob{}, false
	}
	return job, ok
}

// datasetJobAnyAge is datasetJob without the retention check: an owner may
// still delete a job past retention.
func (a *API) datasetJobAnyAge(w http.ResponseWriter, r *http.Request) (domain.DatasetJob, bool) {
	id := r.PathValue("id")
	if !datasetJobIDPattern.MatchString(id) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return domain.DatasetJob{}, false
	}
	job, err := a.store.GetDatasetJob(r.Context(), id)
	if err != nil {
		a.writeError(w, r, err)
		return domain.DatasetJob{}, false
	}
	principal, _ := principalFrom(r.Context())
	if job.UserID != principal.User.ID && !callerCan(r.Context(), domain.CapRunDatasetJobs) {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return domain.DatasetJob{}, false
	}
	return job, true
}

func (a *API) getDatasetJob(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsReachable(w, r) {
		return
	}
	if job, ok := a.datasetJob(w, r); ok {
		writeJSON(w, http.StatusOK, job)
	}
}

// cancelDatasetJob serves POST /v1/datasets/{id}/cancel. A finished job is
// 409.
func (a *API) cancelDatasetJob(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsReachable(w, r) {
		return
	}
	job, ok := a.datasetJob(w, r)
	if !ok {
		return
	}
	now := a.cfg.Now().UTC()
	cancelled, err := a.store.UpdateDatasetJob(r.Context(), job.ID, domain.DatasetJobUpdate{From: openJobStatuses,
		Status: domain.DatasetJobCancelled, ErrorCode: "", ErrorMessage: "", FinishedAt: &now})
	if errors.Is(err, domain.ErrConflict) {
		writeErrorCode(w, http.StatusConflict, "conflict", "the job has already finished")
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.datasets.runner.Cancel(job.ID)
	a.datasets.links.revokeJob(job.ID)
	a.audit(r, "", SecurityEvent{Action: AuditDatasetCancel, EntityKind: "dataset_job", EntityID: job.ID,
		Detail: datasetAuditDetail(job)})
	writeJSON(w, http.StatusOK, cancelled)
}

// deleteDatasetJob serves DELETE /v1/datasets/{id}: an open job is
// cancelled first, then its files and its row go.
func (a *API) deleteDatasetJob(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsReachable(w, r) {
		return
	}
	job, ok := a.datasetJobAnyAge(w, r)
	if !ok {
		return
	}
	if !job.Status.Terminal() {
		now := a.cfg.Now().UTC()
		_, err := a.store.UpdateDatasetJob(r.Context(), job.ID, domain.DatasetJobUpdate{From: openJobStatuses,
			Status: domain.DatasetJobCancelled, FinishedAt: &now})
		if err != nil && !errors.Is(err, domain.ErrConflict) {
			a.writeError(w, r, err)
			return
		}
		a.datasets.runner.Cancel(job.ID)
	}
	a.datasets.links.revokeJob(job.ID)
	if err := a.datasets.cleanup(job.ID); err != nil {
		a.logger.Error("dataset job files could not be removed", "request_id", requestIDFrom(r.Context()), "dataset_job", job.ID, "error", err)
		writeErrorCode(w, http.StatusInternalServerError, "internal", "the job files could not be removed; retry")
		return
	}
	if err := a.store.DeleteDatasetJob(r.Context(), job.ID); err != nil && !errors.Is(err, domain.ErrNotFound) {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{Action: AuditDatasetDelete, EntityKind: "dataset_job", EntityID: job.ID,
		Detail: datasetAuditDetail(job)})
	w.WriteHeader(http.StatusNoContent)
}

// datasetAuditDetail names the recipe, the scope and the counts (S6 §8).
func datasetAuditDetail(job domain.DatasetJob) map[string]any {
	detail := map[string]any{"recipe": job.Request.Recipe, "scope": string(job.Scope), "status": string(job.Status),
		"owner": job.UserID}
	if job.Result != nil {
		detail["examples"] = job.Result.Examples
		detail["train"] = job.Result.Train
		detail["validation"] = job.Result.Validation
		detail["bytes"] = job.Result.Bytes
	}
	return detail
}

// createDatasetLink serves POST /v1/datasets/{id}/download-link: a link for
// the job's own requester only, once the job succeeded with files. A new
// link revokes the job's older unused links (one live link per job).
func (a *API) createDatasetLink(w http.ResponseWriter, r *http.Request) {
	if !a.datasetsAvailable(w, r) || !requireDatasetWriteScope(w, r) {
		return
	}
	job, ok := a.datasetJob(w, r)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	if job.UserID != principal.User.ID {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	// A project-limited credential gets no link to a job that covers a
	// project it cannot read.
	readable, err := a.datasetJobReadable(r.Context(), job)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if !readable {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if job.Status != domain.DatasetJobSucceeded || job.Request.DryRun {
		writeErrorCode(w, http.StatusConflict, datasetNotReadyCode, "the job has no files to download (not finished, failed or a dry run)")
		return
	}
	link, expires, err := a.datasets.links.issue(principal, grantFrom(r.Context()), job.ID)
	if errors.Is(err, errTooManyDatasetLinks) {
		writeErrorCode(w, http.StatusTooManyRequests, "rate_limited", err.Error())
		return
	}
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"url": "/v1/datasets/" + job.ID + "/download?link=" + link, "link": link, "expiresAt": expires.UTC(),
	})
}

// datasetJobReadable reports whether the principal in ctx (with its token's
// project allow-list) may read every project of the job and still holds
// the capability of the job's scope (datasets.run for an org job).
func (a *API) datasetJobReadable(ctx context.Context, job domain.DatasetJob) (bool, error) {
	if !callerCan(ctx, datasetScopeCapability(job.Scope)) {
		return false, nil
	}
	view, err := a.accessView(ctx)
	if err != nil {
		return false, err
	}
	for _, projectID := range job.Projects {
		if view.project(projectID).level < levelRead {
			return false, nil
		}
	}
	return true, nil
}

// downloadDataset serves GET /v1/datasets/{id}/download?link=: the link is
// the credential. Every failure is 404 and consumes the link, so a link
// cannot be probed: unknown, used, expired, for another job, minted by a
// revoked credential, presented with an Authorization header of another
// account, a job past retention, datasets.enabled off, or an owner that is
// gone or can no longer read every project of the job.
//
// HEAD is 405 and leaves the link alone (Go's mux would otherwise route it
// here and spend the link on a body nobody reads). A Range header is
// ignored: the answer is always the full zip with 200.
func (a *API) downloadDataset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeErrorCode(w, http.StatusMethodNotAllowed, "method_not_allowed", "use GET")
		return
	}
	notFound := func() { writeErrorCode(w, http.StatusNotFound, "not_found", "not found") }
	id := r.PathValue("id")
	link := strings.TrimSpace(r.URL.Query().Get("link"))
	if a.datasets.runner == nil || !datasetJobIDPattern.MatchString(id) || !strings.HasPrefix(link, datasetLinkPrefix) {
		notFound()
		return
	}
	entry, ok := a.datasets.links.redeem(link, id)
	if !ok {
		notFound()
		return
	}
	job, ok := a.redeemedDatasetJob(r, entry, id)
	if !ok {
		notFound()
		return
	}
	dir, err := a.datasets.jobDir(job.ID)
	if err != nil {
		notFound()
		return
	}
	files, err := datasetFiles(dir)
	if err != nil || len(files) == 0 {
		notFound()
		return
	}
	r = r.WithContext(withPrincipal(r.Context(), entry.principal))
	// The audit row is written before the first byte.
	a.audit(r, entry.principal.User.Login, SecurityEvent{Action: AuditDatasetDownload, EntityKind: "dataset_job", EntityID: job.ID,
		Detail: datasetAuditDetail(job)})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+datasetZipName(job)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := writeDatasetZip(w, files); err != nil {
		a.logger.Warn("dataset download interrupted", "request_id", requestIDFrom(r.Context()), "dataset_job", job.ID, "error", err)
	}
}

// redeemedDatasetJob re-checks a redeemed link at download time: the
// Authorization header (if any), the minting credential, the setting, the
// owner's account and access, and the job itself.
func (a *API) redeemedDatasetJob(r *http.Request, entry downloadLink, id string) (domain.DatasetJob, bool) {
	ctx := r.Context()
	if bearerToken(r) != "" {
		principal, grant, err := a.authenticate(r)
		if err != nil || principal.User.ID != entry.principal.User.ID || (grant != nil && grant.machineID != "") {
			return domain.DatasetJob{}, false
		}
	}
	if err := a.ticketCredentialLive(r, entry.principal, entry.grant); err != nil {
		return domain.DatasetJob{}, false
	}
	values, err := a.settingValues(ctx)
	if err != nil || !values.Bool(domain.SettingDatasetsEnabled) {
		return domain.DatasetJob{}, false
	}
	job, err := a.store.GetDatasetJob(ctx, id)
	if err != nil || job.UserID != entry.principal.User.ID || job.Status != domain.DatasetJobSucceeded || job.Expired(a.cfg.Now()) {
		return domain.DatasetJob{}, false
	}
	owner, err := a.store.GetUser(ctx, entry.principal.User.ID)
	if err != nil {
		return domain.DatasetJob{}, false
	}
	principal := entry.principal
	principal.User = owner.User
	ownerCtx := context.WithValue(withPrincipal(ctx, principal), grantContextKey{}, entry.grant)
	readable, err := a.datasetJobReadable(ownerCtx, job)
	if err != nil || !readable {
		return domain.DatasetJob{}, false
	}
	return job, true
}

// withPrincipal puts a link's principal into ctx for the audit row.
func withPrincipal(ctx context.Context, principal auth.Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, principal)
}

var datasetZipUnsafe = regexp.MustCompile(`[^a-z0-9-]+`)

// datasetZipName is brain-dataset-<recipe>-<job id>.zip.
func datasetZipName(job domain.DatasetJob) string {
	recipe := strings.Trim(datasetZipUnsafe.ReplaceAllString(strings.ToLower(job.Request.Recipe), "-"), "-")
	return "brain-dataset-" + recipe + "-" + job.ID + ".zip"
}

// writeDatasetZip streams the job files as a zip, one file at a time.
func writeDatasetZip(w io.Writer, files []datasetFile) error {
	archive := zip.NewWriter(w)
	for _, f := range files {
		header := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		header.SetMode(0o644)
		dst, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		src, err := os.Open(f.path)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, src)
		_ = src.Close()
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

// datasetConsentBody is the body and answer of /v1/datasets/consent.
type datasetConsentBody struct {
	Consent domain.DatasetConsent `json:"consent"`
	// RequireUserConsent shows datasets.require_user_consent: when false a
	// superadmin may include every user's data (S6 §7).
	RequireUserConsent *bool `json:"requireUserConsent,omitempty"`
}

func (a *API) getDatasetConsent(w http.ResponseWriter, r *http.Request) {
	if MachineFromContext(r.Context()) != "" {
		writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode, "a machine-bound token cannot use dataset settings")
		return
	}
	principal, _ := principalFrom(r.Context())
	consent, err := a.store.GetDatasetConsent(r.Context(), principal.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	require := values.Bool(domain.SettingDatasetsUserConsent)
	writeJSON(w, http.StatusOK, datasetConsentBody{Consent: consent, RequireUserConsent: &require})
}

func (a *API) putDatasetConsent(w http.ResponseWriter, r *http.Request) {
	if MachineFromContext(r.Context()) != "" {
		writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode, "a machine-bound token cannot use dataset settings")
		return
	}
	if !requireCapability(w, r, domain.CapDatasetOwn, "dataset consent needs a member account") {
		return
	}
	var body datasetConsentBody
	if err := a.decodeJSON(w, r, &body); err != nil {
		a.writeError(w, r, err)
		return
	}
	if !body.Consent.Valid() || body.RequireUserConsent != nil {
		a.writeError(w, r, domain.NewValidationError("consent", "must be none, own or org"))
		return
	}
	principal, _ := principalFrom(r.Context())
	before, err := a.store.GetDatasetConsent(r.Context(), principal.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	if err := a.store.SetDatasetConsent(r.Context(), principal.User.ID, body.Consent); err != nil {
		a.writeError(w, r, err)
		return
	}
	a.audit(r, "", SecurityEvent{Action: AuditDatasetConsent, EntityKind: "user", EntityID: principal.User.ID,
		Detail: map[string]any{"from": string(before), "to": string(body.Consent)}})
	writeJSON(w, http.StatusOK, datasetConsentBody{Consent: body.Consent})
}
