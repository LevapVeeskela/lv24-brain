package httpapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/exchange"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The import planner and writer of POST /v1/import (handlers_exchange.go).

// serverFields are, per kind, the record line fields the server stores (the
// fields of the matching create route). They are what an import writes and
// what decides unchanged versus conflict; every other field of a line is
// reported in droppedFields.
var serverFields = map[string][]string{
	ports.RecordNote:     {"title", "body", "tags", "permalink", "provenance"},
	ports.RecordDecision: {"title", "status", "context", "alternatives", "consequences", "evidence", "permalink", "provenance"},
	ports.RecordAttempt:  {"title", "hypothesis", "result", "reason", "permalink", "provenance"},
	ports.RecordHandoff:  {"summary", "gitContext", "nextAction", "permalink", "provenance"},
	ports.RecordState:    {"goal", "active", "blocked", "nextAction", "openQuestions", "freshUntil"},
}

// lineBookkeeping are line fields that are identity or stamped by the server.
var lineBookkeeping = []string{"v", "key", "projectId", "kind", "id", "contentHash", "createdAt", "updatedAt"}

// errImportStopped wraps the storage failure that stopped an import.
var errImportStopped = errors.New("import stopped")

type importer struct {
	api        *API
	r          *http.Request
	ctx        context.Context // carries the write visibility
	opts       importOptions
	view       accessView
	callerID   string
	summary    exchange.ImportSummary
	projects   map[string]string // project id -> "" usable, or the refusal reason
	redactions map[[2]string]int
	dropped    map[string]map[string]bool
	// plan digests every project and line decision, in order (planHash).
	plan hash.Hash
}

// runImport plans every line before it writes any, then applies the plan in
// archive order. A storage failure stops the run (summary.Complete false);
// the lines before it stay written and a rerun finishes the import.
func (a *API) runImport(r *http.Request, bundle exchange.Bundle, opts importOptions) (exchange.ImportSummary, error) {
	principal, _ := principalFrom(r.Context())
	view, err := a.accessView(r.Context())
	imp := &importer{
		api: a, r: r, ctx: ports.WithWriteVisibility(r.Context(), opts.visibility), opts: opts,
		view: view, callerID: principal.User.ID,
		projects: map[string]string{}, redactions: map[[2]string]int{}, dropped: map[string]map[string]bool{},
		plan: sha256.New(),
		summary: exchange.ImportSummary{
			DryRun: opts.dryRun, Visibility: string(opts.visibility),
			Kinds: map[string]*exchange.ImportCounts{}, Items: []exchange.ImportItem{},
		},
	}
	if err != nil {
		return imp.summary, err
	}
	records := slices.Clone(bundle.Records)
	slices.SortStableFunc(records, func(x, y exchange.RecordEntry) int {
		return cmp.Or(cmp.Compare(x.ProjectID, y.ProjectID), cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.ID, y.ID))
	})
	if err := imp.resolveProjects(bundle.Projects, records); err != nil {
		return imp.finish(), err
	}
	for _, line := range records {
		if err := imp.importLine(line); err != nil {
			return imp.finish(), err
		}
	}
	summary := imp.finish()
	summary.Complete = true
	summary.PlanHash = imp.planHash()
	return summary, nil
}

// importPlanVersion versions the plan hash input.
const importPlanVersion = "lvef-import-plan-v1"

// planHash is the hex SHA-256 over the plan version, the archive's SHA-256,
// the options that change decisions and the decision digest.
func (imp *importer) planHash() string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\n%s\n%s\n%t\n", importPlanVersion, imp.opts.archiveHash, imp.opts.visibility, imp.opts.createProjects)
	sum.Write(imp.plan.Sum(nil))
	return hex.EncodeToString(sum.Sum(nil))
}

// planStep adds one decision to the plan digest; fields are separated by a
// tab and ended by a newline, values quoted so no value can forge one.
func (imp *importer) planStep(fields ...string) {
	for i, field := range fields {
		if i > 0 {
			_, _ = imp.plan.Write([]byte{'\t'})
		}
		_, _ = imp.plan.Write([]byte(strconv.Quote(field)))
	}
	_, _ = imp.plan.Write([]byte{'\n'})
}

