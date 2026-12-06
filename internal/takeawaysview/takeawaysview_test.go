package takeawaysview

import (
	"errors"
	"fmt"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestCodedMessagePrintsTheCodeOnce(t *testing.T) {
	cases := []struct {
		err  error
		code string
		ok   bool
	}{
		{&app.ReflectCallError{Code: app.ReflectCodeReflectionOff, Field: "reflection.mode", Message: "is off"}, "reflection_off", true},
		{fmt.Errorf("wrapped: %w", &domain.TakeawayError{Code: domain.TakeawayCodeInvalidTransition, Field: "takeaway.status", Message: "final"}), "invalid_transition", true},
		{errors.New("disk full"), "", false},
	}
	for _, test := range cases {
		code, message, ok := CodedMessage(test.err)
		if code != test.code || ok != test.ok {
			t.Fatalf("%v: code %q ok %v", test.err, code, ok)
		}
		if ok && (message == "" || len(message) >= len(test.err.Error())+1 || message[len(message)-1] == ')') {
			t.Fatalf("%v: message %q keeps the code suffix", test.err, message)
		}
	}
}

func TestItemLinesAndCompleteness(t *testing.T) {
	result := app.ReflectSubmitResult{ProjectID: "alpha", Items: []app.ReflectItemResult{
		{Status: app.ReflectItemCreated, ID: "tk-a", Contradicts: "tk-b"},
		{Status: app.ReflectItemRefused, Code: "unknown_polarity", Message: "must be positive or negative"},
	}}
	lines := SubmitOf(result).Lines()
	if lines[0] != "1. created tk-a contradicts tk-b" || lines[1] != "2. refused unknown_polarity: must be positive or negative" {
		t.Fatalf("lines = %q", lines)
	}
	if !SubmitComplete(result, 2) || SubmitComplete(result, 3) || SubmitComplete(app.ReflectSubmitResult{}, 0) {
		t.Fatal("SubmitComplete disagrees with the item count")
	}
}

func TestStoragePathAndRowOmitTheBodyOnLists(t *testing.T) {
	project := domain.Takeaway{ID: "tk-a", ProjectID: "alpha", Body: "text"}
	global := domain.Takeaway{ID: "tk-g", Body: "text"}
	if StoragePath(project) != "projects/alpha/takeaways/tk-a.md" || StoragePath(global) != "global/takeaways/tk-g.md" {
		t.Fatalf("paths = %q %q", StoragePath(project), StoragePath(global))
	}
	if RowOf(project, false).Body != nil || RowOf(project, true).Body == nil {
		t.Fatal("body presence does not follow withBody")
	}
}
