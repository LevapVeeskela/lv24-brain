package agentcontrol

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/localapi"
	"github.com/levapveeskela/lv24-brain/internal/app"
)

// TakeawayApp is the takeaway review surface of *app.App the local API
// serves.
type TakeawayApp interface {
	ListTakeaways(context.Context, app.TakeawayListOptions) (app.TakeawayListResult, error)
	SetTakeawayStatus(context.Context, app.TakeawayStatusOptions) (app.TakeawayStatusResult, error)
	TakeawayFeedback(context.Context, app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error)
}

var _ TakeawayApp = (*app.App)(nil)

// takeawayService binds feedback to the machine-local session log of the
// data directory: the voting session is resolved through this machine's
// session pointer, and the event log bounds the votes of one session. The
// machine resolver stays the app default (machine.json).
type takeawayService struct {
	TakeawayApp
	log *fsstore.SessionLog
}

// TakeawayFeedback implements localapi.TakeawayService.
func (s takeawayService) TakeawayFeedback(ctx context.Context, opts app.TakeawayFeedbackOptions) (app.TakeawayFeedbackResult, error) {
	opts.Pointers = s.log
	opts.Events = s.log
	return s.TakeawayApp.TakeawayFeedback(ctx, opts)
}

// newTakeawayService returns the takeaway surface of application, or nil when
// the app does not serve takeaways (the routes then report unavailable).
func newTakeawayService(application MemoryApp, dataDir string) localapi.TakeawayService {
	takeaways, ok := application.(TakeawayApp)
	if !ok || dataDir == "" {
		return nil
	}
	return takeawayService{TakeawayApp: takeaways, log: fsstore.NewSessionLog(dataDir)}
}
