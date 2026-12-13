package httpapi

import (
	"net/http"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset/recipes"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// datasetRecipeItem is one recipe of GET /v1/datasets/recipes, read from the
// built-in registry (internal/app/dataset/recipes).
type datasetRecipeItem struct {
	Name    string              `json:"name"`
	Version int                 `json:"version"`
	Shape   domain.DatasetShape `json:"shape"`
	Summary string              `json:"summary"`
	Labels  []string            `json:"labels"`
	Limits  []string            `json:"limits"`
	// Needs names the specs the recipe depends on (S1 sessions, S2
	// takeaways); empty when it reads knowledge records only.
	Needs []string `json:"needs"`
	// Formats are the output formats that can render the recipe's shape;
	// the first is the one a job without format uses.
	Formats       []domain.DatasetFormat `json:"formats"`
	DefaultFormat domain.DatasetFormat   `json:"defaultFormat"`
}

// datasetScopeItem is what a job of one scope needs; it is the same for
// every recipe.
type datasetScopeItem struct {
	Scope      domain.DatasetJobScope `json:"scope"`
	Capability domain.Capability      `json:"capability"`
	// UserConsent is the consent another user must have given for their
	// data to be included: org while datasets.require_user_consent is on,
	// none otherwise and for scope me (it reads the requester's own data).
	UserConsent domain.DatasetConsent `json:"userConsent"`
	// Allowed reports whether the caller (with its token) may start a job
	// of this scope.
	Allowed bool `json:"allowed"`
}

type datasetRecipesResponse struct {
	Items  []datasetRecipeItem `json:"items"`
	Scopes []datasetScopeItem  `json:"scopes"`
}

// listDatasetRecipes serves GET /v1/datasets/recipes (datasets.own): the
// recipes this server builds and what each job scope needs, so a client
// does not hard-code them.
func (a *API) listDatasetRecipes(w http.ResponseWriter, r *http.Request) {
	values, err := a.settingValues(r.Context())
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	registry := recipes.Registry()
	items := make([]datasetRecipeItem, 0, len(registry.Names()))
	for _, recipe := range registry.List() {
		info := recipe.Info()
		formats := domain.DatasetFormatsFor(recipe.Shape())
		item := datasetRecipeItem{
			Name: recipe.Name(), Version: recipe.Version(), Shape: recipe.Shape(), Summary: info.Summary,
			Labels: nonNilStrings(info.Labels), Limits: nonNilStrings(info.Limits), Needs: nonNilStrings(info.Needs),
			Formats: formats,
		}
		if len(formats) > 0 {
			item.DefaultFormat = formats[0]
		}
		items = append(items, item)
	}
	orgConsent := domain.DatasetConsentNone
	if values.Bool(domain.SettingDatasetsUserConsent) {
		orgConsent = domain.DatasetConsentOrg
	}
	scopes := []datasetScopeItem{
		{Scope: domain.DatasetJobScopeMe, Capability: datasetScopeCapability(domain.DatasetJobScopeMe), UserConsent: domain.DatasetConsentNone},
		{Scope: domain.DatasetJobScopeOrg, Capability: datasetScopeCapability(domain.DatasetJobScopeOrg), UserConsent: orgConsent},
	}
	for i := range scopes {
		scopes[i].Allowed = callerCan(r.Context(), scopes[i].Capability)
	}
	writeJSON(w, http.StatusOK, datasetRecipesResponse{Items: items, Scopes: scopes})
}
