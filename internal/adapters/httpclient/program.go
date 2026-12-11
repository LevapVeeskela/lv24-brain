package httpclient

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// Relations, takeaways and proposals against a server (S4 §8): the client
// implements the same ports the file store implements, so the app's
// relation, reflection, review and promotion commands run unchanged in
// server mode. None of these writes is queued in the outbox: offline they
// fail with the delivery error, like every write that has no outbox kind.

var (
	_ ports.RecordRelationSetter = (*Client)(nil)
	_ ports.TakeawayStore        = (*Client)(nil)
	_ ports.TakeawaySearcher     = (*Client)(nil)
	_ ports.ProposalStore        = (*Client)(nil)
	_ ports.ProposalSnoozer      = (*Client)(nil)
	_ ports.ProposalReopener     = (*Client)(nil)
	_ ports.ProposalDismisser    = (*Client)(nil)
	_ ports.ProposalLocker       = (*Client)(nil)
)

const (
	takeawayStaleCode     = "takeaway_stale"
	takeawayMutateRetries = 3
	// maxCreatedIDs bounds the planned-to-server id map of one process; the
	// least recently used entry goes first.
	maxCreatedIDs = 4096
)

var _ ports.RecordIDResolver = (*Client)(nil)

// ServerRecordID returns the id the server gave a record this client created
// under the planned id, or planned itself (ports.RecordIDResolver).
func (c *Client) ServerRecordID(planned string) string {
	return c.created.resolve(planned)
}

// createdIDs maps the id the app planned for a record (note-<date>-<slug>-
// <ULID>) to the id the server gave it (note_<hex>): the server generates
// knowledge ids, while the app names a record it just wrote (a promotion,
// a relation judged right after a write) by its planned id. Only records
// created through this client are mapped. It is a bounded LRU: a miss (an
// evicted or never mapped id) falls through to the id as given.
type createdIDs struct {
	mu    sync.Mutex
	order *list.List
	ids   map[string]*list.Element
}

type createdID struct {
	planned, server string
}

