package app

import (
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
		wantOK := kind != ports.RecordState
		if err := validateRecordKind(kind); (err == nil) != wantOK {
			t.Errorf("validateRecordKind(%q) err = %v, want ok = %v", kind, err, wantOK)
		}
	}
	if err := validateRecordKind("bogus"); err == nil {
		t.Error("validateRecordKind(bogus) = nil, want error")
	}
}
