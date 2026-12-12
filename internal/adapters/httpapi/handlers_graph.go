package httpapi

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// GET /v1/graph (S4 §10): the knowledge graph of S3 §7, built on the server
// from what the caller may read.
//
// Order of filters, so that nothing hidden can show through: the store's
// visibility filter (the reader of the request) and the token's project
// allow-list apply to every listing; the project ACL decides which projects
// are walked; the scope keeps the subject's own records; only then are
// nodes and edges assembled and the node and edge caps applied. An edge is
// kept only when both ends are nodes of the answer, so a link or relation to
// a hidden record leaves no id behind, and stats.dangling_edges is never
// reported (its count would tell that hidden records exist).
//
// Scopes: me (default) and project:<id> for every reader; user:<id> of
// another user and org need records.read_others_private (an admin) and
// write access-audit rows: one graph row naming the subject for user:<id>,
// plus the usual rows for the private records of other users in the answer.
// The audit fails closed. Admin scopes add user and machine nodes.

const (
	// graphDefaultNodes and graphMaxNodes bound the node cap (limit).
	graphDefaultNodes = 2000
	graphMaxNodes     = 5000
	// graphPageSize is the page of every listing the graph walks.
	graphPageSize = 500
	// privateReadKindGraph is the access-audit kind of an admin's graph of
	// another user.
	privateReadKindGraph = "graph"
)

// Scopes of GET /v1/graph.
const (
	graphScopeMe      = "me"
	graphScopeUser    = "user"
	graphScopeProject = "project"
	graphScopeOrg     = "org"
)

// graphMaxCandidates bounds the records, relations, sessions and takeaways
// one request reads; past it the answer is truncated. A variable only so
// tests can lower it.
var graphMaxCandidates = 50000

// errGraphCandidateCap stops a walk that reached graphMaxCandidates.
var errGraphCandidateCap = errors.New("graph candidate cap reached")

// graphRequest is the parsed query of GET /v1/graph.
type graphRequest struct {
	scope string
	// subject is the user of me and user:<id>; empty for project and org.
	subject string
	// projectID is the project of project:<id>.
	projectID string
	kinds     []string
	since     time.Time
	until     time.Time
	limit     int
	// people adds user and machine nodes (admin scopes).
	people bool
}

