package exchange

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// scrubBundle runs the scrubber over every exported text of the bundle lines
// (brain export --scrub) and remaps record ids, whose slug repeats a title.
// Project ids, kinds, statuses, enum values, times and hashes are structure
// and stay; keys and content hashes are recomputed. Each record is one
// example, so its placeholders are numbered together. In strict mode a record
// with a credential is dropped; project lines are always kept and replaced,
// because records depend on them.
func scrubBundle(records []RecordEntry, projects []ProjectEntry, opts scrub.Options) ([]RecordEntry, []ProjectEntry, scrub.Report) {
	opts.KnownHosts, opts.KnownUsers = withSessionNames(records, opts.KnownHosts, opts.KnownUsers)
	opts.KnownUsers = append(opts.KnownUsers, homeNames(records, projects)...)
	scrubber := scrub.New(opts)
	ids := newIDRemapper(records)
	kept := make([]RecordEntry, 0, len(records))
	for _, re := range records {
		ex := scrubber.Begin(re.Kind)
		ex.Reserve(rawJSON(re))
		out := scrubRecord(ex, ids, re)
		if err := ex.End(); err != nil {
			continue
		}
		out.Key = recordKey(out.ProjectID, out.Kind, out.ID)
		out.ContentHash = contentHashOf(out)
		kept = append(kept, out)
	}
	scrubbedProjects := make([]ProjectEntry, len(projects))
	for i, pe := range projects {
		ex := scrubber.Begin("project")
		ex.Reserve(rawJSON(pe))
		scrubbedProjects[i] = scrubProject(ex, pe)
		ex.EndKept()
	}
	report := scrubber.Report()
	report.RemappedIDs = ids.count()
	return kept, scrubbedProjects, report
}

// rawJSON renders a line without HTML escaping, so placeholders ("<EMAIL_1>")
// and paths read as they are written.
func rawJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return b.String()
}

// withSessionNames adds the machine labels and user names of the exported
// session records to the known names: they are the host and user names the
// brain itself recorded.
func withSessionNames(records []RecordEntry, hosts, users []string) ([]string, []string) {
	hosts = append([]string(nil), hosts...)
	users = append([]string(nil), users...)
	for _, re := range records {
		if re.Session == nil {
			continue
		}
		hosts = append(hosts, re.Session.Machine)
		users = append(users, re.Session.User)
	}
	return hosts, users
}

// homeNames collects the user names of every home directory path in the
// bundle, so a name seen in one project path is replaced in every record. It
// reads the JSON lines, which covers every field without listing them twice;
// the path detector understands JSON-escaped backslashes.
func homeNames(records []RecordEntry, projects []ProjectEntry) []string {
	var names []string
	for _, re := range records {
		names = append(names, scrub.HomeNames(rawJSON(re))...)
	}
	for _, pe := range projects {
		names = append(names, scrub.HomeNames(rawJSON(pe))...)
	}
	return names
}

// scrubRecord returns a scrubbed copy of one record line. Slices and nested
// structs are copied, never changed in place. Every string field is either
// scrubbed, remapped as a record id, or structural (an enum, the project id);
// TestExportScrubCoversEveryStringField keeps that classification complete.
func scrubRecord(ex *scrub.Example, ids *idRemapper, re RecordEntry) RecordEntry {
	text := func(field, value string) string { return ex.String(field, ids.text(value)) }
	if re.Kind != "state" {
		re.ID = ids.remap(re.ID)
	}
	re.Title = text("title", re.Title)
	re.Body = text("body", re.Body)
	re.Tags = ex.Strings("tags", re.Tags)
	re.Permalink = text("permalink", re.Permalink)
	re.Source = scrubSource(ex, ids, re.Source)
	re.Provenance.Session = ex.String("provenance.session", re.Provenance.Session)
	re.Provenance.Harness = ex.String("provenance.harness", re.Provenance.Harness)
	re.Provenance.LastSession = ex.String("provenance.lastSession", re.Provenance.LastSession)
	re.Provenance.LastHarness = ex.String("provenance.lastHarness", re.Provenance.LastHarness)
	re.Validity.SupersededBy = ids.remap(re.Validity.SupersededBy)
	re.Validity.Supersedes = ids.remap(re.Validity.Supersedes)
	re.MergeInfo.MergedInto = ids.remap(re.MergeInfo.MergedInto)
	re.MergeInfo.MergedFrom = ids.remapAll(re.MergeInfo.MergedFrom)
	re.Taxonomy.Subtype = ex.String("taxonomy.subtype", re.Taxonomy.Subtype)
	re.Taxonomy.TopicKey = text("taxonomy.topicKey", re.Taxonomy.TopicKey)
	re.TopicHistory = scrubHistory(ex, ids, re.TopicHistory)
	re.Relations = scrubRelations(ex, ids, re.Relations)
	re.Context = text("context", re.Context)
	re.Alternatives = textList(ex, ids, "alternatives", re.Alternatives)
	re.Consequences = textList(ex, ids, "consequences", re.Consequences)
	re.Evidence = textList(ex, ids, "evidence", re.Evidence)
	re.Paths = ex.Strings("paths", re.Paths)
	re.Hypothesis = text("hypothesis", re.Hypothesis)
	re.Result = text("result", re.Result)
	re.Reason = text("reason", re.Reason)
	re.Summary = text("summary", re.Summary)
	re.GitContext = text("gitContext", re.GitContext)
	re.NextAction = text("nextAction", re.NextAction)
	re.Goal = text("goal", re.Goal)
	re.Active = textList(ex, ids, "active", re.Active)
	re.Blocked = textList(ex, ids, "blocked", re.Blocked)
	re.OpenQuestions = textList(ex, ids, "openQuestions", re.OpenQuestions)
	re.Idea = scrubIdea(ex, ids, re.Idea)
	re.Memo = scrubMemo(ex, ids, re.Memo)
	re.Session = scrubSession(ex, re.Session)
	return re
}

