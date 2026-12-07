package recipes

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// retrievalCorpus is a small project about release signing with lexical
// neighbours, a supersede chain and a superseded record.
func retrievalCorpus() *fakeSource {
	src := newSource("alpha")
	oldKeys := supersededDecision("alpha", "dec-keys-old", "Sign releases with a GPG key", "Release signing keys lived on one laptop.", "dec-keys")
	src.decisions = []domain.Decision{
		acceptedDecision("alpha", "dec-keys", "Sign releases with cosign keyless", "Release signing keys must not live on laptops; verification keys are published."),
		oldKeys,
		acceptedDecision("alpha", "dec-notes", "Write release notes by hand", "Release notes need a human voice; signing is separate."),
		acceptedDecision("alpha", "dec-ci", "Run release builds in CI", "Release builds need clean runners and signing access."),
		acceptedDecision("alpha", "dec-cache", "Cache the search index", "Search latency matters more than memory."),
	}
	src.notes = []domain.Note{
		note("alpha", "note-verify", "How to verify a release signature", "Download the bundle and check the signing keys of the release."),
		note("alpha", "note-other", "Lunch order", "Unrelated text about food and drinks."),
	}
	return src
}

func TestParseRetrievalQueries(t *testing.T) {
	// Arrange
	raw := []byte(`{"version":1,"source":"synthetic","queries":[
		{"project":"alpha","query":" Where do the signing keys live? ","expected_id":"dec-keys","expected_ids":["note-verify","dec-keys"],
		 "forbidden_ids":["dec-notes"],"note":"ignored","category":"policy","reference_hit":true}]}`)

	// Act
	queries, err := ParseRetrievalQueries(raw)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []RetrievalQuery{{Project: "alpha", Query: "Where do the signing keys live?", Expected: []string{"dec-keys", "note-verify", "dec-keys"}, Forbidden: []string{"dec-notes"}}}
	if fmt.Sprint(queries) != fmt.Sprint(want) {
		t.Errorf("queries = %+v, want %+v", queries, want)
	}
	for _, bad := range []string{`{"version":2,"queries":[]}`, `{"version":1,"queries":[{"project":"alpha","query":"q"}]}`, `not json`} {
		if _, err := ParseRetrievalQueries([]byte(bad)); err == nil {
			t.Errorf("ParseRetrievalQueries(%s) accepted", bad)
		}
	}
}

