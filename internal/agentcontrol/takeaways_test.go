package agentcontrol

import (
	"context"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app"
)

// recordingTakeaways records the feedback options the service forwards.
type recordingTakeaways struct {
	TakeawayApp
	feedback app.TakeawayFeedbackOptions
}

func (r *recordingTakeaways) TakeawayFeedback(_ context.Context, opts app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error) {
	r.feedback = opts
	return app.TakeawayFeedbackResult{ID: opts.ID}, nil
}

func TestTakeawayServiceBindsTheMachineLocalSessionLog(t *testing.T) {
	// Arrange
	inner := &recordingTakeaways{}
	service := newTakeawayService(&app.App{}, t.TempDir()).(takeawayService)
	service.TakeawayApp = inner

	// Act
	_, err := service.TakeawayFeedback(context.Background(), app.TakeawayFeedbackOptions{ID: "tk-1"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if inner.feedback.Pointers == nil || inner.feedback.Events == nil || inner.feedback.Machine != nil {
		t.Fatalf("feedback options = %+v", inner.feedback)
	}
}

func TestTakeawayServiceIsAbsentWithoutADataDir(t *testing.T) {
	if service := newTakeawayService(&app.App{}, ""); service != nil {
		t.Fatalf("service = %#v, want nil", service)
	}
}
