package ports

import (
	"errors"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Relations, takeaways and proposals on the server (S4 §8). These are the row
// shapes the server stores (PostgreSQL and the in-memory store) share with the
// HTTP layer, like WorkSession for sessions. Clients see the same JSON.

// Errors of the server program stores.
var (
	// ErrTakeawayAlreadyVoted: the user already voted on the takeaway (one
	// vote per user and takeaway, S2 §9).
	ErrTakeawayAlreadyVoted = errors.New("takeaway: this user already voted on it")
	// ErrProposalClaimed: another process holds the unexpired promotion
	// claim of the proposal (it is promoting it), so this claim or write is
	// refused.
	ErrProposalClaimed = errors.New("proposal: another process is promoting it")
)

// ServerRelation is one stored relation: the source record carries it, the
// target is a record of the same project. The endpoint access fields are
// resolved by the store through the reader's filter and never serialised.
type ServerRelation struct {
	ID         int64                 `json:"id"`
	ProjectID  string                `json:"projectId"`
	FromKind   string                `json:"fromKind"`
	FromID     string                `json:"fromId"`
	ToKind     string                `json:"toKind"`
	ToID       string                `json:"toId"`
	Relation   domain.RelationKind   `json:"relation"`
	Status     domain.RelationStatus `json:"status"`
	Reason     string                `json:"reason,omitempty"`
	Confidence float64               `json:"confidence,omitempty"`
	JudgedAt   time.Time             `json:"judgedAt,omitzero"`
	VerdictBy  domain.VerdictBy      `json:"verdictBy,omitempty"`
	CreatedBy  string                `json:"createdBy,omitempty"`
	CreatedAt  time.Time             `json:"createdAt"`
	UpdatedAt  time.Time             `json:"updatedAt"`

	FromVisibility domain.Visibility `json:"-"`
	FromOwner      string            `json:"-"`
	ToVisibility   domain.Visibility `json:"-"`
	ToOwner        string            `json:"-"`
}

// DomainRelation is the relation as the source record's list holds it.
func (r ServerRelation) DomainRelation() domain.Relation {
	return domain.Relation{
		Target: r.ToID, Relation: r.Relation, Reason: r.Reason, Confidence: r.Confidence,
		Status: r.Status, JudgedAt: r.JudgedAt, VerdictBy: r.VerdictBy,
	}.Normalize()
}

// ServerRelationFilter narrows a relation listing of one project. Statuses
// and Relations empty keep every value. Limit <= 0 is the store default and
// is capped by the store; Offset pages.
type ServerRelationFilter struct {
	ProjectID string
	// SourceKind keeps the relations whose source is a record of this kind
	// (note, decision, attempt, handoff); "" keeps every kind.
	SourceKind string
	SourceID   string
	TargetID   string
	Statuses   []domain.RelationStatus
	Relations  []domain.RelationKind
	// OrgOnly keeps the relations whose both ends are org-visible records:
	// the relations of an org record a caller without project read may list.
	// The store applies it before LIMIT.
	OrgOnly bool
	Limit   int
	Offset  int
}

// ServerRecordRef is one knowledge record as a relation end sees it: its kind,
// project, visibility and owner. A store returns refs only through the
// reader's filter, so an invisible record has no ref.
type ServerRecordRef struct {
	Kind       string
	ID         string
	ProjectID  string
	Visibility domain.Visibility
	Owner      string
}

// ServerTakeaway is a takeaway with its owner and visibility (S4 §5).
type ServerTakeaway struct {
	domain.Takeaway
	CreatedBy  string            `json:"createdBy,omitempty"`
	Visibility domain.Visibility `json:"visibility,omitempty"`
	// IdempotencyKey and RequestHash bind a keyed create: the id the server
	// derives from the caller's Idempotency-Key and the hash of the request
	// that created the takeaway. Server-internal, never serialized.
	IdempotencyKey string `json:"-"`
	RequestHash    string `json:"-"`
	// ReinforcedUsers maps a session of reinforced_by to the user whose
	// write added it (reinforcements by someone other than the owner or an
	// admin): one counted reinforcement per user. Server-internal (stored in
	// the takeaway data), never serialized; nil on rows older than it.
	ReinforcedUsers map[string]string `json:"-"`
}

// ServerTakeawayFilter narrows a takeaway listing. ProjectID empty lists every
// project the filter allows (and, with IncludeGlobal or Scope global, the
// global takeaways); a project id lists that project, plus the global
// takeaways when IncludeGlobal is set. Unreadable lists projects to leave out
// and Allowed, when non-empty, the only projects to keep (a project-limited
// token); both apply in the store before LIMIT, to the caller's own takeaways
// too, except that Unreadable spares org takeaways (S4 §5: org bypasses the
// project ACL, not a token's allow-list). NoGlobal leaves every global
// takeaway out (a project-limited token). Query, when set, is a websearch
// query over the trigger, the recommendation and the body (PostgreSQL
// full-text search, configuration 'simple'). The reader's visibility filter
// applies on top; owning a takeaway lifts that filter only.
type ServerTakeawayFilter struct {
	CallerID      string
	ProjectID     string
	IncludeGlobal bool
	NoGlobal      bool
	Scope         domain.TakeawayScope
	Polarity      domain.TakeawayPolarity
	Status        domain.TakeawayStatus
	Query         string
	Unreadable    []string
	Allowed       []string
	// CreatedBy keeps only the takeaways this user created; "" keeps all.
	CreatedBy string
	// Session keeps only the takeaways whose first producing session
	// (domain.Takeaway.Session: the work-session id when the engine knew the
	// session, else the harness's native id) is this one; Harness, when set as
	// well, must match too (case-insensitively). "" keeps all.
	Session string
	Harness string
	// SessionAliases are further forms of the same session, matched with OR:
	// the native id of a work session named by Session, or the work-session
	// ids of a native Session. Ignored without Session.
	SessionAliases []TakeawaySessionMatch
	Limit          int
	Offset         int
}

// TakeawaySessionMatch is one stored form of a producing session: the
// session value and, when set, the harness it must carry.
type TakeawaySessionMatch struct {
	Session string
	Harness string
}

// Matches reports whether a takeaway stored with session and harness is of
// this form.
func (m TakeawaySessionMatch) Matches(session, harness string) bool {
	return session == m.Session && (m.Harness == "" || strings.EqualFold(harness, m.Harness))
}

// SessionMatches is the primary form of the filter followed by its aliases.
func (f ServerTakeawayFilter) SessionMatches() []TakeawaySessionMatch {
	if f.Session == "" {
		return nil
	}
	return append([]TakeawaySessionMatch{{Session: f.Session, Harness: f.Harness}}, f.SessionAliases...)
}

// ServerTakeawayVote is one vote of a user on a takeaway.
type ServerTakeawayVote struct {
	UserID  string
	Helpful bool
}

// ServerTakeawayStatusChange is one row of the status trail.
type ServerTakeawayStatusChange struct {
	From   domain.TakeawayStatus
	To     domain.TakeawayStatus
	Reason string
	// ActorID is set on rows read back: the store records the
	// ServerTakeawayUpdate's ActorID (the authenticated caller).
	ActorID string
}

// ServerTakeawayUpdate is one compare-and-swap write of a takeaway. Expected
// must equal the stored updated_at (else a domain.RevisionConflictError).
// Visibility "" keeps the stored visibility. Vote, when set, is inserted in
// the same transaction (ErrTakeawayAlreadyVoted when the user voted before);
// StatusChange, when set, appends a status trail row.
type ServerTakeawayUpdate struct {
	Expected     time.Time
	Next         domain.Takeaway
	Visibility   domain.Visibility
	Vote         *ServerTakeawayVote
	StatusChange *ServerTakeawayStatusChange
	ActorID      string
	// ReinforcedUsers, when non-nil, replaces the stored map; nil keeps it.
	ReinforcedUsers map[string]string
}

// ServerProposal is a proposal with its owner (S4 §8: proposals are owned by a
// user and never shared).
type ServerProposal struct {
	domain.Proposal
	OwnerID string `json:"ownerId,omitempty"`
}

// ServerProposalFilter narrows a proposal listing of one owner and project.
type ServerProposalFilter struct {
	OwnerID      string
	ProjectID    string
	Statuses     []domain.ProposalStatus
	Kind         domain.ProposalKind
	ConnectionID string
	Rule         string
	Limit        int
	Offset       int
}

// ProposalPromotionFacts are what the store found under the proposal's lock
// that the plan cannot read itself.
type ProposalPromotionFacts struct {
	// ImportedElsewhere: the owner has a promoted proposal in another project
	// with the same external id (or one of its legacy forms) whose record
	// still exists. It is computed only for a memory proposal with an
	// external id.
	ImportedElsewhere bool
	// ImportedProjectID and ImportedRecordID name one such record when
	// ImportedElsewhere is set; the caller decides whether it may name it.
	ImportedProjectID string
	ImportedRecordID  string
}

// ProposalPromotionStep is the plan's answer for the proposal as re-read under
// its lock. Already says it is promoted: nothing is written. Otherwise Record
// is the record to create (its id empty: the store draws one) and Now the
// time of the promoted mark.
type ProposalPromotionStep struct {
	Already bool
	Record  domain.ProposalRecord
	Now     time.Time
}

// ProposalPromotionPlan decides a one-call promotion under the proposal's
// lock. current is nil when the owner has no proposal with the id. An error
// is returned unchanged and nothing is written.
type ProposalPromotionPlan func(current *domain.Proposal, facts ProposalPromotionFacts) (ProposalPromotionStep, error)

// ServerProposalPromotion is the result of a one-call promotion: the proposal
// as stored and the record it was promoted to. Revision, Visibility and
// CreatedBy describe a record written by this call (zero when Already).
type ServerProposalPromotion struct {
	Proposal   ServerProposal
	RecordKind domain.ProposalKind
	RecordID   string
	Already    bool
	Revision   domain.SyncRevision
	Visibility domain.Visibility
	CreatedBy  string
}