func TestRetrievalTripletsRealQueryHappyPath(t *testing.T) {
	// Arrange
	recipe := NewRetrievalTriplets([]RetrievalQuery{{Project: "alpha", Query: "Where do the release signing keys live?",
		Expected: []string{"dec-keys"}, Forbidden: []string{"dec-notes"}}})

	// Act
	examples, skips := collect(t, recipe, retrievalCorpus(), nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	ex := examples[0]
	if ex.Query != "Where do the release signing keys live?" ||
		ex.Positive != "Sign releases with cosign keyless\n\nRelease signing keys must not live on laptops; verification keys are published." {
		t.Errorf("query/positive = %q / %q", ex.Query, ex.Positive)
	}
	var negIDs []string
	for _, src := range ex.Sources[1:] {
		if src.Role != domain.DatasetSourceNegative {
			t.Errorf("source %s role %q, want negative", src.ID, src.Role)
		}
		negIDs = append(negIDs, src.ID)
	}
	// Forbidden first, then the best lexical neighbours; never the old key
	// decision (supersede chain) nor the unrelated note.
	if want := []string{"dec-notes", "note-verify", "dec-ci"}; !slices.Equal(negIDs, want) {
		t.Errorf("negatives = %v, want %v", negIDs, want)
	}
	if len(ex.Negatives) != len(negIDs) || !strings.HasPrefix(ex.Negatives[0], "Write release notes by hand") {
		t.Errorf("negative texts = %q", ex.Negatives)
	}
	if ex.Sources[0].ID != "dec-keys" || ex.Sources[0].Role != domain.DatasetSourcePrimary {
		t.Errorf("positive source = %+v", ex.Sources[0])
	}
	if ex.Meta[metaQuerySource] != querySourceReal || ex.Meta[metaKind] != domain.DatasetKindDecision || ex.Meta[metaProject] != "alpha" {
		t.Errorf("meta = %v", ex.Meta)
	}
	assertSkips(t, skips, map[string]int{})
}

func TestRetrievalTripletsNegativesExcludeHitsAndChains(t *testing.T) {
	// Arrange: both release-signing records are hits of the query.
	recipe := NewRetrievalTriplets([]RetrievalQuery{{Project: "alpha", Query: "release signing keys verification",
		Expected: []string{"dec-keys", "note-verify"}}})

	// Act
	examples, _ := collect(t, recipe, retrievalCorpus(), nil)

	// Assert
	if len(examples) != 2 {
		t.Fatalf("examples = %d, want 2", len(examples))
	}
	for _, ex := range examples {
		for _, src := range ex.Sources[1:] {
			if src.ID == "dec-keys" || src.ID == "note-verify" || src.ID == "dec-keys-old" || src.ID == ex.Sources[0].ID {
				t.Errorf("positive %s has forbidden negative %s", ex.Sources[0].ID, src.ID)
			}
		}
	}
}

func TestRetrievalTripletsSkipRules(t *testing.T) {
	// Arrange
	src := retrievalCorpus()
	src.notes = append(src.notes, note("alpha", "note-lonely", "Zebra", "Quixotic"))
	recipe := NewRetrievalTriplets([]RetrievalQuery{
		{Project: "missing", Query: "anything at all", Expected: []string{"dec-keys"}},
		{Project: "alpha", Query: "release signing keys", Expected: []string{"dec-gone", "dec-keys-old"}},
		{Project: "alpha", Query: "zebra quixotic", Expected: []string{"note-lonely"}},
		{Project: "alpha", Query: "release signing keys", Expected: []string{"dec-keys", "dec-keys"}},
	})

	// Act
	examples, skips := collect(t, recipe, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1", len(examples))
	}
	assertSkips(t, skips, map[string]int{SkipQueryProjectAbsent: 1, SkipPositiveAbsent: 1, SkipPositivePairOnly: 1,
		SkipNoNegative: 1, SkipDuplicateQuery: 1})
}

func TestRetrievalTripletsFromSessionEvents(t *testing.T) {
	// Arrange
	src := retrievalCorpus()
	src.sessions = []domain.Session{{ID: "sess-1", ProjectID: "alpha", NativeID: "native-1", Harness: "test", StartedAt: baseTime, UpdatedAt: baseTime}}
	ok := true
	events := fakeEvents{"sess-1": {
		{Kind: domain.SessionEventPrompt, At: baseTime, Text: "where are the keys"},
		{Kind: domain.SessionEventTool, At: baseTime, Tool: "Bash", Target: `brain context --project alpha "release signing keys" --budget 2000`, OK: &ok},
		{Kind: domain.SessionEventTool, At: baseTime, Tool: "Read", Target: "projects/alpha/decisions/dec-keys.md", OK: &ok},
		{Kind: domain.SessionEventPrompt, At: baseTime, Text: "next"},
		{Kind: domain.SessionEventTool, At: baseTime, Tool: "Read", Target: "projects/alpha/notes/note-verify.md", OK: &ok},
	}}

	// Act
	examples, skips := collect(t, retrievalTriplets{}, src, events)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d, want 1: %+v", len(examples), examples)
	}
	ex := examples[0]
	if ex.Query != "release signing keys" || ex.Sources[0].ID != "dec-keys" || ex.Meta[metaQuerySource] != querySourceLog {
		t.Errorf("example = %+v", ex)
	}
	if ex.Sources[1].Kind != domain.DatasetKindSession || ex.Sources[1].Role != domain.DatasetSourcePrimary {
		t.Errorf("second source = %+v, want the session", ex.Sources[1])
	}
	assertSkips(t, skips, map[string]int{})
}

func TestRetrievalTripletsWithoutEventReaderReadsNoLogs(t *testing.T) {
	src := retrievalCorpus()
	src.sessions = []domain.Session{{ID: "sess-1", ProjectID: "alpha", Harness: "test", StartedAt: baseTime, UpdatedAt: baseTime}}
	examples, skips := collect(t, retrievalTriplets{}, src, nil)
	if len(examples) != 0 {
		t.Errorf("examples = %d, want 0", len(examples))
	}
	assertSkips(t, skips, map[string]int{})
}

