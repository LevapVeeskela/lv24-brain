package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// KnowledgeGraphOptions selects what KnowledgeGraph exports (spec S3 §7).
type KnowledgeGraphOptions struct {
	// ProjectID exports one project (id, alias or path). Empty exports every
	// project, and every record, session and takeaway node id is then
	// qualified as "<project>/<id>" because record ids are unique per project
	// only.
	ProjectID string
	// AllowedProjects restricts an all-projects export to these project ids
	// (the token allowlist of the local API). It does not apply to ProjectID:
	// the caller checks an explicit project itself.
	AllowedProjects []string
	// Kinds keeps only these node kinds (domain.KnowledgeGraphNodeKinds);
	// empty keeps every kind.
	Kinds []string
	// Since keeps records, sessions and takeaways that changed at or after
	// it. Project and tag nodes then stay only when an edge reaches them.
	Since time.Time
	// MaxNodes caps the node count (0 = no cap); see domain.BuildKnowledgeGraph
	// for the ranking.
	MaxNodes int
	// IncludeSuperseded also exports records whose validity ended.
	IncludeSuperseded bool
	// IncludeUnreviewed also exports quarantined records (unreviewed agent,
	// connector or import writes) and proposed takeaways, which are left out
	// by default like in agent context (only accepted takeaways reach it).
	IncludeUnreviewed bool
}

// KnowledgeGraph exports projects, curated records (notes, decisions,
// attempts, handoffs, ideas), sessions, takeaways and tags as one graph with
// typed relations, [[id]] links, written_in, evidence, in_project and tagged
// edges. Memos and the project state are never exported; rejected relations,
// rejected or retired takeaways, global takeaways and commit evidence are
// left out. Each project costs one listing per kind, so the export is linear
// in the number of records. A node limit also caps edges at
// domain.GraphEdgeCap. Sessions and takeaways need their local stores; when a
// requested kind has no store (server mode) it is listed in
// stats.unavailable_kinds instead of silently missing.
func (a *App) KnowledgeGraph(ctx context.Context, opts KnowledgeGraphOptions) (domain.KnowledgeGraph, error) {
	if err := a.requireStore(); err != nil {
		return domain.KnowledgeGraph{}, err
	}
	kinds, err := domain.ParseGraphKinds(opts.Kinds)
	if err != nil {
		return domain.KnowledgeGraph{}, err
	}
	if opts.MaxNodes < 0 {
		return domain.KnowledgeGraph{}, domain.NewValidationError("max_nodes", "must not be negative")
	}
	projects, err := a.graphProjects(ctx, opts)
	if err != nil {
		return domain.KnowledgeGraph{}, err
	}
	collector := &graphCollector{
		opts: opts, kinds: kinds, qualify: strings.TrimSpace(opts.ProjectID) == "",
		filter: archiveFilter(time.Time{}, opts.IncludeSuperseded), now: a.now(),
		projectIDs: map[string]string{}, tags: map[string]graphTag{},
	}
	collector.resolveProject = func(selector string) string { return a.graphProjectID(ctx, collector, selector) }
	for _, project := range projects {
		if err := a.collectProjectGraph(ctx, collector, project); err != nil {
			return domain.KnowledgeGraph{}, err
		}
	}
	collector.flushTags()
	build := domain.GraphBuildOptions{
		MaxNodes: opts.MaxNodes, MaxEdges: domain.GraphEdgeCap(opts.MaxNodes),
		DropIsolatedKinds: []string{domain.GraphNodeTag},
	}
	if len(kinds) > 0 || !opts.Since.IsZero() {
		build.DropIsolatedKinds = append(build.DropIsolatedKinds, domain.GraphNodeProject)
	}
	graph := domain.BuildKnowledgeGraph(collector.nodes, collector.edges, build)
	graph.Stats.UnavailableKinds = a.unavailableGraphKinds(collector)
	return graph, nil
}

