package dataset

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// renderCard writes DATASET_CARD.md from the manifest and the recipe info. It
// holds settings, counts and static text only, never record content.
func renderCard(w io.Writer, m Manifest, info RecipeInfo) error {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	line("# Dataset card: %s", m.Recipe.Name)
	line("")
	line("## What it is")
	line("")
	line("%s", orNone(info.Summary))
	line("")
	line("- Recipe: `%s` version %d, shape `%s`, format `%s`.", m.Recipe.Name, m.Recipe.Version, m.Recipe.Shape, m.OutputFormat)
	line("- Examples: %d (train %d in %d groups, validation %d in %d groups).",
		m.Counts.Examples, m.Counts.Train, m.Counts.TrainGroups, m.Counts.Validation, m.Counts.ValidGroups)
	line("- Languages: en %d, ru %d, other %d.", m.Counts.Languages[LanguageEN], m.Counts.Languages[LanguageRU], m.Counts.Languages[LanguageOther])
	line("- Approximate tokens: %d (train %d, validation %d); an estimate, not a tokenizer count.",
		m.Counts.Tokens.Total, m.Counts.Tokens.Train, m.Counts.Tokens.Validation)
	line("")
	line("## How it was built")
	line("")
	line("- Engine version: %s; source revision: %s.", orNone(m.EngineVersion), orNone(m.SourceRevision))
	line("- Filters: %s.", describeFilters(m))
	line("- Split: a group goes to validation when sha256(seed, group) mod 100 < %d; seed %d. "+
		"A group joins every example that shares a session, topic, trigger or record chain, so related examples never straddle the split. "+
		"When a new record joins two groups, the merged group may move to the other split; unrelated groups keep their split.",
		m.ValidationPercent, m.Seed)
	line("- Split as built: %d groups, the largest holds %d examples (%.2f%%); validation share %.2f%% (requested %d%%). "+
		"Checked against at most %d points of deviation and %d%% for one group, for datasets of %d examples or more.",
		m.Split.Groups, m.Split.LargestGroup, m.Split.LargestGroupPercent, m.Split.ValidationPercentActual, m.ValidationPercent,
		m.Split.Policy.MaxDeviation, m.Split.Policy.MaxGroupShare, m.Split.Policy.MinExamples)
	for _, w := range m.Warnings {
		line("- Warning: %s.", w)
	}
	line("- Group hashes in the data are HMAC-SHA256 keyed by the seed: they link examples within this dataset only.")
	if m.Recipe.Shape == "triplet" {
		line("- Retrieval negatives do not join a group; %d negative(s) whose own group fell into the other split were dropped, "+
			"so a train negative is never a validation positive.", m.Counts.DroppedNegatives)
	}
	line("- Quality: fields of %d to %d characters, at most %d characters and %d turns per example; exact duplicates and near-duplicates (simhash within %d bits) dropped, the higher-weight example kept.",
		m.Quality.MinFieldRunes, m.Quality.MaxFieldRunes, m.Quality.MaxExampleRunes, m.Quality.MaxMessages, m.Quality.NearDuplicateDistance)
	line("- Rejected: %d (%s); rejected examples %s.", m.Counts.Rejected, ruleList(m.Counts.RejectedByRule), keptWord(m.KeepRejected))
	if len(m.Counts.Skipped) > 0 {
		line("- Left out by the recipe before the rules: %s.", skipList(m.Counts.Skipped))
	}
	line("")
	line("## Labels")
	line("")
	writeList(&b, info.Labels)
	line("")
	line("## Scrubbing")
	line("")
	mode := "replaced by typed placeholders (<EMAIL_1>, <HOST_2>, <USER_1>)"
	if m.Scrub.Strict {
		mode += "; strict mode dropped every example with a credential"
	}
	line("Every text was scrubbed before formatting: %s. %d replacements in %d of %d examples, %d dropped.",
		mode, m.Scrub.Replacements, m.Scrub.Changed, m.Scrub.Examples, m.Scrub.Dropped)
	line("Counts per detector: %s. The full report is scrub-report.json.", detectorList(m.Scrub.Detectors))
	line("The report's examples count every scrubbed candidate, including those a quality rule dropped afterwards.")
	if m.Counts.StrictExamples > 0 {
		line("%d example(s) were scrubbed in strict mode because they use records admitted under a wider consent.", m.Counts.StrictExamples)
	}
	line("")
	line("## Known limits")
	line("")
	limits := append([]string{
		"The scrubber is pattern-based: it misses personal names and other personal data in free text.",
		"Language tags test the script (Cyrillic, Latin), not the language.",
	}, info.Limits...)
	writeList(&b, limits)
	line("")
	line("## Consent basis")
	line("")
	line("- Basis: %s.", orNone(m.Consent.Basis))
	line("- Projects: %s.", orNone(strings.Join(m.Consent.Projects, ", ")))
	if len(m.Consent.Subjects) > 0 {
		line("- Subjects (ids): %s.", strings.Join(m.Consent.Subjects, ", "))
	}
	line("")
	line("## Legal note")
	line("")
	line("The operator who builds and uses this dataset is responsible for the right to use the material: " +
		"employment agreements, client confidentiality and third-party code or text in the records and transcripts.")
	_, err := io.WriteString(w, b.String())
	return err
}

