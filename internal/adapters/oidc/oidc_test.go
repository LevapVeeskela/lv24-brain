package oidc

import (
	"errors"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestMapRole(t *testing.T) {
	mapping := map[string]domain.Role{
		"brain-admins": domain.RoleAdmin,
		"brain-team":   domain.RoleMember,
		"brain-view":   domain.RoleViewer,
	}
	tests := []struct {
		name   string
		groups []string
		want   domain.Role
	}{
		{name: "no groups", groups: nil, want: domain.RoleViewer},
		{name: "member", groups: []string{"brain-team"}, want: domain.RoleMember},
		{name: "highest wins", groups: []string{"brain-team", "brain-admins"}, want: domain.RoleAdmin},
		{name: "unknown group", groups: []string{"other"}, want: domain.RoleViewer},
		{name: "trimmed", groups: []string{" brain-admins "}, want: domain.RoleAdmin},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := MapRole(tt.groups, mapping, domain.RoleViewer); got != tt.want {
				t.Fatalf("MapRole(%v) = %q, want %q", tt.groups, got, tt.want)
			}
		})
	}
}

func TestPKCEChallengeLength(t *testing.T) {
	challenge := PKCEChallenge("verifier-value")
	if len(challenge) != 43 {
		t.Fatalf("challenge length = %d, want 43", len(challenge))
	}
	if challenge == PKCEChallenge("another-verifier") {
		t.Fatal("challenge must depend on the verifier")
	}
}

// TestNewRefusesSuperadminMapping: superadmin is never provisioned through an
// identity provider, so a mapping to it fails fast before discovery.
func TestNewRefusesSuperadminMapping(t *testing.T) {
	base := Config{Issuer: "https://idp.example.com", ClientID: "brain", RedirectURL: "https://brain.example.com/cb"}
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{"group", func(c *Config) { c.GroupRoles = map[string]domain.Role{"root": domain.RoleSuperadmin} }},
		{"default", func(c *Config) { c.DefaultRole = domain.RoleSuperadmin }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := base
			tt.mutate(&cfg)
			if _, err := New(t.Context(), cfg); !errors.Is(err, ErrSuperadminNotMappable) {
				t.Fatalf("New() error = %v, want ErrSuperadminNotMappable", err)
			}
		})
	}
}