// getGraph serves GET /v1/graph.
func (a *API) getGraph(w http.ResponseWriter, r *http.Request) {
	req, ok := a.graphRequest(w, r)
	if !ok {
		return
	}
	view, err := a.accessView(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	builder := &graphBuilder{api: a, ctx: r.Context(), req: req, view: view, access: map[string]privateRead{}}
	if err := builder.collect(); err != nil {
		a.writeError(w, r, err)
		return
	}
	graph := builder.build()
	if !a.allowPrivateReads(w, r, privateReadList, builder.privateReads(graph)) {
		return
	}
	writeJSON(w, http.StatusOK, graph)
}

// graphRequest parses and authorises the query. It writes the error and
// returns false when the request is refused.
func (a *API) graphRequest(w http.ResponseWriter, r *http.Request) (graphRequest, bool) {
	principal, _ := principalFrom(r.Context())
	req := graphRequest{limit: graphDefaultNodes}
	if err := req.parse(r); err != nil {
		a.writeError(w, r, err)
		return req, false
	}
	switch req.scope {
	case graphScopeMe:
		req.subject = principal.User.ID
	case graphScopeUser:
		if req.subject == principal.User.ID {
			req.scope = graphScopeMe
			break
		}
		// Order: the capability first (403, so a member learns nothing about
		// which users exist), then the subject's existence (404), then the
		// reason (400), as for a record: a missing one is 404 whatever the
		// headers say.
		if !callerCan(r.Context(), domain.CapReadOthersPrivate) {
			writeErrorCode(w, http.StatusForbidden, "forbidden", "the graph of another user needs an admin")
			return req, false
		}
		if _, err := a.store.GetUser(r.Context(), req.subject); err != nil {
			a.writeError(w, r, err)
			return req, false
		}
		if !a.requireAccessReason(w, r) {
			return req, false
		}
		req.people = true
	case graphScopeOrg:
		if !callerCan(r.Context(), domain.CapReadOthersPrivate) {
			writeErrorCode(w, http.StatusForbidden, "forbidden", "the organisation graph needs an admin")
			return req, false
		}
		if !a.requireAccessReason(w, r) {
			return req, false
		}
		req.people = true
	case graphScopeProject:
		if _, ok := a.requireProject(w, r, req.projectID, levelRead); !ok {
			return req, false
		}
	}
	return req, true
}

// requireAccessReason applies access.require_reason to an admin read of
// other users' data that is not a read by id (the admin graph scopes, admin
// hook health): with the setting on, a request without X-Access-Reason is
// refused with 400 access_reason_required; the reason goes into the audit
// rows. It writes the refusal and returns false.
func (a *API) requireAccessReason(w http.ResponseWriter, r *http.Request) bool {
	values, err := a.settingValues(r.Context())
	if err != nil {
		writePrivateReadRefusal(w, errAccessAuditUnavailable)
		return false
	}
	if values.Bool(domain.SettingRequireReason) && accessReason(r) == "" {
		writePrivateReadRefusal(w, errAccessReasonRequired)
		return false
	}
	return true
}

func (req *graphRequest) parse(r *http.Request) error {
	scope := queryString(r, "scope")
	switch {
	case scope == "" || scope == graphScopeMe:
		req.scope = graphScopeMe
	case scope == graphScopeOrg:
		req.scope = graphScopeOrg
	case strings.HasPrefix(scope, graphScopeUser+":") && len(scope) > len(graphScopeUser)+1:
		req.scope, req.subject = graphScopeUser, strings.TrimPrefix(scope, graphScopeUser+":")
	case strings.HasPrefix(scope, graphScopeProject+":") && len(scope) > len(graphScopeProject)+1:
		req.scope, req.projectID = graphScopeProject, strings.TrimPrefix(scope, graphScopeProject+":")
	default:
		return domain.NewValidationError("scope", "must be me, user:<id>, project:<id> or org")
	}
	kinds, err := parseServerGraphKinds(r.URL.Query()["kinds"])
	if err != nil {
		return err
	}
	req.kinds = kinds
	if req.since, err = graphTimeParam(r, "since"); err != nil {
		return err
	}
	if req.until, err = graphTimeParam(r, "until"); err != nil {
		return err
	}
	if !req.since.IsZero() && !req.until.IsZero() && req.until.Before(req.since) {
		return domain.NewValidationError("until", "must not be before since")
	}
	if raw := queryString(r, "limit"); raw != "" {
		limit := queryInt(r, "limit")
		if limit < 1 || limit > graphMaxNodes {
			return domain.NewValidationError("limit", "must be between 1 and 5000")
		}
		req.limit = limit
	}
	return nil
}

// parseServerGraphKinds accepts the kinds of the local export plus user and
// machine, comma-separated or repeated.
func parseServerGraphKinds(values []string) ([]string, error) {
	var local, people []string
	for _, value := range values {
		for _, kind := range strings.Split(value, ",") {
			kind = strings.ToLower(strings.TrimSpace(kind))
			switch {
			case kind == domain.GraphNodeUser || kind == domain.GraphNodeMachine:
				if !slices.Contains(people, kind) {
					people = append(people, kind)
				}
			case kind != "":
				local = append(local, kind)
			}
		}
	}
	kinds, err := domain.ParseGraphKinds(local)
	if err != nil {
		return nil, err
	}
	return append(kinds, people...), nil
}

func graphTimeParam(r *http.Request, name string) (time.Time, error) {
	raw := queryString(r, name)
	if raw == "" {
		return time.Time{}, nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, domain.NewValidationError(name, "must be an RFC 3339 time")
	}
	return value.UTC(), nil
}

// graphBuilder collects the candidate nodes and edges of one request.
type graphBuilder struct {
	api  *API
	ctx  context.Context
	req  graphRequest
	view accessView

	nodes []domain.GraphNode
	edges []domain.GraphEdge
	// access maps a node id to the private read it is when an admin reads
	// another user's private data (only private nodes of other users).
	access map[string]privateRead
	// tags holds one tag node per key.
	tags map[string]graphTagNode
	// candidates counts what the walk read; truncated is set when it
	// stopped at graphMaxCandidates.
	candidates int
	truncated  bool
	// sessionUsers and sessionMachines remember the owners of the session
	// nodes for the user and machine nodes of an admin scope.
	sessionUsers    map[string][]string
	sessionMachines map[string][]string
}

type graphTagNode struct{ label, project string }

func (b *graphBuilder) wants(kind string) bool {
	return len(b.req.kinds) == 0 || slices.Contains(b.req.kinds, kind)
}

// mine reports whether an owned item belongs to the scope's subject; project
// and org keep everything the caller reads.
func (b *graphBuilder) mine(owner string) bool {
	return b.req.subject == "" || owner == b.req.subject
}

// inWindow applies since (changed at or after) and until (created at or
// before).
func (b *graphBuilder) inWindow(created, changed time.Time) bool {
	if changed.IsZero() {
		changed = created
	}
	if !b.req.since.IsZero() && changed.Before(b.req.since) {
		return false
	}
	return b.req.until.IsZero() || !created.After(b.req.until)
}

// count charges one candidate; past the cap the walk stops.
func (b *graphBuilder) count() error {
	if b.candidates >= graphMaxCandidates {
		b.truncated = true
		return errGraphCandidateCap
	}
	b.candidates++
	return nil
}

func (b *graphBuilder) addNode(kind, id, label, project string, ts time.Time) {
	if !b.wants(kind) {
		return
	}
	if label == "" {
		label = kind
	}
	b.nodes = append(b.nodes, domain.GraphNode{ID: id, Kind: kind, Label: label, Project: project, TS: ts})
}

func (b *graphBuilder) addEdge(from, to, kind, status string) {
	b.edges = append(b.edges, domain.GraphEdge{From: from, To: to, Type: kind, Status: status})
}

// notePrivate remembers a node that is another user's private data.
func (b *graphBuilder) notePrivate(kind, id string, visibility domain.Visibility, owner string) {
	if ports.RecordReaderFromContext(b.ctx).ReadsOthersPrivate(visibility, owner) {
		b.access[id] = privateRead{Kind: kind, ID: id, OwnerID: owner}
	}
}

// collect walks the readable projects of the scope.
func (b *graphBuilder) collect() error {
	projects, err := b.projects()
	if err != nil {
		return err
	}
	b.tags = map[string]graphTagNode{}
	b.sessionUsers, b.sessionMachines = map[string][]string{}, map[string][]string{}
	for _, project := range projects {
		if err := b.collectProject(project); err != nil {
			if errors.Is(err, errGraphCandidateCap) {
				break
			}
			return err
		}
	}
	b.flushTags()
	if b.req.people {
		return b.collectPeople()
	}
	return nil
}

// projects lists the projects the walk covers: the one of project:<id>, else
// every project the caller reads through the project ACL and the token's
// allow-list. An org record of a project the caller cannot read is not part
// of the graph: like the routes addressed by project, the graph keeps the
// project gate, so it never names a restricted project.
func (b *graphBuilder) projects() ([]domain.Project, error) {
	if b.req.scope == graphScopeProject {
		project, err := b.api.store.GetProject(b.ctx, b.req.projectID)
		if err != nil {
			return nil, err
		}
		return []domain.Project{project.Project}, nil
	}
	records, err := b.api.store.ListProjects(b.ctx)
	if err != nil {
		return nil, err
	}
	out := make([]domain.Project, 0, len(records))
	for _, record := range records {
		if b.view.project(record.ID).level >= levelRead {
			out = append(out, record.Project)
		}
	}
	slices.SortFunc(out, func(x, y domain.Project) int { return strings.Compare(x.ID, y.ID) })
	return out, nil
}

// collectProject adds one project with its records, relations, sessions and
// takeaways.
func (b *graphBuilder) collectProject(project domain.Project) error {
	projectNode := domain.GraphProjectIDPrefix + project.ID
	b.addNode(domain.GraphNodeProject, projectNode, domain.GraphLabel(valueOrDefault(project.Name, project.ID)), project.ID, graphTime(project.CreatedAt))
	sessions, err := b.sessions(project.ID)
	if err != nil {
		return err
	}
	written := graphSessionsByAttribution(sessions)
	walkers := []func(string, string, map[string][]string) error{b.notes, b.decisions, b.attempts, b.handoffs}
	for _, walk := range walkers {
		if err := walk(project.ID, projectNode, written); err != nil {
			return err
		}
	}
	for _, session := range sessions {
		b.addSession(project.ID, projectNode, session)
	}
	if err := b.relations(project.ID); err != nil {
		return err
	}
	return b.takeaways(project.ID, projectNode, written)
}

// graphRecord is what the graph needs of one knowledge record.
type graphRecord struct {
	kind       string
	id         string
	title      string
	owner      string
	visibility domain.Visibility
	provenance domain.Provenance
	validity   domain.Validity
	created    time.Time
	changed    time.Time
	texts      []string
	tags       []string
}

// addRecord adds a record node with its project, supersedes, link, session
// and tag edges, unless the scope, the window or the default filters (no
// quarantined or superseded records, as in the local export) leave it out.
func (b *graphBuilder) addRecord(projectID, projectNode string, record graphRecord, written map[string][]string) {
	if !b.mine(record.owner) || record.provenance.Quarantined() {
		return
	}
	if !(domain.ValidityFilter{}).Allows(record.validity, record.created, b.api.cfg.Now()) {
		return
	}
	if !b.inWindow(record.created, record.changed) {
		return
	}
	b.addNode(record.kind, record.id, domain.GraphLabel(record.title), projectID, graphTime(record.created))
	b.notePrivate(record.kind, record.id, record.visibility, record.owner)
	b.addEdge(record.id, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
	if supersedes := strings.TrimSpace(record.validity.Supersedes); supersedes != "" {
		b.addEdge(record.id, supersedes, string(domain.RelationSupersedes), domain.GraphStatusAccepted)
	}
	for _, text := range record.texts {
		for _, link := range domain.ParseRecordLinks(text) {
			// Server ids are unique across projects, so the target id
			// alone names the node.
			b.addEdge(record.id, link.ID, domain.GraphEdgeLinks, domain.GraphStatusAccepted)
		}
	}
	for _, session := range written[graphAttributionKey(record.provenance.Harness, record.provenance.Session)] {
		b.addEdge(record.id, session, domain.GraphEdgeWrittenIn, domain.GraphStatusAccepted)
	}
	b.addTags(projectID, record.id, record.tags)
}

func (b *graphBuilder) addTags(projectID, from string, tags []string) {
	tagProject := projectID
	if b.req.scope != graphScopeProject {
		tagProject = ""
	}
	for _, tag := range tags {
		key := domain.GraphTagKey(tag)
		if key == "" {
			continue
		}
		id := domain.GraphTagIDPrefix + key
		label := domain.GraphLabel(tag)
		if seen, ok := b.tags[id]; !ok || label < seen.label {
			b.tags[id] = graphTagNode{label: label, project: tagProject}
		}
		b.addEdge(from, id, domain.GraphEdgeTagged, domain.GraphStatusAccepted)
	}
}

func (b *graphBuilder) flushTags() {
	ids := make([]string, 0, len(b.tags))
	for id := range b.tags {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		b.addNode(domain.GraphNodeTag, id, b.tags[id].label, b.tags[id].project, time.Time{})
	}
}

// pageAll calls fetch with growing offsets until a page is short.
func pageAll(fetch func(offset int) (int, error)) error {
	for offset := 0; ; offset += graphPageSize {
		n, err := fetch(offset)
		if err != nil {
			return err
		}
		if n < graphPageSize {
			return nil
		}
	}
}

func (b *graphBuilder) notes(projectID, projectNode string, written map[string][]string) error {
	if !b.wants(domain.GraphNodeNote) {
		return nil
	}
	return pageAll(func(offset int) (int, error) {
		items, err := b.api.store.ListNotes(b.ctx, b.listOptions(projectID, offset))
		for _, item := range items {
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addRecord(projectID, projectNode, graphRecord{
				kind: domain.GraphNodeNote, id: item.ID, title: item.Title, owner: item.CreatedBy, visibility: item.Visibility,
				provenance: item.Provenance, validity: item.Validity, created: item.CreatedAt,
				changed: latest(item.ContentUpdatedAt, item.UpdatedAt), texts: []string{item.Body}, tags: item.Tags,
			}, written)
		}
		return len(items), err
	})
}

func (b *graphBuilder) decisions(projectID, projectNode string, written map[string][]string) error {
	if !b.wants(domain.GraphNodeDecision) {
		return nil
	}
	return pageAll(func(offset int) (int, error) {
		items, err := b.api.store.ListDecisions(b.ctx, b.listOptions(projectID, offset))
		for _, item := range items {
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addRecord(projectID, projectNode, graphRecord{
				kind: domain.GraphNodeDecision, id: item.ID, title: item.Title, owner: item.CreatedBy, visibility: item.Visibility,
				provenance: item.Provenance, validity: item.Validity, created: item.CreatedAt,
				changed: latest(item.ContentUpdatedAt, item.UpdatedAt),
				texts:   []string{item.Context, strings.Join(item.Alternatives, "\n"), strings.Join(item.Consequences, "\n"), strings.Join(item.Evidence, "\n")},
			}, written)
		}
		return len(items), err
	})
}

func (b *graphBuilder) attempts(projectID, projectNode string, written map[string][]string) error {
	if !b.wants(domain.GraphNodeAttempt) {
		return nil
	}
	return pageAll(func(offset int) (int, error) {
		items, err := b.api.store.ListAttempts(b.ctx, b.listOptions(projectID, offset))
		for _, item := range items {
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addRecord(projectID, projectNode, graphRecord{
				kind: domain.GraphNodeAttempt, id: item.ID, title: item.Title, owner: item.CreatedBy, visibility: item.Visibility,
				provenance: item.Provenance, validity: item.Validity, created: item.CreatedAt,
				changed: latest(item.ContentUpdatedAt, item.UpdatedAt), texts: []string{item.Hypothesis, item.Result, item.Reason},
			}, written)
		}
		return len(items), err
	})
}

func (b *graphBuilder) handoffs(projectID, projectNode string, written map[string][]string) error {
	if !b.wants(domain.GraphNodeHandoff) {
		return nil
	}
	return pageAll(func(offset int) (int, error) {
		items, err := b.api.store.ListHandoffs(b.ctx, b.listOptions(projectID, offset))
		for _, item := range items {
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addRecord(projectID, projectNode, graphRecord{
				kind: domain.GraphNodeHandoff, id: item.ID, title: item.Summary, owner: item.CreatedBy, visibility: item.Visibility,
				provenance: item.Provenance, validity: item.Validity, created: item.CreatedAt,
				changed: latest(item.ContentUpdatedAt, item.UpdatedAt), texts: []string{item.Summary, item.NextAction},
			}, written)
		}
		return len(items), err
	})
}

// listOptions reads one page of a project's records; me and user:<id> ask
// the store for the subject's records only, so other users' records never
// spend the candidate budget.
func (b *graphBuilder) listOptions(projectID string, offset int) ListOptions {
	return ListOptions{ProjectID: projectID, CreatedBy: b.req.subject, Limit: graphPageSize, Offset: offset}
}

// relations adds the typed relations of the project (accepted and pending;
// rejected ones are never exported), each charged to the candidate budget.
// Their ends become edges only when both are nodes of the answer.
func (b *graphBuilder) relations(projectID string) error {
	return pageAll(func(offset int) (int, error) {
		items, err := b.api.store.ListRelations(b.ctx, ports.ServerRelationFilter{
			ProjectID: projectID, Statuses: []domain.RelationStatus{domain.RelationAccepted, domain.RelationPending},
			Limit: graphPageSize, Offset: offset,
		})
		for _, item := range items {
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addEdge(item.FromID, item.ToID, string(item.Relation), string(item.Status))
		}
		return len(items), err
	})
}

// sessions lists the project sessions the caller reads. Like GET
// /v1/sessions, a reader without records.read_others_private sees only its
// own sessions.
func (b *graphBuilder) sessions(projectID string) ([]ports.WorkSession, error) {
	if !b.wants(domain.GraphNodeSession) && !b.wants(domain.GraphNodeUser) && !b.wants(domain.GraphNodeMachine) {
		return nil, nil
	}
	principal, _ := principalFrom(b.ctx)
	filter := ports.WorkSessionFilter{ProjectID: projectID, UserID: b.req.subject, Limit: graphPageSize}
	if !ports.RecordReaderFromContext(b.ctx).OthersPrivate {
		filter.UserID = principal.User.ID
	}
	if b.view.grant.projectLimited() {
		filter.AllowedProjects = slices.Clone(b.view.grant.projects)
	}
	var out []ports.WorkSession
	err := pageAll(func(offset int) (int, error) {
		filter.Offset = offset
		items, err := b.api.store.ListWorkSessions(b.ctx, filter)
		for _, item := range items {
			if !sessionReadable(b.view, principal.User.ID, item) || !b.inWindow(item.StartedAt, item.UpdatedAt) {
				continue
			}
			if err := b.count(); err != nil {
				return 0, err
			}
			out = append(out, item)
		}
		return len(items), err
	})
	return out, err
}

// addSession adds a session node. Its label is the harness and the start
// date only: machine, user, model and git paths never leave the server in a
// session node (S3 §7).
func (b *graphBuilder) addSession(projectID, projectNode string, session ports.WorkSession) {
	if !b.mine(session.UserID) {
		return
	}
	label := domain.GraphLabel(session.Harness + " " + session.StartedAt.UTC().Format(time.DateOnly))
	b.addNode(domain.GraphNodeSession, session.ID, label, projectID, graphTime(session.StartedAt))
	b.notePrivate(privateReadKindSession, session.ID, session.Visibility, session.UserID)
	b.addEdge(session.ID, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
	if b.req.people {
		b.sessionUsers[session.UserID] = append(b.sessionUsers[session.UserID], session.ID)
		if session.MachineID != "" {
			b.sessionMachines[session.MachineID] = append(b.sessionMachines[session.MachineID], session.ID)
		}
	}
}

// takeaways adds the accepted takeaways of the project with their evidence
// edges (commit evidence is not a node).
func (b *graphBuilder) takeaways(projectID, projectNode string, written map[string][]string) error {
	if !b.wants(domain.GraphNodeTakeaway) {
		return nil
	}
	principal, _ := principalFrom(b.ctx)
	filter := ports.ServerTakeawayFilter{
		CallerID: principal.User.ID, ProjectID: projectID, Status: domain.TakeawayAccepted,
		Unreadable: b.view.unreadable(), Limit: graphPageSize,
	}
	if b.view.grant.projectLimited() {
		filter.Allowed, filter.NoGlobal = slices.Clone(b.view.grant.projects), true
	}
	return pageAll(func(offset int) (int, error) {
		filter.Offset = offset
		items, err := b.api.store.ListTakeaways(b.ctx, filter)
		for _, item := range items {
			if item.ProjectID != projectID || !b.mine(item.CreatedBy) || !b.inWindow(item.CreatedAt, item.UpdatedAt) {
				continue
			}
			if err := b.count(); err != nil {
				return 0, err
			}
			b.addNode(domain.GraphNodeTakeaway, item.ID, domain.GraphLabel(item.Recommendation), projectID, graphTime(item.CreatedAt))
			b.notePrivate(ports.RecordTakeaway, item.ID, item.Visibility, item.CreatedBy)
			b.addEdge(item.ID, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
			for _, evidence := range item.Evidence {
				if evidence.Kind != domain.TakeawayEvidenceCommit {
					b.addEdge(item.ID, evidence.ID, domain.GraphEdgeEvidence, domain.GraphStatusAccepted)
				}
			}
			for _, session := range written[graphAttributionKey(item.Harness, item.Session)] {
				b.addEdge(item.ID, session, domain.GraphEdgeWrittenIn, domain.GraphStatusAccepted)
			}
		}
		return len(items), err
	})
}

// collectPeople adds, for an admin scope, a node per user and enrolled
// machine behind the session nodes, with user → session (owns) and
// machine → session (ran) edges.
func (b *graphBuilder) collectPeople() error {
	if len(b.sessionUsers) == 0 {
		return nil
	}
	if b.wants(domain.GraphNodeUser) {
		users, err := b.api.store.ListUsers(b.ctx)
		if err != nil {
			return err
		}
		for _, user := range users {
			sessions, ok := b.sessionUsers[user.ID]
			if !ok {
				continue
			}
			id := domain.GraphUserIDPrefix + user.ID
			b.addNode(domain.GraphNodeUser, id, domain.GraphLabel(valueOrDefault(user.DisplayName, user.Login)), "", graphTime(user.CreatedAt))
			for _, session := range sessions {
				b.addEdge(id, session, domain.GraphEdgeOwns, domain.GraphStatusAccepted)
			}
		}
	}
	if !b.wants(domain.GraphNodeMachine) || len(b.sessionMachines) == 0 {
		return nil
	}
	return pageAll(func(offset int) (int, error) {
		machines, err := b.api.store.ListMachines(b.ctx, MachineFilter{UserID: b.req.subject, Limit: graphPageSize, Offset: offset})
		for _, machine := range machines {
			sessions, ok := b.sessionMachines[machine.ID]
			if !ok {
				continue
			}
			id := domain.GraphMachineIDPrefix + machine.ID
			b.addNode(domain.GraphNodeMachine, id, domain.GraphLabel(valueOrDefault(machine.Name, machine.ID)), "", graphTime(machine.FirstSeen))
			for _, session := range sessions {
				b.addEdge(id, session, domain.GraphEdgeRan, domain.GraphStatusAccepted)
			}
		}
		return len(machines), err
	})
}

// build assembles the answer: the node cap after every filter, the edge cap
// of the local export, no dangling-edge count.
func (b *graphBuilder) build() domain.KnowledgeGraph {
	opts := domain.GraphBuildOptions{
		MaxNodes: b.req.limit, MaxEdges: domain.GraphEdgeCap(b.req.limit),
		DropIsolatedKinds: []string{domain.GraphNodeTag},
	}
	if len(b.req.kinds) > 0 || !b.req.since.IsZero() || !b.req.until.IsZero() || b.req.subject != "" {
		// A filtered or personal graph keeps only the projects it reaches.
		opts.DropIsolatedKinds = append(opts.DropIsolatedKinds, domain.GraphNodeProject)
	}
	graph := domain.BuildKnowledgeGraph(b.nodes, b.edges, opts)
	graph.Stats.DanglingEdges = 0
	graph.Truncated = graph.Truncated || b.truncated
	if b.wants(domain.GraphNodeIdea) {
		// Ideas stay on the machines (S4 §11).
		graph.Stats.UnavailableKinds = []string{domain.GraphNodeIdea}
	}
	return graph
}

// privateReads lists the audited reads of the answer: the private nodes of
// other users it returns and, for user:<id>, the graph of that user.
func (b *graphBuilder) privateReads(graph domain.KnowledgeGraph) []privateRead {
	var reads []privateRead
	if b.req.scope == graphScopeUser {
		reads = append(reads, privateRead{Kind: privateReadKindGraph, ID: domain.GraphUserIDPrefix + b.req.subject, OwnerID: b.req.subject})
	}
	for _, node := range graph.Nodes {
		if read, ok := b.access[node.ID]; ok {
			reads = append(reads, read)
		}
	}
	return reads
}

// graphSessionsByAttribution maps (harness, native session id) to the
// session ids that carry it.
func graphSessionsByAttribution(sessions []ports.WorkSession) map[string][]string {
	out := make(map[string][]string, len(sessions))
	for _, session := range sessions {
		if session.NativeID == "" {
			continue
		}
		key := session.Harness + "\x00" + session.NativeID
		out[key] = append(out[key], session.ID)
	}
	return out
}

// graphAttributionKey is the graphSessionsByAttribution key of a record's
// attribution, "" when it names no session. The harness is turned into the
// session slug the way the engine does (app.SessionHarnessSlug).
func graphAttributionKey(harness, native string) string {
	native = strings.TrimSpace(native)
	if native == "" {
		return ""
	}
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		case r >= 'A' && r <= 'Z':
			return unicode.ToLower(r)
		default:
			return '-'
		}
	}, strings.TrimSpace(harness))
	slug = strings.Trim(slug, "-")
	if len(slug) > domain.MaxSessionHarnessBytes {
		slug = strings.TrimRight(slug[:domain.MaxSessionHarnessBytes], "-")
	}
	if domain.ValidateSessionHarness(slug) != nil {
		return ""
	}
	return slug + "\x00" + native
}

func graphTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC()
}

func latest(times ...time.Time) time.Time {
	var out time.Time
	for _, t := range times {
		if t.After(out) {
			out = t
		}
	}
	return out
}

func valueOrDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}
