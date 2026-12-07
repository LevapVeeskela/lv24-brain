package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// retrieval-triplets (spec S6 §4): a query, the record that answers it and
// hard negatives - same-project records that look like the query but are not
// its answer.
//
// Queries come from two places: labelled real queries passed to
// NewRetrievalTriplets (the eval/realqueries.json shape, parsed by
// ParseRetrievalQueries), and context requests in session event logs that
// were followed by a read of a record. Negatives are lexical neighbours computed inside the recipe; it
// calls no index, no embedder and no network.

const (
	retrievalTripletsName    = "retrieval-triplets"
	retrievalTripletsVersion = 1

	// HardNegatives is how many negatives an example gets at most.
	HardNegatives = 3
	// lexicalMinTokenRunes drops shorter words from the lexical index.
	lexicalMinTokenRunes = 3
	// lexicalMaxPostings skips words that occur in more records of a project
	// than this: they say little and would make the search linear in the
	// corpus. It bounds the work of one example by
	// probe words x lexicalMaxPostings.
	lexicalMaxPostings = 512
	// eventReadWindow is how many events after a context request may hold
	// the record read that labels it.
	eventReadWindow = 8
	// chainMaxHops bounds the walk of a supersede or merge chain.
	chainMaxHops = 64
	// retrievalQueriesVersion is the realqueries.json schema version.
	retrievalQueriesVersion = 1
)

// Meta keys of retrieval-triplets. The triplets line has no meta field, so
// these stay in memory (and in a future meta-carrying format) only.
const (
	metaQuerySource = "query_source"
	querySourceReal = "real"
	querySourceLog  = "event"
)

// Skip reasons of retrieval-triplets.
const (
	SkipQueryProjectAbsent = "query_project_absent"
	SkipPositiveAbsent     = "positive_absent"
	SkipPositivePairOnly   = "positive_pair_only"
	SkipNoNegative         = "no_negative"
	SkipDuplicateQuery     = "duplicate_query"
	SkipEventsUnreadable   = "events_unreadable"
	SkipUnparsableCommand  = "unparsable_command"
	SkipUnknownFlag        = "unknown_flag"
)

// RetrievalQuery is one labelled query: the records in Expected answer it,
// the records in Forbidden must not (they become the first negatives).
type RetrievalQuery struct {
	Project   string
	Query     string
	Expected  []string
	Forbidden []string
}

// realQueriesFile is the eval/realqueries.json shape. Unknown keys (note,
// category, reference_hit, id) are ignored.
type realQueriesFile struct {
	Version int `json:"version"`
	Queries []struct {
		Project      string   `json:"project"`
		Query        string   `json:"query"`
		ExpectedID   string   `json:"expected_id"`
		ExpectedIDs  []string `json:"expected_ids"`
		ForbiddenIDs []string `json:"forbidden_ids"`
	} `json:"queries"`
}

// ParseRetrievalQueries reads a question set in the eval/realqueries.json
// shape. The caller reads the file; this function does no I/O.
func ParseRetrievalQueries(raw []byte) ([]RetrievalQuery, error) {
	var f realQueriesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("dataset: retrieval queries: %w", err)
	}
	if f.Version != retrievalQueriesVersion {
		return nil, fmt.Errorf("dataset: retrieval queries: version %d, want %d", f.Version, retrievalQueriesVersion)
	}
	out := make([]RetrievalQuery, 0, len(f.Queries))
	for i, q := range f.Queries {
		rq := RetrievalQuery{Project: strings.TrimSpace(q.Project), Query: strings.TrimSpace(q.Query),
			Expected: nonEmpty(append([]string{q.ExpectedID}, q.ExpectedIDs...)), Forbidden: nonEmpty(q.ForbiddenIDs)}
		if rq.Project == "" || rq.Query == "" || len(rq.Expected) == 0 {
			return nil, fmt.Errorf("dataset: retrieval queries: query %d needs a project, a query and an expected id", i+1)
		}
		out = append(out, rq)
	}
	return out, nil
}

