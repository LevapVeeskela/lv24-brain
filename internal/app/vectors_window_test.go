package app_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// windowEmbedder records the rune length of every text of every call and
// fails a call when fail returns an error for one of its texts, as a runtime
// with a small context window does.
type windowEmbedder struct {
	mu    sync.Mutex
	calls [][]int
	sent  []string
	fail  func(text string) error
}

func (w *windowEmbedder) Space(context.Context) (domain.VectorSpace, error) { return fakeSpace, nil }

func (w *windowEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	w.mu.Lock()
	lengths := make([]int, len(texts))
	for i, text := range texts {
		lengths[i] = utf8.RuneCountInString(text)
	}
	w.calls = append(w.calls, lengths)
	w.sent = append(w.sent, texts...)
	fail := w.fail
	w.mu.Unlock()
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if fail != nil {
			if err := fail(text); err != nil {
				return nil, err
			}
		}
		out[i] = fakeVector(text)
	}
	return out, nil
}

func (w *windowEmbedder) requests() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.calls)
}

// above fails every text longer than limit runes with kind and status.
func above(limit int, kind ports.EmbedderErrorKind, status int) func(string) error {
	return func(text string) error {
		if utf8.RuneCountInString(text) > limit {
			return &ports.EmbedderError{Kind: kind, Status: status, Message: "input is too large to process"}
		}
		return nil
	}
}

func windowApp(f *vectorFixture, embedder ports.Embedder) *app.App {
	return app.New(f.cfg, app.Dependencies{
		Store: f.store, Connections: f.connection, Takeaways: f.store,
		Now: func() time.Time { return f.now },
		Vectors: app.VectorDependencies{
			Store:    f.vectors,
			Embedder: func(context.Context) (ports.Embedder, error) { return embedder, nil },
			Sources:  f.lookup,
		},
	})
}

// longNote saves a note whose embedded text is far above MaxEmbedTextRunes.
func longNote(t *testing.T, f *vectorFixture, title string) {
	t.Helper()
	f.notes(t)
	body := strings.Repeat("lorem ", 600)
	if _, err := f.app().Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: title, Body: body}); err != nil {
		t.Fatal(err)
	}
}

func withBatch(f *vectorFixture, size int) { f.cfg.Embeddings.Batch = &size }

func runWindow(t *testing.T, f *vectorFixture, embedder ports.Embedder) (app.IndexVectorsResult, error) {
	t.Helper()
	return windowApp(f, embedder).IndexVectors(context.Background(), app.IndexVectorsOptions{})
}

func requireNoFailures(t *testing.T, f *vectorFixture) {
	t.Helper()
	if failures, err := f.vectors.Failures(context.Background(), fakeSpace); err != nil || len(failures) != 0 {
		t.Fatalf("failures = %+v, %v", failures, err)
	}
}

