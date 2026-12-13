package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/auth"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
)

// BuildInfo is the version payload served at /version.
type BuildInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Go      string `json:"go"`
}

// Config configures the HTTP API.
type Config struct {
	Secret         []byte
	Issuer         string
	Audience       string
	AccessTTL      time.Duration
	RefreshTTL     time.Duration
	TokenPrefix    string
	MaxBodyBytes   int64
	SSEHeartbeat   time.Duration
	SSERetry       time.Duration
	LoginRateLimit int
	// TrustedProxies are peers whose X-Forwarded-For is honoured when
	// attributing requests to clients for rate limiting.
	TrustedProxies []netip.Prefix
	// PublicURL is the external origin (scheme://host[:port]) used for
	// links the server hands out, such as the device verification URI.
	// Empty derives it from the request (forwarded headers only from
	// TrustedProxies).
	PublicURL string
	// StreamHeartbeat, when set, replaces the SSEHeartbeat ticker of every
	// open stream: it returns the tick channel and a stop function. Each
	// tick writes a heartbeat and re-checks the stream's credential. Nil
	// uses a ticker of SSEHeartbeat; tests set it to tick on demand.
	StreamHeartbeat func() (<-chan time.Time, func())
	// MachineIdleExpiry refuses a machine-bound token whose machine was not
	// seen for longer than this (401 machine_expired). 0 disables the check;
	// the server sets domain.DefaultMachineIdleExpiry unless configured.
	MachineIdleExpiry time.Duration
	PasswordParams    auth.Argon2Params
	OIDC              auth.OIDCProvider
	OIDCAllowSignup   bool
	ConnectorRunner   ConnectorRunner
	Now               func() time.Time
	Logger            *slog.Logger
	// RequestLogger receives one structured record per HTTP request. Nil uses
	// Logger.
	RequestLogger *slog.Logger
	// Metrics enables request metrics. Nil disables them.
	Metrics *Metrics
	Build   BuildInfo
	// SupportedSchemaVersion is the newest database schema this binary
	// understands, shown by GET /v1/admin/status; zero omits it.
	SupportedSchemaVersion int
	// Logs is the in-memory log ring behind GET /v1/logs (S4 §10); nil
	// answers 503 logs_unavailable.
	Logs LogSource
	// RetentionSchedule reports this process's retention job for GET
	// /v1/admin/status; nil, or a nil answer, means it runs no retention.
	RetentionSchedule func() *RetentionSchedule
	// TranscriptDir is where session transcripts are stored (S4 §6.2), one
	// gzip file per session; empty refuses transcript uploads.
	TranscriptDir string
	// DatasetDir is where dataset jobs write their files (S6 §8), one directory
	// per job; empty disables dataset jobs (503 datasets_unavailable).
	DatasetDir string
	// SettingDefaults replaces built-in setting defaults (S4 §7): the
	// server passes its environment values of the retention keys here, so
	// a key that is not set shows and applies them. Keys and values are
	// validated by New.
	SettingDefaults map[string]any

	// OIDCDisplayName names the identity provider on the console's sign-in
	// page (GET /v1/auth/methods); empty uses "Single sign-on".
	OIDCDisplayName string
	// Console serves the browser console (S5 §4) for GET and HEAD requests
	// that no API or probe route matched, outside /v1/. Nil disables it: such
	// requests answer the JSON 404 envelope.
	Console http.Handler
	// ConsoleInsecureCookies drops Secure and the __Host- prefix from the
	// console's refresh cookie, for a loopback test stand over plain HTTP.
	ConsoleInsecureCookies bool

	// privateReadHook receives the reads of other users' private records
	// (see API.recordPrivateReads); nil selects the access audit
	// (accessaudit.go). Package tests set it to record or fail the calls.
	privateReadHook func(r *http.Request, action privateReadAction, reads []privateRead) error
	// capturePolicyHook returns the capture policy of a request (see
	// API.capturePolicy); nil selects the settings store.
	capturePolicyHook func(r *http.Request) CapturePolicy
}

