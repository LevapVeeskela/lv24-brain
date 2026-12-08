package serverstore

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The work-session contract (S4 §6.2) runs against the memory store and
// against PostgreSQL through this adapter, so both keep the same semantics.
// Synthetic ids only.

func TestWorkSessionContractMemoryStore(t *testing.T) {
	runWorkSessionContract(t, httpapi.NewMemoryStore())
}

func TestWorkSessionContractPostgres(t *testing.T) {
	runWorkSessionContract(t, newTestStore(t))
}

func contractSession(t *testing.T, native, machine string, started time.Time) domain.Session {
	t.Helper()
	id, err := domain.NewSessionID("claude", native, machine, started)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Session{
		ID: id, ProjectID: "ws_contract", SchemaVersion: 1, Harness: "claude", NativeID: native,
		Machine: "devbox", MachineID: machine, Status: domain.SessionOpen, StartedAt: started,
		Capture: domain.CaptureMetadata, UpdatedAt: started,
		Git: domain.SessionGit{Branch: "main"}, Counters: domain.SessionCounters{Prompts: 2},
	}
}

func runWorkSessionContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	owner := contractUser(t, ctx, store, "ws-owner@example.test")
	other := contractUser(t, ctx, store, "ws-other@example.test")
	asOwner := ports.WithRecordReader(ctx, domain.RecordReader{UserID: owner.ID, OwnPrivate: true})
	asOther := ports.WithRecordReader(ctx, domain.RecordReader{UserID: other.ID, OwnPrivate: true})
	asAdmin := ports.WithRecordReader(ctx, domain.RecordReader{UserID: "admin", OwnPrivate: true, OthersPrivate: true})
	first := contractSession(t, "native-1", contractMachine, base)
	second := contractSession(t, "native-2", contractMachine, base.Add(time.Hour))
	theirs := contractSession(t, "native-3", contractOther, base.Add(2*time.Hour))
	put := func(session domain.Session, user string, visibility domain.Visibility, now time.Time) (ports.WorkSession, bool, error) {
		return store.PutWorkSession(ctx, ports.WorkSessionPut{
			Session: ports.WorkSession{Session: session, UserID: user, Visibility: visibility}, Now: now,
		})
	}

	t.Run("create and idempotent upsert", func(t *testing.T) {
		created, isNew, err := put(first, owner.ID, "", base)
		if err != nil || !isNew || created.Visibility != domain.VisibilityPrivate || !created.UpdatedAt.Equal(base) {
			t.Fatalf("create = %+v %v %v", created, isNew, err)
		}
		again, isNew, err := put(first, owner.ID, "", base)
		if err != nil || isNew || !again.UpdatedAt.Equal(base.Add(time.Second)) {
			t.Fatalf("upsert = %+v %v %v", again, isNew, err)
		}
		if _, _, err := put(second, owner.ID, domain.VisibilityProject, base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := put(theirs, other.ID, "", base.Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		got, err := store.GetWorkSession(asOwner, first.ID)
		if err != nil || got.Git.Branch != "main" || got.Counters.Prompts != 2 || got.UserID != owner.ID {
			t.Fatalf("round trip = %+v %v", got, err)
		}
	})

	t.Run("owner, machine, compare-and-swap and status rules", func(t *testing.T) {
		if _, _, err := put(first, other.ID, "", base); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("another user = %v, want not found", err)
		}
		moved := first
		moved.MachineID = contractOther
		if _, _, err := put(moved, owner.ID, "", base); !errors.Is(err, ports.ErrSessionMachineMismatch) {
			t.Fatalf("another machine = %v", err)
		}
		_, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{
			Session:           ports.WorkSession{Session: first, UserID: owner.ID},
			ExpectedUpdatedAt: base.Add(-time.Hour), Now: base,
		})
		if !errors.Is(err, ports.ErrSessionStale) {
			t.Fatalf("stale = %v", err)
		}
		closed := first
		closed.Status, closed.EndReason, closed.EndedAt = domain.SessionClosed, domain.SessionEndExit, base.Add(time.Minute)
		stored, _, err := put(closed, owner.ID, "", base.Add(2*time.Minute))
		if err != nil || stored.Status != domain.SessionClosed {
			t.Fatalf("close = %+v %v", stored, err)
		}
		if _, _, err := put(first, owner.ID, "", base.Add(3*time.Minute)); !errors.Is(err, ports.ErrSessionStatusConflict) {
			t.Fatalf("reopen = %v", err)
		}
		if _, _, err := put(closed, owner.ID, domain.VisibilityProject, base.Add(3*time.Minute)); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("visibility change via PUT = %v, want validation error", err)
		}
		createOnly, isNew, err := store.PutWorkSession(ctx, ports.WorkSessionPut{
			Session: ports.WorkSession{Session: first, UserID: owner.ID}, CreateOnly: true, Now: base,
		})
		if err != nil || isNew || createOnly.Status != domain.SessionClosed {
			t.Fatalf("create-only = %+v %v %v", createOnly, isNew, err)
		}
		user, machine, err := store.WorkSessionOwner(ctx, first.ID)
		if err != nil || user != owner.ID || machine != contractMachine {
			t.Fatalf("owner = %s %s %v", user, machine, err)
		}
	})

	t.Run("reads follow visibility", func(t *testing.T) {
		if _, err := store.GetWorkSession(asOther, first.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("other reads private = %v", err)
		}
		if _, err := store.GetWorkSession(asOther, second.ID); err != nil {
			t.Fatalf("other reads project session = %v", err)
		}
		if _, err := store.GetWorkSession(ctx, first.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("a context without a reader must fail closed: %v", err)
		}
		ids := func(ctx context.Context, filter ports.WorkSessionFilter) []string {
			sessions, err := store.ListWorkSessions(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			out := []string{}
			for _, session := range sessions {
				out = append(out, session.ID)
			}
			return out
		}
		if got := ids(asAdmin, ports.WorkSessionFilter{}); !slices.Equal(got, []string{theirs.ID, second.ID, first.ID}) {
			t.Fatalf("admin list = %v", got)
		}
		if got := ids(asOther, ports.WorkSessionFilter{}); !slices.Equal(got, []string{theirs.ID, second.ID}) {
			t.Fatalf("other list = %v", got)
		}
		key := domain.SessionKey("claude", "native-1", contractMachine)
		for name, tc := range map[string]struct {
			filter ports.WorkSessionFilter
			want   []string
		}{
			"user":            {ports.WorkSessionFilter{UserID: owner.ID}, []string{second.ID, first.ID}},
			"machine":         {ports.WorkSessionFilter{MachineID: contractOther}, []string{theirs.ID}},
			"status":          {ports.WorkSessionFilter{Status: domain.SessionClosed}, []string{first.ID}},
			"since":           {ports.WorkSessionFilter{Since: base.Add(30 * time.Minute)}, []string{theirs.ID, second.ID}},
			"key":             {ports.WorkSessionFilter{Harness: "claude", Key: key}, []string{first.ID}},
			"project":         {ports.WorkSessionFilter{ProjectID: "elsewhere"}, []string{}},
			"allowed_project": {ports.WorkSessionFilter{AllowedProjects: []string{"ws_contract"}, Limit: 1}, []string{theirs.ID}},
			"allowed_empty":   {ports.WorkSessionFilter{AllowedProjects: []string{"elsewhere"}, Limit: 10}, []string{}},
			"page":            {ports.WorkSessionFilter{Limit: 1, Offset: 1}, []string{second.ID}},
		} {
			if got := ids(asAdmin, tc.filter); !slices.Equal(got, tc.want) {
				t.Errorf("%s: %v, want %v", name, got, tc.want)
			}
		}
		// Parity check: AllowedProjects filters BEFORE LIMIT when newer sessions exist in other projects.
		newerOther := contractSession(t, "native-other-proj", contractMachine, base.Add(5*time.Hour))
		newerOther.ProjectID = "ws_other_proj"
		if _, _, err := put(newerOther, owner.ID, domain.VisibilityProject, base.Add(5*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got := ids(asAdmin, ports.WorkSessionFilter{AllowedProjects: []string{"ws_contract"}, Limit: 1}); !slices.Equal(got, []string{theirs.ID}) {
			t.Fatalf("allowed projects before limit = %v, want [%s]", got, theirs.ID)
		}
	})

	t.Run("events are idempotent, bounded and ordered by seq", func(t *testing.T) {
		event := func(seq int64) ports.WorkSessionEvent {
			return ports.WorkSessionEvent{Seq: seq, SessionEvent: domain.SessionEvent{At: base, Kind: domain.SessionEventTool, Tool: "Bash"}}
		}
		result, err := store.AppendWorkSessionEvents(ctx, second.ID, []ports.WorkSessionEvent{event(30), event(10)})
		if err != nil || result.Inserted != 2 {
			t.Fatalf("append = %+v %v", result, err)
		}
		result, err = store.AppendWorkSessionEvents(ctx, second.ID, []ports.WorkSessionEvent{event(10), event(20)})
		if err != nil || result.Inserted != 1 || result.Duplicates != 1 {
			t.Fatalf("replay = %+v %v", result, err)
		}
		events, err := store.ListWorkSessionEvents(ctx, second.ID, 0, 0)
		if err != nil || len(events) != 3 || events[0].Seq != 10 || events[2].Seq != 30 || events[0].Tool != "Bash" {
			t.Fatalf("events = %+v %v", events, err)
		}
		page, err := store.ListWorkSessionEvents(ctx, second.ID, 10, 1)
		if err != nil || len(page) != 1 || page[0].Seq != 20 {
			t.Fatalf("page = %+v %v", page, err)
		}
		if _, err := store.AppendWorkSessionEvents(ctx, "ses-2026-12-08-claude-0000000000000000", []ports.WorkSessionEvent{event(1)}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing session = %v", err)
		}
		many := make([]ports.WorkSessionEvent, 0, ports.MaxWorkSessionEvents)
		for seq := int64(100); len(many) < ports.MaxWorkSessionEvents; seq++ {
			many = append(many, event(seq))
		}
		result, err = store.AppendWorkSessionEvents(ctx, second.ID, many)
		if err != nil || result.Inserted != ports.MaxWorkSessionEvents-3 || result.Dropped != 3 {
			t.Fatalf("limit = %+v %v", result, err)
		}
	})

	t.Run("records and owners by session reference", func(t *testing.T) {
		if _, _, err := store.CreateProject(ctx, domain.Project{ID: "ws_contract", Name: "WS", Kind: domain.ProjectKindApp}); err != nil {
			t.Fatal(err)
		}
		write := ports.WithWriteVisibility(ports.WithActorID(ctx, owner.ID), domain.VisibilityPrivate)
		note, _, err := store.CreateNote(write, domain.Note{ProjectID: "ws_contract", Title: "attributed", Body: "b",
			Provenance: domain.Provenance{Session: "native-2", Harness: "claude"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CreateNote(write, domain.Note{ProjectID: "ws_contract", Title: "unrelated", Body: "b"}); err != nil {
			t.Fatal(err)
		}
		refs := []string{second.ID, "native-2"}
		mine, err := store.ListSessionRecords(asOwner, refs, owner.ID, "ws_contract", 10)
		if err != nil || len(mine) != 1 || mine[0].ID != note.ID || mine[0].Kind != "note" || mine[0].Title != "attributed" || mine[0].CreatedBy != owner.ID {
			t.Fatalf("owner records = %+v %v", mine, err)
		}
		if theirsView, err := store.ListSessionRecords(asOther, refs, owner.ID, "ws_contract", 10); err != nil || len(theirsView) != 0 {
			t.Fatalf("private record leaked: %+v %v", theirsView, err)
		}
		for _, ref := range []string{second.ID, "native-2"} {
			users, err := store.WorkSessionUsers(ctx, ref, "ws_contract")
			if err != nil || !slices.Equal(users, []string{owner.ID}) {
				t.Fatalf("users(%s) = %v %v", ref, users, err)
			}
		}
		if users, err := store.WorkSessionUsers(ctx, "native-unknown", "ws_contract"); err != nil || len(users) != 0 {
			t.Fatalf("unknown = %v %v", users, err)
		}
		// Pre-claiming by another user does not show up in owner's ListSessionRecords.
		otherWrite := ports.WithWriteVisibility(ports.WithActorID(ctx, other.ID), domain.VisibilityProject)
		if _, _, err := store.CreateNote(otherWrite, domain.Note{ProjectID: "ws_contract", Title: "preclaimed", Body: "b",
			Provenance: domain.Provenance{Session: "native-2", Harness: "claude"}}); err != nil {
			t.Fatal(err)
		}
		if mineAgain, err := store.ListSessionRecords(asOwner, refs, owner.ID, "ws_contract", 10); err != nil || len(mineAgain) != 1 || mineAgain[0].ID != note.ID {
			t.Fatalf("preclaimed leaked = %+v %v", mineAgain, err)
		}
		// Cross-project WorkSessionUsers ignores sessions in other projects.
		if users, err := store.WorkSessionUsers(ctx, "native-2", "other_project"); err != nil || len(users) != 0 {
			t.Fatalf("cross-project users = %v %v, want empty", users, err)
		}
	})
}
