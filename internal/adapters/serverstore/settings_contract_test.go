package serverstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// The settings, audit-of-read and session-share contract (S4 §7, §9, §5;
// migration 0016) on the memory store and on PostgreSQL. Synthetic ids only.

func TestSettingsContractMemoryStore(t *testing.T) {
	runSettingsContract(t, httpapi.NewMemoryStore())
}

func TestSettingsContractPostgres(t *testing.T) {
	runSettingsContract(t, newTestStore(t))
}

func runSettingsContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := ports.WithActor(context.Background(), "settings-super")
	change := func(key string, value json.RawMessage) (*httpapi.StoredSetting, error) {
		return store.PutSetting(ctx, httpapi.SettingChange{
			Key: key, Value: value, UpdatedBy: "user-super",
			Event: httpapi.SecurityEvent{Action: httpapi.AuditSettingChanged, EntityKind: "setting", EntityID: key},
		})
	}

	t.Run("set, replace and clear with audit", func(t *testing.T) {
		previous, err := change(domain.SettingCaptureLevel, json.RawMessage(`"prompts"`))
		if err != nil || previous != nil {
			t.Fatalf("first set = %+v %v", previous, err)
		}
		previous, err = change(domain.SettingCaptureLevel, json.RawMessage(`"full"`))
		if err != nil || previous == nil || string(previous.Value) != `"prompts"` {
			t.Fatalf("replace previous = %+v %v", previous, err)
		}
		stored, err := store.ListSettings(ctx)
		if err != nil || len(stored) != 1 || stored[0].Key != domain.SettingCaptureLevel ||
			string(stored[0].Value) != `"full"` || stored[0].UpdatedBy != "user-super" || stored[0].UpdatedAt.IsZero() {
			t.Fatalf("stored = %+v %v", stored, err)
		}
		if _, err := change(domain.SettingCaptureLevel, nil); err != nil {
			t.Fatal(err)
		}
		if stored, err := store.ListSettings(ctx); err != nil || len(stored) != 0 {
			t.Fatalf("after clear = %+v %v", stored, err)
		}
		events, err := store.ListAuditEvents(ctx, httpapi.AuditFilter{Action: httpapi.AuditSettingChanged, Limit: 10})
		if err != nil || len(events) != 3 {
			t.Fatalf("audit = %+v %v", events, err)
		}
		detail, _ := json.Marshal(events[0].Detail)
		var got map[string]any
		_ = json.Unmarshal(detail, &got)
		if events[0].EntityID != domain.SettingCaptureLevel || got["from"] != "full" || got["to"] != nil || got["cleared"] != true || events[0].Actor != "settings-super" {
			t.Fatalf("clear event = %+v", events[0])
		}
	})

	t.Run("access audit rows and filters", func(t *testing.T) {
		at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
		rows := []httpapi.AccessAuditEntry{
			{At: at, ActorID: "admin-1", SubjectUserID: "user-a", EntityKind: "note", EntityID: "note-1", Action: "read", Route: "GET /v1/notes/{id}", Reason: "review", Count: 1},
			{At: at.Add(time.Minute), ActorID: "admin-1", SubjectUserID: "user-b", EntityKind: "note", Action: "list", Route: "GET /v1/projects/{id}/notes", Count: 4},
			{At: at.Add(2 * time.Minute), ActorID: "admin-2", SubjectUserID: "user-a", EntityKind: "session", EntityID: "ses-1", Action: "read", Count: 1},
		}
		if err := store.RecordAccessAudit(ctx, rows); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordAccessAudit(ctx, []httpapi.AccessAuditEntry{{ActorID: "admin-1", SubjectUserID: "user-a", EntityKind: "note", Action: "read"}, {ActorID: "admin-1"}}); err == nil {
			t.Fatal("an invalid row was accepted")
		}
		all, err := store.ListAccessAudit(ctx, httpapi.AccessAuditFilter{})
		if err != nil || len(all) != 3 || all[0].EntityID != "ses-1" || all[2].Reason != "review" || all[1].Count != 4 || all[1].EntityID != "" {
			t.Fatalf("all (all-or-none) = %+v %v", all, err)
		}
		check := func(name string, filter httpapi.AccessAuditFilter, want int) {
			got, err := store.ListAccessAudit(ctx, filter)
			if err != nil || len(got) != want {
				t.Fatalf("%s = %+v %v, want %d", name, got, err, want)
			}
		}
		since, until := at.Add(time.Minute), at.Add(2*time.Minute)
		check("subject", httpapi.AccessAuditFilter{SubjectUserID: "user-a"}, 2)
		check("actor", httpapi.AccessAuditFilter{ActorID: "admin-2"}, 1)
		check("kind", httpapi.AccessAuditFilter{EntityKind: "note"}, 2)
		check("since", httpapi.AccessAuditFilter{Since: &since}, 2)
		check("until", httpapi.AccessAuditFilter{Until: &until}, 2)
		check("limit", httpapi.AccessAuditFilter{Limit: 1}, 1)
		check("offset", httpapi.AccessAuditFilter{Offset: 2}, 1)
	})

	t.Run("share a work session", func(t *testing.T) {
		owner := contractUser(t, context.Background(), store, "share-owner@example.test")
		started := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		session := contractSession(t, "native-share", contractMachine, started)
		created, _, err := store.PutWorkSession(ctx, ports.WorkSessionPut{
			Session: ports.WorkSession{Session: session, UserID: owner.ID}, Now: started, DefaultVisibility: domain.VisibilityProject,
		})
		if err != nil || created.Visibility != domain.VisibilityProject {
			t.Fatalf("create with default visibility = %+v %v", created, err)
		}
		shared, changed, err := store.ShareWorkSession(ctx, ports.WorkSessionShare{ID: session.ID, Visibility: domain.VisibilityPrivate, Now: started.Add(time.Minute)})
		if err != nil || !changed || shared.Visibility != domain.VisibilityPrivate || !shared.UpdatedAt.After(created.UpdatedAt) {
			t.Fatalf("share = %+v %v %v", shared, changed, err)
		}
		if _, changed, err := store.ShareWorkSession(ctx, ports.WorkSessionShare{ID: session.ID, Visibility: domain.VisibilityPrivate, Now: started.Add(2 * time.Minute)}); err != nil || changed {
			t.Fatalf("repeat share changed = %v %v", changed, err)
		}
		if _, _, err := store.ShareWorkSession(ctx, ports.WorkSessionShare{ID: session.ID, Visibility: domain.VisibilityProject, ExpectedUpdatedAt: created.UpdatedAt, Now: started.Add(3 * time.Minute)}); !errors.Is(err, ports.ErrSessionStale) {
			t.Fatalf("stale share = %v", err)
		}
		if _, _, err := store.ShareWorkSession(ctx, ports.WorkSessionShare{ID: session.ID, Visibility: domain.VisibilityOrg, Now: started.Add(3 * time.Minute)}); err == nil {
			t.Fatal("org share accepted")
		}
		if _, _, err := store.ShareWorkSession(ctx, ports.WorkSessionShare{ID: "ses-missing", Visibility: domain.VisibilityProject}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing session = %v", err)
		}
	})
}
