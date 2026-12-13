package httpapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// LvEF export and import over the API (S4 §10, WP8).
//
// POST /v1/export streams a zip of what the caller may read: the store's
// visibility filter applies to every listing, the project ACL and a token's
// project allow-list decide which projects are walked (an export is
// addressed by project, like /v1/projects/{id}/notes, so an org record of a
// project the caller cannot read stays out). scope=me (default) needs
// exchange.export_own and keeps the caller's own records; scope=org and
// scope=user:<id> need exchange.export (superadmin). Another user's private
// records are audited before the first byte is sent (fails closed: 503) and
// need X-Access-Reason when access.require_reason is on.
//
// POST /v1/import reads an uploaded zip (bounded, validated by
// exchange.ReadArchive) and writes its records as the caller through the
// normal create path: project write access, visibility no wider than the
// caller may give (default private, because LvEF carries no visibility),
// session attribution, redaction, server-stamped owner and times. A line
// whose id is stored with the same content is unchanged, other content is a
// conflict; nothing is overwritten, so the same archive imported twice
// creates nothing the second time.
//
// Machine-bound tokens are refused on both routes.

const (
	exportTooLargeCode   = "export_too_large"
	archiveInvalidCode   = "archive_invalid"
	archiveTooLargeCode  = "archive_too_large"
	importIncompleteCode = "import_incomplete"
	// AuditExchangeExport and AuditExchangeImport are the security audit
	// actions of the two routes (counts only, never content).
	AuditExchangeExport = "exchange.export"
	AuditExchangeImport = "exchange.import"
	// importItemsCap bounds the per-line items of an import summary.
	importItemsCap = 2000
)

var (
	// archiveLimits bound both directions: an export is cut beyond them and
	// an upload is refused beyond them, so every export the server completes
	// imports. exportTimeout bounds one export; importMaxBody bounds the
	// uploaded zip and importReadTimeout the upload time. Variables so tests
	// can lower them.
	archiveLimits = exchange.DefaultArchiveLimits()
	// exchangePageSize is the page of every listing an export walks (the
	// stores' maximum list limit); only one page is held at a time.
	exchangePageSize        = 500
	exportTimeout           = 30 * time.Minute
	importMaxBody     int64 = 64 << 20
	importReadTimeout       = 10 * time.Minute

	errExportTooLarge = errors.New("the export is over the archive limits")

	// exportOmittedKinds are server kinds LvEF cannot carry yet; the
	// manifest lists them under scope.omittedKinds.
	exportOmittedKinds = []string{"relation", ports.RecordTakeaway, "proposal"}
	// importableKinds are the kinds POST /v1/import writes.
	importableKinds = map[string]bool{
		ports.RecordNote: true, ports.RecordDecision: true, ports.RecordAttempt: true,
		ports.RecordHandoff: true, ports.RecordState: true,
	}
)

// Unwrap lets http.ResponseController reach the connection through the
// request log and metrics wrappers (import extends its read deadline).
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// notMachineToken answers 403 and returns false for a machine-bound token:
// exports and imports are user actions, never a hook's.
func notMachineToken(w http.ResponseWriter, r *http.Request) bool {
	if MachineFromContext(r.Context()) == "" {
		return true
	}
	writeErrorCode(w, http.StatusForbidden, machineTokenForbiddenCode,
		"a machine-bound token cannot export or import; use a login session or an API token that is not bound to a machine")
	return false
}

// exportParams are the query parameters of POST /v1/export.
type exportParams struct {
	scope           string
	owner           string // created_by filter; "" keeps every owner
	projectID       string
	since           time.Time
	includeSessions bool
}