// finish reports redactions and dropped fields into the summary. The
// plan check before a bound import (opts.quiet) reports no redactions: the
// real run that follows does.
func (imp *importer) finish() exchange.ImportSummary {
	for key, count := range imp.redactions {
		if !imp.opts.quiet {
			imp.api.redactWrite(imp.r, key[0], key[1], count)
		}
	}
	imp.redactions = map[[2]string]int{}
	if len(imp.dropped) > 0 {
		imp.summary.DroppedFields = map[string][]string{}
		for kind, fields := range imp.dropped {
			names := make([]string, 0, len(fields))
			for name := range fields {
				names = append(names, name)
			}
			slices.Sort(names)
			imp.summary.DroppedFields[kind] = names
		}
	}
	return imp.summary
}

// resolveProjects decides for every project a line refers to whether lines
// may be written into it, creating missing projects when asked.
func (imp *importer) resolveProjects(lines []exchange.ProjectEntry, records []exchange.RecordEntry) error {
	known := map[string]exchange.ProjectEntry{}
	ids := []string{}
	for _, line := range lines {
		if _, ok := known[line.ID]; !ok {
			ids = append(ids, line.ID)
		}
		known[line.ID] = line
	}
	for _, record := range records {
		if _, ok := known[record.ProjectID]; !ok {
			known[record.ProjectID] = exchange.ProjectEntry{ID: record.ProjectID}
			ids = append(ids, record.ProjectID)
		}
	}
	slices.Sort(ids)
	existing, err := imp.api.store.ListProjects(imp.ctx)
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, project := range existing {
		exists[project.ID] = true
	}
	for _, id := range ids {
		reason, err := imp.resolveProject(known[id], exists[id])
		if err != nil {
			return err
		}
		imp.projects[id] = reason
		imp.planStep("project", id, strconv.FormatBool(exists[id]), reason)
	}
	return nil
}

func (imp *importer) resolveProject(line exchange.ProjectEntry, exists bool) (string, error) {
	switch {
	case strings.TrimSpace(line.ID) == "":
		imp.summary.Projects.Refused++
		return exchange.ReasonInvalidRecord, nil
	case !imp.view.grant.allowsProject(line.ID):
		// Checked before existence, so a project-limited token learns
		// nothing about projects outside its allow-list.
		imp.summary.Projects.Refused++
		return exchange.ReasonProjectNotWritable, nil
	case exists:
		if imp.view.project(line.ID).level < levelWrite {
			imp.summary.Projects.Refused++
			return exchange.ReasonProjectNotWritable, nil
		}
		imp.summary.Projects.Existing++
		return "", nil
	case !imp.opts.createProjects:
		imp.summary.Projects.Refused++
		return exchange.ReasonProjectMissing, nil
	}
	if imp.opts.dryRun {
		imp.summary.Projects.Created++
		return "", nil
	}
	project := domain.Project{
		ID: line.ID, Name: line.Name, Paths: line.Paths, Aliases: line.Aliases, Kind: line.Kind,
		RepoURL: line.RepoURL, DefaultBranch: line.DefaultBranch,
	}
	if project.Name == "" {
		project.Name = project.ID
	}
	if project.Kind == "" {
		project.Kind = domain.ProjectKindOther
	}
	record, revision, err := imp.api.store.CreateProject(imp.ctx, project)
	switch {
	case err == nil:
		imp.api.publish(revision, "project", record.ID, "create")
		imp.summary.Projects.Created++
		return "", nil
	case errors.Is(err, domain.ErrConflict):
		// Created meanwhile: judge it like an existing project.
		return imp.resolveProject(line, true)
	case errors.Is(err, domain.ErrValidation):
		imp.summary.Projects.Refused++
		return exchange.ReasonInvalidRecord, nil
	default:
		return "", errors.Join(errImportStopped, err)
	}
}

// record notes one line's outcome.
func (imp *importer) record(line exchange.RecordEntry, action, reason string) {
	counts := imp.summary.Kinds[line.Kind]
	if counts == nil {
		counts = &exchange.ImportCounts{}
		imp.summary.Kinds[line.Kind] = counts
	}
	counts.Add(action)
	imp.summary.Totals.Add(action)
	imp.planStep("line", line.ProjectID, line.Kind, line.ID, action, reason)
	if len(imp.summary.Items) >= importItemsCap {
		imp.summary.ItemsTruncated = true
		return
	}
	imp.summary.Items = append(imp.summary.Items, exchange.ImportItem{
		Kind: line.Kind, ID: line.ID, ProjectID: line.ProjectID, Action: action, Reason: reason,
	})
}