// API is the brain HTTP surface.
type API struct {
	cfg    Config
	store  Store
	bridge authBridge
	auth   *auth.Service
	broker *broker
	flows  *flowStore
	mux    *routeMux
	logger *slog.Logger
	// requestLogger writes the structured per-request log.
	requestLogger *slog.Logger
	metrics       *Metrics
	limit         *loginLimiter
	// accountLimit bounds login attempts per account across all clients.
	accountLimit *loginLimiter
	sseTickets   *sseTickets
	// devices holds pending device authorizations; deviceLimit bounds their
	// anonymous starts per client address.
	devices     *deviceFlows
	deviceLimit *loginLimiter
	// machinesSeen throttles last_seen writes of machine-bound tokens.
	machinesSeen *machineSeen
	// patterns lists every authenticated route pattern in registration order
	// (route-walking tests enumerate the read routes from it).
	patterns []string
	// privateReadHook receives the reads of other users' private records
	// (see recordPrivateReads): the access audit unless a test replaced it.
	privateReadHook func(r *http.Request, action privateReadAction, reads []privateRead) error
	// settings caches the resolved server settings (handlers_settings.go).
	settings settingsCache
	// capturePolicyHook: see Config.capturePolicyHook.
	capturePolicyHook func(r *http.Request) CapturePolicy
	// sessionEvents bounds uploaded session events per machine.
	sessionEvents *eventLimiter
	// sessionEventIdempotency caches recent event batch responses by
	// (userID, sessionID, Idempotency-Key).
	sessionEventIdempotency *sessionEventIdempotencyCache
	// transcriptLocks serializes concurrent transcript renames per session id.
	transcriptLocks [64]sync.Mutex
	// logStreams counts open GET /v1/logs/stream connections (handlers_logs.go).
	logStreams logStreamSlots
	// datasets runs dataset jobs and holds their download links (datasets.go).
	datasets *datasetService
	// links are the single-use download links of datasets, exports and the
	// audit CSV (datasets_links.go).
	links *downloadLinks
	// importPlanChecked, when set (tests only), runs between the plan check
	// of a bound import and its writes (handlers_exchange.go).
	importPlanChecked func()
	// countsCache holds the table counts of GET /v1/admin/status
	// (handlers_stats.go).
	countsCache statusCountsCache

	handlerOnce sync.Once
	handler     http.Handler
}