func TestParseCommandLine(t *testing.T) {
	cases := []struct {
		line, query string
		reads       []string
		skip        string
	}{
		{line: `brain context "release keys"`, query: "release keys"},
		{line: `/usr/local/bin/brain search --project alpha --json 'sync loop'`, query: "sync loop"},
		{line: `C:\tools\brain.exe search --limit=5 merge drivers | head`, query: "merge drivers"},
		{line: `brain search foo --page-size 20`, query: "foo"},
		{line: `brain search --match-mode any foo`, query: "foo"},
		{line: `brain search foo > out.txt`, query: "foo"},
		{line: `brain search foo 2>&1`, query: "foo"},
		{line: `brain search foo;echo hi`, query: "foo"},
		{line: `brain search foo|head`, query: "foo"},
		{line: `brain --project p search foo`, query: "foo"},
		{line: `X=1 brain context foo`, query: "foo"},
		{line: `& brain search foo`, query: "foo"},
		{line: `brain search "a|b" c`, query: "a|b c"},
		{line: `brain search foo <<EOF`, skip: SkipUnparsableCommand},
		{line: `brain search $(cat q.txt)`, skip: SkipUnparsableCommand},
		{line: "brain search `cat q.txt`", skip: SkipUnparsableCommand},
		{line: `brain search "foo \"bar\""`, skip: SkipUnparsableCommand},
		{line: `brain search foo^ bar`, skip: SkipUnparsableCommand},
		{line: `brain search @"` + "\nfoo\n" + `"@`, skip: SkipUnparsableCommand},
		{line: `brain search "unclosed`, skip: SkipUnparsableCommand},
		{line: `brain search --frobnicate 3 foo`, skip: SkipUnknownFlag},
		{line: `brain --frobnicate search foo`, skip: SkipUnknownFlag},
		{line: `brain search --project`, skip: SkipUnparsableCommand},
		{line: `brain search --frobnicate`, query: ""},
		{line: `grep brain context internal/app/x.go`},
		{line: `echo brain search secret-thing`},
		{line: `brain note "not a query"`},
		{line: `cat a | grep b > c`, reads: []string{"a"}},
		{line: `foo <<EOF`},
		{line: `brain search foo && brain get dec-1`, query: "foo", reads: []string{"dec-1"}},
		{line: `brain context foo; brain record show --project alpha dec-2`, query: "foo", reads: []string{"dec-2"}},
		{line: `brain search foo && cat projects/alpha/notes/note-1.md`, query: "foo", reads: []string{"note-1"}},
	}
	for _, c := range cases {
		got := parseCommandLine(c.line)
		if got.query != c.query || got.skip != c.skip || strings.Join(got.reads, ",") != strings.Join(c.reads, ",") {
			t.Errorf("parseCommandLine(%q) = %+v, want query %q reads %v skip %q", c.line, got, c.query, c.reads, c.skip)
		}
	}
}

