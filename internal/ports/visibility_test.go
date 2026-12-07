package ports

import (
	"context"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestRecordReaderContextFailsClosed(t *testing.T) {
	// Arrange
	bare := context.Background()
	reader := domain.RecordReader{UserID: "u1", OwnPrivate: true}
	// Act
	zero := RecordReaderFromContext(bare)
	got := RecordReaderFromContext(WithRecordReader(bare, reader))
	// Assert
	if zero.CanSee(domain.VisibilityPrivate, "") || !zero.FiltersPrivate() {
		t.Fatal("a context without a reader must see no private record")
	}
	if got != reader {
		t.Fatalf("reader = %+v, want %+v", got, reader)
	}
}

func TestWriteVisibilityDefaultsToProject(t *testing.T) {
	bare := context.Background()
	if got := WriteVisibilityFromContext(bare); got != domain.VisibilityProject {
		t.Fatalf("default = %q, want project", got)
	}
	if got := WriteVisibilityFromContext(WithWriteVisibility(bare, "")); got != domain.VisibilityProject {
		t.Fatalf("empty = %q, want project", got)
	}
	if got := WriteVisibilityFromContext(WithWriteVisibility(bare, domain.VisibilityPrivate)); got != domain.VisibilityPrivate {
		t.Fatalf("private = %q", got)
	}
}
