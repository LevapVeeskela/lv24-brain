package mergedriver

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/levapveeskela/lv24-brain/internal/markdown"
)

// ideaConflictKind names a conflict record of the lv24-ideas driver.
const ideaConflictKind = "idea"

// ideaDocument is one side of an idea file: the frontmatter keys in file
// order with their YAML values, and the Markdown body.
type ideaDocument struct {
	keys   []string
	values map[string]*yaml.Node
	body   string
}

// ideaKeyGroups are frontmatter keys that are only valid together: the
// status with its completion and claim, and the two due forms with the
// reminder. A group both sides changed is taken whole from one side, so the
// merge can never combine one side's status with the other side's
// completion, or a due_at with a due_date.
var ideaKeyGroups = [][]string{
	{"status", "completed_at", "completion_note", "completion", "claim"},
	{"due_at", "due_date", "remind_before_minutes"},
}

// maxIdeaDeferredSeen caps deferred.seen, matching the engine.
const maxIdeaDeferredSeen = 99

// MergeIdeas merges two versions of one idea file (projects/*/ideas/*.md)
// key by key. A side that kept the base value takes the other side's value
// (a removal included); equal values stay. Keys both sides changed
// differently:
//
//   - updated_at keeps the later instant;
//   - tags keep both sides' additions minus either side's removals;
//   - deferred keeps the larger seen (at most 99) and the later
//     last_seen_at, the other fields from the side seen last;
//   - a key group (see ideaKeyGroups) is taken whole from one side: two
//     starts of the same idea keep the claim with the later at, anything else
//     the side whose updated_at is later (the byte order breaks a tie), with
//     a conflict record that names the kept side;
//   - every other key follows the same later-side rule with a record.
//
// The body is merged by lines (diff3); overlapping edits are an error. Keys
// this engine does not know are merged by the generic rule, so a newer
// engine's key is never dropped. The merged file is checked with
// Options.ValidateIdea; a result the reader would refuse, a side that is not
// an idea file, or a body conflict is an error: the CLI exits non-zero and
// git records an ordinary conflict.
func MergeIdeas(base, ours, theirs []byte, opts Options) (Result, error) {
	if opts.ValidateIdea == nil {
		return Result{}, fmt.Errorf("mergedriver: ideas: no idea validator configured")
	}
	if err := checkInputs(base, ours, theirs); err != nil {
		return Result{}, err
	}
	if shortcut, ok := unchangedSide(ours, theirs, base); ok {
		return Result{Merged: shortcut}, nil
	}
	oursDoc, err := parseIdeaDocument(ours)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: parse current idea: %w", err)
	}
	theirsDoc, err := parseIdeaDocument(theirs)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: parse incoming idea: %w", err)
	}
	baseDoc := ideaDocument{values: map[string]*yaml.Node{}}
	if len(bytes.TrimSpace(base)) > 0 {
		if parsed, err := parseIdeaDocument(base); err == nil {
			baseDoc = parsed
		}
	}
	oursLater := ideaSideLater(oursDoc, theirsDoc)
	kept := KeptIncoming
	if oursLater {
		kept = KeptCurrent
	}
	merged := ideaDocument{values: map[string]*yaml.Node{}}
	var conflicts []Conflict
	groupSource := map[int]ideaDocument{}
	for index, group := range ideaKeyGroups {
		source, conflict := mergeIdeaGroup(group, baseDoc, oursDoc, theirsDoc, oursLater)
		groupSource[index] = source
		if conflict {
			conflicts = append(conflicts, Conflict{
				Kind: ideaConflictKind, Field: strings.Join(group, "+"), Path: opts.Path, Kept: kept,
				Base: groupText(group, baseDoc), Ours: groupText(group, oursDoc), Theirs: groupText(group, theirsDoc),
			})
		}
	}
	for _, key := range ideaKeyOrder(oursDoc, theirsDoc) {
		var value *yaml.Node
		if index, grouped := ideaKeyGroup(key); grouped {
			value = groupSource[index].values[key]
		} else {
			var conflict bool
			value, conflict = mergeIdeaKey(key, baseDoc.values[key], oursDoc.values[key], theirsDoc.values[key], oursLater)
			if conflict {
				conflicts = append(conflicts, Conflict{
					Kind: ideaConflictKind, Field: key, Path: opts.Path, Kept: kept,
					Base: nodeText(baseDoc.values[key]), Ours: nodeText(oursDoc.values[key]), Theirs: nodeText(theirsDoc.values[key]),
				})
			}
		}
		if value != nil {
			merged.keys = append(merged.keys, key)
			merged.values[key] = value
		}
	}
	merged.body, err = MergeLines(baseDoc.body, oursDoc.body, theirsDoc.body)
	if err != nil {
		return Result{}, fmt.Errorf("mergedriver: idea body: %w", err)
	}
	raw, err := renderIdeaDocument(merged)
	if err != nil {
		return Result{}, err
	}
	if err := opts.ValidateIdea(raw, opts.Path); err != nil {
		return Result{}, fmt.Errorf("mergedriver: the merged idea would not read back, leaving the conflict to git: %w", err)
	}
	return Result{Merged: raw, Conflicts: conflicts}, nil
}