func (m *createdIDs) remember(planned, server string) {
	if planned == "" || server == "" || planned == server {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ids == nil {
		m.ids, m.order = map[string]*list.Element{}, list.New()
	}
	if element, ok := m.ids[planned]; ok {
		element.Value = createdID{planned: planned, server: server}
		m.order.MoveToFront(element)
		return
	}
	m.ids[planned] = m.order.PushFront(createdID{planned: planned, server: server})
	for m.order.Len() > maxCreatedIDs {
		oldest := m.order.Back()
		m.order.Remove(oldest)
		delete(m.ids, oldest.Value.(createdID).planned)
	}
}

// resolve returns the server id of a planned id, or id itself.
func (m *createdIDs) resolve(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	element, ok := m.ids[id]
	if !ok {
		return id
	}
	m.order.MoveToFront(element)
	return element.Value.(createdID).server
}

// relationRow is one relation as GET /v1/relations returns it.
type relationRow struct {
	ID         int64                 `json:"id"`
	FromID     string                `json:"fromId"`
	ToID       string                `json:"toId"`
	Relation   domain.RelationKind   `json:"relation"`
	Status     domain.RelationStatus `json:"status"`
	Reason     string                `json:"reason,omitempty"`
	Confidence float64               `json:"confidence,omitempty"`
	JudgedAt   time.Time             `json:"judgedAt,omitzero"`
	VerdictBy  domain.VerdictBy      `json:"verdictBy,omitempty"`
}

func (r relationRow) relation() domain.Relation {
	return domain.Relation{
		Target: r.ToID, Relation: r.Relation, Status: r.Status, Reason: r.Reason,
		Confidence: r.Confidence, JudgedAt: r.JudgedAt, VerdictBy: r.VerdictBy,
	}.Normalize()
}

// SetRecordRelations replaces the relation list of one record (the relations
// the caller can see) and reports whether it changed.
func (c *Client) SetRecordRelations(ctx context.Context, projectID, kind, id string, relations domain.RelationList) (bool, error) {
	id = c.created.resolve(id)
	relations = append(domain.RelationList(nil), relations...)
	for i := range relations {
		relations[i].Target = c.created.resolve(relations[i].Target)
	}
	relations = relations.Normalize()
	if err := relations.Validate("relations", id); err != nil {
		return false, err
	}
	if relations == nil {
		relations = domain.RelationList{}
	}
	var out struct {
		Changed bool `json:"changed"`
	}
	body := map[string]any{"projectId": projectID, "id": id, "relations": relations}
	if err := c.do(ctx, http.MethodPost, "/v1/relations", nil, body, &out); err != nil {
		return false, err
	}
	return out.Changed, nil
}

// projectRelations reads every relation of a project the caller can see
// whose source is a record of kind, keyed by source id. One listing of
// records reads only its own kind's relations, so listing all four kinds
// reads each relation once; it pages until a short page, with no cap
// (each page is one bounded request).
func (c *Client) projectRelations(ctx context.Context, projectID, kind string) (map[string]domain.RelationList, error) {
	out := map[string]domain.RelationList{}
	for offset := 0; ; offset += listPageSize {
		query := url.Values{}
		query.Set("project", projectID)
		query.Set("sourceKind", kind)
		query.Set("limit", strconv.Itoa(listPageSize))
		query.Set("offset", strconv.Itoa(offset))
		var payload struct {
			Items []relationRow `json:"items"`
		}
		err := c.do(ctx, http.MethodGet, "/v1/relations", query, nil, &payload)
		if errors.Is(err, domain.ErrNotFound) && offset == 0 {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for _, row := range payload.Items {
			out[row.FromID] = append(out[row.FromID], row.relation())
		}
		if len(payload.Items) < listPageSize {
			return out, nil
		}
	}
}

// setCreatedRelations writes the relations of a record the server just
// created. A create queued in the outbox has no id yet, so its relations
// cannot follow (the caller's error says it was queued).
func (c *Client) setCreatedRelations(ctx context.Context, projectID, kind, id string, relations domain.RelationList) error {
	if len(relations) == 0 || id == "" {
		return nil
	}
	_, err := c.SetRecordRelations(ctx, projectID, kind, id, relations)
	if err != nil {
		return fmt.Errorf("httpclient: %s %s was created, but its relations were not stored: %w", kind, id, err)
	}
	return nil
}

// CreateTakeaway stores a new takeaway (create-only: an existing id is
// domain.ErrConflict).
func (c *Client) CreateTakeaway(ctx context.Context, takeaway domain.Takeaway) (domain.Takeaway, error) {
	if err := takeaway.Validate(); err != nil {
		return domain.Takeaway{}, err
	}
	key, err := NewIdempotencyKey()
	if err != nil {
		return domain.Takeaway{}, err
	}
	var stored domain.Takeaway
	if err := c.doKeyed(ctx, http.MethodPost, "/v1/takeaways", takeaway, &stored, key); err != nil {
		return domain.Takeaway{}, takeawayError(err, takeaway.ID)
	}
	return stored, nil
}

// GetTakeaway loads one takeaway; projectID, when set, must be its project
// (a global takeaway matches any).
func (c *Client) GetTakeaway(ctx context.Context, projectID, id string) (domain.Takeaway, error) {
	if !domain.IsTakeawayID(id) {
		return domain.Takeaway{}, domain.NewValidationError("takeaway.id", fmt.Sprintf("%q is not a takeaway id", id))
	}
	var takeaway domain.Takeaway
	if err := c.do(ctx, http.MethodGet, "/v1/takeaways/"+url.PathEscape(id), nil, nil, &takeaway); err != nil {
		return domain.Takeaway{}, err
	}
	if projectID != "" && takeaway.ProjectID != "" && takeaway.ProjectID != projectID {
		return domain.Takeaway{}, fmt.Errorf("httpclient: takeaway %s: %w", id, domain.ErrNotFound)
	}
	return takeaway, nil
}

// MutateTakeaway applies mutate with a compare-and-swap on updatedAt. A zero
// expectedUpdatedAt retries a concurrent write a few times; a set one returns
// a domain.RevisionConflictError when the stored takeaway moved.
func (c *Client) MutateTakeaway(ctx context.Context, projectID, id string, expectedUpdatedAt time.Time, mutate func(*domain.Takeaway) error) (domain.Takeaway, error) {
	if mutate == nil {
		return domain.Takeaway{}, domain.NewValidationError("takeaway.mutate", "is required")
	}
	for attempt := 1; ; attempt++ {
		current, err := c.GetTakeaway(ctx, projectID, id)
		if err != nil {
			return domain.Takeaway{}, err
		}
		if !expectedUpdatedAt.IsZero() && !expectedUpdatedAt.Equal(current.UpdatedAt) {
			return domain.Takeaway{}, domain.NewRevisionConflictError(ports.RecordTakeaway, id, current.UpdatedAt)
		}
		next := current
		next.Evidence = append([]domain.TakeawayEvidence(nil), current.Evidence...)
		next.ReinforcedBy = append([]string(nil), current.ReinforcedBy...)
		if err := mutate(&next); err != nil {
			return domain.Takeaway{}, err
		}
		var stored domain.Takeaway
		body := map[string]any{"takeaway": next, "expectedUpdatedAt": current.UpdatedAt}
		err = c.do(ctx, http.MethodPut, "/v1/takeaways/"+url.PathEscape(id), nil, body, &stored)
		if err == nil {
			return stored, nil
		}
		if ErrorCode(err) != takeawayStaleCode {
			return domain.Takeaway{}, takeawayError(err, id)
		}
		if !expectedUpdatedAt.IsZero() || attempt >= takeawayMutateRetries {
			return domain.Takeaway{}, domain.NewRevisionConflictError(ports.RecordTakeaway, id, current.UpdatedAt)
		}
	}
}

// ListTakeaways reads the takeaways matching filter, newest first. The
// server reports no problem files.
func (c *Client) ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	takeaways, err := c.listTakeaways(ctx, filter, "")
	return takeaways, nil, err
}

// SearchTakeaways lists the takeaways matching filter whose text matches the
// websearch query; the server searches its full-text column
// (ports.TakeawaySearcher).
func (c *Client) SearchTakeaways(ctx context.Context, filter ports.TakeawayFilter, query string) ([]domain.Takeaway, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, domain.NewValidationError("takeaways.query", "is required")
	}
	return c.listTakeaways(ctx, filter, query)
}

