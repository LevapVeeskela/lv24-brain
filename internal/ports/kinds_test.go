package ports

import (
	"reflect"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// A plain search keeps ideas (existing contract) but leaves memos, sessions
// and takeaways out.
func TestDefaultSearchExcludesMemosAndSessions(t *testing.T) {
	if want := []string{"memo", "session", "takeaway"}; !reflect.DeepEqual(DefaultSearchExcludedKinds(), want) {
		t.Fatalf("DefaultSearchExcludedKinds = %v, want %v", DefaultSearchExcludedKinds(), want)
	}
}

func TestKindListsHaveNoDrift(t *testing.T) {
	// Arrange
	all := RecordKinds()

	// Act / Assert
	if want := []string{"state", "note", "decision", "attempt", "handoff", "idea", "memo", "session", "takeaway"}; !reflect.DeepEqual(all, want) {
		t.Fatalf("RecordKinds = %v, want %v", all, want)
	}
	if want := []string{"note", "decision", "attempt", "handoff"}; !reflect.DeepEqual(RecordIDKinds(), want) {
		t.Fatalf("RecordIDKinds = %v, want %v", RecordIDKinds(), want)
	}
	if want := []string{"note", "decision", "attempt", "handoff", "idea"}; !reflect.DeepEqual(LifecycleRecordKinds(), want) {
		t.Fatalf("LifecycleRecordKinds = %v, want %v", LifecycleRecordKinds(), want)
	}
	if want := []string{"idea", "memo", "session", "takeaway"}; !reflect.DeepEqual(RetrievalExcludedKinds(), want) {
		t.Fatalf("RetrievalExcludedKinds = %v, want %v", RetrievalExcludedKinds(), want)
	}
	if want := []string{"state", "note", "decision", "attempt", "handoff"}; !reflect.DeepEqual(ExportDefaultKinds(), want) {
		t.Fatalf("ExportDefaultKinds = %v, want %v", ExportDefaultKinds(), want)
	}
	for _, kind := range append(RecordIDKinds(), RetrievalExcludedKinds()...) {
		if !containsKind(all, kind) {
			t.Fatalf("kind %q is not in RecordKinds", kind)
		}
	}
}

// The session kind is declared twice because domain cannot import ports; the
// two constants must never drift.
func TestRecordSessionEqualsDomainSessionKind(t *testing.T) {
	if RecordSession != domain.SessionKind {
		t.Fatalf("RecordSession = %q, domain.SessionKind = %q", RecordSession, domain.SessionKind)
	}
	if containsKind(ExportDefaultKinds(), RecordSession) || containsKind(LifecycleRecordKinds(), RecordSession) {
		t.Fatalf("session must not be exported by default or have a record lifecycle")
	}
}

// The takeaway kind is declared twice because domain cannot import ports; the
// two constants must never drift. Takeaways have their own review verbs, reach
// context only through the lessons layer and are not exported by default.
func TestRecordTakeawayEqualsDomainTakeawayKind(t *testing.T) {
	if RecordTakeaway != domain.TakeawayKind {
		t.Fatalf("RecordTakeaway = %q, domain.TakeawayKind = %q", RecordTakeaway, domain.TakeawayKind)
	}
	if containsKind(ExportDefaultKinds(), RecordTakeaway) || containsKind(LifecycleRecordKinds(), RecordTakeaway) ||
		!containsKind(DefaultSearchExcludedKinds(), RecordTakeaway) {
		t.Fatalf("takeaway must not be exported by default, have a record lifecycle or be in a plain search")
	}
}