// ideaKeyGroup returns the group index of a coupled key.
func ideaKeyGroup(key string) (int, bool) {
	for index, group := range ideaKeyGroups {
		for _, member := range group {
			if member == key {
				return index, true
			}
		}
	}
	return 0, false
}

// groupText is the canonical text of a key group on one side.
func groupText(group []string, doc ideaDocument) string {
	var out strings.Builder
	for _, key := range group {
		if value, ok := doc.values[key]; ok {
			out.WriteString(key + ": ")
			out.WriteString(nodeText(value))
		}
	}
	return out.String()
}

// mergeIdeaGroup picks the side a key group comes from. Two starts of the
// same idea (both sides doing with a claim) keep the later claim without a
// conflict record.
func mergeIdeaGroup(group []string, base, ours, theirs ideaDocument, oursLater bool) (ideaDocument, bool) {
	baseText, oursText, theirsText := groupText(group, base), groupText(group, ours), groupText(group, theirs)
	switch {
	case oursText == theirsText, theirsText == baseText:
		return ours, false
	case oursText == baseText:
		return theirs, false
	}
	oursClaim, theirsClaim := ours.values["claim"], theirs.values["claim"]
	if group[0] == "status" && oursClaim != nil && theirsClaim != nil &&
		scalarValue(ours.values["status"]) == "doing" && scalarValue(theirs.values["status"]) == "doing" {
		oursAt, theirsAt := mappingInstant(oursClaim, "at"), mappingInstant(theirsClaim, "at")
		if oursAt.After(theirsAt) || (oursAt.Equal(theirsAt) && oursLater) {
			return ours, false
		}
		return theirs, false
	}
	if oursLater {
		return ours, true
	}
	return theirs, true
}

func parseIdeaDocument(data []byte) (ideaDocument, error) {
	var root yaml.Node
	body, err := markdown.Parse(data, &root)
	if err != nil {
		return ideaDocument{}, err
	}
	mapping := &root
	if mapping.Kind == yaml.DocumentNode && len(mapping.Content) == 1 {
		mapping = mapping.Content[0]
	}
	if mapping.Kind != yaml.MappingNode {
		return ideaDocument{}, fmt.Errorf("front matter is not a mapping")
	}
	doc := ideaDocument{values: map[string]*yaml.Node{}, body: body}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		key := mapping.Content[index].Value
		if _, seen := doc.values[key]; seen {
			return ideaDocument{}, fmt.Errorf("duplicate front matter key %q", key)
		}
		doc.keys = append(doc.keys, key)
		doc.values[key] = mapping.Content[index+1]
	}
	if kind := scalarValue(doc.values["kind"]); kind != "idea" {
		return ideaDocument{}, fmt.Errorf("expected kind idea, found %q", kind)
	}
	return doc, nil
}

// ideaKeyOrder is ours' key order followed by the keys only theirs has.
func ideaKeyOrder(ours, theirs ideaDocument) []string {
	order := append([]string(nil), ours.keys...)
	for _, key := range theirs.keys {
		if _, ok := ours.values[key]; !ok {
			order = append(order, key)
		}
	}
	return order
}

// mergeIdeaKey merges one key. A nil result removes the key.
func mergeIdeaKey(key string, base, ours, theirs *yaml.Node, oursLater bool) (*yaml.Node, bool) {
	baseText, oursText, theirsText := nodeText(base), nodeText(ours), nodeText(theirs)
	switch {
	case oursText == theirsText, theirsText == baseText:
		return ours, false
	case oursText == baseText:
		return theirs, false
	}
	later := theirs
	if oursLater {
		later = ours
	}
	switch key {
	case "updated_at":
		if nodeInstant(ours).After(nodeInstant(theirs)) {
			return ours, false
		}
		return theirs, false
	case "tags":
		if merged, ok := mergeTagNodes(base, ours, theirs); ok {
			return merged, false
		}
	case "deferred":
		if ours != nil && theirs != nil {
			return mergeDeferredNode(ours, theirs), false
		}
		return later, false
	}
	return later, true
}