func (c *Client) listTakeaways(ctx context.Context, filter ports.TakeawayFilter, text string) ([]domain.Takeaway, error) {
	if filter.Limit < 0 {
		return nil, domain.NewValidationError("takeaways.limit", "must not be negative")
	}
	base := url.Values{}
	setQuery(base, "query", text)
	setQuery(base, "project", filter.ProjectID)
	setQuery(base, "scope", string(filter.Scope))
	setQuery(base, "polarity", string(filter.Polarity))
	setQuery(base, "status", string(filter.Status))
	if filter.IncludeGlobal {
		base.Set("includeGlobal", "true")
	}
	var out []domain.Takeaway
	for offset := 0; ; offset += listPageSize {
		if offset >= maxListedRecords {
			return nil, fmt.Errorf("httpclient: more than %d takeaways; the listing was not read in full", maxListedRecords)
		}
		query := cloneValues(base)
		query.Set("limit", strconv.Itoa(listPageSize))
		query.Set("offset", strconv.Itoa(offset))
		var payload struct {
			Items []domain.Takeaway `json:"items"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/takeaways", query, nil, &payload); err != nil {
			return nil, err
		}
		out = append(out, payload.Items...)
		if filter.Limit > 0 && len(out) >= filter.Limit {
			return out[:filter.Limit], nil
		}
		if len(payload.Items) < listPageSize {
			if out == nil {
				out = []domain.Takeaway{}
			}
			return out, nil
		}
	}
}

// takeawayError turns a coded 400 back into the domain.TakeawayError the
// file store returns, and a stale write into a RevisionConflictError.
func takeawayError(err error, id string) error {
	code := ErrorCode(err)
	switch {
	case code == takeawayStaleCode:
		return domain.NewRevisionConflictError(ports.RecordTakeaway, id, time.Time{})
	case errors.Is(err, domain.ErrValidation) && code != "" && code != "invalid_argument":
		return &domain.TakeawayError{Code: domain.TakeawayErrorCode(code), Field: "takeaway", Message: err.Error()}
	}
	return err
}

func setQuery(query url.Values, name, value string) {
	if value != "" {
		query.Set(name, value)
	}
}

func cloneValues(values url.Values) url.Values {
	out := make(url.Values, len(values))
	for key, list := range values {
		out[key] = append([]string(nil), list...)
	}
	return out
}

// List returns the caller's proposals of one project, newest updated first.
func (c *Client) List(ctx context.Context, projectID string, opts ports.ProposalListOptions) ([]domain.Proposal, error) {
	if opts.Limit < 0 {
		return nil, domain.NewValidationError("proposals.limit", "must not be negative")
	}
	base := url.Values{}
	base.Set("project", projectID)
	for _, status := range opts.Statuses {
		base.Add("status", string(status))
	}
	setQuery(base, "kind", string(opts.Kind))
	setQuery(base, "connection", opts.ConnectionID)
	setQuery(base, "rule", opts.Rule)
	out := []domain.Proposal{}
	for offset := 0; ; offset += listPageSize {
		if offset >= maxListedRecords {
			return nil, fmt.Errorf("httpclient: more than %d proposals; the listing was not read in full", maxListedRecords)
		}
		query := cloneValues(base)
		query.Set("limit", strconv.Itoa(listPageSize))
		query.Set("offset", strconv.Itoa(offset))
		var payload struct {
			Items []domain.Proposal `json:"items"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/proposals", query, nil, &payload); err != nil {
			return nil, err
		}
		out = append(out, payload.Items...)
		if opts.Limit > 0 && len(out) >= opts.Limit {
			return out[:opts.Limit], nil
		}
		if len(payload.Items) < listPageSize {
			return out, nil
		}
	}
}

