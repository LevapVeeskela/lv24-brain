package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MachineStatus is the server-side state of an enrolled machine (S4 §6.1).
type MachineStatus string

const (
	// MachineActive machines may authenticate with their bound tokens.
	MachineActive MachineStatus = "active"
	// MachineRevoked machines have every bound token revoked. A fresh
	// enrolment by the same owner reactivates the machine.
	MachineRevoked MachineStatus = "revoked"
)

// Valid reports whether s is a known machine status.
func (s MachineStatus) Valid() bool { return s == MachineActive || s == MachineRevoked }

// MachineSeenInterval bounds how often a machine's last_seen and engine
// version are written: at most once per interval per machine.
const MachineSeenInterval = time.Minute

// DefaultMachineIdleExpiry is how long a machine may stay unseen before its
// tokens stop working (S4 §6.1); the server setting overrides it and 0
// disables the check.
const DefaultMachineIdleExpiry = 90 * 24 * time.Hour

// DefaultMachineScopes are the scopes of a machine token unless more are
// requested: read and write. admin is added only on request and only when
// the owner's role allows it; superadmin is never granted to a machine.
var DefaultMachineScopes = []TokenScope{TokenScopeRead, TokenScopeWrite}

// MachineTokenScopes resolves the scopes of a machine token: the defaults
// plus requested extras. Only "admin" may be requested (read and write are
// accepted and redundant); superadmin is refused because superadmin actions
// need a login session. role is the owner's role.
func MachineTokenScopes(requested []string, role Role) ([]TokenScope, error) {
	extra, err := NormalizeTokenScopes(requested)
	if err != nil {
		return nil, err
	}
	scopes := []TokenScope{TokenScopeRead, TokenScopeWrite}
	for _, scope := range extra {
		switch scope {
		case TokenScopeRead, TokenScopeWrite:
		case TokenScopeAdmin:
			if !role.AtLeast(TokenScopeAdmin.MinRole()) {
				return nil, NewValidationError("machine.scopes", "the admin scope needs an admin account")
			}
			scopes = append(scopes, TokenScopeAdmin)
		default:
			return nil, NewValidationError("machine.scopes", "a machine token cannot carry the "+string(scope)+" scope; superadmin actions need a login session")
		}
	}
	return scopes, nil
}

// maxEngineVersionBytes bounds the reported engine version.
const maxEngineVersionBytes = 64

// ErrMachineOwned reports a machine id that is already enrolled under
// another user. The id is the client's own ULID (S1 §4.1), so a second user
// presenting it is refused instead of taking the machine over.
var ErrMachineOwned = errors.New("machine is enrolled by another user")

// ErrMachineRevoked reports a re-enrolment of a machine that someone other
// than its owner (an admin) revoked. Only a machine its owner revoked may be
// re-enrolled; otherwise the machine needs a new identity.
var ErrMachineRevoked = errors.New("machine was revoked by an administrator")

// EnrolledMachine is the server's record of one client machine. ID is the
// client's machine ULID; UserID is the owner, fixed at the first enrolment.
// Revision is a per-machine counter that guards renames and revocations.
type EnrolledMachine struct {
	ID            string        `json:"id"`
	UserID        string        `json:"userId"`
	Name          string        `json:"name"`
	OS            string        `json:"os,omitempty"`
	Arch          string        `json:"arch,omitempty"`
	EngineVersion string        `json:"engineVersion,omitempty"`
	Status        MachineStatus `json:"status"`
	// RevokedBy is the user who revoked the machine ("" while active).
	RevokedBy string    `json:"revokedBy,omitempty"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
	Revision  int64     `json:"revision"`
}

// ValidateEnrolment checks the client-supplied fields of an enrolment: the
// machine identity (Machine.Validate) and the optional engine version.
func (m EnrolledMachine) ValidateEnrolment() error {
	if err := ValidateRequired("machine.userId", strings.TrimSpace(m.UserID)); err != nil {
		return err
	}
	identity := Machine{ID: m.ID, Name: m.Name, OS: m.OS, Arch: m.Arch}
	if err := identity.Validate(); err != nil {
		return err
	}
	if err := rejectFormatCharacters("machine.name", m.Name); err != nil {
		return err
	}
	return ValidateEngineVersion(m.EngineVersion)
}

// ValidateMachineName checks a display name for a rename. Besides control
// characters it refuses Unicode format characters (category Cf: bidi
// overrides, zero-width), which can disguise a name in a console. Names are
// otherwise stored as given; clients must HTML-escape them.
func ValidateMachineName(name string) error {
	if err := validateMachineText("machine.name", name, MaxMachineNameBytes); err != nil {
		return err
	}
	return rejectFormatCharacters("machine.name", name)
}

func rejectFormatCharacters(field, value string) error {
	if strings.IndexFunc(value, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) >= 0 {
		return NewValidationError(field, "must not contain format characters (bidi controls, zero-width)")
	}
	return nil
}

// ValidateEngineVersion accepts an empty value or a short printable version
// string. It is informational: the server never trusts it for decisions.
func ValidateEngineVersion(version string) error {
	if version == "" {
		return nil
	}
	if len(version) > maxEngineVersionBytes || !utf8.ValidString(version) ||
		strings.IndexFunc(version, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return NewValidationError("machine.engineVersion",
			fmt.Sprintf("must be printable without spaces and at most %d bytes", maxEngineVersionBytes))
	}
	return nil
}