func (imp *importer) importLine(line exchange.RecordEntry) error {
	if reason := imp.projects[line.ProjectID]; reason != "" {
		imp.record(line, exchange.ActionRefused, reason)
		return nil
	}
	if !importableKinds[line.Kind] {
		imp.record(line, exchange.ActionRefused, exchange.ReasonKindNotSupported)
		return nil
	}
	imp.noteDropped(line)
	if line.Kind == ports.RecordState {
		return imp.importState(line)
	}
	if strings.TrimSpace(line.ID) == "" {
		imp.record(line, exchange.ActionRefused, exchange.ReasonInvalidRecord)
		return nil
	}
	write, ok := imp.prepare(line)
	if !ok {
		imp.record(line, exchange.ActionRefused, exchange.ReasonInvalidRecord)
		return nil
	}
	if allowed, err := imp.sessionAttributed(line.ProjectID, write.provenance); err != nil {
		return errors.Join(errImportStopped, err)
	} else if !allowed {
		imp.record(line, exchange.ActionRefused, exchange.ReasonSessionNotOwned)
		return nil
	}
	stored, storedProject, err := imp.storedEntry(line.Kind, line.ID)
	switch {
	case err == nil:
		switch {
		case storedProject != line.ProjectID:
			imp.record(line, exchange.ActionConflict, exchange.ReasonOtherProject)
		case sameServerContent(line.Kind, stored, write.entry):
			imp.record(line, exchange.ActionUnchanged, "")
		default:
			imp.record(line, exchange.ActionConflict, "")
		}
		return nil
	case !errors.Is(err, domain.ErrNotFound):
		return errors.Join(errImportStopped, err)
	}
	return imp.create(line, write)
}

// noteDropped records the fields of line, set to a non-empty value, that the
// server does not store.
func (imp *importer) noteDropped(line exchange.RecordEntry) {
	raw, err := json.Marshal(line)
	if err != nil {
		return
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return
	}
	for _, name := range append(slices.Clone(lineBookkeeping), serverFields[line.Kind]...) {
		delete(fields, name)
	}
	defaultProvenance, _ := json.Marshal(domain.Provenance{}.Normalized())
	lineProvenance, _ := json.Marshal(line.Provenance.Normalized())
	for name, value := range fields {
		if emptyJSON(value) || (name == "provenance" && string(lineProvenance) == string(defaultProvenance)) {
			continue
		}
		if imp.dropped[line.Kind] == nil {
			imp.dropped[line.Kind] = map[string]bool{}
		}
		imp.dropped[line.Kind][name] = true
	}
}

// pendingWrite is one line turned into the record its create route would
// store, and that record rendered back as a line for the comparison.
type pendingWrite struct {
	note       domain.Note
	decision   domain.Decision
	attempt    domain.Attempt
	handoff    domain.Handoff
	provenance domain.Provenance
	entry      exchange.RecordEntry
}

// prepare builds the record a create route would store from line: only the
// fields that route accepts, provenance validated, texts redacted, the
// created date kept (an import is a superadmin action, S4 §10) but never in
// the future. ok is false for an invalid line.
func (imp *importer) prepare(line exchange.RecordEntry) (pendingWrite, bool) {
	provenance := line.Provenance.Normalized()
	if provenance.Validate() != nil {
		return pendingWrite{}, false
	}
	created := line.CreatedAt.UTC()
	if now := imp.api.cfg.Now().UTC(); created.After(now) {
		created = now
	}
	write := pendingWrite{provenance: provenance}
	key := [2]string{line.Kind, line.ProjectID}
	switch line.Kind {
	case ports.RecordNote:
		n := exchange.EntryNote(line)
		write.note = domain.Note{ID: n.ID, ProjectID: n.ProjectID, Title: n.Title, Body: n.Body, Tags: n.Tags,
			Permalink: n.Permalink, Provenance: provenance, CreatedAt: created}
		imp.redactions[key] += redactTexts(&write.note.Title, &write.note.Body) + redactList(write.note.Tags)
		if write.note.Validate() != nil {
			return write, false
		}
		write.entry = exchange.NoteEntry(write.note)
	case ports.RecordDecision:
		d := exchange.EntryDecision(line)
		write.decision = domain.Decision{ID: d.ID, ProjectID: d.ProjectID, Title: d.Title, Status: d.Status,
			Context: d.Context, Alternatives: d.Alternatives, Consequences: d.Consequences, Evidence: d.Evidence,
			Permalink: d.Permalink, Provenance: provenance, CreatedAt: created}
		imp.redactions[key] += redactTexts(&write.decision.Title, &write.decision.Context) +
			redactList(write.decision.Alternatives) + redactList(write.decision.Consequences) + redactList(write.decision.Evidence)
		if write.decision.Validate() != nil {
			return write, false
		}
		write.entry = exchange.DecisionEntry(write.decision)
	case ports.RecordAttempt:
		at := exchange.EntryAttempt(line)
		write.attempt = domain.Attempt{ID: at.ID, ProjectID: at.ProjectID, Title: at.Title, Hypothesis: at.Hypothesis,
			Result: at.Result, Reason: at.Reason, Permalink: at.Permalink, Provenance: provenance, CreatedAt: created}
		imp.redactions[key] += redactTexts(&write.attempt.Title, &write.attempt.Hypothesis, &write.attempt.Result, &write.attempt.Reason)
		if write.attempt.Validate() != nil {
			return write, false
		}
		write.entry = exchange.AttemptEntry(write.attempt)
	case ports.RecordHandoff:
		h := exchange.EntryHandoff(line)
		write.handoff = domain.Handoff{ID: h.ID, ProjectID: h.ProjectID, Summary: h.Summary, GitContext: h.GitContext,
			NextAction: h.NextAction, Permalink: h.Permalink, Provenance: provenance, CreatedAt: created}
		imp.redactions[key] += redactTexts(&write.handoff.Summary, &write.handoff.GitContext, &write.handoff.NextAction)
		if write.handoff.Validate() != nil {
			return write, false
		}
		write.entry = exchange.HandoffEntry(write.handoff)
	}
	return write, true
}