// unavailableGraphKinds lists the requested kinds this brain has no store
// for: sessions and takeaways live in the local data directory only.
func (a *App) unavailableGraphKinds(c *graphCollector) []string {
	var out []string
	if c.wants(domain.GraphNodeSession) && a.deps.Sessions == nil {
		out = append(out, domain.GraphNodeSession)
	}
	if c.wants(domain.GraphNodeTakeaway) && a.deps.Takeaways == nil {
		out = append(out, domain.GraphNodeTakeaway)
	}
	return out
}

// graphProjectID resolves a link's project selector (id or alias) to the
// project id, once per selector; an unknown project keeps the selector, so
// its links stay dangling.
func (a *App) graphProjectID(ctx context.Context, c *graphCollector, selector string) string {
	if id, ok := c.projectIDs[selector]; ok {
		return id
	}
	id := selector
	if project, ok, err := a.LookupProject(ctx, selector); err == nil && ok {
		id = project.ID
	}
	c.projectIDs[selector] = id
	return id
}

// graphProjects resolves the exported projects, sorted by id.
func (a *App) graphProjects(ctx context.Context, opts KnowledgeGraphOptions) ([]domain.Project, error) {
	if strings.TrimSpace(opts.ProjectID) != "" {
		project, err := a.ensureProject(ctx, opts.ProjectID, false)
		if err != nil {
			return nil, err
		}
		return []domain.Project{project}, nil
	}
	projects, err := a.deps.Store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	if len(opts.AllowedProjects) > 0 {
		projects = slices.DeleteFunc(slices.Clone(projects), func(project domain.Project) bool {
			return !slices.Contains(opts.AllowedProjects, project.ID)
		})
	}
	slices.SortFunc(projects, func(x, y domain.Project) int { return strings.Compare(x.ID, y.ID) })
	return projects, nil
}

// graphCollector accumulates candidate nodes and edges; BuildKnowledgeGraph
// drops the edges whose ends were not exported.
type graphCollector struct {
	opts    KnowledgeGraphOptions
	kinds   []string
	qualify bool
	filter  domain.ValidityFilter
	now     time.Time
	nodes   []domain.GraphNode
	edges   []domain.GraphEdge
	// resolveProject maps a link's project selector to a project id;
	// projectIDs caches it.
	resolveProject func(string) string
	projectIDs     map[string]string
	// tags holds one node per tag key until flushTags.
	tags map[string]graphTag
}

// graphTag is a pending tag node: the label is the smallest spelling seen,
// so the label does not depend on listing order.
type graphTag struct {
	label, project string
}

func (c *graphCollector) wants(kind string) bool {
	return len(c.kinds) == 0 || slices.Contains(c.kinds, kind)
}

// nodeID is the id of a record, session or takeaway node of projectID.
func (c *graphCollector) nodeID(projectID, id string) string {
	if c.qualify {
		return projectID + "/" + id
	}
	return id
}

// linkTargetID is the node id of a [[...]] target. A target in another
// project is always qualified, so in a one-project export it can never be
// mistaken for a record of the same id in the exported project.
func (c *graphCollector) linkTargetID(ownerID, targetProject, id string) string {
	if c.resolveProject != nil {
		targetProject = c.resolveProject(targetProject)
	}
	if targetProject == ownerID {
		return c.nodeID(ownerID, id)
	}
	return targetProject + "/" + id
}

func (c *graphCollector) addNode(kind, id, label, projectID string, ts time.Time) {
	if !c.wants(kind) {
		return
	}
	if label == "" {
		label = kind
	}
	if !ts.IsZero() {
		ts = ts.UTC()
	}
	c.nodes = append(c.nodes, domain.GraphNode{ID: id, Kind: kind, Label: label, Project: projectID, TS: ts})
}

func (c *graphCollector) addEdge(from, to, kind, status string) {
	c.edges = append(c.edges, domain.GraphEdge{From: from, To: to, Type: kind, Status: status})
}