func TestReadIDsCountsOnlyReads(t *testing.T) {
	cases := map[string][]string{
		`brain get dec-1`:                         {"dec-1"},
		`brain get --max-tokens 0 dec-1`:          {"dec-1"},
		`brain record show dec-1`:                 {"dec-1"},
		`cat projects/alpha/decisions/dec-1.md`:   {"dec-1"},
		`Get-Content C:\data\decisions\dec-1.md`:  {"dec-1"},
		`brain record status dec-1 accepted`:      nil,
		`brain promote dec-1`:                     nil,
		`brain note "dec-1"`:                      nil,
		`git commit -m "fix dec-1"`:               nil,
		`brain record supersede dec-1 --by dec-2`: nil,
		`echo projects/alpha/decisions/dec-1.md`:  nil,
		`brain get --frobnicate x dec-1`:          nil,
	}
	for line, want := range cases {
		segments, ok := shellSegments(line)
		if !ok || len(segments) != 1 {
			t.Fatalf("shellSegments(%q) = %v, %v", line, segments, ok)
		}
		if got := readIDs(segments[0]); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("readIDs(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestContextRequestsCountOnlyReadActions(t *testing.T) {
	ok, failed := true, false
	known := func(id string) bool { return id == "dec-1" || id == "dec-2" }
	request := domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: `brain search queue retry`, OK: &ok}
	cases := []struct {
		name  string
		event domain.SessionEvent
		reads []string
	}{
		{"read tool", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Read", Target: "p/alpha/decisions/dec-1.md", OK: &ok}, []string{"dec-1"}},
		{"read_file tool", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "read_file", Target: "dec-2.md", OK: &ok}, []string{"dec-2"}},
		{"brain get", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: "brain get dec-1", OK: &ok}, []string{"dec-1"}},
		{"record show", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: "brain record show dec-1", OK: &ok}, []string{"dec-1"}},
		{"edit tool", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Edit", Target: "p/alpha/decisions/dec-1.md", OK: &ok}, nil},
		{"write tool", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Write", Target: "p/alpha/decisions/dec-1.md", OK: &ok}, nil},
		{"record status", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: "brain record status dec-1 accepted", OK: &ok}, nil},
		{"promote", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: "brain promote dec-1", OK: &ok}, nil},
		{"commit message", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: `git commit -m "dec-1"`, OK: &ok}, nil},
		{"failed read", domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Read", Target: "dec-1.md", OK: &failed}, nil},
		{"prompt text", domain.SessionEvent{Kind: domain.SessionEventPrompt, Text: "see dec-1"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requests, _ := contextRequests([]domain.SessionEvent{request, c.event}, known)
			var got []string
			for _, r := range requests {
				got = append(got, r.reads...)
			}
			if strings.Join(got, ",") != strings.Join(c.reads, ",") {
				t.Errorf("reads = %v, want %v", got, c.reads)
			}
		})
	}
	t.Run("chained in the request line", func(t *testing.T) {
		chained := domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: `brain search queue retry && brain get dec-2`, OK: &ok}
		requests, _ := contextRequests([]domain.SessionEvent{chained}, known)
		if len(requests) != 1 || strings.Join(requests[0].reads, ",") != "dec-2" {
			t.Errorf("requests = %+v", requests)
		}
	})
	t.Run("failed request", func(t *testing.T) {
		bad := request
		bad.OK = &failed
		requests, _ := contextRequests([]domain.SessionEvent{bad, cases[0].event}, known)
		if len(requests) != 0 {
			t.Errorf("a failed request labelled a read: %+v", requests)
		}
	})
	t.Run("unparsable request is counted", func(t *testing.T) {
		bad := domain.SessionEvent{Kind: domain.SessionEventTool, Tool: "Bash", Target: `brain search $(cat q)`, OK: &ok}
		requests, skips := contextRequests([]domain.SessionEvent{bad, cases[0].event}, known)
		if len(requests) != 0 || strings.Join(skips, ",") != SkipUnparsableCommand {
			t.Errorf("requests = %+v, skips = %v", requests, skips)
		}
	})
}

func TestRetrievalTripletsQueryOrderDoesNotMatter(t *testing.T) {
	// Arrange: the same query twice with different labels.
	queries := []RetrievalQuery{
		{Project: "alpha", Query: "release signing keys", Expected: []string{"dec-keys"}, Forbidden: []string{"dec-notes"}},
		{Project: "alpha", Query: "release signing keys", Expected: []string{"dec-keys"}, Forbidden: []string{"dec-ci"}},
		{Project: "alpha", Query: "release signing keys", Expected: []string{"note-verify"}},
	}
	reversed := slices.Clone(queries)
	slices.Reverse(reversed)

	// Act
	first, _ := fullBuild(t, retrievalCorpus(), NewRetrievalTriplets(queries), dataset.BuildOptions{})
	second, _ := fullBuild(t, retrievalCorpus(), NewRetrievalTriplets(reversed), dataset.BuildOptions{})

	// Assert
	if first.all() != second.all() {
		t.Error("the output depends on the order of the question file")
	}
}

func TestRetrievalTripletsNegativesExcludeTopicRelationsAndSameText(t *testing.T) {
	// Arrange
	src := newSource("alpha")
	pos := acceptedDecision("alpha", "dec-pos", "Rotate release signing keys yearly", "Release signing keys expire every year.")
	pos.TopicKey = "release/keys"
	pos.Relations = domain.RelationList{{Target: "note-rel", Relation: domain.RelationRelatesTo}}
	sameTopic := acceptedDecision("alpha", "dec-topic", "Store release signing keys offline", "Release signing keys stay offline.")
	sameTopic.TopicKey = "Release/Keys"
	inbound := note("alpha", "note-in", "Release signing keys checklist", "Points at the rotation decision about signing keys.")
	inbound.Relations = domain.RelationList{{Target: "dec-pos", Relation: domain.RelationEvidences}}
	src.decisions = []domain.Decision{pos, sameTopic}
	src.notes = []domain.Note{
		note("alpha", "note-rel", "Release signing keys history", "Old release signing keys were rotated by hand."),
		inbound,
		note("alpha", "note-copy", "ROTATE release   signing keys yearly", "Release signing keys expire every year."),
		note("alpha", "note-ok", "Release builds and signing keys", "Release builds read signing keys from the vault."),
	}
	recipe := NewRetrievalTriplets([]RetrievalQuery{{Project: "alpha", Query: "release signing keys", Expected: []string{"dec-pos"}}})

	// Act
	examples, _ := collect(t, recipe, src, nil)

	// Assert
	if len(examples) != 1 {
		t.Fatalf("examples = %d", len(examples))
	}
	var negs []string
	for _, s := range examples[0].Sources[1:] {
		negs = append(negs, s.ID)
	}
	if strings.Join(negs, ",") != "note-ok" {
		t.Errorf("negatives = %v, want only note-ok", negs)
	}
}