// New validates cfg, wires authentication and returns an API.
func New(cfg Config, store Store) (*API, error) {
	if store == nil {
		return nil, errors.New("httpapi: store is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Issuer == "" {
		cfg.Issuer = "lv24-brain"
	}
	if cfg.Audience == "" {
		cfg.Audience = "lv24-brain-api"
	}
	if cfg.AccessTTL <= 0 {
		cfg.AccessTTL = 15 * time.Minute
	}
	if cfg.RefreshTTL <= 0 {
		cfg.RefreshTTL = 30 * 24 * time.Hour
	}
	if cfg.RefreshTTL <= cfg.AccessTTL {
		return nil, errors.New("httpapi: refresh ttl must exceed access ttl")
	}
	if cfg.TokenPrefix == "" {
		cfg.TokenPrefix = "brain_"
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = 1 << 20
	}
	if cfg.SSEHeartbeat <= 0 {
		cfg.SSEHeartbeat = 15 * time.Second
	}
	if cfg.SSERetry <= 0 {
		cfg.SSERetry = 3 * time.Second
	}
	if cfg.PasswordParams == (auth.Argon2Params{}) {
		cfg.PasswordParams = auth.DefaultArgon2Params
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Build.Version == "" {
		cfg.Build = CurrentBuildInfo()
	}
	if cfg.RequestLogger == nil {
		cfg.RequestLogger = cfg.Logger
	}
	if _, err := domain.ResolveSettings(nil, cfg.SettingDefaults); err != nil {
		return nil, fmt.Errorf("httpapi: setting defaults: %w", err)
	}

	signer, err := auth.NewSigner(auth.SignerConfig{
		Secret:   cfg.Secret,
		Issuer:   cfg.Issuer,
		Audience: cfg.Audience,
		TTL:      cfg.AccessTTL,
		Leeway:   30 * time.Second,
		Now:      cfg.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("httpapi: %w", err)
	}
	bridge := authBridge{store: store, now: cfg.Now}
	service, err := auth.NewService(auth.ServiceConfig{
		Signer:         signer,
		Users:          bridge,
		Sessions:       store,
		APITokens:      bridge,
		RefreshTTL:     cfg.RefreshTTL,
		PasswordParams: cfg.PasswordParams,
		Now:            cfg.Now,
	})
	if err != nil {
		return nil, fmt.Errorf("httpapi: %w", err)
	}
	api := &API{
		cfg:           cfg,
		store:         store,
		bridge:        bridge,
		auth:          service,
		broker:        newBroker(),
		mux:           newRouteMux(),
		logger:        cfg.Logger,
		requestLogger: cfg.RequestLogger,
		metrics:       cfg.Metrics,
		limit:         newLoginLimiter(cfg.LoginRateLimit, time.Minute, cfg.Now),
		accountLimit:  newLoginLimiter(cfg.LoginRateLimit, time.Minute, cfg.Now),
		sseTickets:    newSSETickets(cfg.Now),
		devices:       newDeviceFlows(cfg.Now),
		deviceLimit:   newLoginLimiter(cfg.LoginRateLimit, time.Minute, cfg.Now),
		machinesSeen:  newMachineSeen(cfg.Now),

		privateReadHook: cfg.privateReadHook,

		capturePolicyHook:       cfg.capturePolicyHook,
		sessionEvents:           newEventLimiter(ports.WorkSessionEventRateLimit, time.Minute, cfg.Now),
		sessionEventIdempotency: newSessionEventIdempotencyCache(cfg.Now),
	}
	if api.privateReadHook == nil {
		api.privateReadHook = api.auditPrivateReads
	}
	if api.capturePolicyHook == nil {
		api.capturePolicyHook = api.capturePolicyFromSettings
	}
	if cfg.OIDC != nil {
		api.flows = newFlowStore(cfg.Now, oidcFlowTTL, 1024)
	}
	if cfg.Metrics != nil {
		cfg.Metrics.SetSSEClients(api.broker.subscriberCount)
	}
	api.links = newDownloadLinks(api.cfg.Now)
	api.datasets = newDatasetService(api)
	api.routes()
	return api, nil
}

// Handler returns the composed HTTP handler.
func (a *API) Handler() http.Handler {
	a.handlerOnce.Do(func() {
		var h http.Handler = a.instrument(a.mux.ServeMux)
		h = a.logRequests(h)
		h = a.securityHeaders(h)
		h = a.recoverPanics(h)
		h = a.requestIDs(h)
		a.handler = h
	})
	return a.handler
}

// Routes returns every authenticated route pattern ("METHOD /path") in
// registration order. Tests walk it so a new read route cannot skip its
// visibility decision.
func (a *API) Routes() []string { return slices.Clone(a.patterns) }

// Close releases long-lived SSE subscribers.
func (a *API) Close() { a.broker.close() }

func (a *API) routes() {
	a.mux.HandleFunc("GET /health", a.health)
	a.mux.HandleFunc("GET /ready", a.ready)
	a.mux.HandleFunc("GET /version", a.version)
	a.mux.HandleFunc("GET /openapi.json", a.openAPI)

	a.mux.HandleFunc("POST /v1/auth/login", a.login)
	a.mux.HandleFunc("POST /v1/auth/refresh", a.refresh)
	a.mux.HandleFunc("GET /v1/auth/methods", a.signInMethods)
	a.authedOrRefreshCookie("POST /v1/auth/logout", a.logout, domain.RoleViewer)
	a.authed("GET /v1/auth/me", a.me, domain.RoleViewer, false)
	a.authed("POST /v1/auth/password", a.changePassword, domain.RoleViewer, false)
	a.authed("POST /v1/auth/sessions/revoke-all", a.revokeOwnSessions, domain.RoleViewer, false)
	a.mux.HandleFunc("GET /v1/auth/oidc/login", a.oidcLogin)
	a.mux.HandleFunc("GET /v1/auth/oidc/callback", a.oidcCallback)
	a.mux.HandleFunc("POST /v1/auth/device", a.startDeviceAuthorization)
	a.mux.HandleFunc("POST /v1/auth/device/token", a.redeemDeviceAuthorization)
	a.authedCap("POST /v1/auth/device/approve", a.approveDeviceAuthorization, domain.CapManageOwnMachines)
	a.authedCap("POST /v1/auth/device/lookup", a.lookupDeviceAuthorization, domain.CapManageOwnMachines)

	a.authedCap("GET /v1/machines", a.listMachines, domain.CapReadOwnMachines)
	a.authedCap("POST /v1/machines", a.enrollMachine, domain.CapManageOwnMachines)
	a.authedCapScopeInHandler("PATCH /v1/machines/{id}", a.renameMachine, domain.CapManageOwnMachines)
	a.authedCapScopeInHandler("POST /v1/machines/{id}/revoke", a.revokeMachine, domain.CapManageOwnMachines)

	a.authed("PUT /v1/sessions/{id}", a.putSession, domain.RoleMember, false)
	a.authed("POST /v1/sessions/{id}/events", a.postSessionEvents, domain.RoleMember, false)
	a.authed("POST /v1/sessions/{id}/transcript", a.postSessionTranscript, domain.RoleMember, false)
	a.authed("GET /v1/sessions", a.listSessions, domain.RoleViewer, false)
	a.authed("GET /v1/sessions/{id}", a.getSession, domain.RoleViewer, false)
	a.authed("GET /v1/sessions/{id}/events", a.listSessionEvents, domain.RoleViewer, false)
	a.authed("GET /v1/sessions/{id}/records", a.listSessionRecords, domain.RoleViewer, false)
	a.authed("POST /v1/sessions/{id}/share", a.shareSession, domain.RoleMember, false)

	// Relations, takeaways and proposals (S4 §8, handlers_{relations,takeaways,proposals}.go).
	a.authed("GET /v1/relations", a.listRelations, domain.RoleViewer, false)
	a.authed("POST /v1/relations", a.setRelations, domain.RoleMember, false)
	a.authed("GET /v1/relations/{id}", a.getRelation, domain.RoleViewer, false)
	a.authed("POST /v1/relations/{id}/judge", a.judgeRelation, domain.RoleMember, false)
	a.authed("GET /v1/takeaways", a.listTakeaways, domain.RoleViewer, false)
	a.authed("POST /v1/takeaways", a.createTakeaway, domain.RoleMember, false)
	a.authed("GET /v1/takeaways/{id}", a.getTakeaway, domain.RoleViewer, false)
	a.authed("PUT /v1/takeaways/{id}", a.updateTakeaway, domain.RoleMember, false)
	a.authed("POST /v1/takeaways/{id}/status", a.setTakeawayStatus, domain.RoleMember, false)
	a.authed("POST /v1/takeaways/{id}/feedback", a.takeawayFeedback, domain.RoleMember, false)
	a.authed("POST /v1/takeaways/{id}/share", a.shareTakeaway, domain.RoleMember, false)
	a.authed("GET /v1/proposals", a.listProposals, domain.RoleViewer, false)
	a.authed("GET /v1/proposals/{id}", a.getProposal, domain.RoleViewer, false)
	a.authed("PUT /v1/proposals/{id}", a.putProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/promote", a.promoteProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/promotion", a.promoteProposalRecord, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/reject", a.rejectProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/status", a.setProposalStatus, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/snooze", a.snoozeProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/reopen", a.reopenProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/claim", a.claimProposal, domain.RoleMember, false)
	a.authed("POST /v1/proposals/{id}/release", a.releaseProposal, domain.RoleMember, false)

	a.authedCap("GET /v1/settings", a.listSettings, domain.CapReadSettings)
	a.authedCap("GET /v1/settings/{key}", a.getSetting, domain.CapReadSettings)
	a.authedCap("PUT /v1/settings/{key}", a.putSetting, domain.CapManageSettings)
	a.authed("GET /v1/policy", a.getPolicy, domain.RoleViewer, false)
	a.authed("GET /v1/access-audit/mine", a.listOwnAccessAudit, domain.RoleViewer, false)
	a.authedCap("GET /v1/access-audit", a.listAccessAudit, domain.CapReadAudit)

	a.authedCap("GET /v1/users", a.listUsers, domain.CapManageUsers)
	a.authedCap("POST /v1/users", a.createUser, domain.CapManageUsers)
	a.authedCap("GET /v1/users/{id}", a.getUser, domain.CapManageUsers)
	a.authedCap("PATCH /v1/users/{id}", a.updateUser, domain.CapManageUsers)
	a.authedCap("DELETE /v1/users/{id}", a.deleteUser, domain.CapManageUsers)
	a.authedCap("POST /v1/users/{id}/sessions/revoke", a.revokeUserSessions, domain.CapManageUsers)
	a.authedCap("POST /v1/users/{id}/disable", a.disableUser, domain.CapManageUsers)
	a.authedCap("POST /v1/users/{id}/enable", a.enableUser, domain.CapManageUsers)
	a.authedCap("GET /v1/users/{id}/stats", a.userStats, domain.CapManageUsers)

	a.authed("GET /v1/tokens", a.listTokens, domain.RoleViewer, false)
	a.authed("POST /v1/tokens", a.createToken, domain.RoleViewer, false)
	a.authed("DELETE /v1/tokens/{id}", a.revokeToken, domain.RoleViewer, false)

	a.authed("GET /v1/projects", a.listProjects, domain.RoleViewer, false)
	a.authed("POST /v1/projects", a.createProject, domain.RoleMember, false)
	a.authed("GET /v1/projects/{id}", a.getProject, domain.RoleViewer, false)
	a.authed("PATCH /v1/projects/{id}", a.updateProject, domain.RoleMember, false)
	a.authedCap("DELETE /v1/projects/{id}", a.deleteProject, domain.CapManageProjects)
	a.authedCap("GET /v1/projects/{id}/members", a.listProjectMembers, domain.CapManageProjects)
	a.authedCap("PUT /v1/projects/{id}/members/{user}", a.putProjectMember, domain.CapManageProjects)
	a.authedCap("DELETE /v1/projects/{id}/members/{user}", a.deleteProjectMember, domain.CapManageProjects)
	a.authedCap("PUT /v1/projects/{id}/access", a.putProjectAccess, domain.CapManageProjects)

	a.authed("GET /v1/projects/{id}/state", a.getState, domain.RoleViewer, false)
	a.authed("PUT /v1/projects/{id}/state", a.putState, domain.RoleMember, false)

	a.authed("GET /v1/projects/{id}/notes", a.listNotes, domain.RoleViewer, false)
	a.authed("POST /v1/projects/{id}/notes", a.createNote, domain.RoleMember, false)
	a.authed("GET /v1/notes/{id}", a.getNote, domain.RoleViewer, false)
	a.authed("PATCH /v1/notes/{id}", a.updateNote, domain.RoleMember, false)
	a.authed("DELETE /v1/notes/{id}", a.deleteNote, domain.RoleMember, false)

	a.authed("GET /v1/projects/{id}/decisions", a.listDecisions, domain.RoleViewer, false)
	a.authed("POST /v1/projects/{id}/decisions", a.createDecision, domain.RoleMember, false)
	a.authed("GET /v1/decisions/{id}", a.getDecision, domain.RoleViewer, false)
	a.authed("PATCH /v1/decisions/{id}", a.updateDecision, domain.RoleMember, false)
	a.authed("DELETE /v1/decisions/{id}", a.deleteDecision, domain.RoleMember, false)

	a.authed("GET /v1/projects/{id}/attempts", a.listAttempts, domain.RoleViewer, false)
	a.authed("POST /v1/projects/{id}/attempts", a.createAttempt, domain.RoleMember, false)
	a.authed("GET /v1/attempts/{id}", a.getAttempt, domain.RoleViewer, false)
	a.authed("PATCH /v1/attempts/{id}", a.updateAttempt, domain.RoleMember, false)
	a.authed("DELETE /v1/attempts/{id}", a.deleteAttempt, domain.RoleMember, false)

	a.authed("GET /v1/projects/{id}/handoffs", a.listHandoffs, domain.RoleViewer, false)
	a.authed("POST /v1/projects/{id}/handoffs", a.createHandoff, domain.RoleMember, false)
	a.authed("GET /v1/handoffs/{id}", a.getHandoff, domain.RoleViewer, false)
	a.authed("DELETE /v1/handoffs/{id}", a.deleteHandoff, domain.RoleMember, false)

	a.authed("POST /v1/projects/{project}/records/{kind}/{id}/review", a.reviewRecord, domain.RoleMember, false)
	a.authed("POST /v1/records/{kind}/{id}/review", a.reviewRecord, domain.RoleMember, false)
	a.authed("POST /v1/records/{kind}/{id}/share", a.shareRecord, domain.RoleMember, false)

	a.authed("GET /v1/search", a.search, domain.RoleViewer, false)
	a.authed("GET /v1/revisions", a.listRevisions, domain.RoleViewer, false)
	a.authedCap("GET /v1/audit", a.listAudit, domain.CapReadAudit)
	// Graph, server logs and hook health (S4 §10, handlers_{graph,logs,hooks}.go).
	a.authed("GET /v1/graph", a.getGraph, domain.RoleViewer, false)
	a.authedCap("GET /v1/logs", a.listLogs, domain.CapReadAudit)
	a.authedCap("GET /v1/admin/status", a.serverStatus, domain.CapReadAudit)
	a.authed("GET /v1/stats/mine", a.myStats, domain.RoleViewer, false)
	a.authedCapStream("GET /v1/logs/stream", a.streamLogs, domain.CapReadAudit)
	a.authedCap("GET /v1/hooks/health", a.hookHealth, domain.CapReadOwnMachines)

	a.authedCap("POST /v1/connectors/run", a.runConnector, domain.CapConnectors)
	a.authed("GET /v1/connectors/runs", a.listConnectorRuns, domain.RoleViewer, false)
	a.authed("GET /v1/connectors/runs/{id}/markdown", a.exportConnectorRun, domain.RoleViewer, false)
	a.authed("GET /v1/connectors/runs/{id}", a.getConnectorRun, domain.RoleViewer, false)

	// LvEF export and import (S4 §10, handlers_exchange.go).
	a.authedCap("POST /v1/export", a.exportArchive, domain.CapExportOwn)
	// The link routes (0.34, handlers_links.go): the download is public, its
	// single-use link is the credential.
	a.authedCap("POST /v1/export/link", a.createExportLink, domain.CapExportOwn)
	a.linkRoute("GET /v1/export/download", exportLinkPrefix, exportLinkTarget, domain.CapExportOwn, a.exportArchive)
	a.authedCap("POST /v1/audit/csv-link", a.createAuditCSVLink, domain.CapReadAudit)
	a.linkRoute("GET /v1/audit/csv", auditCSVLinkPrefix, auditCSVLinkTarget, domain.CapReadAudit, a.auditCSV)
	a.authedCap("POST /v1/import", a.importArchive, domain.CapImport)

	// Dataset jobs (S6 §8, handlers_datasets.go). The download is public: its
	// single-use link is the credential.
	a.authedCapScopeInHandler("POST /v1/datasets", a.createDatasetJob, domain.CapDatasetOwn)
	a.authedCap("GET /v1/datasets", a.listDatasetJobs, domain.CapDatasetOwn)
	a.authedCap("GET /v1/datasets/consent", a.getDatasetConsent, domain.CapDatasetOwn)
	a.authedCap("GET /v1/datasets/recipes", a.listDatasetRecipes, domain.CapDatasetOwn)
	a.authed("PUT /v1/datasets/consent", a.putDatasetConsent, domain.RoleMember, false)
	a.authedCap("GET /v1/datasets/{id}", a.getDatasetJob, domain.CapDatasetOwn)
	a.authed("POST /v1/datasets/{id}/cancel", a.cancelDatasetJob, domain.RoleMember, false)
	a.authed("DELETE /v1/datasets/{id}", a.deleteDatasetJob, domain.RoleMember, false)
	a.authedCap("POST /v1/datasets/{id}/download-link", a.createDatasetLink, domain.CapDatasetOwn)
	a.mux.HandleFunc("GET /v1/datasets/{id}/download", a.downloadDataset)

	a.authed("POST /v1/events/ticket", a.createEventTicket, domain.RoleViewer, false)
	a.authed("GET /v1/events", a.events, domain.RoleViewer, true)
}

// authed registers a handler behind authentication and a minimum role.
// allowTicket additionally accepts a single-use event-stream ticket in the
// query string (GET /v1/events only); long-lived tokens are header-only.
func (a *API) authed(pattern string, handler http.HandlerFunc, min domain.Role, allowTicket bool) {
	a.patterns = append(a.patterns, pattern)
	check := func(role domain.Role) bool { return role.AtLeast(min) }
	a.mux.Handle(pattern, a.withAuth(check, requiredScope(pattern, min), allowTicket, handler))
}

// authedOrRefreshCookie registers a handler like authed and additionally
// answers a request that carries no bearer token but the console's refresh
// cookie through cookieLogout (S5 §4.1). It is used by POST /v1/auth/logout
// only: the cookie authenticates nothing else.
func (a *API) authedOrRefreshCookie(pattern string, handler http.HandlerFunc, min domain.Role) {
	a.patterns = append(a.patterns, pattern)
	check := func(role domain.Role) bool { return role.AtLeast(min) }
	bearer := a.withAuth(check, requiredScope(pattern, min), false, handler)
	a.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if bearerToken(r) == "" {
			if _, ok := a.refreshCookie(r); ok {
				a.cookieLogout(w, r)
				return
			}
		}
		bearer.ServeHTTP(w, r)
	}))
}

// authedCapScopeInHandler registers a handler that admits every role holding
// capability but leaves the token scope to the handler (read is the floor):
// for routes whose capability depends on the target, such as an own machine
// (machines.manage_own, write scope) versus another user's (users.manage,
// admin scope). The handler must call requireCapability.
func (a *API) authedCapScopeInHandler(pattern string, handler http.HandlerFunc, capability domain.Capability) {
	a.patterns = append(a.patterns, pattern)
	check := func(role domain.Role) bool { return role.Can(capability) }
	a.mux.Handle(pattern, a.withAuth(check, domain.TokenScopeRead, false, handler))
}

// authedCap registers a handler behind authentication and one capability of
// the role table (domain.Role.Can). The token scope is the capability's scope,
// so a scoped API token narrows its owner's capabilities.
func (a *API) authedCap(pattern string, handler http.HandlerFunc, capability domain.Capability) {
	a.patterns = append(a.patterns, pattern)
	check := func(role domain.Role) bool { return role.Can(capability) }
	a.mux.Handle(pattern, a.withAuth(check, capability.Scope(), false, handler))
}

func (a *API) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.store.Ping(ctx); err != nil {
		a.logger.Warn("readiness check failed", "request_id", requestIDFrom(r.Context()), "error", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (a *API) version(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.cfg.Build)
}

type principalContextKey struct{}

// routeRoleContextKey holds the role check of the route withAuth admitted
// the request to.
type routeRoleContextKey struct{}

func principalFrom(ctx context.Context) (auth.Principal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(auth.Principal)
	return principal, ok
}

func (a *API) withAuth(allowed func(domain.Role) bool, scope domain.TokenScope, allowTicket bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var principal auth.Principal
		var grant *tokenGrant
		var err error
		if allowTicket {
			principal, grant, err = a.eventStreamPrincipal(r)
		} else {
			principal, grant, err = a.authenticate(r)
		}
		if err != nil {
			if !isCredentialError(err) {
				// A database or adapter failure is not the caller's fault.
				// Log it with the request id and never echo token material.
				a.logger.Error("authentication failed",
					"request_id", requestIDFrom(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"error", err,
				)
				writeErrorCode(w, http.StatusInternalServerError, "internal", "internal server error")
				return
			}
			if errors.Is(err, errMachineIdle) {
				writeErrorCode(w, http.StatusUnauthorized, machineExpiredCode,
					"this machine was not seen for too long; run brain login --server again")
				return
			}
			writeAuthError(w)
			return
		}
		// Token scopes are checked before the role so a narrowed token can
		// never do more than its scopes allow.
		if !grant.allowsScope(scope) {
			writeErrorCode(w, http.StatusForbidden, "insufficient_scope", "api token lacks the "+string(scope)+" scope")
			return
		}
		if !allowed(principal.User.Role) {
			writeErrorCode(w, http.StatusForbidden, "forbidden", "insufficient role")
			return
		}
		next.ServeHTTP(w, r.WithContext(authContext(r.Context(), principal, grant, allowed)))
	})
}

// authContext is the request context of an authenticated principal: the
// principal, the route's role check, the grant, the actor and the record
// reader every store read filters by (S4 §5).
func authContext(parent context.Context, principal auth.Principal, grant *tokenGrant, allowed func(domain.Role) bool) context.Context {
	ctx := context.WithValue(parent, principalContextKey{}, principal)
	// A long-lived response re-applies the route's role check on each
	// heartbeat (streamStillAuthorized).
	ctx = context.WithValue(ctx, routeRoleContextKey{}, allowed)
	if grant != nil {
		ctx = context.WithValue(ctx, grantContextKey{}, grant)
	}
	ctx = ports.WithActor(ctx, principal.User.Login)
	ctx = ports.WithActorID(ctx, principal.User.ID)
	ctx = ports.WithRecordReader(ctx, recordReader(ctx))
	if state := requestStateFrom(ctx); state != nil {
		state.userID = principal.User.ID
	}
	return ctx
}

// isCredentialError reports failures that legitimately mean the presented
// credential is unusable. Everything else is an infrastructure failure.
func isCredentialError(err error) bool {
	return errors.Is(err, auth.ErrInvalidToken) ||
		errors.Is(err, auth.ErrInvalidCredentials) ||
		errors.Is(err, auth.ErrInvalidRefresh)
}

// authenticate resolves the bearer credential. API tokens also return their
// grant (scopes, project allow-list); JWTs return a nil grant.
func (a *API) authenticate(r *http.Request) (auth.Principal, *tokenGrant, error) {
	raw := bearerToken(r)
	if raw == "" {
		return auth.Principal{}, nil, auth.ErrInvalidToken
	}
	if strings.HasPrefix(raw, a.cfg.TokenPrefix) {
		user, record, err := a.bridge.authenticateAPIToken(r.Context(), raw)
		if err != nil {
			return auth.Principal{}, nil, err
		}
		if a.machineIdle(record) {
			return auth.Principal{}, nil, errMachineIdle
		}
		a.noteMachineSeen(r, record.MachineID)
		return auth.Principal{User: user, AuthSource: "api_token"}, newTokenGrant(record), nil
	}
	principal, err := a.auth.AuthenticateJWT(r.Context(), raw)
	return principal, nil, err
}

// machineExpiredCode answers a machine-bound token whose machine was idle
// longer than Config.MachineIdleExpiry; the CLI tells the user to enrol again.
const machineExpiredCode = "machine_expired"

// errMachineIdle is a credential error: the token is unusable until the
// machine enrols again.
var errMachineIdle = fmt.Errorf("%w: machine idle", auth.ErrInvalidToken)

// machineIdle reports a machine-bound token whose machine was last seen
// before the idle limit. last_seen comes with the token lookup, so the check
// adds no query and no write.
func (a *API) machineIdle(record APITokenRecord) bool {
	if a.cfg.MachineIdleExpiry <= 0 || record.MachineID == "" || record.MachineLastSeen == nil {
		return false
	}
	return a.cfg.Now().Sub(*record.MachineLastSeen) > a.cfg.MachineIdleExpiry
}

func bearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return ""
	}
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}

