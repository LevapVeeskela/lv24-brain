package domain_test

import (
	"errors"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

func TestProjectDatasetConsent(t *testing.T) {
	cases := []struct {
		name      string
		consent   domain.ProjectDatasetConsent
		valid     bool
		effective domain.ProjectDatasetConsent
		allows    bool
	}{
		{name: "allow", consent: domain.DatasetConsentAllow, valid: true, effective: domain.DatasetConsentAllow, allows: true},
		{name: "deny", consent: domain.DatasetConsentDeny, valid: true, effective: domain.DatasetConsentDeny, allows: false},
		{name: "absent", consent: "", valid: false, effective: domain.DatasetConsentDeny, allows: false},
		{name: "unknown", consent: domain.ProjectDatasetConsent("maybe"), valid: false, effective: domain.DatasetConsentDeny, allows: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.consent.Valid(); got != tc.valid {
				t.Errorf("Valid() = %v, want %v", got, tc.valid)
			}
			if got := tc.consent.Effective(); got != tc.effective {
				t.Errorf("Effective() = %q, want %q", got, tc.effective)
			}
			p := domain.Project{ID: "demo", Name: "Demo", Dataset: tc.consent}
			if got := p.AllowsDataset(); got != tc.allows {
				t.Errorf("AllowsDataset() = %v, want %v", got, tc.allows)
			}
		})
	}
}

func TestProjectValidateDatasetConsent(t *testing.T) {
	for _, valid := range []domain.ProjectDatasetConsent{"", domain.DatasetConsentAllow, domain.DatasetConsentDeny} {
		p := domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindRepository, Dataset: valid}
		if err := p.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", valid, err)
		}
	}
	bad := domain.Project{ID: "demo", Name: "Demo", Kind: domain.ProjectKindRepository, Dataset: "always"}
	if err := bad.Validate(); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("Validate(always) = %v, want ErrValidation", err)
	}
}
