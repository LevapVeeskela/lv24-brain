package server

import (
	"strings"
	"testing"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func machineEnv(values map[string]string) func(string) string {
	return func(key string) string {
		if key == "BRAIN_JWT_SECRET" {
			return strings.Repeat("x", 32)
		}
		return values[key]
	}
}

func TestLoadConfigMachineIdleExpiry(t *testing.T) {
	cases := []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"", domain.DefaultMachineIdleExpiry, true},
		{"0", 0, true},
		{"0s", 0, true},
		{"720h", 720 * time.Hour, true},
		{"30m", 0, false},
		{"-1h", 0, false},
		{"soon", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadConfig(nil, machineEnv(map[string]string{"BRAIN_MACHINE_IDLE_EXPIRY": tc.value}))
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
			if tc.ok && cfg.MachineIdleExpiry != tc.want {
				t.Fatalf("expiry = %s, want %s", cfg.MachineIdleExpiry, tc.want)
			}
		})
	}
	if domain.DefaultMachineIdleExpiry != 90*24*time.Hour {
		t.Fatalf("default = %s", domain.DefaultMachineIdleExpiry)
	}
}

func TestLoadConfigPublicURL(t *testing.T) {
	cases := []struct {
		value, want string
		ok          bool
	}{
		{"", "", true},
		{"https://brain.example.test", "https://brain.example.test", true},
		{"https://brain.example.test/", "https://brain.example.test", true},
		{"http://127.0.0.1:8080", "http://127.0.0.1:8080", true},
		{"https://brain.example.test/console", "", false},
		{"ftp://brain.example.test", "", false},
		{"https://user:pw@brain.example.test", "", false},
		{"brain.example.test", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadConfig(nil, machineEnv(map[string]string{"BRAIN_PUBLIC_URL": tc.value}))
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}
			if tc.ok && cfg.PublicURL != tc.want {
				t.Fatalf("public url = %q, want %q", cfg.PublicURL, tc.want)
			}
		})
	}
}
