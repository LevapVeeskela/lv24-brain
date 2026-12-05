package config

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// DefaultCaptureRetentionDays is how long a machine-local session event log
// is kept before session start removes it.
const DefaultCaptureRetentionDays = 30

// maxCaptureToolNameBytes bounds one entry of capture.tools.
const maxCaptureToolNameBytes = 128

// CaptureMachineName selects what a session record stores as its machine
// label: the machine name (host name or machine_id) or the opaque machine id.
type CaptureMachineName string

const (
	CaptureMachineNameName CaptureMachineName = "name"
	CaptureMachineNameID   CaptureMachineName = "id"
)

// DefaultCaptureMachineName stores the human machine name.
const DefaultCaptureMachineName = CaptureMachineNameName

// CaptureConfig is the `capture` block of brain.yaml: how much a hooked
// session records. Omitted keys select the defaults (level metadata,
// retention 30 days, machine label by name, all tools).
type CaptureConfig struct {
	// Level is off, metadata, prompts, excerpt or full. Empty selects
	// domain.DefaultCaptureLevel.
	Level domain.CaptureLevel `yaml:"level,omitempty"`
	// RetentionDays is the age after which a session event log is removed.
	// Zero selects DefaultCaptureRetentionDays.
	RetentionDays int `yaml:"retention_days,omitempty"`
	// MachineName is name or id. Empty selects DefaultCaptureMachineName.
	MachineName CaptureMachineName `yaml:"machine_name,omitempty"`
	// Tools lists the tool names whose detail is recorded at excerpt and
	// full. Empty means all tools.
	Tools []string `yaml:"tools,omitempty"`
}

// IsZero lets yaml omit a capture block that was never configured.
func (c CaptureConfig) IsZero() bool {
	return c.Level == "" && c.RetentionDays == 0 && c.MachineName == "" && len(c.Tools) == 0
}

// Effective resolves omitted keys to their defaults and trims the tool list.
func (c CaptureConfig) Effective() CaptureConfig {
	out := CaptureConfig{
		Level:         c.Level,
		RetentionDays: c.RetentionDays,
		MachineName:   c.MachineName,
		Tools:         normalizeToolNames(c.Tools),
	}
	if out.Level == "" {
		out.Level = domain.DefaultCaptureLevel
	}
	if out.RetentionDays <= 0 {
		out.RetentionDays = DefaultCaptureRetentionDays
	}
	if out.MachineName == "" {
		out.MachineName = DefaultCaptureMachineName
	}
	return out
}

// EffectiveCapture returns the capture settings with defaults applied.
func (c BrainConfig) EffectiveCapture() CaptureConfig {
	return c.Capture.Effective()
}

// Validate rejects an unknown level or machine label, a negative retention
// and blank or malformed tool names, naming the key.
func (c CaptureConfig) Validate() error {
	if c.Level != "" && !c.Level.Valid() {
		return domain.NewValidationError("config.capture.level",
			fmt.Sprintf("must be off, metadata, prompts, excerpt or full, got %q", c.Level))
	}
	if c.RetentionDays < 0 {
		return domain.NewValidationError("config.capture.retention_days",
			"must be zero (use the default) or a positive number of days")
	}
	switch c.MachineName {
	case "", CaptureMachineNameName, CaptureMachineNameID:
	default:
		return domain.NewValidationError("config.capture.machine_name",
			fmt.Sprintf("must be name or id, got %q", c.MachineName))
	}
	return validateToolNames(c.Tools)
}

func validateToolNames(tools []string) error {
	for i, tool := range tools {
		trimmed := strings.TrimSpace(tool)
		if trimmed == "" {
			return domain.NewValidationError("config.capture.tools", fmt.Sprintf("entry %d is empty", i+1))
		}
		if len(trimmed) > maxCaptureToolNameBytes || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
			return domain.NewValidationError("config.capture.tools", fmt.Sprintf(
				"entry %d must be at most %d bytes without control characters", i+1, maxCaptureToolNameBytes))
		}
	}
	return nil
}

func normalizeToolNames(tools []string) []string {
	var out []string
	for _, tool := range tools {
		if trimmed := strings.TrimSpace(tool); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