// NewRetrievalTriplets returns the recipe with labelled real queries. The
// registered instance has none and reads only session event logs.
func NewRetrievalTriplets(queries []RetrievalQuery) dataset.Recipe {
	return retrievalTriplets{queries: append([]RetrievalQuery(nil), queries...)}
}

// RegistryWithRetrievalQueries returns the built-in registry with the
// retrieval recipe replaced by one that also reads queries.
func RegistryWithRetrievalQueries(queries []RetrievalQuery) *dataset.Registry {
	mu.Lock()
	defer mu.Unlock()
	recipes := make([]dataset.Recipe, 0, len(all))
	for _, r := range all {
		if r.Name() == retrievalTripletsName {
			r = NewRetrievalTriplets(queries)
		}
		recipes = append(recipes, r)
	}
	reg, err := dataset.NewRegistry(recipes...)
	if err != nil {
		panic(fmt.Sprintf("dataset recipes: %v", err))
	}
	return reg
}

type retrievalTriplets struct {
	queries []RetrievalQuery
}

func init() { register(retrievalTriplets{}) }

func (retrievalTriplets) Name() string               { return retrievalTripletsName }
func (retrievalTriplets) Version() int               { return retrievalTripletsVersion }
func (retrievalTriplets) Shape() domain.DatasetShape { return domain.DatasetShapeTriplet }

func (retrievalTriplets) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{
		Summary: "A search query, the record that answers it and up to three same-project records that look similar but do not.",
		Labels: []string{
			"query: a labelled real query, or the query of a `brain context`/`brain search` command in a session log",
			"positive: the title and body of an expected hit, or of the record read right after the command",
			"negatives: forbidden hits of the query first, then same-project lexical neighbours (word-set Jaccard against the query and the positive's title)",
		},
		Limits: []string{
			"Real queries are read only when the caller passes a question set; the default build reads session logs only.",
			"A session-log query is a `brain context` or `brain search` command at command position in a shell command line that did not fail; MCP tool calls record no query. " +
				"Lines with command substitution, heredocs, backslash-escaped quotes, cmd `^` escapes or PowerShell here-strings are skipped (unparsable_command); " +
				"an unknown flag followed by a value is skipped (unknown_flag).",
			"A record counts as read only through: a Read, read_file, view or open_file tool on its file; `brain get <id>`; `brain record show <id>`; " +
				"or cat, type, Get-Content, gc, less, more, head, tail, bat on its file - in the request's own command line after `&&`, `||`, `;` or `|`, " +
				"or in the next 8 tool events before the next prompt or request. Write and edit tools, other brain commands and free text never count.",
			"Negatives never include the positive, a record in its supersede or merge chain, a record linked to it by an accepted relation, a record with its topic key, " +
				"another expected hit, a superseded record, or a record with the same normalised text. A negative whose group falls in the other split is dropped by the build.",
			"The triplets format writes query, positive and negatives only: the query source, kind and project are not in the data files.",
			"Skipped and counted: query_project_absent, positive_absent, positive_pair_only, no_negative, duplicate_query, events_unreadable, unparsable_command, unknown_flag.",
			"Version 1.",
		},
	}
}

func (r retrievalTriplets) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	b := &tripletBuilder{snap: snap, emit: emit, corpus: newLexicalCorpus(snap), seen: map[string]bool{}}
	if err := b.realQueries(ctx, r.queries); err != nil {
		return err
	}
	return b.eventQueries(ctx)
}

type tripletBuilder struct {
	snap   *dataset.Snapshot
	emit   dataset.Emit
	corpus *lexicalCorpus
	seen   map[string]bool
}