func parseExportParams(r *http.Request, callerID string) (exportParams, error) {
	params := exportParams{scope: queryString(r, "scope"), projectID: queryString(r, "project")}
	switch {
	case params.scope == "" || params.scope == exchange.ExportScopeMe:
		params.scope, params.owner = exchange.ExportScopeMe, callerID
	case params.scope == exchange.ExportScopeOrg:
	case strings.HasPrefix(params.scope, exchange.ExportScopeUserPre):
		params.owner = strings.TrimSpace(strings.TrimPrefix(params.scope, exchange.ExportScopeUserPre))
		if params.owner == "" {
			return params, domain.NewValidationError("scope", "user:<id> needs a user id")
		}
	default:
		return params, domain.NewValidationError("scope", "must be me, org or user:<id>")
	}
	if raw := queryString(r, "since"); raw != "" {
		since, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return params, domain.NewValidationError("since", "must be an RFC 3339 timestamp")
		}
		params.since = since.UTC()
	}
	include, err := queryBool(r, "includeSessions")
	if err != nil {
		return params, err
	}
	params.includeSessions = include
	return params, nil
}

func queryBool(r *http.Request, name string) (bool, error) {
	raw := queryString(r, name)
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, domain.NewValidationError(name, "must be true or false")
	}
	return value, nil
}

// exportArchive is POST /v1/export, and GET /v1/export/download when its
// link replays the minting request.
func (a *API) exportArchive(w http.ResponseWriter, r *http.Request) {
	params, projects, ok := a.exportPrecheck(w, r)
	if !ok {
		return
	}
	principal, _ := principalFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), exportTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	auditor := a.newExportAuditor(r, params, principal.User.ID)
	if !a.exportUpFront(w, r, params, projects, auditor) {
		return
	}
	a.streamExport(w, r, params, projects, auditor)
}

// exportPrecheck runs the checks of an export that need no walk: not a
// machine token, valid parameters, the scope's capability and the
// readable projects. A refusal is answered (and audited) here.
func (a *API) exportPrecheck(w http.ResponseWriter, r *http.Request) (exportParams, []ProjectRecord, bool) {
	if !notMachineToken(w, r) {
		return exportParams{}, nil, false
	}
	principal, _ := principalFrom(r.Context())
	params, err := parseExportParams(r, principal.User.ID)
	if err != nil {
		a.writeError(w, r, err)
		return params, nil, false
	}
	if params.scope != exchange.ExportScopeMe && !callerCan(r.Context(), domain.CapExportAll) {
		a.auditExport(r, params, "forbidden", 0)
		requireCapability(w, r, domain.CapExportAll, "only a superadmin can export beyond scope=me")
		return params, nil, false
	}
	projects, refusal, ok := a.exportProjects(w, r, params.projectID)
	if !ok {
		if refusal != "" { // a server error writes no row, as in exportUpFront
			a.auditExport(r, params, refusal, 0)
		}
		return params, nil, false
	}
	return params, projects, true
}

// auditExport writes the general audit row of one export: who, which
// scope and how it ended (complete, cut or the refusal code).
func (a *API) auditExport(r *http.Request, params exportParams, outcome string, records int) {
	a.audit(r, "", SecurityEvent{
		Action: AuditExchangeExport, EntityKind: "exchange", EntityID: params.scope,
		Detail: map[string]any{"scope": params.scope, "project": params.projectID, "records": records, "outcome": outcome},
	})
}

// exportProjects lists the projects the caller can read, by id, narrowed
// to projectID when set (404 when it is not readable). When it writes a
// refusal it returns the refusal code; a server error returns none.
func (a *API) exportProjects(w http.ResponseWriter, r *http.Request, projectID string) ([]ProjectRecord, string, bool) {
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return nil, "", false
	}
	all, err := a.store.ListProjects(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return nil, "", false
	}
	readable := make([]ProjectRecord, 0, len(all))
	for _, project := range all {
		if projectID != "" && project.ID != projectID {
			continue
		}
		if view.project(project.ID).level >= levelRead {
			readable = append(readable, project)
		}
	}
	if projectID != "" && len(readable) == 0 {
		writeErrorCode(w, http.StatusNotFound, "not_found", "not found")
		return nil, "not_found", false
	}
	slices.SortFunc(readable, func(x, y ProjectRecord) int { return cmp.Compare(x.ID, y.ID) })
	return readable, "", true
}

