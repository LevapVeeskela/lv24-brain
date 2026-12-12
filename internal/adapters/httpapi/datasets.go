package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/levapveeskela/lv24-brain/internal/adapters/datasetdir"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
	"github.com/levapveeskela/lv24-brain/internal/app/datasetjobs"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// Dataset jobs on the server (spec S6 §7, §8). A job is created by a route
// (handlers_datasets.go), stored as queued, and run by the process's job
// runner (internal/app/datasetjobs) one at a time. The executor here runs
// the dataset core as the requester: the store reads filter by the
// requester's record reader, the projects are the job's frozen set
// intersected with the requester's current access, and consent is the
// server user consent. Files are written under Config.DatasetDir/<job id>.

// Limits of a server dataset job. Variables so tests can lower them.
var (
	// datasetMaxExamples and datasetMaxBytes bound one build (the core
	// fails with dataset.ErrBudget past either).
	datasetMaxExamples       = 1_000_000
	datasetMaxBytes    int64 = 512 << 20
	// datasetMaxFileBytes bounds what one job writes to disk in total
	// (data files, card, report and manifest).
	datasetMaxFileBytes int64 = 1 << 30
)

const (
	datasetJobIDPrefix = "dsj"
	// datasetBasisScopeMe and the org bases name the consent in the
	// manifest (S6 §9: the setting and the user ids).
	datasetBasisScopeMe        = "server-scope-me"
	datasetBasisUserConsent    = "server-user-consent"
	datasetBasisConsentOff     = "server-require-user-consent-off"
	datasetsUnavailableCode    = "datasets_unavailable"
	datasetsDisabledCode       = "datasets_disabled"
	datasetConsentRequiredCode = "dataset_consent_required"
	datasetManifestName        = "manifest.json"
)

// datasetJobIDPattern is the shape of a job id; nothing else reaches the
// file system.
var datasetJobIDPattern = regexp.MustCompile(`^dsj_[0-9a-f]{24}$`)

// datasetService holds the job runner and the download links.
type datasetService struct {
	api    *API
	dir    string
	runner *datasetjobs.Runner
	links  *datasetLinks
}

func newDatasetService(api *API) *datasetService {
	s := &datasetService{api: api, dir: api.cfg.DatasetDir, links: newDatasetLinks(api.cfg.Now)}
	if s.dir == "" {
		return s
	}
	s.runner = datasetjobs.New(datasetjobs.Config{
		Store: api.store, Execute: s.execute, Cleanup: s.cleanup, FileJobs: s.fileJobs, Now: api.cfg.Now, Logger: api.logger,
	})
	return s
}

// RunDatasetJobs runs the dataset job queue until ctx is done (the server
// starts it once). Without Config.DatasetDir it returns at once.
func (a *API) RunDatasetJobs(ctx context.Context) {
	if a.datasets.runner != nil {
		a.datasets.runner.Run(ctx)
	}
}

// DatasetJobs returns the job runner, nil without Config.DatasetDir.
func (a *API) DatasetJobs() *datasetjobs.Runner { return a.datasets.runner }

// jobDir is where the files of a job live.
func (s *datasetService) jobDir(id string) (string, error) {
	if s.dir == "" || !datasetJobIDPattern.MatchString(id) {
		return "", domain.ErrNotFound
	}
	return filepath.Join(s.dir, id), nil
}

