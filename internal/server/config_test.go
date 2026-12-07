package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/adapters/oidc"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestLoadConfigClampsConnectorTimeout(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 5 * time.Minute},
		{"0s", 10 * time.Second},
		{"-1s", 10 * time.Second},
		{"1s", 10 * time.Second},
		{"10s", 10 * time.Second},
		{"17m", 17 * time.Minute},
		{"1h", time.Hour},
		{"2h", time.Hour},
	} {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadConfig(nil, func(key string) string {
				switch key {
				case "BRAIN_JWT_SECRET":
					return strings.Repeat("x", 32)
				case "BRAIN_CONNECTOR_TIMEOUT":
					return tc.value
				default:
					return ""
				}
			})
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if cfg.ConnectorTimeout != tc.want {
				t.Fatalf("timeout = %s, want %s", cfg.ConnectorTimeout, tc.want)
			}
		})
	}
}

func TestLoadConfigRejectsMalformedConnectorTimeout(t *testing.T) {
	_, err := LoadConfig(nil, func(key string) string {
		if key == "BRAIN_CONNECTOR_TIMEOUT" {
			return "invalid"
		}
		if key == "BRAIN_JWT_SECRET" {
			return strings.Repeat("x", 32)
		}
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "BRAIN_CONNECTOR_TIMEOUT") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfigValidateRejectsUnboundedConnectorTimeout(t *testing.T) {
	for _, timeout := range []time.Duration{0, 9 * time.Second, 2 * time.Hour} {
		cfg := DefaultConfig()
		cfg.ConnectorTimeout = timeout
		if err := cfg.Validate(); err == nil {
			t.Fatalf("Validate accepted timeout %s", timeout)
		}
	}
}

// TestValidateOIDCRefusesSuperadminMapping: config validation reports the
// same refusal as the OIDC adapter.
func TestValidateOIDCRefusesSuperadminMapping(t *testing.T) {
	base := oidc.Config{Issuer: "https://idp.example.com", ClientID: "brain", RedirectURL: "https://brain.example.com/cb"}
	group := base
	group.GroupRoles = map[string]domain.Role{"root": domain.RoleSuperadmin}
	fallback := base
	fallback.DefaultRole = domain.RoleSuperadmin
	for name, cfg := range map[string]oidc.Config{"group": group, "default": fallback} {
		if err := validateOIDC(cfg); !errors.Is(err, oidc.ErrSuperadminNotMappable) {
			t.Fatalf("%s: validateOIDC = %v, want ErrSuperadminNotMappable", name, err)
		}
	}
	allowed := base
	allowed.GroupRoles = map[string]domain.Role{"ops": domain.RoleAdmin}
	if err := validateOIDC(allowed); err != nil {
		t.Fatalf("admin mapping refused: %v", err)
	}
}