// exportReadKey is (owner, kind) of other users' private records read.
type exportReadKey [2]string

// exportReadCount counts the records of one key; id is the record's id while
// the count is one, so a single read names its entity as other list rows do.
type exportReadCount struct {
	n  int
	id string
}

// exportReads counts other users' private records read, per owner and kind.
type exportReads map[exportReadKey]exportReadCount

func (reads exportReads) add(key exportReadKey, id string, n int) {
	count := reads[key]
	count.n += n
	count.id = ""
	if count.n == 1 {
		count.id = id
	}
	reads[key] = count
}

// exportAuditor writes the audit of reads of one export (S4 §9) as one row
// per subject user and kind, with a count. It holds counts only, never
// records: the up-front pass counts and audits, and the streaming pass
// audits whatever it reads beyond those counts (a record made private in
// between), with the same reason rule, before writing it.
type exportAuditor struct {
	api     *API
	r       *http.Request
	values  domain.SettingValues
	loaded  bool
	audited map[exportReadKey]int
	read    map[exportReadKey]int
	// probe runs the checks without writing access-audit rows: the mint of
	// an export link (handlers_links.go); the download audits for real.
	probe bool
}

// newExportAuditor returns nil when the export cannot contain another
// user's private record: the reader cannot see them, or the export is the
// caller's own.
func (a *API) newExportAuditor(r *http.Request, params exportParams, callerID string) *exportAuditor {
	if !ports.RecordReaderFromContext(r.Context()).OthersPrivate || params.owner == callerID {
		return nil
	}
	return &exportAuditor{api: a, r: r, audited: map[exportReadKey]int{}, read: map[exportReadKey]int{}}
}

// startStream begins the streaming pass: what it reads is compared with
// what the up-front pass audited.
func (x *exportAuditor) startStream() {
	if x != nil {
		x.read = map[exportReadKey]int{}
	}
}