func TestIndexVectorsRefusedLongTextSucceedsAtHalfLength(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	longNote(t, f, "long refused note")
	embedder := &windowEmbedder{fail: above(1000, ports.EmbedderRefused, 400)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Embedded != 1 || result.Shortened != 1 || result.Failed != 0 || remaining(result) != 0 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{2000}, {1000}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
	requireNoFailures(t, f)
}

func TestIndexVectorsServerErrorBatchGoesOneByOneAndShortens(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	longNote(t, f, "long window note")
	f.notes(t, "short one text", "short two text")
	embedder := &windowEmbedder{fail: above(500, ports.EmbedderUnavailable, 500)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Embedded != 3 || result.Shortened != 1 || result.Failed != 0 || result.Stopped != "" {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if len(embedder.calls) == 0 || len(embedder.calls[0]) != 3 {
		t.Fatalf("calls = %v", embedder.calls)
	}
	want := [][]int{embedder.calls[0]}
	for _, length := range embedder.calls[0] {
		if length == app.MaxEmbedTextRunes {
			want = append(want, []int{2000}, []int{1000}, []int{500})
			continue
		}
		want = append(want, []int{length})
	}
	if !slices.Contains(embedder.calls[0], app.MaxEmbedTextRunes) || !slices.EqualFunc(embedder.calls, want, slices.Equal) {
		t.Fatalf("calls = %v, want %v", embedder.calls, want)
	}
	requireNoFailures(t, f)
}

func TestIndexVectorsLearnsTheTextLimitWithinOneRun(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	withBatch(f, 1)
	longNote(t, f, "first long note")
	longNote(t, f, "second long note")
	longNote(t, f, "third long note")
	embedder := &windowEmbedder{fail: above(500, ports.EmbedderUnavailable, 500)}

	// Act
	first, err := runWindow(t, f, embedder)

	// Assert: the first shortened success leaves the limit, the second
	// lowers it, and the third text is sent at 500 runes at once.
	if err != nil || first.Embedded != 3 || first.Shortened != 3 {
		t.Fatalf("first = %+v, err %v", first, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{2000}, {1000}, {500}, {2000}, {1000}, {500}, {500}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}

	// The limit is not persisted, and a shortened vector is current.
	longNote(t, f, "fourth long note")
	second, err := runWindow(t, f, embedder)
	if err != nil || second.Already != 3 || second.Embedded != 1 || second.Shortened != 1 {
		t.Fatalf("second = %+v, err %v", second, err)
	}
	if !slices.EqualFunc(embedder.calls[7:], [][]int{{2000}, {1000}, {500}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
}

func TestIndexVectorsTransientServerErrorDoesNotLowerTheLimit(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	withBatch(f, 1)
	longNote(t, f, "first long note")
	longNote(t, f, "second long note")
	var mu sync.Mutex
	failed := false
	embedder := &windowEmbedder{fail: func(string) error {
		mu.Lock()
		defer mu.Unlock()
		if failed {
			return nil
		}
		failed = true
		return &ports.EmbedderError{Kind: ports.EmbedderUnavailable, Status: 500, Message: "transient"}
	}}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Embedded != 2 || result.Shortened != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{2000}, {1000}, {2000}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
}

func TestIndexVectorsLimitLearnedInOneByOnePassCutsLaterTexts(t *testing.T) {
	// Arrange: batches of three; four long records.
	f := newVectorFixture(t, "", nil, nil)
	withBatch(f, 3)
	for _, title := range []string{"long a", "long b", "long c", "long d"} {
		longNote(t, f, title)
	}
	embedder := &windowEmbedder{fail: above(500, ports.EmbedderUnavailable, 500)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert: the second shortened success in the one-by-one pass lowers the
	// limit for the third text of that pass and for the next batch.
	if err != nil || result.Embedded != 4 || result.Shortened != 4 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	want := [][]int{{2000, 2000, 2000}, {2000}, {1000}, {500}, {2000}, {1000}, {500}, {500}, {500}}
	if !slices.EqualFunc(embedder.calls, want, slices.Equal) {
		t.Fatalf("calls = %v, want %v", embedder.calls, want)
	}
}

func TestIndexVectorsMediumTextIsCutToTheFloor(t *testing.T) {
	// Arrange: "s", newline, 398 runes: 400 runes.
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t)
	if _, err := f.app().Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: "s",
		Body: strings.Repeat("x", 398)}); err != nil {
		t.Fatal(err)
	}
	embedder := &windowEmbedder{fail: above(app.MinEmbedTextRunes, ports.EmbedderRefused, 400)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Embedded != 1 || result.Shortened != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{400}, {250}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
}

func TestIndexVectorsPersistentServerErrorStopsAfterBoundedRequests(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	longNote(t, f, "long broken provider note")
	embedder := &windowEmbedder{fail: above(0, ports.EmbedderUnavailable, 500)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if ports.EmbedderErrorKindOf(err) != ports.EmbedderUnavailable || result.Stopped != "unavailable" ||
		result.Embedded != 0 || result.Failed != 0 || remaining(result) != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{2000}, {1000}, {500}, {250}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
	requireNoFailures(t, f)
}

func TestIndexVectorsPersistentRefusalRecordsFailureAndContinues(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	withBatch(f, 1)
	longNote(t, f, "POISON long note")
	f.notes(t, "good text here")
	embedder := &windowEmbedder{fail: func(text string) error {
		if strings.Contains(text, "POISON") {
			return &ports.EmbedderError{Kind: ports.EmbedderRefused, Status: 400, Message: "refused"}
		}
		return nil
	}}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Failed != 1 || result.Embedded != 1 || result.Shortened != 0 || result.Stopped != "" {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	var poisoned [][]int
	for i, text := range embedder.sent {
		if strings.Contains(text, "POISON") {
			poisoned = append(poisoned, embedder.calls[i])
		}
	}
	if len(embedder.calls) != 5 || !slices.EqualFunc(poisoned, [][]int{{2000}, {1000}, {500}, {250}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
	failures, err := f.vectors.Failures(context.Background(), fakeSpace)
	if err != nil || len(failures) != 1 || failures[0].Count != 1 {
		t.Fatalf("failures = %+v, %v", failures, err)
	}
}

func TestIndexVectorsDoesNotShortenOnOtherErrors(t *testing.T) {
	cases := []struct {
		kind   ports.EmbedderErrorKind
		status int
	}{
		{ports.EmbedderUnavailable, 0},
		{ports.EmbedderUnavailable, 408},
		{ports.EmbedderUnavailable, 429},
		{ports.EmbedderUnavailable, 502},
		{ports.EmbedderUnavailable, 503},
		{ports.EmbedderUnavailable, 504},
		{ports.EmbedderUnauthorized, 401},
		{ports.EmbedderMisconfigured, 404},
		{ports.EmbedderBlocked, 0},
	}
	for _, tc := range cases {
		for _, notes := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s-%d-%d-records", tc.kind, tc.status, notes), func(t *testing.T) {
				// Arrange
				f := newVectorFixture(t, "", nil, nil)
				longNote(t, f, "long note")
				if notes == 2 {
					f.notes(t, "short note text")
				}
				embedder := &windowEmbedder{fail: above(0, tc.kind, tc.status)}

				// Act
				result, err := runWindow(t, f, embedder)

				// Assert
				if embedder.requests() != 1 || ports.EmbedderErrorKindOf(err) != tc.kind || result.Stopped != string(tc.kind) ||
					result.Failed != 0 {
					t.Fatalf("requests %d, result %+v, err %v", embedder.requests(), result, err)
				}
				requireNoFailures(t, f)
			})
		}
	}
}

func TestIndexVectorsBadResponseIsNotShortened(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	longNote(t, f, "long unreadable note")
	embedder := &windowEmbedder{fail: above(0, ports.EmbedderBadResponse, 200)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || embedder.requests() != 1 || result.Failed != 1 || result.Stopped != "" {
		t.Fatalf("requests %d, result %+v, err %v", embedder.requests(), result, err)
	}
}

func TestIndexVectorsShortTextIsNotRetriedShorter(t *testing.T) {
	for _, tc := range []struct {
		kind    ports.EmbedderErrorKind
		status  int
		stopped string
		failed  int
	}{
		{ports.EmbedderRefused, 400, "", 1},
		{ports.EmbedderUnavailable, 500, "unavailable", 0},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			// Arrange
			f := newVectorFixture(t, "", nil, nil)
			f.notes(t)
			// "s", newline, body: exactly MinEmbedTextRunes runes.
			body := strings.Repeat("x", app.MinEmbedTextRunes-2)
			if _, err := f.app().Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: "s", Body: body}); err != nil {
				t.Fatal(err)
			}
			embedder := &windowEmbedder{fail: above(0, tc.kind, tc.status)}

			// Act
			result, _ := runWindow(t, f, embedder)

			// Assert
			if embedder.requests() != 1 || embedder.calls[0][0] != app.MinEmbedTextRunes || result.Stopped != tc.stopped ||
				result.Failed != tc.failed {
				t.Fatalf("calls %v, result %+v", embedder.calls, result)
			}
		})
	}
}

func TestIndexVectorsCutsOnRuneBoundaries(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	f.notes(t)
	body := strings.Repeat("жж😀", 1000)
	if _, err := f.app().Note(context.Background(), app.NoteInput{ProjectID: "demo", Title: "cyr", Body: body}); err != nil {
		t.Fatal(err)
	}
	full := "cyr\n" + body
	embedder := &windowEmbedder{fail: above(app.MinEmbedTextRunes, ports.EmbedderRefused, 413)}

	// Act
	result, err := runWindow(t, f, embedder)

	// Assert
	if err != nil || result.Embedded != 1 || result.Shortened != 1 {
		t.Fatalf("result = %+v, err %v", result, err)
	}
	if !slices.EqualFunc(embedder.calls, [][]int{{2000}, {1000}, {500}, {250}}, slices.Equal) {
		t.Fatalf("calls = %v", embedder.calls)
	}
	for _, text := range embedder.sent {
		if !utf8.ValidString(text) || !strings.HasPrefix(full, text) {
			t.Fatalf("text of %d runes is not a valid prefix", utf8.RuneCountInString(text))
		}
	}
	if !strings.HasSuffix(embedder.sent[1], "😀") {
		t.Fatal("the 1,000-rune cut does not end with the four-byte rune")
	}
}

func TestIndexVectorsCancelBetweenAttemptsSendsNothingMore(t *testing.T) {
	// Arrange
	f := newVectorFixture(t, "", nil, nil)
	longNote(t, f, "long cancelled note")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	embedder := &windowEmbedder{fail: func(string) error {
		cancel()
		return &ports.EmbedderError{Kind: ports.EmbedderRefused, Status: 400, Message: "refused"}
	}}

	// Act
	_, err := windowApp(f, embedder).IndexVectors(ctx, app.IndexVectorsOptions{})

	// Assert
	if !errors.Is(err, context.Canceled) || embedder.requests() != 1 {
		t.Fatalf("requests %d, err %v", embedder.requests(), err)
	}
	requireNoFailures(t, f)
}
