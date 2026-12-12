package server

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/httpapi"
	"github.com/levapveeskela/lv24-brain/internal/adapters/oidc"
	"github.com/levapveeskela/lv24-brain/internal/auth"
	brainconfig "github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

const (
	defaultAddr        = "127.0.0.1:8080"
	defaultIssuer      = "lv24-brain"
	defaultAudience    = "lv24-brain-api"
	minJWTSecretLength = auth.MinJWTSecretLength
)

// Config is the brain-server runtime configuration.
type Config struct {
	Addr       string
	ConfigPath string
	Notice     string

	JWTSecret string
	Issuer    string
	Audience  string

	AccessTTL       time.Duration
	RefreshTTL      time.Duration
	MaxBodyBytes    int64
	SSEHeartbeat    time.Duration
	SSERetry        time.Duration
	ShutdownTimeout time.Duration
	LoginRateLimit  int
	// TrustedProxies lists reverse proxies (BRAIN_TRUSTED_PROXIES) whose
	// X-Forwarded-For is used to attribute login attempts to clients.
	TrustedProxies []netip.Prefix
	// PublicURL (BRAIN_PUBLIC_URL) is the external origin used for links
	// the server hands out, such as the device verification URI. Empty
	// derives it from the request.
	PublicURL string
	// MachineIdleExpiry (BRAIN_MACHINE_IDLE_EXPIRY) refuses machine tokens
	// whose machine was not seen for longer; 0 disables the check.
	MachineIdleExpiry time.Duration
	// DataDir (BRAIN_DATA_DIR) is the server's file storage directory;
	// uploaded session transcripts live in its transcripts/ subdirectory.
	// Empty disables transcript uploads (503).
	DataDir string
	// ConnectorTimeout bounds one server-side connector run.
	ConnectorTimeout time.Duration

	BootstrapLogin    string
	BootstrapPassword string

	// DatabaseURL enables durable server-mode persistence. When empty the
	// server uses the in-memory store, which is a development-only mode.
	DatabaseURL string
	// DatabaseTimeout bounds the startup health check and migrations.
	DatabaseTimeout time.Duration
	// DatabaseBackupConfirmed acknowledges that a backup exists before
	// pending migrations are applied to an existing schema.
	DatabaseBackupConfirmed bool
	// DatabaseMaxConns caps the pgx pool (BRAIN_DATABASE_MAX_CONNS).
	DatabaseMaxConns int32
	// DatabaseStatementTimeout is applied per connection as the
	// statement_timeout runtime parameter. Zero disables it
	// (BRAIN_DATABASE_STATEMENT_TIMEOUT).
	DatabaseStatementTimeout time.Duration

	// MetricsEnabled exposes Prometheus metrics on MetricsAddr only
	// (BRAIN_METRICS_ENABLED). The public API listener never serves them.
	MetricsEnabled bool
	MetricsAddr    string

	// RetentionDisabled turns off the in-process retention job
	// (BRAIN_RETENTION_DISABLED). It has no effect in memory mode.
	RetentionDisabled bool
	// AuditRetention is how long audit events are kept (BRAIN_AUDIT_RETENTION).
	AuditRetention time.Duration
	// RevisionRetention is how long unreferenced revisions are kept
	// (BRAIN_REVISION_RETENTION).
	RevisionRetention time.Duration
	// RetentionInterval is the period between retention runs
	// (BRAIN_RETENTION_INTERVAL).
	RetentionInterval time.Duration

	// RequestLogger receives the structured per-request log. Nil uses the
	// process logger passed to New.
	RequestLogger *slog.Logger
	// LogRing keeps the newest redacted log records for GET /v1/logs (S4
	// §10); nil disables the log routes (503).
	LogRing *LogRing

	OIDC            oidc.Config
	OIDCAllowSignup bool
	// OIDCDisplayName (BRAIN_OIDC_DISPLAY_NAME) names the identity provider
	// on the console's sign-in page.
	OIDCDisplayName string

	// ConsoleDisabled (BRAIN_CONSOLE=off) turns the embedded web console
	// off for API-only deployments; the console is on by default.
	ConsoleDisabled bool
	// ConsoleInsecureCookies (BRAIN_CONSOLE_INSECURE_COOKIES) drops Secure
	// and the __Host- prefix from the console's refresh cookie, for a
	// loopback test stand over plain HTTP only.
	ConsoleInsecureCookies bool

	Now            func() time.Time
	PasswordParams auth.Argon2Params
}