// mergeTagNodes keeps the current tags without those the incoming side
// removed, then adds the incoming side's new tags. Tags compare
// case-insensitively, like the store. ok is false when a value is not a list.
func mergeTagNodes(base, ours, theirs *yaml.Node) (*yaml.Node, bool) {
	baseTags, okBase := sequenceValues(base)
	oursTags, okOurs := sequenceValues(ours)
	theirsTags, okTheirs := sequenceValues(theirs)
	if !okBase || !okOurs || !okTheirs {
		return nil, false
	}
	has := func(values []string, value string) bool {
		for _, candidate := range values {
			if strings.EqualFold(candidate, value) {
				return true
			}
		}
		return false
	}
	var out []string
	for _, tag := range oursTags {
		if has(baseTags, tag) && !has(theirsTags, tag) {
			continue
		}
		out = append(out, tag)
	}
	for _, tag := range theirsTags {
		if !has(baseTags, tag) && !has(out, tag) && !(has(baseTags, tag) && !has(oursTags, tag)) {
			out = append(out, tag)
		}
	}
	node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if ours != nil {
		node.Style = ours.Style
	}
	for _, tag := range out {
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: tag})
	}
	if len(out) == 0 {
		return nil, true
	}
	return node, true
}

// sequenceValues reads a list of scalars; an absent value is an empty list.
func sequenceValues(node *yaml.Node) ([]string, bool) {
	if node == nil {
		return nil, true
	}
	if node.Kind != yaml.SequenceNode {
		return nil, false
	}
	values := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode {
			return nil, false
		}
		values = append(values, item.Value)
	}
	return values, true
}

// mergeDeferredNode keeps the larger seen and the later last_seen_at; the
// other fields come from the side seen last.
func mergeDeferredNode(ours, theirs *yaml.Node) *yaml.Node {
	oursSeen, theirsSeen := mappingInstant(ours, "last_seen_at"), mappingInstant(theirs, "last_seen_at")
	winner, other := theirs, ours
	if oursSeen.After(theirsSeen) || (oursSeen.Equal(theirsSeen) && nodeText(ours) > nodeText(theirs)) {
		winner, other = ours, theirs
	}
	merged := cloneNode(winner)
	if seen := min(max(mappingInt(ours, "seen"), mappingInt(theirs, "seen")), maxIdeaDeferredSeen); seen > 0 {
		setMappingScalar(merged, "seen", strconv.Itoa(seen), "!!int")
	}
	if latest := mappingScalar(winner, "last_seen_at"); latest == "" {
		if fallback := mappingScalar(other, "last_seen_at"); fallback != "" {
			setMappingScalar(merged, "last_seen_at", fallback, "!!str")
		}
	}
	return merged
}

// ideaSideLater reports whether ours carries the later updated_at. A tie is
// broken by the byte order of the whole front matter, so the result does not
// depend on which side git called ours.
func ideaSideLater(ours, theirs ideaDocument) bool {
	oursAt, theirsAt := nodeInstant(ours.values["updated_at"]), nodeInstant(theirs.values["updated_at"])
	if !oursAt.Equal(theirsAt) {
		return oursAt.After(theirsAt)
	}
	return documentText(ours) > documentText(theirs)
}

func documentText(doc ideaDocument) string {
	var out strings.Builder
	for _, key := range doc.keys {
		out.WriteString(key)
		out.WriteString(nodeText(doc.values[key]))
	}
	out.WriteString(doc.body)
	return out.String()
}

func renderIdeaDocument(doc ideaDocument) ([]byte, error) {
	mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, key := range doc.keys {
		mapping.Content = append(mapping.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, doc.values[key])
	}
	raw, err := markdown.Render(mapping, doc.body)
	if err != nil {
		return nil, fmt.Errorf("mergedriver: render idea: %w", err)
	}
	return raw, nil
}

// nodeText is the canonical YAML of a value; an absent value is empty.
func nodeText(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return fmt.Sprintf("%#v", node.Value)
	}
	return string(raw)
}

func scalarValue(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(node.Value)
}

func nodeInstant(node *yaml.Node) time.Time {
	value := scalarValue(node)
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}

func mappingScalar(node *yaml.Node, key string) string {
	return scalarValue(mappingValue(node, key))
}

func mappingInstant(node *yaml.Node, key string) time.Time {
	return nodeInstant(mappingValue(node, key))
}

func mappingInt(node *yaml.Node, key string) int {
	value, err := strconv.Atoi(mappingScalar(node, key))
	if err != nil {
		return 0
	}
	return value
}

func setMappingScalar(node *yaml.Node, key, value, tag string) {
	if current := mappingValue(node, key); current != nil {
		*current = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
		return
	}
	node.Content = append(node.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value})
}

func cloneNode(node *yaml.Node) *yaml.Node {
	if node == nil {
		return nil
	}
	clone := *node
	clone.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		clone.Content[index] = cloneNode(child)
	}
	return &clone
}