// Get returns one of the caller's proposals.
func (c *Client) Get(ctx context.Context, projectID, id string) (domain.Proposal, error) {
	if err := domain.ValidateProposalID("proposal.id", id); err != nil {
		return domain.Proposal{}, err
	}
	query := url.Values{}
	query.Set("project", projectID)
	var proposal domain.Proposal
	if err := c.do(ctx, http.MethodGet, "/v1/proposals/"+url.PathEscape(id), query, nil, &proposal); err != nil {
		return domain.Proposal{}, err
	}
	return proposal, nil
}

// Put creates or refreshes one pending proposal (ports.ProposalStore.Put).
func (c *Client) Put(ctx context.Context, proposal domain.Proposal) (domain.Proposal, error) {
	if proposal.ID == "" {
		proposal.ID = domain.ProposalID(proposal.ProjectID, proposal.ConnectionID, proposal.ExternalID)
		proposal.PayloadHash = ""
	}
	if err := domain.ValidateProposalID("proposal.id", proposal.ID); err != nil {
		return domain.Proposal{}, err
	}
	var stored domain.Proposal
	if err := c.do(ctx, http.MethodPut, "/v1/proposals/"+url.PathEscape(proposal.ID), nil, proposal, &stored); err != nil {
		return domain.Proposal{}, err
	}
	return stored, nil
}

// SetStatus moves a proposal to status (ports.ProposalStore.SetStatus).
func (c *Client) SetStatus(ctx context.Context, projectID, id string, status domain.ProposalStatus, recordID string) (domain.Proposal, error) {
	return c.writeProposal(ctx, id, "status", map[string]any{"projectId": projectID, "status": status, "recordId": c.created.resolve(recordID)})
}

// SetSnooze hides a proposal until a time; zero clears it.
func (c *Client) SetSnooze(ctx context.Context, projectID, proposalID string, until time.Time) (domain.Proposal, error) {
	body := map[string]any{"projectId": projectID}
	if !until.IsZero() {
		body["until"] = until.UTC()
	}
	return c.writeProposal(ctx, proposalID, "snooze", body)
}

// ReopenProposal moves a proposal promoted to recordID back to pending.
func (c *Client) ReopenProposal(ctx context.Context, projectID, id, recordID string) (domain.Proposal, error) {
	return c.writeProposal(ctx, id, "reopen", map[string]any{"projectId": projectID, "recordId": c.created.resolve(recordID)})
}

// DismissProposal dismisses a pending or stale proposal with reason.
func (c *Client) DismissProposal(ctx context.Context, projectID, id, reason string) (domain.Proposal, error) {
	return c.writeProposal(ctx, id, "reject", map[string]any{"projectId": projectID, "reason": reason})
}

func (c *Client) writeProposal(ctx context.Context, id, action string, body map[string]any) (domain.Proposal, error) {
	if err := domain.ValidateProposalID("proposal.id", id); err != nil {
		return domain.Proposal{}, err
	}
	projectID, _ := body["projectId"].(string)
	if claim := c.claims.get(projectID, id); claim != "" {
		body["claim"] = claim
	}
	var stored domain.Proposal
	if err := c.do(ctx, http.MethodPost, "/v1/proposals/"+url.PathEscape(id)+"/"+action, nil, body, &stored); err != nil {
		return domain.Proposal{}, proposalClaimError(err, id)
	}
	return stored, nil
}

// proposalClaimedCode is the server's answer to a claim or a write while
// another process holds the promotion claim.
const proposalClaimedCode = "proposal_claimed"

// proposalClaims are the promotion claims this client holds, by project and
// proposal id.
type proposalClaims struct {
	mu     sync.Mutex
	tokens map[[2]string]string
}

type createdRecord struct {
	collection, id string
}

// promotionCreates collects the records created under one promotion claim.
// WithProposalLock puts a fresh one into the context it hands to its
// callback; only creates made with that context register in it, so a record
// created by an unrelated call on a shared client is never attributed to the
// promotion (and never removed when the promotion loses its claim).
type promotionCreates struct {
	mu      sync.Mutex
	records []createdRecord
}