// DefaultConfig returns a valid development configuration with an ephemeral
// signing key. Production callers must set BRAIN_JWT_SECRET via LoadConfig.
func DefaultConfig() Config {
	return Config{
		Addr:              defaultAddr,
		JWTSecret:         randomSecret(),
		Issuer:            defaultIssuer,
		Audience:          defaultAudience,
		AccessTTL:         15 * time.Minute,
		RefreshTTL:        30 * 24 * time.Hour,
		MaxBodyBytes:      1 << 20,
		SSEHeartbeat:      15 * time.Second,
		SSERetry:          3 * time.Second,
		ShutdownTimeout:   10 * time.Second,
		LoginRateLimit:    20,
		MachineIdleExpiry: domain.DefaultMachineIdleExpiry,
		ConnectorTimeout:  5 * time.Minute,
		DatabaseTimeout:   30 * time.Second,
		// Sized for a small team; raise together with the Postgres max_connections.
		DatabaseMaxConns:         defaultDatabaseMaxConns,
		DatabaseStatementTimeout: defaultDatabaseStatementTimeout,
		MetricsAddr:              defaultMetricsAddr,
		AuditRetention:           defaultAuditRetention,
		RevisionRetention:        defaultRevisionRetention,
		RetentionInterval:        defaultRetentionInterval,
		OIDCAllowSignup:          true,
		Now:                      time.Now,
		PasswordParams:           auth.DefaultArgon2Params,
	}
}

