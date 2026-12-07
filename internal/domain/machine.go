package domain

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxMachineNameBytes bounds a machine name. A DNS host name is at most
	// 253 bytes, so an OS host name always fits.
	MaxMachineNameBytes = 255
	// maxMachinePlatformBytes bounds the OS and Arch values (runtime.GOOS and
	// runtime.GOARCH are short identifiers).
	maxMachinePlatformBytes = 32
)

// Machine identifies the computer a session ran on. ID is a stable ULID kept
// in the per-user config directory, the same for every data directory of the
// machine. Name is the human label: machine_id from brain.yaml when set, else
// the OS host name. OS and Arch come from the Go runtime.
type Machine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// Validate checks the machine fields.
func (m Machine) Validate() error {
	if !IsULID(m.ID) {
		return NewValidationError("machine.id", fmt.Sprintf("%q is not a lowercase ULID", m.ID))
	}
	if err := validateMachineText("machine.name", m.Name, MaxMachineNameBytes); err != nil {
		return err
	}
	if err := validateMachineText("machine.os", m.OS, maxMachinePlatformBytes); err != nil {
		return err
	}
	return validateMachineText("machine.arch", m.Arch, maxMachinePlatformBytes)
}

// validateMachineText requires a non-blank, printable UTF-8 value of at most
// maxBytes bytes.
func validateMachineText(field, value string, maxBytes int) error {
	if strings.TrimSpace(value) == "" {
		return NewValidationError(field, "is required")
	}
	if len(value) > maxBytes || !utf8.ValidString(value) ||
		strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return NewValidationError(field,
			fmt.Sprintf("must be valid UTF-8 without control characters and at most %d bytes", maxBytes))
	}
	return nil
}