func TestRetrievalCorpusKeysByKind(t *testing.T) {
	// Arrange: a note and a decision share an id.
	src := retrievalCorpus()
	src.notes = append(src.notes, note("alpha", "dec-keys", "Note with a decision id", "Release signing keys in a note."))
	snap, err := dataset.ReadSnapshot(context.Background(), src, dataset.SnapshotOptions{Consent: allowAll()})
	if err != nil {
		t.Fatal(err)
	}

	// Act
	c := newLexicalCorpus(snap)
	pos, _ := c.lookup("alpha", "dec-keys")

	// Assert
	if len(c.byID["alpha\x00dec-keys"]) != 2 || len(c.byRef) != len(c.docs) {
		t.Errorf("records sharing an id were merged: %d docs, %d refs", len(c.docs), len(c.byRef))
	}
	if pos.ref.Kind != domain.DatasetKindDecision {
		t.Errorf("lookup resolved %s, want the decision first", pos.ref.Kind)
	}
}

// TestVariantIsKeyedBySeed: the example id hashes the variant keyed by the
// seed, never the raw text a recipe put into the variant.
func TestVariantIsKeyedBySeed(t *testing.T) {
	// Arrange
	src := retrievalCorpus()
	query := "release signing keys"
	recipe := NewRetrievalTriplets([]RetrievalQuery{{Project: "alpha", Query: query, Expected: []string{"dec-keys"}}})
	examples, _ := collect(t, recipe, src, nil)
	rawID := domain.DatasetExampleID(retrievalTripletsName, examples[0].Variant, examples[0].Sources)
	idsOf := func(seed int64) string {
		// A minimum length above the query drops the example, so its id
		// reaches rejected.jsonl.
		out, _ := fullBuild(t, src, recipe, dataset.BuildOptions{Seed: seed, KeepRejected: true,
			Quality: dataset.Quality{MinFieldRunes: 200, MaxFieldRunes: 1000, MaxExampleRunes: 10000}})
		return string(out.files[dataset.PathRejected])
	}

	// Act
	a, b, c := idsOf(1), idsOf(1), idsOf(2)

	// Assert
	if !strings.Contains(a, `"id":`) {
		t.Fatalf("no rejected line: %s", a)
	}
	if strings.Contains(a, rawID) {
		t.Error("the id is an unkeyed hash of the raw variant")
	}
	if a != b {
		t.Error("ids differ for the same seed")
	}
	if a == c {
		t.Error("ids do not depend on the seed")
	}
}

// TestRetrievalTripletsFullBuildDropsCrossSplitNegatives runs the core over
// many queries whose negatives are other queries' positives: the core accepts
// every example, and no train negative is a validation positive.
func TestRetrievalTripletsFullBuildDropsCrossSplitNegatives(t *testing.T) {
	// Arrange
	src, queries := scaleCorpus(200)
	recipe := NewRetrievalTriplets(queries)

	// Act
	out, res := fullBuild(t, src, recipe, dataset.BuildOptions{Seed: 3, ValidationPercent: 40})

	// Assert
	if res.Manifest.Counts.DroppedNegatives == 0 {
		t.Error("no negative was dropped across the split")
	}
	validPositives := map[string]bool{}
	for _, l := range jsonLines(t, string(out.files[dataset.PathValidation])) {
		validPositives[l["positive"].(string)] = true
	}
	for _, l := range jsonLines(t, string(out.files[dataset.PathTrain])) {
		for _, n := range l["negatives"].([]any) {
			if validPositives[n.(string)] {
				t.Fatalf("a train negative is a validation positive: %q", n)
			}
		}
	}
}

func TestRetrievalTripletsIsDeterministic(t *testing.T) {
	src, queries := scaleCorpus(60)
	assertDeterministic(t, src, NewRetrievalTriplets(queries), dataset.BuildOptions{})
}