// LoadConfig parses flags and environment. It fails fast when the signing key
// is absent or any value is invalid.
func LoadConfig(args []string, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	fs := flag.NewFlagSet("brain-server", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	envAddr := getenv("BRAIN_ADDR")
	if envAddr == "" {
		envAddr = defaultAddr
	}
	addr := fs.String("addr", envAddr, "listen address")
	cfgPath := fs.String("config", "", "optional path to brain.yaml")
	if err := fs.Parse(args); err != nil {
		return Config{}, fmt.Errorf("parse flags: %w", err)
	}

	cfg := DefaultConfig()
	cfg.Addr = strings.TrimSpace(*addr)
	cfg.ConfigPath = strings.TrimSpace(*cfgPath)
	if cfg.ConfigPath != "" {
		instance, err := brainconfig.Load(cfg.ConfigPath)
		if err != nil {
			return Config{}, err
		}
		if err := instance.Validate(); err != nil {
			return Config{}, err
		}
		if instance.Mode != brainconfig.ModeServer {
			cfg.Notice = fmt.Sprintf("brain.yaml mode is %q, expected %q", instance.Mode, brainconfig.ModeServer)
		}
	}
	if err := applyEnvironment(&cfg, getenv); err != nil {
		return Config{}, err
	}
	if strings.TrimSpace(getenv("BRAIN_JWT_SECRET")) == "" {
		return Config{}, errors.New("BRAIN_JWT_SECRET is required (at least 32 bytes)")
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	if cfg.BootstrapLogin == "" && cfg.OIDC.Issuer == "" {
		cfg.Notice = addNotice(cfg.Notice, "no bootstrap administrator and no OIDC issuer: no principal can authenticate")
	}
	return cfg, nil
}

func addNotice(existing, message string) string {
	if existing == "" {
		return message
	}
	return existing + "; " + message
}

// Validate checks the server configuration.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("server: addr is required")
	}
	if len(c.JWTSecret) < minJWTSecretLength {
		return fmt.Errorf("server: JWT secret must be at least %d bytes", minJWTSecretLength)
	}
	if c.AccessTTL <= 0 {
		return errors.New("server: access ttl must be positive")
	}
	if c.RefreshTTL <= c.AccessTTL {
		return errors.New("server: refresh ttl must exceed access ttl")
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 16<<20 {
		return errors.New("server: max body bytes must be between 1024 and 16777216")
	}
	if c.SSEHeartbeat < time.Second || c.SSEHeartbeat > 5*time.Minute {
		return errors.New("server: sse heartbeat must be between 1s and 5m")
	}
	if c.SSERetry < 100*time.Millisecond || c.SSERetry > time.Minute {
		return errors.New("server: sse retry must be between 100ms and 1m")
	}
	if c.ShutdownTimeout < time.Second || c.ShutdownTimeout > 2*time.Minute {
		return errors.New("server: shutdown timeout must be between 1s and 2m")
	}
	if c.LoginRateLimit < 0 || c.LoginRateLimit > 10000 {
		return errors.New("server: login rate limit must be between 0 and 10000")
	}
	if c.MachineIdleExpiry < 0 {
		return errors.New("server: machine idle expiry must not be negative (0 disables it)")
	}
	if c.MachineIdleExpiry > 0 && c.MachineIdleExpiry < time.Hour {
		return errors.New("server: machine idle expiry must be 0 (disabled) or at least 1h")
	}
	if err := validatePublicURL(c.PublicURL); err != nil {
		return err
	}
	if err := validateConsoleCookies(c.ConsoleInsecureCookies, c.PublicURL); err != nil {
		return err
	}
	if c.ConnectorTimeout < 10*time.Second || c.ConnectorTimeout > time.Hour {
		return errors.New("server: connector timeout must be between 10s and 1h")
	}
	if c.DatabaseTimeout < time.Second || c.DatabaseTimeout > 5*time.Minute {
		return errors.New("server: database timeout must be between 1s and 5m")
	}
	if err := c.validateOperations(); err != nil {
		return err
	}
	if err := validateDatabaseURL(c.DatabaseURL); err != nil {
		return err
	}
	if (c.BootstrapLogin == "") != (c.BootstrapPassword == "") {
		return errors.New("server: bootstrap admin login and password must be set together")
	}
	if c.BootstrapLogin != "" {
		if err := auth.ValidatePassword(c.BootstrapPassword); err != nil {
			return fmt.Errorf("server: bootstrap admin password: %w", err)
		}
	}
	if err := validateOIDC(c.OIDC); err != nil {
		return err
	}
	return nil
}

func validateOIDC(cfg oidc.Config) error {
	if strings.TrimSpace(cfg.Issuer) == "" {
		return nil
	}
	if err := oidc.ValidateIssuerURL(cfg.Issuer); err != nil {
		return fmt.Errorf("server: BRAIN_OIDC_ISSUER: %w", err)
	}
	if strings.TrimSpace(cfg.ClientID) == "" {
		return errors.New("server: BRAIN_OIDC_CLIENT_ID is required when OIDC is enabled")
	}
	if strings.TrimSpace(cfg.RedirectURL) == "" {
		return errors.New("server: BRAIN_OIDC_REDIRECT_URL is required when OIDC is enabled")
	}
	if cfg.DefaultRole != "" {
		if err := oidc.ValidateMappedRole(cfg.DefaultRole); err != nil {
			return fmt.Errorf("server: OIDC default role: %w", err)
		}
	}
	for group, role := range cfg.GroupRoles {
		if strings.TrimSpace(group) == "" {
			return errors.New("server: OIDC group names must not be empty")
		}
		if err := oidc.ValidateMappedRole(role); err != nil {
			return fmt.Errorf("server: OIDC role for group %q: %w", group, err)
		}
	}
	return nil
}

// PersistenceBackend names the configured store for startup logs.
func (c Config) PersistenceBackend() string {
	if strings.TrimSpace(c.DatabaseURL) != "" {
		return "postgres"
	}
	return "memory"
}

// validateDatabaseURL rejects malformed or non-Postgres URLs without ever
// including the configured value in an error.
func validateDatabaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return errors.New("server: database url must be a postgres:// URL with a host")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "postgres", "postgresql":
		return nil
	default:
		return errors.New("server: database url must use the postgres or postgresql scheme")
	}
}

