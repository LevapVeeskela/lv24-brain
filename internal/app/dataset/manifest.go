package dataset

import (
	"bytes"
	"encoding/json"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// Manifest identity.
const (
	ManifestFormat  = "lv24-brain-dataset"
	ManifestVersion = 1
)

// Manifest describes one dataset (spec S6 §5). It carries ids, counts,
// settings and hashes only: never record text, machine paths, user names or
// host names. Project ids and consent subject ids are opaque identifiers.
type Manifest struct {
	Format        string         `json:"format"`
	FormatVersion int            `json:"formatVersion"`
	Recipe        ManifestRecipe `json:"recipe"`
	// OutputFormat is the line format of the data files.
	OutputFormat   domain.DatasetFormat `json:"outputFormat"`
	EngineVersion  string               `json:"engineVersion"`
	SourceRevision string               `json:"sourceRevision,omitempty"`
	// CreatedAt is injected by the caller (RFC 3339, UTC); a build without
	// one leaves it out, so two builds stay byte-identical.
	CreatedAt         string               `json:"createdAt,omitempty"`
	Seed              int64                `json:"seed"`
	ValidationPercent int                  `json:"validationPercent"`
	Filters           domain.DatasetFilter `json:"filters"`
	Consent           ManifestConsent      `json:"consent"`
	Selection         SelectionStats       `json:"selection"`
	Quality           Quality              `json:"quality"`
	Counts            Counts               `json:"counts"`
	Split             SplitStats           `json:"split"`
	// Warnings are split-policy breaches; empty when none.
	Warnings     []string     `json:"warnings"`
	Scrub        ScrubSummary `json:"scrub"`
	KeepRejected bool         `json:"keepRejected"`
	DryRun       bool         `json:"dryRun,omitempty"`
	// Files lists every file but the manifest, with its sha256.
	Files []FileEntry `json:"files"`
}

// ManifestRecipe names the recipe and its version.
type ManifestRecipe struct {
	Name    string              `json:"name"`
	Version int                 `json:"version"`
	Shape   domain.DatasetShape `json:"shape"`
}

// ManifestConsent is the consent basis: the setting and the ids it covers.
type ManifestConsent struct {
	Basis    string   `json:"basis"`
	Projects []string `json:"projects"`
	Subjects []string `json:"subjects,omitempty"`
	// RecordPolicy is true when a per-record consent function selected the
	// records (server user consent).
	RecordPolicy bool `json:"recordPolicy,omitempty"`
}

// Counts are the example counts of a build.
type Counts struct {
	// Candidates is how many examples the recipe emitted, Examples how many
	// were written, Rejected how many the rules dropped.
	Candidates  int `json:"candidates"`
	Examples    int `json:"examples"`
	Train       int `json:"train"`
	Validation  int `json:"validation"`
	TrainGroups int `json:"trainGroups"`
	ValidGroups int `json:"validationGroups"`
	Rejected    int `json:"rejected"`
	// DroppedNegatives counts retrieval negatives removed because their
	// group fell into the other split.
	DroppedNegatives int `json:"droppedNegatives"`
	// StrictExamples counts examples scrubbed in strict mode because a
	// source's owner is a strict subject (beyond the build's own mode).
	StrictExamples int            `json:"strictExamples"`
	RejectedByRule map[string]int `json:"rejectedByRule"`
	// Skipped counts the candidates the recipe left out on purpose, per
	// reason (Snapshot.Skip); absent when the recipe skipped nothing.
	Skipped   map[string]int `json:"skipped,omitempty"`
	Languages map[string]int `json:"languages"`
	Tokens    TokenCounts    `json:"tokens"`
}

// TokenCounts are approximate token totals (see approxTokens).
type TokenCounts struct {
	Total      int `json:"total"`
	Train      int `json:"train"`
	Validation int `json:"validation"`
}

// ScrubSummary is the manifest share of the scrub report; the full report is
// scrub-report.json.
type ScrubSummary struct {
	Strict         bool               `json:"strict"`
	Examples       int                `json:"examples"`
	Changed        int                `json:"changed"`
	Dropped        int                `json:"dropped"`
	Replacements   int                `json:"replacements"`
	DroppedMatches int                `json:"droppedMatches"`
	Detectors      map[scrub.Kind]int `json:"detectors"`
}

func summarize(r scrub.Report) ScrubSummary {
	return ScrubSummary{Strict: r.Strict, Examples: r.Examples, Changed: r.Changed, Dropped: r.Dropped,
		Replacements: r.Replacements, DroppedMatches: r.DroppedMatches, Detectors: r.Detectors}
}

func newCounts() Counts {
	c := Counts{RejectedByRule: map[string]int{}, Languages: map[string]int{}}
	for _, rule := range Rules() {
		c.RejectedByRule[rule] = 0
	}
	for _, lang := range []string{LanguageEN, LanguageRU, LanguageOther} {
		c.Languages[lang] = 0
	}
	return c
}

// encodeDocument renders an indented JSON document with a trailing newline
// and without HTML escaping.
func encodeDocument(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