// admit audits reads not audited yet: the reason is required when the
// setting says so, and a failed audit write refuses them.
func (x *exportAuditor) admit(reads exportReads) error {
	if x == nil {
		return nil
	}
	pending := exportReads{}
	for key, count := range reads {
		x.read[key] += count.n
		if extra := x.read[key] - x.audited[key]; extra > 0 {
			pending.add(key, count.id, extra)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if !x.loaded {
		values, err := x.api.settingValues(x.r.Context())
		if err != nil {
			return errAccessAuditUnavailable
		}
		x.values, x.loaded = values, true
	}
	if x.values.Bool(domain.SettingRequireReason) && accessReason(x.r) == "" {
		return errAccessReasonRequired
	}
	if x.probe {
		return nil
	}
	if x.values.Bool(domain.SettingAuditAdminReads) {
		if err := x.write(pending); err != nil {
			return err
		}
	}
	for key, count := range pending {
		x.audited[key] += count.n
	}
	return nil
}

func (x *exportAuditor) write(pending exportReads) error {
	principal, _ := principalFrom(x.r.Context())
	keys := slices.SortedFunc(maps.Keys(pending), func(p, q exportReadKey) int {
		return cmp.Or(cmp.Compare(p[0], q[0]), cmp.Compare(p[1], q[1]))
	})
	entries := make([]AccessAuditEntry, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, AccessAuditEntry{
			ActorID: principal.User.ID, SubjectUserID: key[0], EntityKind: key[1], EntityID: pending[key].id,
			Action: string(privateReadList), Route: accessAuditRoute(x.r), Reason: accessReason(x.r), Count: pending[key].n,
		})
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(x.r.Context()), accessAuditWriteTimeout)
	defer cancel()
	if err := x.api.store.RecordAccessAudit(ctx, entries); err != nil {
		x.api.logger.Error("access audit write failed",
			"request_id", requestIDFrom(x.r.Context()),
			"action", string(privateReadList),
			"rows", len(entries),
			"error", err,
		)
		return errAccessAuditUnavailable
	}
	return nil
}

// exportUpFront walks the export once, without keeping any record, when it
// can contain other users' private records: the record and byte limits, the
// reason check and the audit rows (or their refusal) all happen before the
// response starts.
func (a *API) exportUpFront(w http.ResponseWriter, r *http.Request, params exportParams, projects []ProjectRecord, auditor *exportAuditor) bool {
	if auditor == nil {
		return true
	}
	reads := exportReads{}
	var lineBytes int64
	err := a.walkExport(r.Context(), params, projects, func(page exportPage) error {
		for key, count := range page.reads {
			reads.add(key, count.id, count.n)
		}
		for _, entry := range page.entries {
			line, err := exchange.MarshalLine(entry)
			if err != nil {
				return err
			}
			if len(line) > archiveLimits.MaxLineBytes {
				return fmt.Errorf("%w: a %s record is %d bytes", errExportTooLarge, entry.Kind, len(line))
			}
			if lineBytes += int64(len(line)); lineBytes > archiveLimits.MaxTotalBytes {
				return fmt.Errorf("%w: more than %d bytes", errExportTooLarge, archiveLimits.MaxTotalBytes)
			}
		}
		return nil
	})
	if err == nil {
		err = auditor.admit(reads)
	}
	switch {
	case err == nil:
		return true
	case errors.Is(err, errExportTooLarge):
		a.auditExport(r, params, exportTooLargeCode, 0)
		writeErrorCode(w, http.StatusRequestEntityTooLarge, exportTooLargeCode, exportTooLargeMessage(err))
	case errors.Is(err, errAccessReasonRequired), errors.Is(err, errAccessAuditUnavailable):
		a.auditExport(r, params, privateReadRefusalCode(err), 0)
		writePrivateReadRefusal(w, err)
	default:
		a.writeError(w, r, err)
	}
	return false
}

// privateReadRefusalCode is the error code writePrivateReadRefusal sends.
func privateReadRefusalCode(err error) string {
	if errors.Is(err, errAccessReasonRequired) {
		return accessReasonRequiredCode
	}
	return accessAuditUnavailableCode
}

func exportTooLargeMessage(err error) string {
	return fmt.Sprintf("%v (at most %d records, %d bytes decompressed, %d bytes per record); narrow the export with project or since",
		err, archiveLimits.MaxRecords, archiveLimits.MaxTotalBytes, archiveLimits.MaxLineBytes)
}

// streamExport writes the archive page by page. Once the status line is
// sent a failure can only cut the stream: the archive then has no zip
// central directory and the trailer, when a proxy passes it, is not
// "complete", so the client discards it.
func (a *API) streamExport(w http.ResponseWriter, r *http.Request, params exportParams, projects []ProjectRecord, auditor *exportAuditor) {
	header := w.Header()
	header.Set("Content-Type", exchange.ArchiveContentType)
	header.Set("Content-Disposition", `attachment; filename="brain-export.zip"`)
	header.Set("X-Accel-Buffering", "no")
	header.Set("Trailer", exchange.ExportStatusTrailer+", "+exchange.ExportRecordsTrailer)
	w.WriteHeader(http.StatusOK)
	records, err := a.writeExport(w, r, params, projects, auditor)
	status, outcome := exchange.ExportComplete, "complete"
	if err != nil {
		status, outcome = "error", "cut"
		switch {
		case errors.Is(err, errExportTooLarge), errors.Is(err, exchange.ErrArchiveTooLarge):
			status, outcome = "error: "+exportTooLargeCode+": "+exportTooLargeMessage(err), exportTooLargeCode
		case errors.Is(err, errAccessReasonRequired), errors.Is(err, errAccessAuditUnavailable):
			status, outcome = "error: "+privateReadRefusalCode(err), privateReadRefusalCode(err)
		}
		a.logger.Error("export stopped",
			"request_id", requestIDFrom(r.Context()),
			"scope", params.scope,
			"records", records,
			"error", err,
		)
	}
	header.Set(exchange.ExportStatusTrailer, status)
	header.Set(exchange.ExportRecordsTrailer, strconv.Itoa(records))
	a.auditExport(r, params, outcome, records)
}

func (a *API) writeExport(w http.ResponseWriter, r *http.Request, params exportParams, projects []ProjectRecord, auditor *exportAuditor) (int, error) {
	archive, err := exchange.NewArchiveWriterLimits(w, archiveLimits)
	if err != nil {
		return 0, err
	}
	records := 0
	written := map[string]bool{}
	auditor.startStream()
	err = a.walkExport(r.Context(), params, projects, func(page exportPage) error {
		// Reads beyond what the up-front pass audited are audited (and
		// need the reason) before their page is written.
		if err := auditor.admit(page.reads); err != nil {
			return err
		}
		if err := archive.WriteRecords(page.entries); err != nil {
			return err
		}
		records += len(page.entries)
		if len(page.entries) > 0 {
			written[page.projectID] = true
		}
		return nil
	})
	if err != nil {
		return records, err
	}
	lines := make([]exchange.ProjectEntry, 0, len(projects))
	for _, project := range projects {
		if params.owner == "" || written[project.ID] || params.projectID != "" {
			lines = append(lines, exchange.ProjectLine(project.Project))
		}
	}
	if err := archive.WriteProjects(lines); err != nil {
		return records, err
	}
	scope := []string{"*"}
	if params.projectID != "" {
		scope = []string{params.projectID}
	}
	manifest := exchange.NewManifest(a.cfg.Build.Version, "server", scope, exportKinds(params), exportOmittedKinds, a.cfg.Now())
	_, err = archive.Close(manifest)
	return records, err
}

// exportKinds are the record kinds an export can contain.
func exportKinds(params exportParams) []string {
	kinds := []string{ports.RecordNote, ports.RecordDecision, ports.RecordAttempt, ports.RecordHandoff}
	if params.owner == "" {
		kinds = append([]string{ports.RecordState}, kinds...)
	}
	if params.includeSessions {
		kinds = append(kinds, ports.RecordSession)
	}
	return kinds
}

// exportPage is one page of one listing: its lines and the count of other
// users' private records among them, per owner and kind.
type exportPage struct {
	projectID string
	entries   []exchange.RecordEntry
	reads     exportReads
}

// exportWalk lists one export through the store (and its visibility
// filter) one page at a time; only the page being visited is held. It is
// not a point in time snapshot: a record written during the walk may or may
// not appear.
type exportWalk struct {
	ctx     context.Context
	params  exportParams
	reader  domain.RecordReader
	visit   func(exportPage) error
	records int
}

func (a *API) walkExport(ctx context.Context, params exportParams, projects []ProjectRecord, visit func(exportPage) error) error {
	walk := &exportWalk{ctx: ctx, params: params, reader: ports.RecordReaderFromContext(ctx), visit: visit}
	for _, project := range projects {
		if err := a.walkProject(walk, project.ID); err != nil {
			return err
		}
	}
	return nil
}

// page filters one listed page and visits what is left. The record cap is
// counted here, before the page is visited.
func (w *exportWalk) page(projectID string, lines []exportLine) error {
	page := exportPage{projectID: projectID, reads: exportReads{}}
	for _, line := range lines {
		if w.params.owner != "" && line.owner != w.params.owner {
			continue
		}
		if !w.params.since.IsZero() && line.entry.UpdatedAt.Before(w.params.since) {
			continue
		}
		if line.kind != ports.RecordState && w.reader.ReadsOthersPrivate(line.visibility, line.owner) {
			page.reads.add(exportReadKey{line.owner, line.kind}, line.entry.ID, 1)
		}
		page.entries = append(page.entries, line.entry)
	}
	if len(page.entries) == 0 {
		return nil
	}
	if w.records += len(page.entries); w.records > archiveLimits.MaxRecords {
		return fmt.Errorf("%w: more than %d records", errExportTooLarge, archiveLimits.MaxRecords)
	}
	return w.visit(page)
}

// exportLine is one listed record before filtering.
type exportLine struct {
	kind       string
	entry      exchange.RecordEntry
	visibility domain.Visibility
	owner      string
}

func (a *API) walkProject(w *exportWalk, projectID string) error {
	ctx := w.ctx
	if w.params.owner == "" {
		state, err := a.store.GetState(ctx, projectID)
		switch {
		case err == nil:
			line := exportLine{kind: ports.RecordState, entry: exchange.StateEntry(state.State)}
			if err := w.page(projectID, []exportLine{line}); err != nil {
				return err
			}
		case !errors.Is(err, domain.ErrNotFound):
			return err
		}
	}
	list := func(offset int) ListOptions {
		return ListOptions{ProjectID: projectID, CreatedBy: w.params.owner, Limit: exchangePageSize, Offset: offset}
	}
	visit := func(lines []exportLine) error { return w.page(projectID, lines) }
	if err := exchangePages(func(o int) ([]NoteRecord, error) { return a.store.ListNotes(ctx, list(o)) },
		func(x NoteRecord) string { return x.ID },
		func(x NoteRecord) exportLine {
			return exportLine{ports.RecordNote, exchange.NoteEntry(x.Note), x.Visibility, x.CreatedBy}
		}, visit); err != nil {
		return err
	}
	if err := exchangePages(func(o int) ([]DecisionRecord, error) { return a.store.ListDecisions(ctx, list(o)) },
		func(x DecisionRecord) string { return x.ID },
		func(x DecisionRecord) exportLine {
			return exportLine{ports.RecordDecision, exchange.DecisionEntry(x.Decision), x.Visibility, x.CreatedBy}
		}, visit); err != nil {
		return err
	}
	if err := exchangePages(func(o int) ([]AttemptRecord, error) { return a.store.ListAttempts(ctx, list(o)) },
		func(x AttemptRecord) string { return x.ID },
		func(x AttemptRecord) exportLine {
			return exportLine{ports.RecordAttempt, exchange.AttemptEntry(x.Attempt), x.Visibility, x.CreatedBy}
		}, visit); err != nil {
		return err
	}
	if err := exchangePages(func(o int) ([]HandoffRecord, error) { return a.store.ListHandoffs(ctx, list(o)) },
		func(x HandoffRecord) string { return x.ID },
		func(x HandoffRecord) exportLine {
			return exportLine{ports.RecordHandoff, exchange.HandoffEntry(x.Handoff), x.Visibility, x.CreatedBy}
		}, visit); err != nil {
		return err
	}
	if !w.params.includeSessions {
		return nil
	}
	filter := ports.WorkSessionFilter{ProjectID: projectID, UserID: w.params.owner}
	return exchangePages(func(offset int) ([]ports.WorkSession, error) {
		filter.Limit, filter.Offset = exchangePageSize, offset
		return a.store.ListWorkSessions(ctx, filter)
	}, func(s ports.WorkSession) string { return s.ID },
		func(s ports.WorkSession) exportLine {
			return exportLine{privateReadKindSession, exchange.SessionEntry(s.Session), s.Visibility, s.UserID}
		}, visit)
}

// exchangePages reads a listing page by page and visits each page before
// the next is read. An id seen on an earlier page (a record that moved
// during the walk) is visited once; only ids are kept across pages.
func exchangePages[T any](list func(offset int) ([]T, error), id func(T) string, line func(T) exportLine, visit func([]exportLine) error) error {
	seen := map[string]bool{}
	for offset := 0; ; offset += exchangePageSize {
		items, err := list(offset)
		if err != nil {
			return err
		}
		lines := make([]exportLine, 0, len(items))
		for _, item := range items {
			if key := id(item); !seen[key] {
				seen[key] = true
				lines = append(lines, line(item))
			}
		}
		if err := visit(lines); err != nil {
			return err
		}
		if len(items) < exchangePageSize {
			return nil
		}
	}
}

// importArchive is POST /v1/import.
func (a *API) importArchive(w http.ResponseWriter, r *http.Request) {
	if !notMachineToken(w, r) {
		return
	}
	if !grantFrom(r.Context()).allowsScope(domain.TokenScopeWrite) {
		writeErrorCode(w, http.StatusForbidden, "insufficient_scope", "an import writes records: the api token needs the write scope too")
		return
	}
	opts, ok := a.importOptions(w, r)
	if !ok {
		return
	}
	bundle, archiveHash, ok := a.readUploadedArchive(w, r)
	if !ok {
		return
	}
	opts.archiveHash = archiveHash
	if !a.importPlanUnchanged(w, r, bundle, opts) {
		return
	}
	if a.importPlanChecked != nil && !opts.dryRun {
		a.importPlanChecked()
	}
	summary, err := a.runImport(r, bundle, opts)
	planDiffers := opts.planHash != "" && summary.Complete && summary.PlanHash != opts.planHash
	if planDiffers && !opts.dryRun {
		// The check passed but a concurrent write changed the plan before
		// the writes: they happened, so the answer is the summary, flagged.
		summary.PlanChanged = true
	}
	detail := map[string]any{
		"dryRun": summary.DryRun, "complete": summary.Complete,
		"created": summary.Totals.Created, "unchanged": summary.Totals.Unchanged,
		"conflicts": summary.Totals.Conflicts, "refused": summary.Totals.Refused,
		"projectsCreated": summary.Projects.Created,
	}
	if summary.PlanChanged {
		// The plan the import applied, as the answer reports it.
		detail["planChanged"], detail["planHash"] = true, summary.PlanHash
	}
	a.audit(r, "", SecurityEvent{Action: AuditExchangeImport, EntityKind: "exchange", EntityID: "import", Detail: detail})
	if err != nil {
		a.logger.Error("import stopped", "request_id", requestIDFrom(r.Context()), "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":  errorBody{Code: importIncompleteCode, Message: "the import stopped on a storage error; the lines before it were written and importing the same archive again finishes it"},
			"result": summary,
		})
		return
	}
	if planDiffers && opts.dryRun {
		// A dry run wrote nothing, so a changed plan is a refusal. A real
		// import never answers plan_changed after its writes.
		writePlanChanged(w, summary.PlanHash)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// importPlanUnchanged checks a real import bound to a plan (?planHash=)
// before it writes anything: a dry run of the same archive and options
// must give the same plan, else 409 plan_changed (audited) and nothing is
// written. Unbound imports and dry runs pass. The stores have no
// transaction spanning an import, so a concurrent write can still change
// the plan between this check and the writes; the real run then reports
// planChanged instead of a refusal (importArchive).
func (a *API) importPlanUnchanged(w http.ResponseWriter, r *http.Request, bundle exchange.Bundle, opts importOptions) bool {
	if opts.planHash == "" || opts.dryRun {
		return true
	}
	check := opts
	check.dryRun, check.quiet = true, true
	planned, err := a.runImport(r, bundle, check)
	if err != nil {
		a.writeError(w, r, err)
		return false
	}
	if planned.PlanHash == opts.planHash {
		return true
	}
	a.audit(r, "", SecurityEvent{
		Action: AuditExchangeImport, EntityKind: "exchange", EntityID: "import",
		Detail: map[string]any{"dryRun": false, "complete": false, "outcome": importPlanChangedCode},
	})
	writePlanChanged(w, planned.PlanHash)
	return false
}

// writePlanChanged answers 409 plan_changed with the current plan hash in
// error.details.planHash.
func writePlanChanged(w http.ResponseWriter, current string) {
	writeJSON(w, http.StatusConflict, errorEnvelope{Error: errorBody{
		Code:    importPlanChangedCode,
		Message: "the archive or the plan changed since the dry run; run the dry run again and review it",
		Details: &errorDetails{PlanHash: current},
	}})
}

// importOptions are the query parameters of POST /v1/import.
type importOptions struct {
	dryRun         bool
	createProjects bool
	visibility     domain.Visibility
	// planHash is the expected plan (?planHash=, 0.34); "" skips the check.
	planHash string
	// archiveHash is the hex SHA-256 of the uploaded archive bytes.
	archiveHash string
	// quiet marks the plan check before a bound import.
	quiet bool
}

// importPlanHashPattern is the shape of a plan hash.
var importPlanHashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// importPlanChangedCode refuses an import whose plan differs from planHash.
const importPlanChangedCode = "plan_changed"

func (a *API) importOptions(w http.ResponseWriter, r *http.Request) (importOptions, bool) {
	var opts importOptions
	var err error
	if opts.dryRun, err = queryBool(r, "dryRun"); err != nil {
		a.writeError(w, r, err)
		return opts, false
	}
	if opts.createProjects, err = queryBool(r, "createProjects"); err != nil {
		a.writeError(w, r, err)
		return opts, false
	}
	if opts.visibility, err = domain.ParseVisibility("visibility", queryString(r, "visibility")); err != nil {
		a.writeError(w, r, err)
		return opts, false
	}
	if opts.visibility == "" {
		// LvEF carries no visibility, so the server cannot tell which lines
		// were private where they came from: the narrowest is the default.
		opts.visibility = domain.VisibilityPrivate
	}
	if !mayGiveVisibility(r.Context(), opts.visibility) {
		writeVisibilityNotAllowed(w, "record", opts.visibility)
		return opts, false
	}
	if opts.planHash = queryString(r, "planHash"); opts.planHash != "" && !importPlanHashPattern.MatchString(opts.planHash) {
		a.writeError(w, r, domain.NewValidationError("planHash", "must be the 64 lower-case hex characters of a dry run's planHash"))
		return opts, false
	}
	return opts, true
}

// readUploadedArchive spools the bounded body to a temporary file and
// validates it. Nothing of it is written anywhere else.
func (a *API) readUploadedArchive(w http.ResponseWriter, r *http.Request) (exchange.Bundle, string, bool) {
	_ = http.NewResponseController(w).SetReadDeadline(a.cfg.Now().Add(importReadTimeout))
	temp, err := os.CreateTemp("", "brain-import-*.zip")
	if err != nil {
		a.writeError(w, r, fmt.Errorf("import: create temporary file: %w", err))
		return exchange.Bundle{}, "", false
	}
	defer func() {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
	}()
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(temp, digest), http.MaxBytesReader(w, r.Body, importMaxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErrorCode(w, http.StatusRequestEntityTooLarge, archiveTooLargeCode,
				fmt.Sprintf("the archive is larger than %d bytes", importMaxBody))
			return exchange.Bundle{}, "", false
		}
		writeErrorCode(w, http.StatusBadRequest, archiveInvalidCode, "the archive upload was cut short")
		return exchange.Bundle{}, "", false
	}
	bundle, err := exchange.ReadArchive(temp, size, archiveLimits)
	switch {
	case errors.Is(err, exchange.ErrArchiveTooLarge):
		writeErrorCode(w, http.StatusRequestEntityTooLarge, archiveTooLargeCode, err.Error())
		return exchange.Bundle{}, "", false
	case err != nil:
		writeErrorCode(w, http.StatusBadRequest, archiveInvalidCode, err.Error())
		return exchange.Bundle{}, "", false
	}
	return bundle, hex.EncodeToString(digest.Sum(nil)), true
}