// cleanup removes a job's files and any staging directory left by a build
// that stopped.
func (s *datasetService) cleanup(id string) error {
	dir, err := s.jobDir(id)
	if err != nil {
		return nil
	}
	staged, _ := filepath.Glob(dir + ".tmp-*")
	var errs []error
	for _, path := range append(staged, dir) {
		if err := os.RemoveAll(path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// fileJobs lists the job ids that have a directory (or a staging directory)
// under the dataset directory. Only names of the job id shape count; nothing
// else in the directory is touched.
func (s *datasetService) fileJobs() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		id, _, _ := strings.Cut(entry.Name(), ".tmp-")
		if entry.IsDir() && datasetJobIDPattern.MatchString(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// execute runs one job as its requester.
func (s *datasetService) execute(ctx context.Context, job domain.DatasetJob) (domain.DatasetJobResult, error) {
	run, err := s.prepare(ctx, job)
	if err != nil {
		return domain.DatasetJobResult{}, err
	}
	dir, err := s.jobDir(job.ID)
	if err != nil {
		return domain.DatasetJobResult{}, &datasetjobs.JobError{Code: domain.DatasetJobErrInvalid, Message: "bad job id"}
	}
	var out dataset.Writer
	var staged *datasetdir.Dir
	if !job.Request.DryRun {
		if staged, err = datasetdir.Create(dir); err != nil {
			return domain.DatasetJobResult{}, err
		}
		out = &datasetJobWriter{dir: staged, audit: run.audit.flush, limit: datasetMaxFileBytes}
	}
	result, err := dataset.Build(run.ctx, run.source, recipes.Registry(), out, run.options)
	if err != nil {
		if staged != nil {
			_ = staged.Abort()
		}
		return domain.DatasetJobResult{}, jobFailure(err)
	}
	// A dry run writes nothing; its counts still come from records read, so
	// the access audit is written before the result is stored.
	if err := run.audit.flush(); err != nil {
		return domain.DatasetJobResult{}, err
	}
	return s.result(result, dir, job.Request.DryRun)
}

// datasetRun is one prepared execution.
type datasetRun struct {
	ctx     context.Context
	source  *datasetSource
	options dataset.BuildOptions
	audit   *datasetAudit
}

// prepare resolves the requester, the projects and the consent of a job.
func (s *datasetService) prepare(ctx context.Context, job domain.DatasetJob) (*datasetRun, error) {
	user, err := s.api.store.GetUser(ctx, job.UserID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, &datasetjobs.JobError{Code: domain.DatasetJobErrRequesterGone, Message: "the requesting account no longer exists"}
	}
	if err != nil {
		return nil, err
	}
	if user.Disabled() {
		return nil, &datasetjobs.JobError{Code: domain.DatasetJobErrForbidden, Message: "the requesting account is disabled"}
	}
	if !user.Role.Can(datasetScopeCapability(job.Scope)) {
		return nil, &datasetjobs.JobError{Code: domain.DatasetJobErrForbidden, Message: "the requesting account may no longer run this job"}
	}
	values, err := s.api.settingValues(ctx)
	if err != nil {
		return nil, err
	}
	if !values.Bool(domain.SettingDatasetsEnabled) {
		return nil, &datasetjobs.JobError{Code: domain.DatasetJobErrDisabled, Message: "dataset jobs were disabled on this server"}
	}
	runCtx := context.WithValue(ctx, principalContextKey{}, auth.Principal{User: user.User, AuthSource: "dataset_job"})
	runCtx = ports.WithActor(runCtx, user.Login)
	runCtx = ports.WithActorID(runCtx, user.ID)
	runCtx = ports.WithRecordReader(runCtx, recordReader(runCtx))
	projects, err := s.api.jobProjects(runCtx, job.Projects)
	if err != nil {
		return nil, err
	}
	users, err := s.api.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	consent, err := s.consent(ctx, job, user.ID, values, users)
	if err != nil {
		return nil, err
	}
	audit := &datasetAudit{api: s.api, job: job, reads: exportReads{}, required: values.Bool(domain.SettingAuditAdminReads),
		reasonRequired: values.Bool(domain.SettingRequireReason)}
	consent.AllowRecord = audit.counting(user.ID, consent.AllowRecord)
	source := newDatasetSource(s.api.store, user.ID, projects)
	filter := job.Request.Filter
	strict := job.Request.Strict || job.Scope == domain.DatasetJobScopeOrg
	return &datasetRun{ctx: runCtx, source: source, audit: audit, options: dataset.BuildOptions{
		Recipe: job.Request.Recipe, Format: job.Request.Format, Filter: filter, Consent: consent,
		Seed: job.Request.Seed, ValidationPercent: job.Request.ValidationPercent,
		Scrub:       scrub.Options{Strict: strict, KnownUsers: knownUserNames(users)},
		MaxExamples: datasetMaxExamples, MaxBytes: datasetMaxBytes,
		KeepRejected: job.Request.KeepRejected, DryRun: job.Request.DryRun,
		EngineVersion: s.api.cfg.Build.Version, CreatedAt: s.api.cfg.Now().UTC(), Events: source,
	}}, nil
}

// datasetScopeCapability is the capability a job of scope needs.
func datasetScopeCapability(scope domain.DatasetJobScope) domain.Capability {
	if scope == domain.DatasetJobScopeOrg {
		return domain.CapRunDatasetJobs
	}
	return domain.CapDatasetOwn
}

// jobProjects is the job's frozen project set narrowed to what the
// requester (in ctx) can read now.
func (a *API) jobProjects(ctx context.Context, frozen []string) ([]ProjectRecord, error) {
	view, err := a.accessView(ctx)
	if err != nil {
		return nil, err
	}
	all, err := a.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProjectRecord, 0, len(frozen))
	for _, p := range all {
		if slices.Contains(frozen, p.ID) && view.project(p.ID).level >= levelRead {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(x, y ProjectRecord) int { return cmp.Compare(x.ID, y.ID) })
	return out, nil
}

// consent is the server consent of a job (S6 §7). scope=me admits the
// requester's own records only. scope=org admits the requester's records
// and those of every user whose consent is org, or of every user when
// datasets.require_user_consent is off; another user's records are always
// scrubbed strictly.
func (s *datasetService) consent(ctx context.Context, job domain.DatasetJob, requester string,
	values domain.SettingValues, users []UserRecord) (dataset.Consent, error) {
	allowed := slices.Clone(job.Projects)
	allow := func(projectID string) bool { return slices.Contains(allowed, projectID) }
	if job.Scope == domain.DatasetJobScopeMe {
		return dataset.Consent{Basis: datasetBasisScopeMe, Allow: allow, Subjects: []string{requester},
			AllowRecord: func(_ domain.DatasetSourceRef, owner, _ string) bool { return owner == requester }}, nil
	}
	basis := datasetBasisUserConsent
	admitted := map[string]bool{requester: true}
	if values.Bool(domain.SettingDatasetsUserConsent) {
		consents, err := s.api.store.ListDatasetConsents(ctx)
		if err != nil {
			return dataset.Consent{}, err
		}
		for id, consent := range consents {
			if consent == domain.DatasetConsentOrg {
				admitted[id] = true
			}
		}
	} else {
		basis = datasetBasisConsentOff
		for _, u := range users {
			admitted[u.ID] = true
		}
	}
	others := make([]string, 0, len(admitted))
	for id := range admitted {
		if id != requester {
			others = append(others, id)
		}
	}
	slices.Sort(others)
	return dataset.Consent{Basis: basis, Allow: allow, StrictSubjects: others,
		Subjects:    append([]string{requester}, others...),
		AllowRecord: func(_ domain.DatasetSourceRef, owner, _ string) bool { return admitted[owner] }}, nil
}

// knownUserNames are the logins and display names the scrubber replaces.
func knownUserNames(users []UserRecord) []string {
	names := make([]string, 0, 2*len(users))
	for _, u := range users {
		names = append(names, u.Login)
		if u.DisplayName != "" {
			names = append(names, u.DisplayName)
			names = append(names, strings.Fields(u.DisplayName)...)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// result turns a build into the stored job result: counts and the manifest,
// never record text.
func (s *datasetService) result(result dataset.Result, dir string, dryRun bool) (domain.DatasetJobResult, error) {
	manifest, err := json.Marshal(result.Manifest)
	if err != nil {
		return domain.DatasetJobResult{}, err
	}
	out := domain.DatasetJobResult{
		Examples: result.Manifest.Counts.Examples, Train: result.Manifest.Counts.Train,
		Validation: result.Manifest.Counts.Validation, Rejected: result.Manifest.Counts.Rejected, Manifest: manifest,
	}
	if dryRun {
		return out, nil
	}
	files, err := datasetFiles(dir)
	if err != nil {
		return domain.DatasetJobResult{}, err
	}
	for _, f := range files {
		out.Bytes += f.size
	}
	return out, nil
}

// jobFailure maps a build error to the stored failure.
func jobFailure(err error) error {
	var jobErr *datasetjobs.JobError
	switch {
	case errors.As(err, &jobErr):
		return err
	case errors.Is(err, dataset.ErrBudget), errors.Is(err, errDatasetTooLarge):
		return &datasetjobs.JobError{Code: domain.DatasetJobErrTooLarge, Message: budgetMessage(err), Err: err}
	case errors.Is(err, errAccessAuditUnavailable):
		return &datasetjobs.JobError{Code: domain.DatasetJobErrAudit, Message: "the access audit could not be written; nothing was kept", Err: err}
	case errors.Is(err, errAccessReasonRequired):
		return &datasetjobs.JobError{Code: domain.DatasetJobErrAudit, Message: "an access reason is required to read other users' private records", Err: err}
	case errors.Is(err, dataset.ErrConsent), errors.Is(err, dataset.ErrNoConsent):
		return &datasetjobs.JobError{Code: domain.DatasetJobErrConsent, Message: "no project of the job allows a dataset", Err: err}
	case errors.Is(err, domain.ErrValidation), errors.Is(err, dataset.ErrSplitImbalance):
		return &datasetjobs.JobError{Code: domain.DatasetJobErrInvalid, Message: validationMessage(err), Err: err}
	default:
		return err
	}
}

func budgetMessage(err error) string {
	if errors.Is(err, errDatasetTooLarge) {
		return fmt.Sprintf("the dataset files exceed %d bytes", datasetMaxFileBytes)
	}
	return fmt.Sprintf("the build exceeds %d examples or %d bytes of text; narrow the filters", datasetMaxExamples, datasetMaxBytes)
}

// validationMessage keeps a validation error's field message: it names
// options of the request, not record text.
func validationMessage(err error) string {
	var v *domain.ValidationError
	if errors.As(err, &v) {
		return v.Error()
	}
	return "the request is not valid for this recipe"
}

// errDatasetTooLarge: a job wrote more than datasetMaxFileBytes.
var errDatasetTooLarge = errors.New("dataset job output too large")

// datasetJobWriter writes into the staged job directory. Its first Create
// writes the access audit (before any output exists, fail closed), and it
// bounds the total bytes written.
type datasetJobWriter struct {
	dir   *datasetdir.Dir
	audit func() error
	limit int64

	mu      sync.Mutex
	written int64
	audited bool
}

// Create implements dataset.Writer.
func (w *datasetJobWriter) Create(name string) (io.WriteCloser, error) {
	w.mu.Lock()
	if !w.audited {
		if err := w.audit(); err != nil {
			w.mu.Unlock()
			return nil, err
		}
		w.audited = true
	}
	w.mu.Unlock()
	file, err := w.dir.Create(name)
	if err != nil {
		return nil, err
	}
	return &datasetJobFile{WriteCloser: file, w: w}, nil
}

// Commit and Abort implement dataset.Committer.
func (w *datasetJobWriter) Commit() error { return w.dir.Commit() }
func (w *datasetJobWriter) Abort() error  { return w.dir.Abort() }

type datasetJobFile struct {
	io.WriteCloser
	w *datasetJobWriter
}

func (f *datasetJobFile) Write(p []byte) (int, error) {
	f.w.mu.Lock()
	f.w.written += int64(len(p))
	over := f.w.written > f.w.limit
	f.w.mu.Unlock()
	if over {
		return 0, errDatasetTooLarge
	}
	return f.WriteCloser.Write(p)
}

// Abort implements dataset.FileAborter when the underlying file does.
func (f *datasetJobFile) Abort() error {
	if a, ok := f.WriteCloser.(dataset.FileAborter); ok {
		return a.Abort()
	}
	return f.WriteCloser.Close()
}

// datasetAudit counts the other users' private records a job admits and
// writes them to the access audit once, before any output exists (S4 §9,
// S6 §7). It holds counts only.
type datasetAudit struct {
	api            *API
	job            domain.DatasetJob
	required       bool
	reasonRequired bool

	mu      sync.Mutex
	reads   exportReads
	written bool
}

// counting wraps a consent's AllowRecord to count admitted private records
// of other users.
func (x *datasetAudit) counting(requester string, allow func(domain.DatasetSourceRef, string, string) bool) func(domain.DatasetSourceRef, string, string) bool {
	return func(ref domain.DatasetSourceRef, owner, visibility string) bool {
		if allow != nil && !allow(ref, owner, visibility) {
			return false
		}
		if owner != requester && visibility == string(domain.VisibilityPrivate) {
			x.mu.Lock()
			x.reads.add(exportReadKey{owner, datasetAuditKind(ref.Kind)}, ref.ID, 1)
			x.mu.Unlock()
		}
		return true
	}
}

func datasetAuditKind(kind string) string {
	if kind == domain.DatasetKindSession {
		return privateReadKindSession
	}
	return kind
}

// flush writes the counted reads once. A refused or failed write fails the
// job: nothing is kept.
func (x *datasetAudit) flush() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.written || len(x.reads) == 0 {
		x.written = true
		return nil
	}
	if x.reasonRequired && x.job.Reason == "" {
		return errAccessReasonRequired
	}
	if x.required {
		keys := slices.SortedFunc(maps.Keys(x.reads), func(p, q exportReadKey) int {
			return cmp.Or(cmp.Compare(p[0], q[0]), cmp.Compare(p[1], q[1]))
		})
		entries := make([]AccessAuditEntry, 0, len(keys))
		for _, key := range keys {
			entries = append(entries, AccessAuditEntry{
				ActorID: x.job.UserID, SubjectUserID: key[0], EntityKind: key[1], EntityID: x.reads[key].id,
				Action: string(privateReadList), Route: datasetJobAuditRoute + " " + x.job.ID, Reason: x.job.Reason,
				Count: x.reads[key].n,
			})
		}
		ctx, cancel := context.WithTimeout(context.Background(), accessAuditWriteTimeout)
		defer cancel()
		if err := x.api.store.RecordAccessAudit(ctx, entries); err != nil {
			x.api.logger.Error("access audit write failed", "dataset_job", x.job.ID, "rows", len(entries), "error", err)
			return errAccessAuditUnavailable
		}
	}
	x.written = true
	return nil
}

// datasetJobAuditRoute names the job in access-audit rows (the job id
// follows).
const datasetJobAuditRoute = "dataset job"

// datasetFile is one file of a finished job.
type datasetFile struct {
	name string
	path string
	size int64
}

// datasetFiles lists the files of a job directory in a stable order (the
// manifest last), refusing anything that is not a regular file.
func datasetFiles(dir string) ([]datasetFile, error) {
	var files []datasetFile
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("dataset job: %s is not a regular file", d.Name())
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, datasetFile{name: filepath.ToSlash(rel), path: path, size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(x, y datasetFile) int {
		xm, ym := x.name == datasetManifestName, y.name == datasetManifestName
		if xm != ym {
			if xm {
				return 1
			}
			return -1
		}
		return cmp.Compare(x.name, y.name)
	})
	return files, nil
}
