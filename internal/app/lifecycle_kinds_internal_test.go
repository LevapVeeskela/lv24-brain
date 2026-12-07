package app

import (
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/ports"
)

func TestKindListsHaveNoDrift(t *testing.T) {
	// Arrange / Act / Assert
	for _, kind := range ports.LifecycleRecordKinds() {
		if err := validateRecordKind(kind); err != nil {
			t.Errorf("validateRecordKind(%q) = %v, want nil", kind, err)
		}
	}
	for _, kind := range ports.RecordKinds() {
		// A memo has its own verbs and no record lifecycle; a session is
		// machine-written activity metadata with its own status; a takeaway
		// has its own review verbs.
		wantOK := kind != ports.RecordState && kind != ports.RecordMemo && kind != ports.RecordSession &&
			kind != ports.RecordTakeaway
		if err := validateRecordKind(kind); (err == nil) != wantOK {
			t.Errorf("validateRecordKind(%q) err = %v, want ok = %v", kind, err, wantOK)
		}
	}
	err := validateRecordKind("bogus")
	if err == nil {
		t.Fatal("validateRecordKind(bogus) = nil, want error")
	}
	if want := "(" + strings.Join(ports.LifecycleRecordKinds(), ", ") + ")"; !strings.Contains(err.Error(), want) {
		t.Errorf("validateRecordKind(bogus) = %q, want the registry list %s", err, want)
	}
}