func textList(ex *scrub.Example, ids *idRemapper, field string, values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = ex.String(field, ids.text(value))
	}
	return out
}

// scrubSource scrubs every provenance string of the source, including the
// external ids: a web page stores its full URL as the external id, so a token
// in its query must be seen (strict mode) and dropped. The proposal id and
// the source project id are structure.
func scrubSource(ex *scrub.Example, ids *idRemapper, source *domain.SourceRef) *domain.SourceRef {
	if source == nil {
		return nil
	}
	out := *source
	out.ConnectionID = ex.String("source.connectionId", out.ConnectionID)
	out.ItemKey = ex.String("source.itemKey", out.ItemKey)
	out.ExternalID = ex.String("source.externalId", ids.text(out.ExternalID))
	out.URL = ex.String("source.url", out.URL)
	out.Session = ex.String("source.session", out.Session)
	if out.ExternalIDs != nil {
		origins := make([]domain.ExternalOrigin, len(out.ExternalIDs))
		for i, origin := range out.ExternalIDs {
			origin.ID = ex.String("source.externalIds.id", ids.text(origin.ID))
			origins[i] = origin
		}
		out.ExternalIDs = origins
	}
	return &out
}

func scrubIdea(ex *scrub.Example, ids *idRemapper, idea *IdeaFields) *IdeaFields {
	if idea == nil {
		return nil
	}
	out := *idea
	out.CompletionNote = ex.String("idea.completionNote", ids.text(out.CompletionNote))
	if out.Source != nil {
		source := *out.Source
		source.ID = ids.ref(ex, "idea.source.id", source.ID)
		source.Harness = ex.String("idea.source.harness", source.Harness)
		out.Source = &source
	}
	return &out
}

func scrubMemo(ex *scrub.Example, ids *idRemapper, memo *MemoFields) *MemoFields {
	if memo == nil {
		return nil
	}
	out := *memo
	out.Harness = ex.String("memo.harness", out.Harness)
	out.Links.Idea = ids.remap(out.Links.Idea)
	out.Links.Record = ids.remap(out.Links.Record)
	return &out
}

func scrubSession(ex *scrub.Example, session *SessionFields) *SessionFields {
	if session == nil {
		return nil
	}
	out := *session
	out.Harness = ex.String("session.harness", out.Harness)
	out.NativeID = ex.String("session.nativeId", out.NativeID)
	out.Machine = ex.String("session.machine", out.Machine)
	out.MachineID = ex.String("session.machineId", out.MachineID)
	out.User = ex.String("session.user", out.User)
	out.Model = ex.String("session.model", out.Model)
	out.OutcomeNote = ex.String("session.outcomeNote", out.OutcomeNote)
	out.Git.Branch = ex.String("session.branch", out.Git.Branch)
	return &out
}

func scrubHistory(ex *scrub.Example, ids *idRemapper, history domain.TopicHistory) domain.TopicHistory {
	if history.History == nil {
		return history
	}
	entries := make([]domain.HistoryEntry, len(history.History))
	for i, entry := range history.History {
		entry.Body = ex.String("topicHistory.body", ids.text(entry.Body))
		entries[i] = entry
	}
	return domain.TopicHistory{History: entries}
}

func scrubRelations(ex *scrub.Example, ids *idRemapper, relations domain.RelationList) domain.RelationList {
	if relations == nil {
		return nil
	}
	out := make(domain.RelationList, len(relations))
	for i, relation := range relations {
		relation.Target = ids.remap(relation.Target)
		relation.Reason = ex.String("relations.reason", ids.text(relation.Reason))
		out[i] = relation
	}
	return out
}

// scrubProject returns a scrubbed copy of one project line: its name,
// aliases, checkout paths (home directories), repository URL, default branch
// and the path keys of its path provenance. The id stays: records reference
// it, and it is a name the owner chose.
func scrubProject(ex *scrub.Example, pe ProjectEntry) ProjectEntry {
	pe.Name = ex.String("name", pe.Name)
	pe.Aliases = ex.Strings("aliases", pe.Aliases)
	pe.Paths = ex.Strings("paths", pe.Paths)
	pe.RepoURL = ex.String("repoUrl", pe.RepoURL)
	pe.DefaultBranch = ex.String("defaultBranch", pe.DefaultBranch)
	pe.PathProvenance = scrubPathProvenance(ex, pe.PathProvenance)
	pe.Key = projectKey(pe.ID)
	return pe
}

// scrubPathProvenance scrubs the path keys. Two paths that differ only by the
// case of a user name scrub to the same key; the later one (in key order)
// gets a "#2", "#3" suffix so no entry is lost.
func scrubPathProvenance(ex *scrub.Example, provenance map[string]string) map[string]string {
	if provenance == nil {
		return nil
	}
	out := make(map[string]string, len(provenance))
	for _, path := range sortedKeys(provenance) {
		base := ex.String("pathProvenance", path)
		key := base
		for n := 2; ; n++ {
			if _, taken := out[key]; !taken {
				break
			}
			key = fmt.Sprintf("%s#%d", base, n)
		}
		out[key] = provenance[path]
	}
	return out
}

// sortedKeys orders map keys so placeholders are numbered deterministically.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
