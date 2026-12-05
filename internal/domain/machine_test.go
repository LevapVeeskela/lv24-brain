package domain

import (
	"errors"
	"strings"
	"testing"
)

func testMachine() Machine {
	return Machine{ID: "01jcs6abcdefghjkmnpqrstvwx", Name: "demo-host", OS: "linux", Arch: "amd64"}
}

func TestMachineValidate(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Machine)
		field  string
	}{
		{name: "valid", mutate: func(*Machine) {}},
		{name: "name at limit", mutate: func(m *Machine) { m.Name = strings.Repeat("a", MaxMachineNameBytes) }},
		{name: "unicode name", mutate: func(m *Machine) { m.Name = "ноутбук" }},
		{name: "empty id", mutate: func(m *Machine) { m.ID = "" }, field: "machine.id"},
		{name: "uppercase id", mutate: func(m *Machine) { m.ID = strings.ToUpper(m.ID) }, field: "machine.id"},
		{name: "short id", mutate: func(m *Machine) { m.ID = "01jcs6" }, field: "machine.id"},
		{name: "empty name", mutate: func(m *Machine) { m.Name = "" }, field: "machine.name"},
		{name: "blank name", mutate: func(m *Machine) { m.Name = "   " }, field: "machine.name"},
		{name: "long name", mutate: func(m *Machine) { m.Name = strings.Repeat("a", MaxMachineNameBytes+1) }, field: "machine.name"},
		{name: "control in name", mutate: func(m *Machine) { m.Name = "demo\nhost" }, field: "machine.name"},
		{name: "invalid utf8 name", mutate: func(m *Machine) { m.Name = "demo\xff" }, field: "machine.name"},
		{name: "empty os", mutate: func(m *Machine) { m.OS = "" }, field: "machine.os"},
		{name: "long arch", mutate: func(m *Machine) { m.Arch = strings.Repeat("x", 33) }, field: "machine.arch"},
		{name: "empty arch", mutate: func(m *Machine) { m.Arch = "" }, field: "machine.arch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			machine := testMachine()
			tc.mutate(&machine)

			// Act
			err := machine.Validate()

			// Assert
			assertValidationField(t, err, tc.field)
		})
	}
}

// assertValidationField checks that err is nil when field is empty, and a
// ValidationError naming field otherwise.
func assertValidationField(t *testing.T, err error, field string) {
	t.Helper()
	if field == "" {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error = %v, want a ValidationError for %s", err, field)
	}
	if validation.Field != field {
		t.Fatalf("field = %q, want %q (%v)", validation.Field, field, err)
	}
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("error does not wrap ErrValidation: %v", err)
	}
}
