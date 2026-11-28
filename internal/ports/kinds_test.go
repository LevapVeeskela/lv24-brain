package ports

import (
	"reflect"
	"testing"
)

// A plain search keeps ideas (existing contract) but leaves memos out.
func TestDefaultSearchExcludesOnlyMemos(t *testing.T) {
	if want := []string{"memo"}; !reflect.DeepEqual(DefaultSearchExcludedKinds(), want) {
		t.Fatalf("DefaultSearchExcludedKinds = %v, want %v", DefaultSearchExcludedKinds(), want)
	}
}

func TestKindListsHaveNoDrift(t *testing.T) {
	// Arrange
	all := RecordKinds()

	// Act / Assert
	if want := []string{"state", "note", "decision", "attempt", "handoff", "idea", "memo"}; !reflect.DeepEqual(all, want) {
		t.Fatalf("RecordKinds = %v, want %v", all, want)
	}
	if want := []string{"note", "decision", "attempt", "handoff"}; !reflect.DeepEqual(RecordIDKinds(), want) {
		t.Fatalf("RecordIDKinds = %v, want %v", RecordIDKinds(), want)
	}
	if want := []string{"note", "decision", "attempt", "handoff", "idea"}; !reflect.DeepEqual(LifecycleRecordKinds(), want) {
		t.Fatalf("LifecycleRecordKinds = %v, want %v", LifecycleRecordKinds(), want)
	}
	if want := []string{"idea", "memo"}; !reflect.DeepEqual(RetrievalExcludedKinds(), want) {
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
