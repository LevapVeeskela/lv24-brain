package serverstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// The machine registry contract (S4 §6.1) runs against the memory store and
// against PostgreSQL through this adapter, so both keep the same semantics.
// Synthetic ids only.

const (
	contractMachine = "01jd0000000000000000000001"
	contractOther   = "01jd0000000000000000000002"
)

func TestMachineContractMemoryStore(t *testing.T) {
	runMachineContract(t, httpapi.NewMemoryStore())
}

func TestMachineContractPostgres(t *testing.T) {
	runMachineContract(t, newTestStore(t))
}

func runMachineContract(t *testing.T, store httpapi.Store) {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	owner := contractUser(t, ctx, store, "owner@example.test")
	intruder := contractUser(t, ctx, store, "intruder@example.test")
	machine := domain.EnrolledMachine{ID: contractMachine, UserID: owner.ID, Name: "devbox", OS: "linux", Arch: "amd64", EngineVersion: "0.33.0"}
	token := func(userID, hash string) httpapi.APITokenRecord {
		return httpapi.APITokenRecord{UserID: userID, Name: "machine devbox", Role: domain.RoleMember, TokenHash: hash}
	}

	t.Run("enrol binds the token", func(t *testing.T) {
		enrolled, stored, reactivated, err := store.EnrollMachine(ctx, machine, token(owner.ID, "hash-1"), base)
		if err != nil || reactivated || enrolled.Revision != 1 || enrolled.Status != domain.MachineActive ||
			stored.MachineID != contractMachine || !enrolled.LastSeen.Equal(base) {
			t.Fatalf("enrol = %+v %+v %v %v", enrolled, stored, reactivated, err)
		}
	})

	t.Run("another user is machine_owned", func(t *testing.T) {
		stolen := machine
		stolen.UserID = intruder.ID
		_, _, _, err := store.EnrollMachine(ctx, stolen, token(intruder.ID, "hash-x"), base)
		if !errors.Is(err, domain.ErrMachineOwned) {
			t.Fatalf("err = %v, want machine owned", err)
		}
		tokens, _ := store.ListAPITokens(ctx, intruder.ID)
		if len(tokens) != 0 {
			t.Fatalf("refused enrolment kept a token: %+v", tokens)
		}
	})

	t.Run("token user must be the owner", func(t *testing.T) {
		_, _, _, err := store.EnrollMachine(ctx, machine, token(intruder.ID, "hash-y"), base)
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("err = %v, want validation", err)
		}
	})

	t.Run("rename checks the revision", func(t *testing.T) {
		if _, err := store.RenameMachine(ctx, contractMachine, "laptop", 9); !isConflict(err) {
			t.Fatalf("stale rename = %v", err)
		}
		renamed, err := store.RenameMachine(ctx, contractMachine, "laptop", 1)
		if err != nil || renamed.Name != "laptop" || renamed.Revision != 2 {
			t.Fatalf("rename = %+v %v", renamed, err)
		}
		if _, err := store.RenameMachine(ctx, "01jd0000000000000000000009", "x", 0); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("missing rename = %v", err)
		}
	})

	t.Run("touch is bounded to once a minute", func(t *testing.T) {
		if err := store.TouchMachine(ctx, contractMachine, "0.34.0", base.Add(30*time.Second)); err != nil {
			t.Fatal(err)
		}
		current, _ := store.GetMachine(ctx, contractMachine)
		if !current.LastSeen.Equal(base) || current.EngineVersion != "0.33.0" {
			t.Fatalf("touch inside the interval wrote %+v", current)
		}
		if err := store.TouchMachine(ctx, contractMachine, "0.34.0", base.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		current, _ = store.GetMachine(ctx, contractMachine)
		if !current.LastSeen.Equal(base.Add(time.Minute)) || current.EngineVersion != "0.34.0" || current.Revision != 2 {
			t.Fatalf("touch after the interval = %+v", current)
		}
	})

	t.Run("list filters by user", func(t *testing.T) {
		second := domain.EnrolledMachine{ID: contractOther, UserID: intruder.ID, Name: "other", OS: "windows", Arch: "arm64"}
		if _, _, _, err := store.EnrollMachine(ctx, second, token(intruder.ID, "hash-2"), base); err != nil {
			t.Fatal(err)
		}
		all, err := store.ListMachines(ctx, httpapi.MachineFilter{})
		if err != nil || len(all) != 2 || all[0].ID != contractMachine {
			t.Fatalf("all = %+v %v", all, err)
		}
		mine, _ := store.ListMachines(ctx, httpapi.MachineFilter{UserID: owner.ID})
		if len(mine) != 1 || mine[0].ID != contractMachine {
			t.Fatalf("mine = %+v", mine)
		}
	})

	t.Run("token lookup carries the machine's last_seen", func(t *testing.T) {
		found, err := store.FindAPITokenByHash(ctx, "hash-1", base.Add(2*time.Minute))
		if err != nil || found.MachineLastSeen == nil || !found.MachineLastSeen.Equal(base.Add(time.Minute)) {
			t.Fatalf("lookup = %+v %v", found, err)
		}
		other, err := store.FindAPITokenByHash(ctx, "hash-2", base.Add(2*time.Minute))
		if err != nil || other.MachineLastSeen == nil {
			t.Fatalf("other lookup = %+v %v", other, err)
		}
	})

	t.Run("re-enrolment revokes the machine's earlier tokens", func(t *testing.T) {
		if _, _, _, err := store.EnrollMachine(ctx, machine, token(owner.ID, "hash-3"), base.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.FindAPITokenByHash(ctx, "hash-1", base.Add(3*time.Minute)); err == nil {
			t.Fatal("the earlier machine token is still valid after re-enrolment")
		}
		if _, err := store.FindAPITokenByHash(ctx, "hash-3", base.Add(3*time.Minute)); err != nil {
			t.Fatalf("new token: %v", err)
		}
	})

	t.Run("revoke revokes bound tokens atomically and records who", func(t *testing.T) {
		current, _ := store.GetMachine(ctx, contractMachine)
		if _, _, err := store.RevokeMachine(ctx, contractMachine, 0, owner.Revision+5, owner.ID, base); !isConflict(err) {
			t.Fatalf("stale owner revision = %v", err)
		}
		if _, _, err := store.RevokeMachine(ctx, contractMachine, current.Revision+1, 0, owner.ID, base); !isConflict(err) {
			t.Fatalf("stale machine revision = %v", err)
		}
		revoked, count, err := store.RevokeMachine(ctx, contractMachine, current.Revision, owner.Revision, owner.ID, base.Add(3*time.Minute))
		if err != nil || count != 1 || revoked.Status != domain.MachineRevoked || revoked.RevokedBy != owner.ID {
			t.Fatalf("revoke = %+v %d %v", revoked, count, err)
		}
		stored, _ := store.GetMachine(ctx, contractMachine)
		if stored.RevokedBy != owner.ID {
			t.Fatalf("revoked_by not stored: %+v", stored)
		}
		for _, hash := range []string{"hash-1", "hash-3"} {
			if _, err := store.FindAPITokenByHash(ctx, hash, base.Add(4*time.Minute)); err == nil {
				t.Fatalf("token %s still valid after revoke", hash)
			}
		}
		if _, err := store.FindAPITokenByHash(ctx, "hash-2", base.Add(4*time.Minute)); err != nil {
			t.Fatalf("another machine's token was revoked: %v", err)
		}
		_ = store.TouchMachine(ctx, contractMachine, "0.35.0", base.Add(time.Hour))
		after, _ := store.GetMachine(ctx, contractMachine)
		if after.EngineVersion == "0.35.0" {
			t.Fatal("touch wrote a revoked machine")
		}
	})

	t.Run("the owner re-enrols a machine they revoked", func(t *testing.T) {
		before, _ := store.GetMachine(ctx, contractMachine)
		enrolled, _, reactivated, err := store.EnrollMachine(ctx, machine, token(owner.ID, "hash-4"), base.Add(time.Hour))
		if err != nil || !reactivated || enrolled.Status != domain.MachineActive || enrolled.Name != "laptop" ||
			enrolled.Revision != before.Revision+1 || !enrolled.FirstSeen.Equal(base) || enrolled.RevokedBy != "" {
			t.Fatalf("re-enrol = %+v %v %v", enrolled, reactivated, err)
		}
	})

	t.Run("a machine revoked by someone else is machine_revoked", func(t *testing.T) {
		current, _ := store.GetMachine(ctx, contractMachine)
		if _, _, err := store.RevokeMachine(ctx, contractMachine, current.Revision, 0, "admin-user-id", base.Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := store.EnrollMachine(ctx, machine, token(owner.ID, "hash-5"), base.Add(3*time.Hour))
		if !errors.Is(err, domain.ErrMachineRevoked) {
			t.Fatalf("err = %v, want machine revoked", err)
		}
		if _, err := store.FindAPITokenByHash(ctx, "hash-5", base.Add(3*time.Hour)); err == nil {
			t.Fatal("a refused re-enrolment kept its token")
		}
		after, _ := store.GetMachine(ctx, contractMachine)
		if after.Status != domain.MachineRevoked || after.RevokedBy != "admin-user-id" {
			t.Fatalf("refused re-enrolment changed the machine: %+v", after)
		}
	})

	t.Run("deleting the user removes machines", func(t *testing.T) {
		if _, err := store.DeleteUser(ctx, intruder.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := store.GetMachine(ctx, contractOther); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("machine after user delete = %v", err)
		}
	})
}

func contractUser(t *testing.T, ctx context.Context, store httpapi.Store, login string) httpapi.UserRecord {
	t.Helper()
	record, _, err := store.CreateUser(ctx, domain.User{Login: login, Role: domain.RoleMember, AuthSource: "local"}, "")
	if err != nil {
		t.Fatalf("create %s: %v", login, err)
	}
	return record
}

func isConflict(err error) bool {
	var conflict *httpapi.ConflictError
	return errors.As(err, &conflict)
}