// sortedQueries orders queries by their whole content, so the output does
// not depend on the order of the question file.
func sortedQueries(queries []RetrievalQuery) []RetrievalQuery {
	key := func(q RetrievalQuery) string {
		return q.Project + "\x00" + q.Query + "\x00" + strings.Join(q.Expected, "\x01") + "\x00" + strings.Join(q.Forbidden, "\x01")
	}
	out := append([]RetrievalQuery(nil), queries...)
	sort.SliceStable(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

func (b *tripletBuilder) realQueries(ctx context.Context, queries []RetrievalQuery) error {
	for _, q := range sortedQueries(queries) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !b.corpus.hasProject(q.Project) {
			b.snap.Skip(SkipQueryProjectAbsent)
			continue
		}
		for _, id := range q.Expected {
			pos, ok := b.corpus.lookup(q.Project, id)
			if !ok {
				b.snap.Skip(SkipPositiveAbsent)
				continue
			}
			if err := b.example(q.Project, q.Query, pos, q.Expected, q.Forbidden, querySourceReal, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *tripletBuilder) eventQueries(ctx context.Context) error {
	for _, sess := range b.snap.Sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		events, err := b.snap.SessionEvents(ctx, sess, 0)
		switch {
		case errors.Is(err, domain.ErrUnsupported):
			return nil
		case errors.Is(err, domain.ErrNotFound) || errors.Is(err, dataset.ErrNotInSnapshot):
			b.snap.Skip(SkipEventsUnreadable)
			continue
		case err != nil:
			return fmt.Errorf("retrieval-triplets: session events: %w", err)
		}
		session := dataset.RefSession(sess)
		known := func(id string) bool { _, ok := b.corpus.lookup(sess.ProjectID, id); return ok }
		requests, skips := contextRequests(events, known)
		for _, reason := range skips {
			b.snap.Skip(reason)
		}
		for _, req := range requests {
			for _, id := range req.reads {
				pos, _ := b.corpus.lookup(sess.ProjectID, id)
				if err := b.example(sess.ProjectID, req.query, pos, req.reads, nil, querySourceLog, &session); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// example emits one triplet for a positive, or skips it.
func (b *tripletBuilder) example(project, query string, pos *lexicalDoc, hits, forbidden []string,
	source string, session *domain.DatasetSourceRef) error {
	if pos.pairOnly {
		b.snap.Skip(SkipPositivePairOnly)
		return nil
	}
	normalized := strings.Join(strings.Fields(strings.ToLower(query)), " ")
	sources := []domain.DatasetSourceRef{pos.ref}
	if session != nil {
		sources = append(sources, *session)
	}
	key := source + "\x00" + normalized + "\x00" + pos.ref.Key()
	if session != nil {
		key += "\x00" + session.Key()
	}
	if b.seen[key] {
		b.snap.Skip(SkipDuplicateQuery)
		return nil
	}
	b.seen[key] = true
	negatives := b.corpus.negatives(pos, query, hits, forbidden)
	if len(negatives) == 0 {
		b.snap.Skip(SkipNoNegative)
		return nil
	}
	texts := make([]string, len(negatives))
	for i, n := range negatives {
		ref := n.ref
		ref.Role = domain.DatasetSourceNegative
		sources = append(sources, ref)
		texts[i] = n.text
	}
	return b.emit(domain.DatasetExample{
		Sources: sources,
		// The core keys the variant with the seed before hashing it into the
		// example id, so the query text cannot be confirmed from the id.
		Variant:   source + ":" + normalized,
		GroupKeys: []string{"query:" + project + "\x00" + normalized},
		Query:     strings.TrimSpace(query),
		Positive:  pos.text,
		Negatives: texts,
		Meta:      map[string]string{metaQuerySource: source, metaKind: pos.ref.Kind, metaProject: project},
	})
}

// ------------------------------------------------------------ session logs

// contextRequest is a context or search command and the records read after
// it, in order.
type contextRequest struct {
	query string
	reads []string
}

// readTools are the tool names (compared without case) whose target is a
// file the tool only reads.
var readTools = map[string]bool{"read": true, "read_file": true, "view": true, "open_file": true}

// contextRequests finds `brain context|search <query>` commands in tool
// events that did not fail and the records read after them: in the rest of
// the same command line, then in the tool events that follow, within
// eventReadWindow events and before the next prompt or request. It also
// returns the skip reasons of brain commands it could not parse.
func contextRequests(events []domain.SessionEvent, known func(id string) bool) ([]contextRequest, []string) {
	var out []contextRequest
	var skips []string
	for i, ev := range events {
		if ev.Kind != domain.SessionEventTool || ev.Failed() || readTools[strings.ToLower(ev.Tool)] {
			continue
		}
		line := parseCommandLine(ev.Target)
		if line.skip != "" {
			skips = append(skips, line.skip)
			continue
		}
		if line.query == "" {
			continue
		}
		req := contextRequest{query: line.query}
		addReads := func(ids []string) {
			for _, id := range ids {
				if known(id) && !containsString(req.reads, id) {
					req.reads = append(req.reads, id)
				}
			}
		}
		addReads(line.reads)
		for j := i + 1; j < len(events) && j <= i+eventReadWindow; j++ {
			next := events[j]
			if next.Kind == domain.SessionEventPrompt {
				break
			}
			if next.Kind != domain.SessionEventTool || next.Failed() {
				continue
			}
			if readTools[strings.ToLower(next.Tool)] {
				addReads([]string{idFromPath(next.Target)})
				continue
			}
			nextLine := parseCommandLine(next.Target)
			if nextLine.query != "" || nextLine.skip != "" {
				break
			}
			addReads(nextLine.reads)
		}
		if len(req.reads) > 0 {
			out = append(out, req)
		}
	}
	return out, skips
}

// commandLine is what a shell command line says to this recipe: the query
// of its first brain context or search command, the record ids read after
// it, or the reason a brain command in it could not be parsed.
type commandLine struct {
	query string
	reads []string
	skip  string
}

// flagSpec lists the flags of one brain command: true takes a value.
type flagSpec map[string]bool

// Flags of the brain commands this recipe reads, as cmd/brain defines them
// today (completion table and flag sets). A flag missing here followed by a
// value makes the line unknown_flag rather than a guess.
var (
	contextFlags = flagSpec{"project": true, "budget": true, "kind": true, "since": true, "subtype": true, "scope": true,
		"topic": true, "as-of": true, "config": true,
		"explain": false, "raw": false, "include-unreviewed": false, "include-superseded": false, "all-time": false, "json": false,
		"h": false, "help": false}
	searchFlags = flagSpec{"project": true, "limit": true, "kind": true, "since": true, "as-of": true, "match-mode": true,
		"min-score": true, "page-size": true, "cursor": true, "subtype": true, "scope": true, "topic": true, "config": true,
		"dumps": false, "include-stubs": false, "include-superseded": false, "all-time": false, "relaxed": false, "explain": false,
		"hybrid": false, "lexical": false, "full": false, "json": false, "h": false, "help": false}
	getFlags        = flagSpec{"project": true, "max-tokens": true, "config": true, "json": false}
	recordShowFlags = flagSpec{"project": true, "as-of": true, "config": true, "history": false, "json": false}
	// leadingFlags are accepted before the subcommand.
	leadingFlags = flagSpec{"project": true, "config": true, "json": false}
)

// fileReaders are shell commands (compared without case) that only print a
// file.
var fileReaders = map[string]bool{"cat": true, "type": true, "get-content": true, "gc": true, "less": true, "more": true,
	"head": true, "tail": true, "bat": true}

// parseCommandLine reads a tool target as a shell command line.
func parseCommandLine(target string) commandLine {
	segments, ok := shellSegments(target)
	if !ok {
		if mentionsBrainQuery(target) {
			return commandLine{skip: SkipUnparsableCommand}
		}
		return commandLine{}
	}
	var out commandLine
	for _, args := range segments {
		if len(args) == 0 {
			continue
		}
		if out.query == "" {
			query, skip := brainQuery(args)
			if skip != "" {
				return commandLine{skip: skip}
			}
			if query != "" {
				out.query = query
				continue
			}
		}
		out.reads = append(out.reads, readIDs(args)...)
	}
	return out
}

func mentionsBrainQuery(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "brain") && (strings.Contains(lower, "context") || strings.Contains(lower, "search"))
}

// brainArgs returns the arguments after `brain` when args is a brain
// command (env assignments before it are allowed), else nil.
func brainArgs(args []string) []string {
	for len(args) > 0 && isEnvAssignment(args[0]) {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil
	}
	name := strings.ToLower(args[0])
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if name != "brain" && name != "brain.exe" {
		return nil
	}
	return args[1:]
}

func isEnvAssignment(word string) bool {
	eq := strings.IndexByte(word, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range word[:eq] {
		if !(r == '_' || unicode.IsLetter(r) || (i > 0 && unicode.IsDigit(r))) {
			return false
		}
	}
	return true
}

// brainQuery returns the query of a `brain [flags] context|search ...`
// command, or a skip reason.
func brainQuery(args []string) (string, string) {
	rest := brainArgs(args)
	if rest == nil {
		return "", ""
	}
	sub, rest, skip := subcommand(rest)
	if skip != "" || (sub != "context" && sub != "search") {
		return "", skip
	}
	spec := contextFlags
	if sub == "search" {
		spec = searchFlags
	}
	words, skip := positionals(rest, spec)
	if skip != "" {
		return "", skip
	}
	return strings.TrimSpace(strings.Join(words, " ")), ""
}

// readIDs returns the record ids a command reads: `brain get <id>`,
// `brain record show <id>` or a file reader on a record file.
func readIDs(args []string) []string {
	if rest := brainArgs(args); rest != nil {
		sub, rest, skip := subcommand(rest)
		var words []string
		switch {
		case skip != "":
			return nil
		case sub == "get":
			words, skip = positionals(rest, getFlags)
		case sub == "record" && len(rest) > 0 && rest[0] == "show":
			words, skip = positionals(rest[1:], recordShowFlags)
		default:
			return nil
		}
		if skip != "" || len(words) == 0 {
			return nil
		}
		return []string{words[0]}
	}
	if !fileReaders[strings.ToLower(args[0])] {
		return nil
	}
	var ids []string
	for _, a := range args[1:] {
		if !strings.HasPrefix(a, "-") {
			ids = append(ids, idFromPath(a))
		}
	}
	return ids
}

// subcommand skips the leading flags and returns the subcommand and the
// arguments after it.
func subcommand(args []string) (string, []string, string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !isFlag(a) {
			return a, args[i+1:], ""
		}
		takesValue, known := flagInfo(a, leadingFlags)
		switch {
		case !known:
			return "", nil, SkipUnknownFlag
		case takesValue:
			i++
		}
	}
	return "", nil, ""
}

// positionals returns the non-flag arguments under a flag spec. An unknown
// flag followed by a non-flag argument is a skip: the parser cannot tell
// whether that argument is its value.
func positionals(args []string, spec flagSpec) ([]string, string) {
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(words, args[i+1:]...), ""
		}
		if !isFlag(a) {
			words = append(words, a)
			continue
		}
		takesValue, known := flagInfo(a, spec)
		switch {
		case !known && i+1 < len(args) && !isFlag(args[i+1]):
			return nil, SkipUnknownFlag
		case takesValue && i+1 >= len(args):
			return nil, SkipUnparsableCommand
		case takesValue:
			i++
		}
	}
	return words, ""
}

func isFlag(a string) bool { return len(a) > 1 && a[0] == '-' }

// flagInfo reports whether a flag argument still needs a value and whether
// the spec knows it. "--name=value" needs none.
func flagInfo(a string, spec flagSpec) (takesValue, known bool) {
	name := strings.TrimLeft(a, "-")
	inline := strings.Contains(name, "=")
	if inline {
		name = name[:strings.IndexByte(name, '=')]
	}
	value, known := spec[name]
	return value && !inline, known
}

// idFromPath returns the record id a file path names: its base name without
// a .md, .json, .yaml or .yml extension.
func idFromPath(p string) string {
	base := p
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	for _, ext := range []string{".md", ".json", ".yaml", ".yml"} {
		if strings.HasSuffix(strings.ToLower(base), ext) {
			return base[:len(base)-len(ext)]
		}
	}
	return base
}

// shellSegments splits a command line into commands at `&&`, `||`, `;`,
// `|` and `&`, each a list of words without quotes. A redirection ends the
// words of its command. ok is false for what this parser cannot read
// safely: command substitution, backticks, heredocs, backslash-escaped
// quotes, cmd `^` escapes, PowerShell here-strings and unbalanced quotes.
func shellSegments(line string) ([][]string, bool) {
	var segments [][]string
	var words []string
	var cur strings.Builder
	inWord, redirected := false, false
	var quote rune
	runes := []rune(line)
	flush := func() {
		if inWord && !redirected {
			words = append(words, cur.String())
		}
		cur.Reset()
		inWord = false
	}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		next := rune(0)
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		switch {
		case quote == '\'' && r == '\'', quote == '"' && r == '"':
			quote = 0
		case quote == '"' && (r == '`' || (r == '$' && next == '(') || (r == '\\' && next == '"')):
			return nil, false
		case quote != 0:
			cur.WriteRune(r)
		case r == '`' || r == '^' || (r == '$' && next == '('):
			return nil, false
		case r == '@' && !inWord && (next == '\'' || next == '"'):
			return nil, false
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case unicode.IsSpace(r):
			flush()
		case strings.ContainsRune("|;&<>", r):
			op := string(r)
			for i+1 < len(runes) && strings.ContainsRune("|;&<>", runes[i+1]) {
				i++
				op += string(runes[i])
			}
			if strings.Contains(op, "<<") {
				return nil, false
			}
			if strings.ContainsAny(op, "<>") {
				if isDigits(cur.String()) {
					cur.Reset()
					inWord = false
				}
				flush()
				redirected = true
				continue
			}
			flush()
			segments = append(segments, words)
			words, redirected = nil, false
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	flush()
	return append(segments, words), true
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func containsString(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------ lexical corpus

// lexicalDoc is one record a triplet may use.
type lexicalDoc struct {
	ref      domain.DatasetSourceRef
	text     string
	norm     string
	headline string
	topic    string
	tokens   []string
	pairOnly bool
}

// lexicalCorpus is an inverted index over the words of the records of each
// project. Building it is linear in the words of the snapshot. Records are
// keyed by their full source ref (kind included); ids are resolved per
// project in the kind order decision, note, attempt, handoff, takeaway.
type lexicalCorpus struct {
	docs     []*lexicalDoc
	byRef    map[string]int
	byID     map[string][]int
	postings map[string][]int
	// chains and related map project + id to linked ids: supersede and
	// merge links (walked transitively), accepted relations (one hop).
	chains   map[string][]string
	related  map[string][]string
	projects map[string]bool
	// scored counts the postings visited by negatives, the work bound the
	// tests check.
	scored int
}

func newLexicalCorpus(snap *dataset.Snapshot) *lexicalCorpus {
	c := &lexicalCorpus{byRef: map[string]int{}, byID: map[string][]int{}, postings: map[string][]int{},
		chains: map[string][]string{}, related: map[string][]string{}, projects: map[string]bool{}}
	for _, p := range snap.Projects {
		c.projects[p.ID] = true
	}
	for _, d := range snap.Decisions {
		c.add(snap, dataset.RefDecision(d), []string{d.Title, d.Context}, d.TopicKey, chainLinks(d.Validity, d.MergeInfo, d.Relations), d.Relations)
	}
	for _, n := range snap.Notes {
		c.add(snap, dataset.RefNote(n), []string{n.Title, n.Body}, n.TopicKey, chainLinks(n.Validity, n.MergeInfo, n.Relations), n.Relations)
	}
	for _, a := range snap.Attempts {
		c.add(snap, dataset.RefAttempt(a), []string{a.Title, a.Hypothesis, a.Result, a.Reason}, a.TopicKey,
			chainLinks(a.Validity, a.MergeInfo, a.Relations), a.Relations)
	}
	for _, h := range snap.Handoffs {
		c.add(snap, dataset.RefHandoff(h), []string{h.Summary, h.NextAction}, h.TopicKey, chainLinks(h.Validity, h.MergeInfo, h.Relations), h.Relations)
	}
	for _, t := range snap.Takeaways {
		c.add(snap, dataset.RefTakeaway(t), []string{t.Trigger, t.Recommendation}, "", nil, nil)
	}
	return c
}

func chainLinks(v domain.Validity, m domain.MergeInfo, rels domain.RelationList) []string {
	links := append([]string{v.SupersededBy, v.Supersedes, m.MergedInto}, m.MergedFrom...)
	for _, rel := range rels.Accepted() {
		if rel.Relation == domain.RelationSupersedes {
			links = append(links, rel.Target)
		}
	}
	return nonEmpty(links)
}

func (c *lexicalCorpus) add(snap *dataset.Snapshot, ref domain.DatasetSourceRef, fields []string, topic string,
	links []string, rels domain.RelationList) {
	parts := nonEmpty(fields)
	if len(parts) == 0 {
		return
	}
	text := normalizeNewlines(strings.Join(parts, "\n\n"))
	doc := &lexicalDoc{ref: ref, text: text, norm: normalizeText(text), headline: parts[0], topic: normalizeTopic(topic),
		tokens: tokenSet(strings.Join(parts, " ")), pairOnly: snap.PairOnly(ref)}
	idx := len(c.docs)
	c.docs = append(c.docs, doc)
	c.byRef[ref.Key()] = idx
	key := ref.ProjectID + "\x00" + ref.ID
	c.byID[key] = append(c.byID[key], idx)
	for _, link := range links {
		c.chains[key] = append(c.chains[key], link)
		c.chains[ref.ProjectID+"\x00"+link] = append(c.chains[ref.ProjectID+"\x00"+link], ref.ID)
	}
	for _, rel := range rels.Accepted() {
		c.related[key] = append(c.related[key], rel.Target)
		c.related[ref.ProjectID+"\x00"+rel.Target] = append(c.related[ref.ProjectID+"\x00"+rel.Target], ref.ID)
	}
	if doc.pairOnly {
		return
	}
	for _, tok := range doc.tokens {
		c.postings[ref.ProjectID+"\x00"+tok] = append(c.postings[ref.ProjectID+"\x00"+tok], idx)
	}
}

func (c *lexicalCorpus) hasProject(project string) bool { return c.projects[project] }

// lookup resolves a bare id of a project to its first record in kind order.
func (c *lexicalCorpus) lookup(project, id string) (*lexicalDoc, bool) {
	idxs := c.byID[project+"\x00"+strings.TrimSpace(id)]
	if len(idxs) == 0 {
		return nil, false
	}
	return c.docs[idxs[0]], true
}

// excludeID adds every record of a project with the id to the exclusions.
func (c *lexicalCorpus) excludeID(excluded map[string]bool, project, id string) {
	for _, idx := range c.byID[project+"\x00"+strings.TrimSpace(id)] {
		excluded[c.docs[idx].ref.Key()] = true
	}
}

// chain returns the ids linked to id by supersede or merge, transitively,
// within chainMaxHops.
func (c *lexicalCorpus) chain(project, id string) []string {
	seen := map[string]bool{id: true}
	out := []string{id}
	frontier := []string{id}
	for hop := 0; hop < chainMaxHops && len(frontier) > 0; hop++ {
		var next []string
		for _, cur := range frontier {
			for _, link := range c.chains[project+"\x00"+cur] {
				if !seen[link] {
					seen[link] = true
					next = append(next, link)
					out = append(out, link)
				}
			}
		}
		frontier = next
	}
	return out
}

// negatives picks up to HardNegatives records for a positive: the forbidden
// hits first, then the lexical neighbours of the query and the positive's
// headline, best Jaccard first (ties by kind, then id).
func (c *lexicalCorpus) negatives(pos *lexicalDoc, query string, hits, forbidden []string) []*lexicalDoc {
	project := pos.ref.ProjectID
	excluded := map[string]bool{pos.ref.Key(): true}
	for _, id := range c.chain(project, pos.ref.ID) {
		c.excludeID(excluded, project, id)
	}
	for _, id := range c.related[project+"\x00"+pos.ref.ID] {
		c.excludeID(excluded, project, id)
	}
	for _, id := range hits {
		c.excludeID(excluded, project, id)
	}
	usable := func(d *lexicalDoc) bool {
		return !d.pairOnly && !excluded[d.ref.Key()] && d.norm != pos.norm && (pos.topic == "" || d.topic != pos.topic)
	}
	var out []*lexicalDoc
	for _, id := range forbidden {
		if d, ok := c.lookup(project, id); ok && usable(d) && len(out) < HardNegatives {
			excluded[d.ref.Key()] = true
			out = append(out, d)
		}
	}
	if len(out) == HardNegatives {
		return out
	}
	probe := tokenSet(query + " " + pos.headline)
	shared := map[int]int{}
	for _, tok := range probe {
		list := c.postings[project+"\x00"+tok]
		if len(list) > lexicalMaxPostings {
			continue
		}
		c.scored += len(list)
		for _, idx := range list {
			shared[idx]++
		}
	}
	type scored struct {
		doc   *lexicalDoc
		score float64
	}
	candidates := make([]scored, 0, len(shared))
	for idx, n := range shared {
		d := c.docs[idx]
		if !usable(d) {
			continue
		}
		candidates = append(candidates, scored{doc: d, score: float64(n) / float64(len(probe)+len(d.tokens)-n)})
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.doc.ref.Kind != b.doc.ref.Kind {
			return a.doc.ref.Kind < b.doc.ref.Kind
		}
		return a.doc.ref.ID < b.doc.ref.ID
	})
	for _, cand := range candidates {
		if len(out) == HardNegatives {
			break
		}
		out = append(out, cand.doc)
	}
	return out
}

// normalizeText lowercases a text and collapses its blanks, for the
// same-text exclusion of negatives.
func normalizeText(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// stopwordList holds frequent English and Russian words of three or more
// letters (shorter words are dropped anyway), sorted.
var stopwordList = []string{
	"all", "and", "are", "but", "can", "does", "for", "from", "has", "have", "how", "into", "its", "not", "one", "our",
	"should", "that", "the", "this", "use", "was", "were", "what", "when", "which", "why", "will", "with", "you",
	"без", "был", "была", "были", "все", "где", "его", "если", "ещё", "или", "как", "когда", "над", "она", "они",
	"под", "при", "про", "так", "также", "уже", "чем", "что", "чтобы", "это",
}

var stopwords = func() map[string]bool {
	m := make(map[string]bool, len(stopwordList))
	for _, w := range stopwordList {
		m[w] = true
	}
	return m
}()

// tokenSet returns the sorted unique lowercase words of s with at least
// lexicalMinTokenRunes runes, without stopwords.
func tokenSet(s string) []string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	seen := map[string]bool{}
	var out []string
	for _, w := range words {
		if utf8.RuneCountInString(w) < lexicalMinTokenRunes || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	sort.Strings(out)
	return out
}
