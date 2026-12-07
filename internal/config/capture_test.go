package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"gopkg.in/yaml.v3"
)

func TestCaptureConfigDefaults(t *testing.T) {
	// Arrange
	var cfg BrainConfig

	// Act
	got := cfg.EffectiveCapture()

	// Assert
	want := CaptureConfig{Level: domain.CaptureMetadata, RetentionDays: 30, MachineName: CaptureMachineNameName}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("effective = %+v, want %+v", got, want)
	}
	if err := cfg.Capture.Validate(); err != nil {
		t.Fatalf("zero block rejected: %v", err)
	}
}

func TestCaptureConfigYAML(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want CaptureConfig
	}{
		{name: "omitted", raw: "mode: local\n",
			want: CaptureConfig{Level: domain.CaptureMetadata, RetentionDays: 30, MachineName: CaptureMachineNameName}},
		{name: "every key", raw: "mode: local\ncapture:\n  level: excerpt\n  retention_days: 7\n  machine_name: id\n  tools: [Bash, ' Edit ']\n",
			want: CaptureConfig{Level: domain.CaptureExcerpt, RetentionDays: 7, MachineName: CaptureMachineNameID, Tools: []string{"Bash", "Edit"}}},
		{name: "off", raw: "mode: local\ncapture:\n  level: off\n",
			want: CaptureConfig{Level: domain.CaptureOff, RetentionDays: 30, MachineName: CaptureMachineNameName}},
		{name: "empty tools", raw: "mode: local\ncapture:\n  tools: []\n",
			want: CaptureConfig{Level: domain.CaptureMetadata, RetentionDays: 30, MachineName: CaptureMachineNameName}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var cfg BrainConfig

			// Act
			err := yaml.Unmarshal([]byte(tc.raw), &cfg)

			// Assert
			if err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if err := cfg.Capture.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			if got := cfg.EffectiveCapture(); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("effective = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCaptureConfigValidateRejects(t *testing.T) {
	cases := []struct {
		name string
		cfg  CaptureConfig
		key  string
	}{
		{name: "unknown level", cfg: CaptureConfig{Level: "verbose"}, key: "config.capture.level"},
		{name: "uppercase level", cfg: CaptureConfig{Level: "Full"}, key: "config.capture.level"},
		{name: "negative retention", cfg: CaptureConfig{RetentionDays: -1}, key: "config.capture.retention_days"},
		{name: "unknown machine name", cfg: CaptureConfig{MachineName: "host"}, key: "config.capture.machine_name"},
		{name: "blank tool", cfg: CaptureConfig{Tools: []string{"Bash", " "}}, key: "config.capture.tools"},
		{name: "control in tool", cfg: CaptureConfig{Tools: []string{"Ba\nsh"}}, key: "config.capture.tools"},
		{name: "long tool", cfg: CaptureConfig{Tools: []string{strings.Repeat("t", 129)}}, key: "config.capture.tools"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := tc.cfg.Validate()

			// Assert
			var validation *domain.ValidationError
			if !errors.As(err, &validation) || validation.Field != tc.key {
				t.Fatalf("error = %v, want a validation error for %s", err, tc.key)
			}
		})
	}
}

func TestBrainConfigValidateChecksCapture(t *testing.T) {
	// Arrange
	cfg := Default()
	cfg.DataDir = "data"
	cfg.Capture.Level = "verbose"

	// Act
	err := cfg.Validate()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "config.capture.level") {
		t.Fatalf("error = %v", err)
	}
}

func TestCaptureBlockIsOmittedWhenUnset(t *testing.T) {
	raw, err := yaml.Marshal(Default())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "capture:") {
		t.Fatalf("unset capture block was written:\n%s", raw)
	}
}