type promotionCreatesKey struct{}

// recordCreate attributes a record just created with ctx to the promotion
// whose collector ctx carries; without one the create is not attributed.
func recordCreate(ctx context.Context, collection, id string) {
	collector, _ := ctx.Value(promotionCreatesKey{}).(*promotionCreates)
	if collector == nil || id == "" {
		return
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	collector.records = append(collector.records, createdRecord{collection: collection, id: id})
}

func (p *promotionCreates) take() []createdRecord {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.records
	p.records = nil
	return out
}

// ErrProposalClaimLost marks a promotion whose claim is held by another
// process, or ran out and was taken: its state change was refused.
var ErrProposalClaimLost = errors.New("another process holds the promotion claim")

func (p *proposalClaims) get(projectID, id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokens[[2]string{projectID, id}]
}

func (p *proposalClaims) set(projectID, id, token string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens == nil {
		p.tokens = map[[2]string]string{}
	}
	if token == "" {
		delete(p.tokens, [2]string{projectID, id})
		return
	}
	p.tokens[[2]string{projectID, id}] = token
}

// WithProposalLock runs fn while this client holds the server's promotion
// claim of the proposal (ports.ProposalLocker): POST .../claim is a
// compare-and-set, so of two concurrent promotions one runs and the other
// gets a domain.ErrConflict naming the claim. The claim is released on every
// path; a release that fails (the server unreachable after fn) is not
// reported, because fn's work is done and the lease expires by itself (two
// minutes), as it does for a process that dies holding the claim. Its state
// changes carry the claim. The context fn receives carries a per-promotion
// collector: records created with it are removed again when the promotion
// turns out to have lost its claim.
func (c *Client) WithProposalLock(ctx context.Context, projectID, proposalID string, fn func(ctx context.Context) error) error {
	if err := domain.ValidateProposalID("proposal.id", proposalID); err != nil {
		return err
	}
	if fn == nil {
		return domain.NewValidationError("proposal.lock", "a callback is required")
	}
	if c.claims.get(projectID, proposalID) != "" {
		return fmt.Errorf("httpclient: proposal %s: %w: the claim is not reentrant", proposalID, domain.ErrConflict)
	}
	path := "/v1/proposals/" + url.PathEscape(proposalID)
	var claimed struct {
		Claim string `json:"claim"`
	}
	if err := c.do(ctx, http.MethodPost, path+"/claim", nil, map[string]any{"projectId": projectID}, &claimed); err != nil {
		return proposalClaimError(err, proposalID)
	}
	c.claims.set(projectID, proposalID, claimed.Claim)
	defer func() {
		c.claims.set(projectID, proposalID, "")
		release := map[string]any{"projectId": projectID, "claim": claimed.Claim}
		// The release outlives a cancelled caller, so a finished promotion
		// does not hold the proposal for the whole lease.
		_ = c.do(context.WithoutCancel(ctx), http.MethodPost, path+"/release", nil, release, nil)
	}()
	collector := &promotionCreates{}
	err := fn(context.WithValue(ctx, promotionCreatesKey{}, collector))
	created := collector.take()
	if err == nil || !errors.Is(err, ErrProposalClaimLost) || len(created) == 0 {
		return err
	}
	return c.removeLostPromotion(context.WithoutCancel(ctx), err, created)
}

// removeLostPromotion deletes the records a promotion created before its
// claim turned out to be lost (a lease that ran out while another process
// promoted the proposal), so no duplicate record stays behind.
func (c *Client) removeLostPromotion(ctx context.Context, cause error, created []createdRecord) error {
	var removed, kept []string
	for _, record := range created {
		if err := c.do(ctx, http.MethodDelete, "/v1/"+record.collection+"/"+url.PathEscape(record.id), nil, nil, nil); err != nil {
			kept = append(kept, record.id)
			continue
		}
		removed = append(removed, record.id)
	}
	if len(kept) > 0 {
		return fmt.Errorf("%w; the record(s) it created could not be removed, delete them by hand: %s", cause, strings.Join(kept, ", "))
	}
	return fmt.Errorf("%w; the record(s) it created were removed again: %s", cause, strings.Join(removed, ", "))
}

// proposalClaimError names the conflict of a proposal another process is
// promoting.
func proposalClaimError(err error, id string) error {
	if ErrorCode(err) == proposalClaimedCode {
		return fmt.Errorf("proposal %s is being promoted by another process (%w); retry when it finished: %w", id, ErrProposalClaimLost, domain.ErrConflict)
	}
	return err
}
