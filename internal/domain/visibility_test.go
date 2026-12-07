package domain

import (
	"errors"
	"testing"
)

func TestParseVisibility(t *testing.T) {
	cases := []struct {
		raw     string
		want    Visibility
		invalid bool
	}{
		{"", "", false},
		{"private", VisibilityPrivate, false},
		{"project", VisibilityProject, false},
		{"org", VisibilityOrg, false},
		{"public", "", true},
		{"Private", "", true},
	}
	for _, tc := range cases {
		// Act
		got, err := ParseVisibility("visibility", tc.raw)
		// Assert
		var validation *ValidationError
		if tc.invalid != errors.As(err, &validation) || got != tc.want {
			t.Fatalf("ParseVisibility(%q) = %q, %v", tc.raw, got, err)
		}
	}
}

func TestVisibilityOrderAndEffective(t *testing.T) {
	if Visibility("").Effective() != VisibilityProject {
		t.Fatal("empty visibility must mean project")
	}
	if !VisibilityOrg.Wider(VisibilityProject) || !VisibilityProject.Wider(VisibilityPrivate) {
		t.Fatal("order must be private < project < org")
	}
	if Visibility("").Wider(VisibilityProject) || VisibilityProject.Wider("") {
		t.Fatal("empty and project must rank equal")
	}
	if Visibility("bogus").Wider(VisibilityPrivate) {
		t.Fatal("an unknown value must rank as private (fail closed)")
	}
}

func TestRecordReaderCanSee(t *testing.T) {
	member := RecordReader{UserID: "u1", OwnPrivate: true}
	viewer := RecordReader{UserID: "u2"}
	admin := RecordReader{UserID: "u3", OwnPrivate: true, OthersPrivate: true}
	cases := []struct {
		name   string
		reader RecordReader
		v      Visibility
		owner  string
		want   bool
	}{
		{"owner sees own private", member, VisibilityPrivate, "u1", true},
		{"member does not see another's private", member, VisibilityPrivate, "u9", false},
		{"member sees project", member, VisibilityProject, "u9", true},
		{"legacy empty is project", member, "", "u9", true},
		{"viewer has no private space", viewer, VisibilityPrivate, "u2", false},
		{"admin sees others' private", admin, VisibilityPrivate, "u9", true},
		{"zero reader fails closed", RecordReader{}, VisibilityPrivate, "", false},
		{"ownerless private hidden from member", member, VisibilityPrivate, "", false},
		{"system reader sees all", SystemReader(), VisibilityPrivate, "u9", true},
	}
	for _, tc := range cases {
		if got := tc.reader.CanSee(tc.v, tc.owner); got != tc.want {
			t.Fatalf("%s: CanSee = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !admin.ReadsOthersPrivate(VisibilityPrivate, "u9") || admin.ReadsOthersPrivate(VisibilityPrivate, "u3") {
		t.Fatal("ReadsOthersPrivate must flag only other users' private records")
	}
	if viewer.OwnerID() != "" || member.OwnerID() != "u1" {
		t.Fatal("OwnerID must be empty without CapReadOwnPrivate")
	}
}
