package domain

import (
	"errors"
	"slices"
	"testing"
)

// TestRoleCapabilitiesMatchSpecTable pins the S4 §4 table: one row per
// capability, one column per role.
func TestRoleCapabilitiesMatchSpecTable(t *testing.T) {
	// Arrange
	type row struct{ viewer, member, admin, superadmin bool }
	want := map[Capability]row{
		CapReadShared:        {true, true, true, true},
		CapReadOwnPrivate:    {false, true, true, true},
		CapWrite:             {false, true, true, true},
		CapShareOwn:          {false, true, true, true},
		CapReadOthersPrivate: {false, false, true, true},
		CapManageUsers:       {false, false, true, true},
		CapManageProjects:    {false, false, true, true},
		CapConnectors:        {false, false, true, true},
		CapReadAudit:         {false, false, true, true},
		CapManageAdmins:      {false, false, false, true},
		CapManageSettings:    {false, false, false, true},
		CapRunDatasetJobs:    {false, false, false, true},
		CapDeleteUserData:    {false, false, false, true},
		CapReadOwnMachines:   {true, true, true, true},
		CapManageOwnMachines: {true, true, true, true},
		CapReadSettings:      {false, false, true, true},
		CapExportOwn:         {false, true, true, true},
		CapExportAll:         {false, false, false, true},
		CapImport:            {false, false, false, true},
		CapDatasetOwn:        {false, true, true, true},
	}
	if len(want) != len(AllCapabilities()) {
		t.Fatalf("table has %d rows, domain has %d capabilities", len(want), len(AllCapabilities()))
	}
	for _, capability := range AllCapabilities() {
		expected, ok := want[capability]
		if !ok {
			t.Fatalf("capability %q missing from the test table", capability)
		}
		// Act
		got := row{
			viewer:     RoleViewer.Can(capability),
			member:     RoleMember.Can(capability),
			admin:      RoleAdmin.Can(capability),
			superadmin: RoleSuperadmin.Can(capability),
		}
		// Assert
		if got != expected {
			t.Errorf("%s: got %+v, want %+v", capability, got, expected)
		}
	}
}

func TestUnknownRoleHoldsNothing(t *testing.T) {
	for _, capability := range AllCapabilities() {
		if Role("owner").Can(capability) {
			t.Fatalf("unknown role holds %s", capability)
		}
	}
	if len(Role("").Capabilities()) != 0 {
		t.Fatal("empty role has capabilities")
	}
}

func TestCapabilityScopeAndMinRole(t *testing.T) {
	cases := []struct {
		capability Capability
		scope      TokenScope
		minRole    Role
	}{
		{CapReadShared, TokenScopeRead, RoleViewer},
		{CapWrite, TokenScopeWrite, RoleMember},
		{CapManageUsers, TokenScopeAdmin, RoleAdmin},
		{CapReadAudit, TokenScopeAdmin, RoleAdmin},
		{CapManageAdmins, TokenScopeSuperadmin, RoleSuperadmin},
		{CapManageSettings, TokenScopeSuperadmin, RoleSuperadmin},
		{CapReadSettings, TokenScopeAdmin, RoleAdmin},
		{CapReadOwnMachines, TokenScopeRead, RoleViewer},
		{CapManageOwnMachines, TokenScopeWrite, RoleViewer},
		{CapExportOwn, TokenScopeRead, RoleMember},
		{CapExportAll, TokenScopeSuperadmin, RoleSuperadmin},
		{CapImport, TokenScopeSuperadmin, RoleSuperadmin},
		{CapDatasetOwn, TokenScopeRead, RoleMember},
		{Capability("nope"), TokenScopeSuperadmin, ""},
	}
	for _, tc := range cases {
		t.Run(string(tc.capability), func(t *testing.T) {
			if got := tc.capability.Scope(); got != tc.scope {
				t.Errorf("Scope() = %q, want %q", got, tc.scope)
			}
			if got := MinRoleFor(tc.capability); got != tc.minRole {
				t.Errorf("MinRoleFor() = %q, want %q", got, tc.minRole)
			}
		})
	}
}

