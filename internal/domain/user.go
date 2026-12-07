package domain

import "fmt"

// Role is the server-side permission level of a user.
type Role string

const (
	// RoleSuperadmin is above admin: it alone manages admins and superadmins,
	// server settings, dataset jobs and user-data deletion (S4 §4).
	RoleSuperadmin Role = "superadmin"
	RoleAdmin      Role = "admin"
	RoleMember     Role = "member"
	RoleViewer     Role = "viewer"
)

// Valid reports whether r is a known global role.
func (r Role) Valid() bool {
	switch r {
	case RoleSuperadmin, RoleAdmin, RoleMember, RoleViewer:
		return true
	default:
		return false
	}
}

// Rank orders roles by privilege: viewer 1, member 2, admin 3, superadmin 4.
// An unknown role ranks 0, below every real role.
func (r Role) Rank() int {
	switch r {
	case RoleSuperadmin:
		return 4
	case RoleAdmin:
		return 3
	case RoleMember:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

// AtLeast reports whether r is at least as privileged as min.
func (r Role) AtLeast(min Role) bool { return r.Rank() >= min.Rank() }

// IsAdmin reports whether r carries the admin powers (admin or superadmin).
func (r Role) IsAdmin() bool { return r.AtLeast(RoleAdmin) }

// Privileged reports whether managing an account of role r needs a
// superadmin: admins and superadmins are managed only by superadmins.
func (r Role) Privileged() bool { return r.IsAdmin() }

// ParseRole converts a textual role into a Role.
func ParseRole(value string) (Role, error) {
	role := Role(value)
	if !role.Valid() {
		return "", NewValidationError("user.role", fmt.Sprintf("unknown role %q", value))
	}
	return role, nil
}

// User is a brain principal.
type User struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	DisplayName string `json:"displayName,omitempty"`
	Role        Role   `json:"role"`
	AuthSource  string `json:"authSource,omitempty"`
}

// Validate checks required user fields.
func (u User) Validate() error {
	if err := ValidateRequired("user.id", u.ID); err != nil {
		return err
	}
	if err := ValidateRequired("user.login", u.Login); err != nil {
		return err
	}
	if !u.Role.Valid() {
		return NewValidationError("user.role", fmt.Sprintf("unknown role %q", u.Role))
	}
	return nil
}

// CheckRoleRemoval is the last-admin and last-superadmin guard. current is the
// account's role today; next is its role after the change, or "" when the
// account is deleted. otherAdmins and otherSuperadmins count the remaining
// accounts other than this one that hold admin-or-higher and superadmin. It
// returns ErrLastSuperadmin when the change would leave no superadmin while one
// exists today, and ErrLastAdmin when it would leave no admin-or-higher
// account.
func CheckRoleRemoval(current, next Role, otherAdmins, otherSuperadmins int) error {
	if current == RoleSuperadmin && next != RoleSuperadmin && otherSuperadmins == 0 {
		return ErrLastSuperadmin
	}
	if current.IsAdmin() && !next.IsAdmin() && otherAdmins == 0 {
		return ErrLastAdmin
	}
	return nil
}

// AuditSuperadminPromoted is the audit action written when the server
// promotes the oldest admin because no superadmin exists (S4 §4 upgrade rule).
const AuditSuperadminPromoted = "user.superadmin_promoted"
