package eval

import (
	"context"
	"errors"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// errCorpusReadOnly is returned by every write a corpus run might attempt.
var errCorpusReadOnly = errors.New("the corpus is read-only")

// CorpusIndexedKinds are the document kinds a corpus run indexes: the
// curated Markdown records the live index holds. Connector dumps and raw
// items are left out on purpose (they can hold mail and connector data).
var CorpusIndexedKinds = []string{"state", "note", "decision", "attempt", "handoff", "idea", "memo", "session", "takeaway"}

// CorpusExcludedKinds are the live-index kinds a corpus run does not read.
var CorpusExcludedKinds = []string{"dump", "item"}

// readOnlyStore is the view of a real data directory a corpus run indexes.
//
// It exposes projects, project states, the four curated record kinds
// (notes, decisions, attempts, handoffs), ideas and memos through their read
// methods. Every write method returns errCorpusReadOnly. It is a narrow type,
// not the fsstore itself, so the other optional capabilities the use cases
// probe for are absent: no index-repair lock file, no connector dumps, no
// raw items, no record editing, no sync lock. CurrentRevision does not walk
// the tree.
type readOnlyStore struct {
	source *fsstore.Store
}

var (
	_ ports.Store     = readOnlyStore{}
	_ ports.IdeaStore = readOnlyStore{}
	_ ports.MemoStore = readOnlyStore{}
)

func (s readOnlyStore) GetProject(ctx context.Context, id string) (domain.Project, error) {
	return s.source.GetProject(ctx, id)
}

func (s readOnlyStore) ListProjects(ctx context.Context) ([]domain.Project, error) {
	return s.source.ListProjects(ctx)
}

func (s readOnlyStore) GetState(ctx context.Context, projectID string) (domain.State, error) {
	return s.source.GetState(ctx, projectID)
}

func (s readOnlyStore) ListNotes(ctx context.Context, projectID string) ([]domain.Note, error) {
	return s.source.ListNotes(ctx, projectID)
}

func (s readOnlyStore) ListDecisions(ctx context.Context, projectID string) ([]domain.Decision, error) {
	return s.source.ListDecisions(ctx, projectID)
}

func (s readOnlyStore) ListAttempts(ctx context.Context, projectID string) ([]domain.Attempt, error) {
	return s.source.ListAttempts(ctx, projectID)
}

func (s readOnlyStore) ListHandoffs(ctx context.Context, projectID string) ([]domain.Handoff, error) {
	return s.source.ListHandoffs(ctx, projectID)
}

func (s readOnlyStore) ListIdeas(ctx context.Context, filter ports.IdeaFilter) ([]domain.Idea, error) {
	return s.source.ListIdeas(ctx, filter)
}

func (s readOnlyStore) GetIdea(ctx context.Context, id string) (domain.Idea, error) {
	return s.source.GetIdea(ctx, id)
}

func (s readOnlyStore) ListMemos(ctx context.Context, filter ports.MemoFilter) ([]domain.Memo, int, error) {
	return s.source.ListMemos(ctx, filter)
}

func (s readOnlyStore) GetMemo(ctx context.Context, id string) (domain.Memo, error) {
	return s.source.GetMemo(ctx, id)
}

// CurrentRevision reports no revision: the real one hashes every file of the
// directory, and nothing in a corpus run needs it.
func (s readOnlyStore) CurrentRevision(context.Context) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, nil
}

func (readOnlyStore) PutProject(context.Context, domain.Project) error { return errCorpusReadOnly }

func (readOnlyStore) PutState(context.Context, domain.State) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) AppendNote(context.Context, domain.Note) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) AppendDecision(context.Context, domain.Decision) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) AppendAttempt(context.Context, domain.Attempt) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) AppendHandoff(context.Context, domain.Handoff) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) AppendIdea(context.Context, domain.Idea) (domain.SyncRevision, error) {
	return domain.SyncRevision{}, errCorpusReadOnly
}

func (readOnlyStore) UpdateIdea(context.Context, domain.Idea) error { return errCorpusReadOnly }

func (readOnlyStore) MutateIdea(context.Context, string, time.Time, func(*domain.Idea) error) (domain.Idea, error) {
	return domain.Idea{}, errCorpusReadOnly
}

func (readOnlyStore) TrashIdea(context.Context, string, string) error { return errCorpusReadOnly }

func (readOnlyStore) RestoreIdea(context.Context, string, string) error { return errCorpusReadOnly }

func (readOnlyStore) AppendMemo(context.Context, domain.Memo) (domain.Memo, error) {
	return domain.Memo{}, errCorpusReadOnly
}

func (readOnlyStore) MutateMemo(context.Context, string, time.Time, func(*domain.Memo) error) (domain.Memo, error) {
	return domain.Memo{}, errCorpusReadOnly
}

func (readOnlyStore) TrashMemo(context.Context, string, string) error { return errCorpusReadOnly }

func (readOnlyStore) RestoreMemo(context.Context, string, string) error { return errCorpusReadOnly }

// readOnlySessions exposes the session records of the corpus for reading.
type readOnlySessions struct {
	source *fsstore.Store
}

var _ ports.SessionStore = readOnlySessions{}

func (s readOnlySessions) GetSession(ctx context.Context, projectID, id string) (domain.Session, error) {
	return s.source.GetSession(ctx, projectID, id)
}

func (s readOnlySessions) FindSession(ctx context.Context, projectID, harness, key string) (domain.Session, error) {
	return s.source.FindSession(ctx, projectID, harness, key)
}

func (s readOnlySessions) ListSessions(ctx context.Context, filter ports.SessionFilter) ([]domain.Session, []ports.RecordProblem, error) {
	return s.source.ListSessions(ctx, filter)
}

func (readOnlySessions) CreateSession(context.Context, domain.Session) (domain.Session, bool, error) {
	return domain.Session{}, false, errCorpusReadOnly
}

func (readOnlySessions) MutateSession(context.Context, string, string, time.Time, func(*domain.Session) error) (domain.Session, error) {
	return domain.Session{}, errCorpusReadOnly
}

// readOnlyTakeaways exposes the takeaways of the corpus for reading. The
// index applies its own status rules, as in the live index.
type readOnlyTakeaways struct {
	source *fsstore.Store
}

var _ ports.TakeawayStore = readOnlyTakeaways{}

func (s readOnlyTakeaways) GetTakeaway(ctx context.Context, projectID, id string) (domain.Takeaway, error) {
	return s.source.GetTakeaway(ctx, projectID, id)
}

func (s readOnlyTakeaways) ListTakeaways(ctx context.Context, filter ports.TakeawayFilter) ([]domain.Takeaway, []ports.RecordProblem, error) {
	return s.source.ListTakeaways(ctx, filter)
}

func (readOnlyTakeaways) CreateTakeaway(context.Context, domain.Takeaway) (domain.Takeaway, error) {
	return domain.Takeaway{}, errCorpusReadOnly
}

func (readOnlyTakeaways) MutateTakeaway(context.Context, string, string, time.Time, func(*domain.Takeaway) error) (domain.Takeaway, error) {
	return domain.Takeaway{}, errCorpusReadOnly
}

// corpusDependencies is the read-only store set of a corpus run.
func corpusDependencies(source *fsstore.Store) (ports.Store, ports.SessionStore, ports.TakeawayStore) {
	return readOnlyStore{source: source}, readOnlySessions{source: source}, readOnlyTakeaways{source: source}
}
