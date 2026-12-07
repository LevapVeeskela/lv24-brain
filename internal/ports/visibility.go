package ports

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

type recordReaderContextKey struct{}

// WithRecordReader attaches the reader every server store read filters by
// (S4 §5). The HTTP layer sets it after authentication, next to the actor, so
// the store layer is the one place that hides private records.
func WithRecordReader(ctx context.Context, reader domain.RecordReader) context.Context {
	return context.WithValue(ctx, recordReaderContextKey{}, reader)
}

// RecordReaderFromContext returns the reader stored by WithRecordReader. A
// context without one gets the zero reader, which sees no private record:
// a read path that forgot to set a reader fails closed.
func RecordReaderFromContext(ctx context.Context) domain.RecordReader {
	reader, _ := ctx.Value(recordReaderContextKey{}).(domain.RecordReader)
	return reader
}

type writeVisibilityContextKey struct{}

// WithWriteVisibility attaches the visibility a create stores, resolved and
// authorised by the HTTP layer. It travels like the owner (WithActorID) so
// the record and its visibility are written in one statement.
func WithWriteVisibility(ctx context.Context, visibility domain.Visibility) context.Context {
	if visibility == "" {
		return ctx
	}
	return context.WithValue(ctx, writeVisibilityContextKey{}, visibility)
}

// WriteVisibilityFromContext returns the visibility for a create, or project
// when none was set (the behaviour before visibility existed).
func WriteVisibilityFromContext(ctx context.Context) domain.Visibility {
	visibility, _ := ctx.Value(writeVisibilityContextKey{}).(domain.Visibility)
	return visibility.Effective()
}
