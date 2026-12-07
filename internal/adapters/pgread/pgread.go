// Package pgread holds the read-only PostgreSQL session rules shared by the
// sources that read a database (postgres-schema, pgvector): the endpoint
// settings and their validation, a connection config with no password in any
// URL, a verified read-only transaction with a statement timeout, and error
// redaction. It depends on the domain and pgx only.
package pgread

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// ReadOnlySQL reads the two settings a verified read-only session must have.
const ReadOnlySQL = `SELECT current_setting('transaction_read_only'), current_setting('default_transaction_read_only')`

// ConnectTimeout bounds connection setup.
const ConnectTimeout = 10 * time.Second

// Endpoint is the validated host, port, database, user and TLS mode of a
// connection. The password never lives here: it comes from the credential
// store at connect time.
type Endpoint struct {
	Host     string
	Port     int
	Database string
	User     string
	SSLMode  string
}

// ParseEndpoint reads the host, port (default 5432), database, user and
// sslmode (default verify-full) settings. field prefixes error fields
// ("dbschema" yields "dbschema.host").
func ParseEndpoint(settings map[string]string, field string) (Endpoint, error) {
	host, err := cleanHost(settings["host"], field)
	if err != nil {
		return Endpoint{}, err
	}
	port := 5432
	if raw := strings.TrimSpace(settings["port"]); raw != "" {
		port, err = strconv.Atoi(raw)
		if err != nil || port < 1 || port > 65535 {
			return Endpoint{}, domain.NewValidationError(field+".port", "must be an integer between 1 and 65535")
		}
	}
	database, err := requiredText(settings, "database", field)
	if err != nil {
		return Endpoint{}, err
	}
	user, err := requiredText(settings, "user", field)
	if err != nil {
		return Endpoint{}, err
	}
	sslMode := strings.ToLower(strings.TrimSpace(settings["sslmode"]))
	if sslMode == "" {
		sslMode = "verify-full"
	}
	switch sslMode {
	case "disable", "require", "verify-ca", "verify-full":
	default:
		return Endpoint{}, domain.NewValidationError(field+".sslmode", "must be disable, require, verify-ca or verify-full")
	}
	return Endpoint{Host: host, Port: port, Database: database, User: user, SSLMode: sslMode}, nil
}

func cleanHost(raw, field string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", domain.NewValidationError(field+".host", "is required")
	}
	if strings.ContainsRune(host, 0) || strings.ContainsAny(host, " \t\r\n/?#@") {
		return "", domain.NewValidationError(field+".host", "must be a host name or IP address without a scheme, path or credentials")
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" {
		return "", domain.NewValidationError(field+".host", "is required")
	}
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		return "", domain.NewValidationError(field+".host", "must not include a port; use the port setting")
	}
	return host, nil
}

func requiredText(settings map[string]string, key, field string) (string, error) {
	value := strings.TrimSpace(settings[key])
	if value == "" {
		return "", domain.NewValidationError(field+"."+key, "is required")
	}
	if strings.ContainsRune(value, 0) {
		return "", domain.NewValidationError(field+"."+key, "must not contain NUL")
	}
	return value, nil
}

// ValidateBaseURL lets BaseURL name the same endpoint for display and
// identity, while refusing userinfo (a password must never live there), query
// strings, fragments and paths. field names the error ("postgres-schema"
// yields "postgres-schema.baseUrl").
func ValidateBaseURL(raw string, endpoint Endpoint, field string) error {
	field += ".baseUrl"
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return domain.NewValidationError(field, "must be an absolute postgres://host[:port] URL")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "postgres" && scheme != "postgresql" {
		return domain.NewValidationError(field, "must use the postgres or postgresql scheme")
	}
	if parsed.User != nil {
		return domain.NewValidationError(field, "must not contain credentials")
	}
	if parsed.RawQuery != "" {
		return domain.NewValidationError(field, "must not contain a query string")
	}
	if parsed.Fragment != "" {
		return domain.NewValidationError(field, "must not contain a fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return domain.NewValidationError(field, "must not contain a path or database name")
	}
	if normalizeHost(parsed.Hostname()) != normalizeHost(endpoint.Host) {
		return domain.NewValidationError(field, "host does not match the host setting")
	}
	if parsed.Port() != "" {
		parsedPort, err := strconv.Atoi(parsed.Port())
		if err != nil || parsedPort != endpoint.Port {
			return domain.NewValidationError(field, "port does not match the port setting")
		}
	}
	return nil
}

func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	return strings.TrimSuffix(host, ".")
}

// Session are the runtime parameters of a read-only session.
type Session struct {
	// ApplicationName is reported to the server.
	ApplicationName string
	// StatementTimeout bounds every statement.
	StatementTimeout time.Duration
	// Params are extra runtime parameters (TimeZone, DateStyle).
	Params map[string]string
}

// Config builds a pgx config with no password in the URL itself: the
// password is assigned to the parsed config and never logged. The session
// defaults to read-only transactions. field names the error.
func (e Endpoint) Config(password string, session Session, field string) (*pgx.ConnConfig, error) {
	endpoint := url.URL{Scheme: "postgres", Host: net.JoinHostPort(e.Host, strconv.Itoa(e.Port)), Path: "/"}
	query := url.Values{}
	query.Set("sslmode", e.SSLMode)
	endpoint.RawQuery = query.Encode()
	config, err := pgx.ParseConfig(endpoint.String())
	if err != nil {
		return nil, domain.NewValidationError(field+".connection", "cannot build a PostgreSQL connection")
	}
	config.Database = e.Database
	config.User = e.User
	config.Password = password
	config.ConnectTimeout = ConnectTimeout
	if config.RuntimeParams == nil {
		config.RuntimeParams = map[string]string{}
	}
	for key, value := range session.Params {
		config.RuntimeParams[key] = value
	}
	config.RuntimeParams["default_transaction_read_only"] = "on"
	config.RuntimeParams["application_name"] = session.ApplicationName
	config.RuntimeParams["statement_timeout"] = strconv.FormatInt(session.StatementTimeout.Milliseconds(), 10)
	return config, nil
}

// BeginReadOnly opens a read-only transaction with a local statement timeout
// and verifies that both the transaction and the session default are
// read-only; otherwise it rolls back and refuses. field names the error.
func BeginReadOnly(ctx context.Context, conn *pgx.Conn, timeout time.Duration, field string) (pgx.Tx, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '"+strconv.FormatInt(timeout.Milliseconds(), 10)+"ms'"); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, err
	}
	var transactionReadOnly, defaultReadOnly string
	if err := tx.QueryRow(ctx, ReadOnlySQL).Scan(&transactionReadOnly, &defaultReadOnly); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, err
	}
	if transactionReadOnly != "on" || defaultReadOnly != "on" {
		_ = tx.Rollback(context.Background())
		return nil, domain.NewValidationError(field+".readOnly", "refusing a writable PostgreSQL session")
	}
	return tx, nil
}

// RedactError replaces every occurrence of secret in err's message.
func RedactError(err error, secret string) error {
	if err == nil {
		return nil
	}
	if secret == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "[redacted]"))
}
