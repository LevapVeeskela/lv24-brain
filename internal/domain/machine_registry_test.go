package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestEnrolledMachineValidateEnrolment(t *testing.T) {
	valid := EnrolledMachine{
		ID: "01jd0000000000000000000000", UserID: "user_1", Name: "devbox",
		OS: "linux", Arch: "amd64", EngineVersion: "0.33.0",
	}
	cases := []struct {
		name   string
		mutate func(*EnrolledMachine)
		ok     bool
	}{
		{"valid", func(*EnrolledMachine) {}, true},
		{"no engine version", func(m *EnrolledMachine) { m.EngineVersion = "" }, true},
		{"uppercase id", func(m *EnrolledMachine) { m.ID = strings.ToUpper(m.ID) }, false},
		{"missing user", func(m *EnrolledMachine) { m.UserID = " " }, false},
		{"blank name", func(m *EnrolledMachine) { m.Name = "  " }, false},
		{"control in name", func(m *EnrolledMachine) { m.Name = "a\nb" }, false},
		{"version with space", func(m *EnrolledMachine) { m.EngineVersion = "0.33 beta" }, false},
		{"version too long", func(m *EnrolledMachine) { m.EngineVersion = strings.Repeat("9", 65) }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			machine := valid
			tc.mutate(&machine)
			// Act
			err := machine.ValidateEnrolment()
			// Assert
			if tc.ok && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrValidation) {
				t.Fatalf("err = %v, want validation error", err)
			}
		})
	}
}

func TestMachineStatusAndName(t *testing.T) {
	if !MachineActive.Valid() || !MachineRevoked.Valid() || MachineStatus("gone").Valid() {
		t.Fatal("unexpected machine status validity")
	}
	if err := ValidateMachineName("laptop"); err != nil {
		t.Fatalf("ValidateMachineName: %v", err)
	}
	if err := ValidateMachineName(strings.Repeat("n", MaxMachineNameBytes+1)); !errors.Is(err, ErrValidation) {
		t.Fatalf("long name err = %v", err)
	}
}

func TestMachineNamesRefuseFormatCharacters(t *testing.T) {
	for _, r := range []rune{0x202E, 0x202A, 0x2066, 0x200B, 0x200D, 0xFEFF} {
		name := "box" + string(r) + "name"
		if err := ValidateMachineName(name); !errors.Is(err, ErrValidation) {
			t.Errorf("name with U+%04X accepted: %v", r, err)
		}
		machine := EnrolledMachine{ID: "01jd0000000000000000000001", UserID: "u1", Name: name, OS: "linux", Arch: "amd64"}
		if err := machine.ValidateEnrolment(); !errors.Is(err, ErrValidation) {
			t.Errorf("enrolment with U+%04X accepted: %v", r, err)
		}
	}
	if err := ValidateMachineName("<img src=x onerror=alert(1)>"); err != nil {
		t.Fatalf("markup is a valid name (clients escape it): %v", err)
	}
}

func TestMachineTokenScopes(t *testing.T) {
	cases := []struct {
		name      string
		requested []string
		role      Role
		want      []TokenScope
		ok        bool
	}{
		{"default member", nil, RoleMember, []TokenScope{TokenScopeRead, TokenScopeWrite}, true},
		{"default viewer", nil, RoleViewer, []TokenScope{TokenScopeRead, TokenScopeWrite}, true},
		{"read and write are implied", []string{"read", "write"}, RoleMember, []TokenScope{TokenScopeRead, TokenScopeWrite}, true},
		{"admin for an admin", []string{"admin"}, RoleAdmin, []TokenScope{TokenScopeRead, TokenScopeWrite, TokenScopeAdmin}, true},
		{"admin for a superadmin", []string{"admin"}, RoleSuperadmin, []TokenScope{TokenScopeRead, TokenScopeWrite, TokenScopeAdmin}, true},
		{"admin for a member", []string{"admin"}, RoleMember, nil, false},
		{"admin for a viewer", []string{"admin"}, RoleViewer, nil, false},
		{"superadmin never", []string{"superadmin"}, RoleSuperadmin, nil, false},
		{"unknown scope", []string{"root"}, RoleSuperadmin, nil, false},
	}
	for _, tc := range cases {
		got, err := MachineTokenScopes(tc.requested, tc.role)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
			continue
		}
		if tc.ok && !slices.Equal(got, tc.want) {
			t.Errorf("%s: scopes = %v, want %v", tc.name, got, tc.want)
		}
	}
}