// sessionAttributed applies the create routes' session rule (S4 §6.2): a
// record naming a session the server knows in its project must come from
// that session's user.
func (imp *importer) sessionAttributed(projectID string, provenance domain.Provenance) (bool, error) {
	ref := strings.TrimSpace(provenance.Session)
	if ref == "" {
		return true, nil
	}
	users, err := imp.api.store.WorkSessionUsers(imp.ctx, ref, projectID)
	if err != nil {
		return false, err
	}
	return len(users) == 0 || slices.Contains(users, imp.callerID), nil
}

// storedEntry loads the stored record with id through the caller's reader
// and renders it as a line. A record the caller cannot see is not found;
// creating it then fails as a conflict.
func (imp *importer) storedEntry(kind, id string) (exchange.RecordEntry, string, error) {
	switch kind {
	case ports.RecordNote:
		record, err := imp.api.store.GetNote(imp.ctx, id)
		return exchange.NoteEntry(record.Note), record.ProjectID, err
	case ports.RecordDecision:
		record, err := imp.api.store.GetDecision(imp.ctx, id)
		return exchange.DecisionEntry(record.Decision), record.ProjectID, err
	case ports.RecordAttempt:
		record, err := imp.api.store.GetAttempt(imp.ctx, id)
		return exchange.AttemptEntry(record.Attempt), record.ProjectID, err
	default:
		record, err := imp.api.store.GetHandoff(imp.ctx, id)
		return exchange.HandoffEntry(record.Handoff), record.ProjectID, err
	}
}

func (imp *importer) create(line exchange.RecordEntry, write pendingWrite) error {
	if imp.opts.dryRun {
		imp.record(line, exchange.ActionCreate, "")
		return nil
	}
	var (
		revision domain.SyncRevision
		owner    string
		vis      domain.Visibility
		err      error
	)
	switch line.Kind {
	case ports.RecordNote:
		var stored NoteRecord
		stored, revision, err = imp.api.store.CreateNote(imp.ctx, write.note)
		owner, vis = stored.CreatedBy, stored.Visibility
	case ports.RecordDecision:
		var stored DecisionRecord
		stored, revision, err = imp.api.store.CreateDecision(imp.ctx, write.decision)
		owner, vis = stored.CreatedBy, stored.Visibility
	case ports.RecordAttempt:
		var stored AttemptRecord
		stored, revision, err = imp.api.store.CreateAttempt(imp.ctx, write.attempt)
		owner, vis = stored.CreatedBy, stored.Visibility
	default:
		var stored HandoffRecord
		stored, revision, err = imp.api.store.CreateHandoff(imp.ctx, write.handoff)
		owner, vis = stored.CreatedBy, stored.Visibility
	}
	switch {
	case err == nil:
		imp.api.publishRecord(revision, line.Kind, line.ID, "create", line.ProjectID, vis, owner)
		imp.record(line, exchange.ActionCreate, "")
	case errors.Is(err, domain.ErrConflict):
		// The id exists where the caller cannot see it.
		imp.record(line, exchange.ActionConflict, "")
	case errors.Is(err, domain.ErrValidation):
		imp.record(line, exchange.ActionRefused, exchange.ReasonInvalidRecord)
	case errors.Is(err, domain.ErrNotFound):
		imp.record(line, exchange.ActionRefused, exchange.ReasonProjectMissing)
	default:
		return errors.Join(errImportStopped, err)
	}
	return nil
}