func (a *API) publish(revision domain.SyncRevision, entityKind, entityID, action string) {
	projectID := ""
	if entityKind == "project" {
		projectID = entityID
	}
	a.publishProject(revision, entityKind, entityID, action, projectID)
}

// publishProject publishes an event that belongs to projectID so the event
// stream can drop it for subscribers who cannot read that project.
func (a *API) publishProject(revision domain.SyncRevision, entityKind, entityID, action, projectID string) {
	a.publishRecord(revision, entityKind, entityID, action, projectID, "", "")
}

// publishRecord publishes an event about one knowledge record. visibility
// and owner never leave the server: the event stream uses them to deliver a
// private record's events only to readers who may see it (S4 §12).
func (a *API) publishRecord(revision domain.SyncRevision, entityKind, entityID, action, projectID string, visibility domain.Visibility, owner string) {
	a.broker.publish(event{
		Revision:   revisionValue(revision),
		EntityKind: entityKind,
		EntityID:   entityID,
		ProjectID:  projectID,
		Action:     action,
		At:         revision.At,
		visibility: visibility,
		owner:      owner,
	})
}

type requestIDKey struct{}

func requestIDFrom(ctx context.Context) string {
	value, _ := ctx.Value(requestIDKey{}).(string)
	return value
}

func (a *API) requestIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

func validRequestID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

func (a *API) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func (a *API) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				a.logger.Error("panic serving request",
					"request_id", requestIDFrom(r.Context()),
					"method", r.Method,
					"path", r.URL.Path,
					"panic", recovered,
				)
				writeErrorCode(w, http.StatusInternalServerError, "internal", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusRecorder) Flush() {
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func newRequestID() string {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "req-unknown"
	}
	return hex.EncodeToString(raw)
}

// loginLimiter is a fixed-window per-key attempt counter.
type loginLimiter struct {
	mu          sync.Mutex
	max         int
	window      time.Duration
	now         func() time.Time
	windowStart time.Time
	counts      map[string]int
}

func newLoginLimiter(max int, window time.Duration, now func() time.Time) *loginLimiter {
	if now == nil {
		now = time.Now
	}
	return &loginLimiter{
		max:         max,
		window:      window,
		now:         now,
		windowStart: now(),
		counts:      make(map[string]int),
	}
}

func (l *loginLimiter) allow(key string) bool {
	if l == nil || l.max <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.windowStart) >= l.window {
		l.windowStart = now
		l.counts = make(map[string]int)
	}
	if l.counts[key] >= l.max {
		return false
	}
	l.counts[key]++
	return true
}