func describeFilters(m Manifest) string {
	f := m.Filters
	var parts []string
	if len(f.Projects) > 0 {
		parts = append(parts, "projects "+strings.Join(f.Projects, ", "))
	}
	if len(f.Kinds) > 0 {
		parts = append(parts, "kinds "+strings.Join(f.Kinds, ", "))
	}
	if !f.Since.IsZero() {
		parts = append(parts, "since "+f.Since.Format(time.RFC3339))
	}
	if !f.Until.IsZero() {
		parts = append(parts, "until "+f.Until.Format(time.RFC3339))
	}
	if f.MinTrust != "" {
		parts = append(parts, "min trust "+string(f.MinTrust))
	}
	if f.Harness != "" {
		parts = append(parts, "harness "+f.Harness)
	}
	if f.Model != "" {
		parts = append(parts, "model "+f.Model)
	}
	if f.IncludeUnreviewed {
		parts = append(parts, "unreviewed included")
	}
	if f.IncludeProposed {
		parts = append(parts, "proposed included")
	}
	parts = append(parts, "quarantined records, memos and raw items never included")
	return strings.Join(parts, "; ")
}

func ruleList(counts map[string]int) string {
	parts := make([]string, 0, len(counts))
	for _, rule := range Rules() {
		parts = append(parts, fmt.Sprintf("%s %d", rule, counts[rule]))
	}
	return strings.Join(parts, ", ")
}

// skipList renders the recipe's skip counts sorted by reason.
func skipList(counts map[string]int) string {
	reasons := make([]string, 0, len(counts))
	for reason := range counts {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	parts := make([]string, len(reasons))
	for i, reason := range reasons {
		parts[i] = fmt.Sprintf("%s %d", reason, counts[reason])
	}
	return strings.Join(parts, ", ")
}

func detectorList(counts map[scrub.Kind]int) string {
	parts := make([]string, 0, len(counts))
	for _, kind := range scrub.Kinds() {
		parts = append(parts, fmt.Sprintf("%s %d", kind, counts[kind]))
	}
	return strings.Join(parts, ", ")
}

func keptWord(kept bool) string {
	if kept {
		return "are in data/rejected.jsonl"
	}
	return "were not kept"
}

func writeList(b *strings.Builder, items []string) {
	if len(items) == 0 {
		b.WriteString("- none\n")
		return
	}
	for _, item := range items {
		b.WriteString("- " + item + "\n")
	}
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "none"
	}
	return s
}
