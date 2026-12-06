package agentcontrol

import (
	"context"

	"github.com/levapveeskela/lv24-brain/internal/adapters/fsstore"
	"github.com/levapveeskela/lv24-brain/internal/adapters/localapi"
	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// SessionApp is the session read surface of *app.App the local API serves.
type SessionApp interface {
	ListSessions(context.Context, app.SessionListOptions) (app.SessionListResult, error)
	GetSession(ctx context.Context, projectID, id string) (domain.Session, error)
	ReadSessionEvents(context.Context, ports.SessionEventLog, app.SessionEventsOptions) (app.SessionEventsResult, error)
}

var _ SessionApp = (*app.App)(nil)

// sessionService binds the session use cases to the machine-local event log
// of the data directory.
type sessionService struct {
	SessionApp
	log ports.SessionEventLog
}

// SessionEvents implements localapi.SessionService.
func (s sessionService) SessionEvents(ctx context.Context, opts app.SessionEventsOptions) (app.SessionEventsResult, error) {
	return s.ReadSessionEvents(ctx, s.log, opts)
}

// newSessionService returns the session surface of application, or nil when
// the app does not serve sessions (the routes then report unavailable).
func newSessionService(application MemoryApp, dataDir string) localapi.SessionService {
	sessions, ok := application.(SessionApp)
	if !ok || dataDir == "" {
		return nil
	}
	return sessionService{SessionApp: sessions, log: fsstore.NewSessionLog(dataDir)}
}
