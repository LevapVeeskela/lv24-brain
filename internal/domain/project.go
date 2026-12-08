package domain

import (
	"fmt"
	"time"
)

// ProjectKind classifies a tracked project.
type ProjectKind string

const (
	ProjectKindApp        ProjectKind = "app"
	ProjectKindService    ProjectKind = "service"
	ProjectKindRepository ProjectKind = "repository"
	ProjectKindInfra      ProjectKind = "infra"
	ProjectKindOther      ProjectKind = "other"
)

func (k ProjectKind) Valid() bool {
	switch k {
	case ProjectKindApp, ProjectKindService, ProjectKindRepository, ProjectKindInfra, ProjectKindOther:
		return true
	default:
		return false
	}
}

// Project is a stable brain project with aliases and repository metadata.
type Project struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	Paths         []string    `json:"paths,omitempty"`
	Aliases       []string    `json:"aliases,omitempty"`
	Kind          ProjectKind `json:"kind"`
	RepoURL       string      `json:"repoUrl,omitempty"`
	DefaultBranch string      `json:"defaultBranch,omitempty"`
	// PathProvenance records which machine registered each checkout path
	// (path → machine id). Optional provenance: a registry without it is
	// valid and older engines ignore the key.
	PathProvenance map[string]string `json:"pathProvenance,omitempty"`
	// Dataset is the training-dataset consent of the project (spec S6 §7,
	// local and git modes). Empty means no decision and reads as deny; see
	// AllowsDataset. Older engines ignore the key.
	Dataset   ProjectDatasetConsent `json:"dataset,omitempty"`
	CreatedAt time.Time             `json:"createdAt"`
	UpdatedAt time.Time             `json:"updatedAt"`
}

// ProjectDatasetConsent says whether `brain dataset build` may read a
// project. Only DatasetConsentAllow allows it: an empty or unknown value is a
// deny, so consent fails closed.
type ProjectDatasetConsent string

const (
	DatasetConsentAllow ProjectDatasetConsent = "allow"
	DatasetConsentDeny  ProjectDatasetConsent = "deny"
)

// Valid reports whether c is allow or deny. Empty is not a value a caller
// may set; it is the absence of a decision.
func (c ProjectDatasetConsent) Valid() bool {
	return c == DatasetConsentAllow || c == DatasetConsentDeny
}

// Effective is the consent to act on: allow only when the stored value is
// exactly allow, deny otherwise.
func (c ProjectDatasetConsent) Effective() ProjectDatasetConsent {
	if c == DatasetConsentAllow {
		return DatasetConsentAllow
	}
	return DatasetConsentDeny
}

// AllowsDataset reports whether the project consents to dataset builds.
func (p Project) AllowsDataset() bool {
	return p.Dataset.Effective() == DatasetConsentAllow
}

// Validate checks required project fields.
func (p Project) Validate() error {
	if err := ValidateRequired("project.id", p.ID); err != nil {
		return err
	}
	if err := ValidateRequired("project.name", p.Name); err != nil {
		return err
	}
	if p.Kind != "" && !p.Kind.Valid() {
		return NewValidationError("project.kind", fmt.Sprintf("unknown kind %q", p.Kind))
	}
	if p.Dataset != "" && !p.Dataset.Valid() {
		return NewValidationError("project.dataset", fmt.Sprintf("unknown dataset consent %q (allow or deny)", p.Dataset))
	}
	return nil
}