func TestRetrievalTripletsScrubAndConsent(t *testing.T) {
	// Arrange
	src := retrievalCorpus()
	src.projects = append(src.projects, domain.Project{ID: "corp", Name: "corp", CreatedAt: baseTime, UpdatedAt: baseTime})
	src.decisions = append(src.decisions,
		acceptedDecision("alpha", "dec-mail", "Release mail goes to "+plantedEmail, "Release signing keys are mailed from "+plantedHome+"."),
		acceptedDecision("corp", "dec-corp", "Vendor release signing", "Corporate release signing keys."))
	recipe := NewRetrievalTriplets([]RetrievalQuery{
		{Project: "alpha", Query: "who gets release mail " + plantedEmail, Expected: []string{"dec-mail"}},
		{Project: "corp", Query: "vendor release signing", Expected: []string{"dec-corp"}},
	})

	// Act
	out, res := fullBuild(t, src, recipe, dataset.BuildOptions{Consent: dataset.AllowProjects("test", "alpha")})

	// Assert
	assertScrubbed(t, out)
	if strings.Contains(out.data(), "Vendor") || strings.Contains(out.data(), "Corporate") || res.Manifest.Counts.Examples != 1 {
		t.Errorf("an unconsented project leaked: %s", out.data())
	}
	if res.Manifest.Counts.Skipped[SkipQueryProjectAbsent] != 1 {
		t.Errorf("skipped = %v", res.Manifest.Counts.Skipped)
	}
}

func TestRetrievalTripletsScalesLinearly(t *testing.T) {
	assertNearLinear(t, func(n int) {
		src, queries := scaleCorpus(n)
		_, res := fullBuild(t, src, NewRetrievalTriplets(queries), dataset.BuildOptions{ValidationPercent: 10})
		if res.Manifest.Counts.Candidates < n*8/10 {
			t.Errorf("candidates = %d, want about %d", res.Manifest.Counts.Candidates, n)
		}
	})
}

// TestLexicalNegativesWorkIsBounded checks the operation count: one
// negatives call visits at most probe words x lexicalMaxPostings postings,
// even when every word is in every record.
func TestLexicalNegativesWorkIsBounded(t *testing.T) {
	// Arrange: 1200 records per project over a 70-word vocabulary.
	src := newSource("alpha")
	for i := range 1200 {
		src.notes = append(src.notes, note("alpha", fmt.Sprintf("note-%05d", i), phrase(uint64(i)*3+1, 6), phrase(uint64(i)*3+2, 60)))
	}
	snap, err := dataset.ReadSnapshot(context.Background(), src, dataset.SnapshotOptions{Consent: allowAll()})
	if err != nil {
		t.Fatal(err)
	}
	c := newLexicalCorpus(snap)

	// Act
	for i := range 100 {
		pos := c.docs[i]
		before := c.scored
		c.negatives(pos, phrase(uint64(i)*7, 4), nil, nil)
		probe := tokenSet(phrase(uint64(i)*7, 4) + " " + pos.headline)

		// Assert
		if work := c.scored - before; work > len(probe)*lexicalMaxPostings {
			t.Fatalf("one call visited %d postings, bound %d", work, len(probe)*lexicalMaxPostings)
		}
	}
}

// scaleCorpus builds n notes over a small vocabulary in two projects and one
// query per note whose expected hit is that note.
func scaleCorpus(n int) (*fakeSource, []RetrievalQuery) {
	src := newSource("alpha", "beta")
	queries := make([]RetrievalQuery, 0, n)
	for i := range n {
		p := src.projects[i%2].ID
		id := fmt.Sprintf("note-%05d", i)
		title := widePhrase(uint64(i)*17+1, 5)
		src.notes = append(src.notes, note(p, id, title, widePhrase(uint64(i)*17+2, 30)))
		queries = append(queries, RetrievalQuery{Project: p, Query: title + " " + widePhrase(uint64(i)*17+3, 2), Expected: []string{id}})
	}
	return src, queries
}

// widePhrase returns n words from a synthetic vocabulary of 4000 words, so a
// large corpus has selective words like a real one.
func widePhrase(seed uint64, n int) string {
	x := seed*0x9E3779B97F4A7C15 + 0x632BE59BD9B4E019
	words := make([]string, n)
	for i := range words {
		x ^= x >> 33
		x *= 0xff51afd7ed558ccd
		x ^= x >> 29
		words[i] = fmt.Sprintf("term%04d", x%4000)
	}
	return strings.Join(words, " ")
}