// importState writes project state only when the project has none: state
// that differs is a conflict, never replaced. An empty state line (a local
// export writes one for every project) is unchanged.
func (imp *importer) importState(line exchange.RecordEntry) error {
	state := exchange.EntryState(line)
	state = domain.State{
		ProjectID: line.ProjectID, Goal: state.Goal, Active: state.Active, Blocked: state.Blocked,
		NextAction: state.NextAction, OpenQuestions: state.OpenQuestions, FreshUntil: state.FreshUntil,
	}
	key := [2]string{ports.RecordState, line.ProjectID}
	imp.redactions[key] += redactTexts(&state.Goal, &state.NextAction) +
		redactList(state.Active) + redactList(state.Blocked) + redactList(state.OpenQuestions)
	entry := exchange.StateEntry(state)
	if serverContentOf(ports.RecordState, entry) == serverContentOf(ports.RecordState, exchange.StateEntry(domain.State{ProjectID: line.ProjectID})) {
		imp.record(line, exchange.ActionUnchanged, exchange.ReasonEmptyState)
		return nil
	}
	stored, err := imp.api.store.GetState(imp.ctx, line.ProjectID)
	switch {
	case err == nil:
		if sameServerContent(ports.RecordState, exchange.StateEntry(stored.State), entry) {
			imp.record(line, exchange.ActionUnchanged, "")
		} else {
			imp.record(line, exchange.ActionConflict, "")
		}
		return nil
	case !errors.Is(err, domain.ErrNotFound):
		return errors.Join(errImportStopped, err)
	}
	if imp.opts.dryRun {
		imp.record(line, exchange.ActionCreate, "")
		return nil
	}
	// Create-only: state written since the read above is a conflict, never
	// overwritten.
	_, revision, err := imp.api.store.CreateStateIfAbsent(imp.ctx, state)
	switch {
	case err == nil:
		imp.api.publishProject(revision, "project_state", line.ProjectID, "put", line.ProjectID)
		imp.record(line, exchange.ActionCreate, "")
	case errors.Is(err, domain.ErrConflict):
		imp.record(line, exchange.ActionConflict, "")
	case errors.Is(err, domain.ErrValidation):
		imp.record(line, exchange.ActionRefused, exchange.ReasonInvalidRecord)
	case errors.Is(err, domain.ErrNotFound):
		imp.record(line, exchange.ActionRefused, exchange.ReasonProjectMissing)
	default:
		return errors.Join(errImportStopped, err)
	}
	return nil
}

// sameServerContent compares two lines of kind by the fields the server
// stores.
func sameServerContent(kind string, stored, line exchange.RecordEntry) bool {
	return serverContentOf(kind, stored) == serverContentOf(kind, line)
}

// serverContentOf renders the stored fields of a line (serverFields) as
// canonical JSON: texts with LF line ends, provenance normalized, times at
// the microsecond the database keeps.
func serverContentOf(kind string, entry exchange.RecordEntry) string {
	raw, err := json.Marshal(entry)
	if err != nil {
		return ""
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	kept := map[string]any{}
	for _, name := range serverFields[kind] {
		if value, ok := fields[name]; ok {
			kept[name] = value
		}
	}
	if _, ok := kept["provenance"]; ok || slices.Contains(serverFields[kind], "provenance") {
		kept["provenance"] = entry.Provenance.Normalized()
	}
	if !entry.FreshUntil.IsZero() && kind == ports.RecordState {
		kept["freshUntil"] = entry.FreshUntil.UTC().Truncate(time.Microsecond)
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return ""
	}
	return string(out)
}

// emptyJSON reports whether a decoded JSON value carries nothing: null, a
// zero scalar, an empty string, or a list or object of empty values. A zero
// timestamp counts as empty.
func emptyJSON(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case bool:
		return !typed
	case float64:
		return typed == 0
	case string:
		return typed == "" || typed == "0001-01-01T00:00:00Z"
	case []any:
		for _, item := range typed {
			if !emptyJSON(item) {
				return false
			}
		}
		return true
	case map[string]any:
		for _, item := range typed {
			if !emptyJSON(item) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
