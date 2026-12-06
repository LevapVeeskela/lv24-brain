package pgread

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func validSettings() map[string]string {
	return map[string]string{"host": "db.example.test", "database": "app", "user": "reader"}
}

func TestParseEndpointDefaultsAndValidation(t *testing.T) {
	endpoint, err := ParseEndpoint(validSettings(), "x")
	if err != nil || endpoint.Port != 5432 || endpoint.SSLMode != "verify-full" {
		t.Fatalf("ParseEndpoint = %+v, %v", endpoint, err)
	}
	v6, err := ParseEndpoint(map[string]string{"host": "[::1]", "database": "app", "user": "r"}, "x")
	if err != nil || v6.Host != "::1" {
		t.Fatalf("IPv6 = %+v, %v", v6, err)
	}
	cases := map[string]map[string]string{
		"no host":        {"host": ""},
		"host with port": {"host": "db.example.test:5432"},
		"host with user": {"host": "u@db.example.test"},
		"bad port":       {"port": "70000"},
		"no database":    {"database": " "},
		"no user":        {"user": ""},
		"bad sslmode":    {"sslmode": "prefer"},
	}
	for name, change := range cases {
		settings := validSettings()
		for key, value := range change {
			settings[key] = value
		}
		_, err := ParseEndpoint(settings, "x")
		if !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateBaseURL(t *testing.T) {
	endpoint := Endpoint{Host: "db.example.test", Port: 5432}
	for _, ok := range []string{"", "postgres://db.example.test", "postgresql://DB.example.test.:5432/"} {
		if err := ValidateBaseURL(ok, endpoint, "x"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"http://db.example.test", "postgres://u:p@db.example.test", "postgres://db.example.test/app",
		"postgres://db.example.test?sslmode=disable", "postgres://other.example.test", "postgres://db.example.test:6543",
	} {
		if err := ValidateBaseURL(bad, endpoint, "x"); err == nil || !strings.Contains(err.Error(), "x.baseUrl") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestConfigKeepsPasswordOutOfTheURLAndForcesReadOnly(t *testing.T) {
	endpoint := Endpoint{Host: "db.example.test", Port: 5432, Database: "app", User: "reader", SSLMode: "disable"}
	config, err := endpoint.Config("pw-secret", Session{ApplicationName: "test", StatementTimeout: 2 * time.Second, Params: map[string]string{"TimeZone": "UTC"}}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(config.ConnString(), "pw-secret") || config.Password != "pw-secret" {
		t.Fatal("password placement")
	}
	params := config.RuntimeParams
	if params["default_transaction_read_only"] != "on" || params["statement_timeout"] != "2000" || params["TimeZone"] != "UTC" {
		t.Fatalf("params = %v", params)
	}
}

func TestRedactError(t *testing.T) {
	err := RedactError(errors.New("auth failed for pw-secret"), "pw-secret")
	if strings.Contains(err.Error(), "pw-secret") || RedactError(nil, "x") != nil {
		t.Fatalf("RedactError = %v", err)
	}
}