// collectProjectGraph adds one project with its records, sessions and
// takeaways.
func (a *App) collectProjectGraph(ctx context.Context, c *graphCollector, project domain.Project) error {
	projectNode := domain.GraphProjectIDPrefix + project.ID
	c.addNode(domain.GraphNodeProject, projectNode, domain.GraphLabel(valueOr(project.Name, project.ID)), project.ID, project.CreatedAt)
	records, err := a.projectRecords(ctx, project.ID)
	if err != nil {
		return err
	}
	ideas, err := a.projectIdeas(ctx, project.ID)
	if err != nil {
		return err
	}
	for i := range ideas {
		records = append(records, Record{Kind: ports.RecordIdea, Idea: &ideas[i]})
	}
	sessions, err := a.graphSessions(ctx, project.ID)
	if err != nil {
		return err
	}
	written := sessionsByAttribution(sessions)
	for _, record := range records {
		c.addRecord(project.ID, projectNode, record, written)
	}
	for _, session := range sessions {
		if !withinSince(time.Time{}, session.UpdatedAt, session.StartedAt, c.opts.Since) {
			continue
		}
		id := c.nodeID(project.ID, session.ID)
		// A session label is its harness and start date only: the machine,
		// user, model and git paths of a session never leave the engine.
		label := domain.GraphLabel(session.Harness + " " + session.StartedAt.UTC().Format(time.DateOnly))
		c.addNode(domain.GraphNodeSession, id, label, project.ID, session.StartedAt)
		c.addEdge(id, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
	}
	takeaways, err := a.graphTakeaways(ctx, project.ID)
	if err != nil {
		return err
	}
	for _, takeaway := range takeaways {
		c.addTakeaway(project.ID, projectNode, takeaway, written)
	}
	return nil
}

// addRecord adds a curated record with its relations, links, session and
// tags, unless a filter excludes it.
func (c *graphCollector) addRecord(projectID, projectNode string, record Record, written map[string][]string) {
	summary := record.Summary()
	if !c.opts.IncludeUnreviewed && summary.Provenance.Quarantined() {
		return
	}
	validity := domain.Validity{ValidFrom: summary.ValidFrom, ValidTo: summary.ValidTo}
	if !c.filter.Allows(validity, summary.CreatedAt, c.now) {
		return
	}
	if !withinSince(summary.ContentUpdatedAt, summary.UpdatedAt, summary.CreatedAt, c.opts.Since) {
		return
	}
	id := c.nodeID(projectID, summary.ID)
	c.addNode(summary.Kind, id, domain.GraphLabel(summary.Title), projectID, summary.CreatedAt)
	c.addEdge(id, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
	for _, relation := range graphRelations(record) {
		relation = relation.Normalize()
		if relation.Status == domain.RelationRejected {
			continue
		}
		c.addEdge(id, c.nodeID(projectID, relation.Target), string(relation.Relation), string(relation.Status))
	}
	if supersedes := strings.TrimSpace(summary.Supersedes); supersedes != "" {
		c.addEdge(id, c.nodeID(projectID, supersedes), string(domain.RelationSupersedes), domain.GraphStatusAccepted)
	}
	for _, raw := range recordRawLinks(record) {
		c.addEdge(id, c.linkTargetID(projectID, raw.projectID, raw.link.ID), domain.GraphEdgeLinks, domain.GraphStatusAccepted)
	}
	for _, session := range written[attributionKey(summary.Provenance.Harness, summary.Provenance.Session)] {
		c.addEdge(id, c.nodeID(projectID, session), domain.GraphEdgeWrittenIn, domain.GraphStatusAccepted)
	}
	c.addTags(projectID, id, recordTags(record))
}

func (c *graphCollector) addTags(projectID, from string, tags []string) {
	tagProject := projectID
	if c.qualify {
		// One tag node is shared by every project of the export.
		tagProject = ""
	}
	for _, tag := range tags {
		key := domain.GraphTagKey(tag)
		if key == "" {
			continue
		}
		id := domain.GraphTagIDPrefix + key
		label := domain.GraphLabel(tag)
		if seen, ok := c.tags[id]; !ok || label < seen.label {
			c.tags[id] = graphTag{label: label, project: tagProject}
		}
		c.addEdge(from, id, domain.GraphEdgeTagged, domain.GraphStatusAccepted)
	}
}

// flushTags adds the collected tag nodes in id order.
func (c *graphCollector) flushTags() {
	ids := make([]string, 0, len(c.tags))
	for id := range c.tags {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		tag := c.tags[id]
		c.addNode(domain.GraphNodeTag, id, tag.label, tag.project, time.Time{})
	}
}

// addTakeaway adds an accepted takeaway (and a proposed one with
// IncludeUnreviewed, the same rule as lesson injection) with its evidence
// edges.
func (c *graphCollector) addTakeaway(projectID, projectNode string, takeaway domain.Takeaway, written map[string][]string) {
	switch takeaway.Status {
	case domain.TakeawayAccepted:
	case domain.TakeawayProposed:
		if !c.opts.IncludeUnreviewed {
			return
		}
	default:
		return
	}
	if !withinSince(time.Time{}, takeaway.UpdatedAt, takeaway.CreatedAt, c.opts.Since) {
		return
	}
	id := c.nodeID(projectID, takeaway.ID)
	c.addNode(domain.GraphNodeTakeaway, id, domain.GraphLabel(takeaway.Recommendation), projectID, takeaway.CreatedAt)
	c.addEdge(id, projectNode, domain.GraphEdgeInProject, domain.GraphStatusAccepted)
	for _, evidence := range takeaway.Evidence {
		if evidence.Kind == domain.TakeawayEvidenceCommit {
			// A commit is not a node: the export holds memory, not history.
			continue
		}
		c.addEdge(id, c.nodeID(projectID, evidence.ID), domain.GraphEdgeEvidence, domain.GraphStatusAccepted)
	}
	for _, session := range written[attributionKey(takeaway.Harness, takeaway.Session)] {
		c.addEdge(id, c.nodeID(projectID, session), domain.GraphEdgeWrittenIn, domain.GraphStatusAccepted)
	}
}

// graphRelations returns a record's typed relations. Ideas carry relations
// too; Record.Relations has no idea case because its setter has none either,
// so the export reads them here.
func graphRelations(record Record) domain.RelationList {
	if record.Idea != nil {
		return record.Idea.Relations
	}
	return record.Relations()
}

func recordTags(record Record) []string {
	switch {
	case record.Note != nil:
		return record.Note.Tags
	case record.Idea != nil:
		return record.Idea.Tags
	}
	return nil
}

// graphSessions lists every session of a project; a store without sessions
// (server mode) has none.
func (a *App) graphSessions(ctx context.Context, projectID string) ([]domain.Session, error) {
	if a.deps.Sessions == nil {
		return nil, nil
	}
	sessions, _, err := a.deps.Sessions.ListSessions(ctx, ports.SessionFilter{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list sessions of %s: %w", projectID, err)
	}
	return sessions, nil
}

// graphTakeaways lists the project takeaways (global ones belong to no
// project and are not exported).
func (a *App) graphTakeaways(ctx context.Context, projectID string) ([]domain.Takeaway, error) {
	if a.deps.Takeaways == nil {
		return nil, nil
	}
	takeaways, _, err := a.deps.Takeaways.ListTakeaways(ctx, ports.TakeawayFilter{ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list takeaways of %s: %w", projectID, err)
	}
	return takeaways, nil
}

// sessionsByAttribution maps the (harness slug, native session id) pair a
// record carries to the session ids of the project with that pair. Two
// machines may report the same native id; the record is then joined to each.
func sessionsByAttribution(sessions []domain.Session) map[string][]string {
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

// attributionKey is the sessionsByAttribution key of a record's attribution,
// or "" when the record names no session.
func attributionKey(harness, native string) string {
	native = strings.TrimSpace(native)
	if native == "" {
		return ""
	}
	slug, ok := SessionHarnessSlug(harness)
	if !ok {
		return ""
	}
	return slug + "\x00" + native
}