// redactDatabaseURL renders a log-safe destination: scheme, host, and path
// stay, while credentials and query parameters are removed.
func redactDatabaseURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "<redacted>"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}

func applyEnvironment(cfg *Config, getenv func(string) string) error {
	if value := strings.TrimSpace(getenv("BRAIN_JWT_SECRET")); value != "" {
		cfg.JWTSecret = value
	}
	if value := strings.TrimSpace(getenv("BRAIN_ISSUER")); value != "" {
		cfg.Issuer = value
	}
	if value := strings.TrimSpace(getenv("BRAIN_AUDIENCE")); value != "" {
		cfg.Audience = value
	}
	var err error
	if cfg.AccessTTL, err = envDuration(getenv, "BRAIN_ACCESS_TTL", cfg.AccessTTL); err != nil {
		return err
	}
	if cfg.RefreshTTL, err = envDuration(getenv, "BRAIN_REFRESH_TTL", cfg.RefreshTTL); err != nil {
		return err
	}
	if cfg.SSEHeartbeat, err = envDuration(getenv, "BRAIN_SSE_HEARTBEAT", cfg.SSEHeartbeat); err != nil {
		return err
	}
	if cfg.SSERetry, err = envDuration(getenv, "BRAIN_SSE_RETRY", cfg.SSERetry); err != nil {
		return err
	}
	if cfg.ShutdownTimeout, err = envDuration(getenv, "BRAIN_SHUTDOWN_TIMEOUT", cfg.ShutdownTimeout); err != nil {
		return err
	}
	if cfg.MaxBodyBytes, err = envInt64(getenv, "BRAIN_MAX_BODY_BYTES", cfg.MaxBodyBytes); err != nil {
		return err
	}
	rateLimit, err := envInt(getenv, "BRAIN_LOGIN_RATE_LIMIT", cfg.LoginRateLimit)
	if err != nil {
		return err
	}
	cfg.LoginRateLimit = rateLimit
	if cfg.TrustedProxies, err = httpapi.ParseTrustedProxies(getenv("BRAIN_TRUSTED_PROXIES")); err != nil {
		return fmt.Errorf("server: BRAIN_TRUSTED_PROXIES: %w", err)
	}
	if cfg.MachineIdleExpiry, err = envDuration(getenv, "BRAIN_MACHINE_IDLE_EXPIRY", cfg.MachineIdleExpiry); err != nil {
		return err
	}
	if value := strings.TrimSpace(getenv("BRAIN_PUBLIC_URL")); value != "" {
		cfg.PublicURL = strings.TrimRight(value, "/")
	}
	if value := strings.TrimSpace(getenv("BRAIN_DATA_DIR")); value != "" {
		cfg.DataDir = filepath.Clean(value)
	}
	if cfg.ConnectorTimeout, err = envDuration(getenv, "BRAIN_CONNECTOR_TIMEOUT", cfg.ConnectorTimeout); err != nil {
		return err
	}
	cfg.ConnectorTimeout = max(10*time.Second, min(cfg.ConnectorTimeout, time.Hour))

	if cfg.DatabaseTimeout, err = envDuration(getenv, "BRAIN_DATABASE_TIMEOUT", cfg.DatabaseTimeout); err != nil {
		return err
	}
	if value := strings.TrimSpace(getenv("BRAIN_DATABASE_URL")); value != "" {
		cfg.DatabaseURL = value
	} else if value := strings.TrimSpace(getenv("DATABASE_URL")); value != "" {
		cfg.DatabaseURL = value
	}
	backupConfirmed, err := envBool(getenv, "BRAIN_DATABASE_BACKUP_CONFIRMED", cfg.DatabaseBackupConfirmed)
	if err != nil {
		return err
	}
	cfg.DatabaseBackupConfirmed = backupConfirmed
	if err := applyOperationsEnvironment(cfg, getenv); err != nil {
		return err
	}

	cfg.BootstrapLogin = strings.TrimSpace(getenv("BRAIN_BOOTSTRAP_ADMIN_LOGIN"))
	cfg.BootstrapPassword = getenv("BRAIN_BOOTSTRAP_ADMIN_PASSWORD")

	cfg.OIDC.Issuer = strings.TrimSpace(getenv("BRAIN_OIDC_ISSUER"))
	cfg.OIDC.ClientID = strings.TrimSpace(getenv("BRAIN_OIDC_CLIENT_ID"))
	cfg.OIDC.ClientSecret = getenv("BRAIN_OIDC_CLIENT_SECRET")
	cfg.OIDC.RedirectURL = strings.TrimSpace(getenv("BRAIN_OIDC_REDIRECT_URL"))
	cfg.OIDC.GroupsClaim = strings.TrimSpace(getenv("BRAIN_OIDC_GROUPS_CLAIM"))
	if value := strings.TrimSpace(getenv("BRAIN_OIDC_SCOPES")); value != "" {
		cfg.OIDC.Scopes = splitList(value)
	}
	if value := strings.TrimSpace(getenv("BRAIN_OIDC_DEFAULT_ROLE")); value != "" {
		role, roleErr := domain.ParseRole(value)
		if roleErr != nil {
			return fmt.Errorf("server: BRAIN_OIDC_DEFAULT_ROLE: %w", roleErr)
		}
		cfg.OIDC.DefaultRole = role
	}
	if value := strings.TrimSpace(getenv("BRAIN_OIDC_GROUP_ROLES")); value != "" {
		roles, roleErr := parseGroupRoles(value)
		if roleErr != nil {
			return roleErr
		}
		cfg.OIDC.GroupRoles = roles
	}
	cfg.OIDCDisplayName = strings.TrimSpace(getenv("BRAIN_OIDC_DISPLAY_NAME"))
	if err := applyConsoleEnvironment(cfg, getenv); err != nil {
		return err
	}
	if value := strings.TrimSpace(getenv("BRAIN_OIDC_ALLOW_SIGNUP")); value != "" {
		allow, boolErr := strconv.ParseBool(value)
		if boolErr != nil {
			return fmt.Errorf("server: BRAIN_OIDC_ALLOW_SIGNUP: %w", boolErr)
		}
		cfg.OIDCAllowSignup = allow
	}
	return nil
}