func TestAccountCapability(t *testing.T) {
	cases := map[Role]Capability{
		RoleViewer:     CapManageUsers,
		RoleMember:     CapManageUsers,
		RoleAdmin:      CapManageAdmins,
		RoleSuperadmin: CapManageAdmins,
	}
	for role, want := range cases {
		if got := AccountCapability(role); got != want {
			t.Errorf("AccountCapability(%s) = %s, want %s", role, got, want)
		}
	}
}

func TestRoleRankAndParse(t *testing.T) {
	order := []Role{RoleViewer, RoleMember, RoleAdmin, RoleSuperadmin}
	for i := 1; i < len(order); i++ {
		if order[i].Rank() <= order[i-1].Rank() {
			t.Fatalf("%s must rank above %s", order[i], order[i-1])
		}
	}
	if !RoleSuperadmin.IsAdmin() || !RoleAdmin.IsAdmin() || RoleMember.IsAdmin() {
		t.Fatal("IsAdmin must hold for admin and superadmin only")
	}
	role, err := ParseRole("superadmin")
	if err != nil || role != RoleSuperadmin {
		t.Fatalf("ParseRole(superadmin) = %q, %v", role, err)
	}
	if _, err := ParseRole("root"); !errors.Is(err, ErrValidation) {
		t.Fatalf("ParseRole(root) = %v, want validation error", err)
	}
}

func TestCheckRoleRemoval(t *testing.T) {
	cases := []struct {
		name                     string
		current, next            Role
		otherAdmins, otherSupers int
		want                     error
	}{
		{"demote last superadmin to admin", RoleSuperadmin, RoleAdmin, 1, 0, ErrLastSuperadmin},
		{"delete last superadmin", RoleSuperadmin, "", 3, 0, ErrLastSuperadmin},
		{"demote superadmin with another", RoleSuperadmin, RoleMember, 1, 1, nil},
		{"superadmin keeps role", RoleSuperadmin, RoleSuperadmin, 0, 0, nil},
		{"demote last admin, no superadmin", RoleAdmin, RoleMember, 0, 0, ErrLastAdmin},
		{"delete last admin", RoleAdmin, "", 0, 0, ErrLastAdmin},
		{"demote admin with a superadmin left", RoleAdmin, RoleViewer, 1, 1, nil},
		{"promote admin", RoleAdmin, RoleSuperadmin, 0, 0, nil},
		{"member change", RoleMember, RoleViewer, 0, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckRoleRemoval(tc.current, tc.next, tc.otherAdmins, tc.otherSupers)
			if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if !errors.Is(ErrLastSuperadmin, ErrLastAdmin) {
		t.Fatal("ErrLastSuperadmin must wrap ErrLastAdmin")
	}
}

func TestTokenScopeSuperadmin(t *testing.T) {
	scopes, err := NormalizeTokenScopes([]string{"Superadmin", "read"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scopes, []TokenScope{TokenScopeRead, TokenScopeSuperadmin}) {
		t.Fatalf("scopes = %v", scopes)
	}
	implies := []struct {
		have, need TokenScope
		want       bool
	}{
		{TokenScopeSuperadmin, TokenScopeAdmin, true},
		{TokenScopeSuperadmin, TokenScopeRead, true},
		{TokenScopeSuperadmin, TokenScopeWrite, false},
		{TokenScopeAdmin, TokenScopeSuperadmin, false},
		{TokenScopeAdmin, TokenScopeRead, true},
		{TokenScopeWrite, TokenScopeAdmin, false},
	}
	for _, tc := range implies {
		if got := tc.have.Implies(tc.need); got != tc.want {
			t.Errorf("%s implies %s = %v, want %v", tc.have, tc.need, got, tc.want)
		}
	}
	if TokenScopeSuperadmin.MinRole() != RoleSuperadmin || TokenScopeAdmin.MinRole() != RoleAdmin || TokenScopeWrite.MinRole() != RoleViewer {
		t.Fatal("unexpected scope minimum roles")
	}
}