// validatePublicURL accepts an empty value or an absolute http(s) origin
// without path, query or credentials.
func validatePublicURL(raw string) error {
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.Trim(parsed.Path, "/") != "" {
		return errors.New("server: public url must be an http(s) origin such as https://brain.example.com")
	}
	return nil
}

func envDuration(getenv func(string) string, name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("server: %s: %w", name, err)
	}
	return parsed, nil
}

func envInt64(getenv func(string) string, name string, fallback int64) (int64, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("server: %s: %w", name, err)
	}
	return parsed, nil
}

func envInt(getenv func(string) string, name string, fallback int) (int, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("server: %s: %w", name, err)
	}
	return parsed, nil
}

func envBool(getenv func(string) string, name string, fallback bool) (bool, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("server: %s: %w", name, err)
	}
	return parsed, nil
}

func parseGroupRoles(value string) (map[string]domain.Role, error) {
	roles := make(map[string]domain.Role)
	for _, pair := range strings.Split(value, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		group, roleText, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, fmt.Errorf("server: BRAIN_OIDC_GROUP_ROLES entry %q must be group=role", pair)
		}
		group = strings.TrimSpace(group)
		if group == "" {
			return nil, errors.New("server: BRAIN_OIDC_GROUP_ROLES contains an empty group")
		}
		role, err := domain.ParseRole(strings.TrimSpace(roleText))
		if err != nil {
			return nil, fmt.Errorf("server: BRAIN_OIDC_GROUP_ROLES: %w", err)
		}
		roles[group] = role
	}
	return roles, nil
}

func splitList(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func randomSecret() string {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		panic("server: generate signing key: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// transcriptDir is where uploaded session transcripts are stored: the
// transcripts/ subdirectory of the data directory, or empty (uploads refused)
// when no data directory is configured.
func transcriptDir(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "transcripts")
}

// datasetDir is where dataset jobs write their files: the datasets/
// subdirectory of the data directory (the brain_data volume), or empty
// (dataset jobs refused) when no data directory is configured.
func datasetDir(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "datasets")
}
