package recipes

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// handoff-summarisation (spec S6 §4): input is the digest of a work session
// (counters, records written, commits, an event excerpt), output the handoff
// a person kept for it.

const (
	handoffSummarisationName    = "handoff-summarisation"
	handoffSummarisationVersion = 1

	handoffSystem      = "You are an engineering assistant. Given the digest of a work session, write the handoff for the next session: what was done and what comes next."
	handoffInstruction = "Write the handoff for this session."

	// Summary prefixes of the handoffs brain writes by itself: the session-end
	// handoff (cmd/brain, "[auto] ") and the compaction checkpoint
	// (app.CheckpointHandoffPrefix, "[checkpoint] "). A checkpoint is never a
	// target; an auto handoff only once someone reviewed it and its summary is
	// complete (not ending in cutMarker), and then without the prefix.
	autoHandoffMarker       = "[auto]"
	checkpointHandoffMarker = "[checkpoint]"

	// Event excerpt budget: the first handoffExcerptHead and the last
	// handoffExcerptTail prompt and tool events (all of them when there are
	// no more than both together), each cut to handoffEventRunes runes.
	// Failing tool output and brain memory calls are never quoted.
	handoffExcerptHead = 5
	handoffExcerptTail = 5
	handoffEventRunes  = 200
	// handoffMaxRecords caps the records written in the session that the
	// digest lists by title.
	handoffMaxRecords = 10

	labelNext        = "Next:"
	labelHarness     = "Harness:"
	labelModel       = "Model:"
	labelOutcome     = "Outcome:"
	labelBranch      = "Branch:"
	labelCounters    = "Counters:"
	labelCommits     = "Commits:"
	labelRecords     = "Records written:"
	labelEvents      = "Events"
	eventUser        = "user:"
	eventTool        = "tool"
	eventFailed      = "(failed)"
	eventNotRecorded = "[text not recorded]"
	cutMarker        = "…"
)

// Skip reasons of handoff-summarisation.
const (
	SkipNoHandoff      = "no_handoff"
	SkipAutoHandoff    = "auto_handoff"
	SkipEarlierHandoff = "earlier_handoff"
	SkipEmptyDigest    = "empty_digest"
	SkipAnswerInInput  = "answer_in_input"
	SkipCheckpoint     = "checkpoint_handoff"
	SkipTruncatedLabel = "truncated_label"
)

type handoffSummarisation struct{}

func init() { register(handoffSummarisation{}) }

func (handoffSummarisation) Name() string               { return handoffSummarisationName }
func (handoffSummarisation) Version() int               { return handoffSummarisationVersion }
func (handoffSummarisation) Shape() domain.DatasetShape { return domain.DatasetShapeInstruction }

func (handoffSummarisation) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{
		Summary: "One work session: the user turn holds its digest, the answer the handoff a person kept for it.",
		Labels: []string{
			"input: harness, model, outcome, branch, counters, commits, the records written in the session (titles) and an event excerpt",
			"output: the handoff summary, then \"Next: <next action>\" when the handoff has one",
			"meta.project: written by the chat format only",
		},
		Limits: []string{
			"Sources are sessions of the snapshot and the handoffs written in them (same project, the handoff's session field equals the session's harness id).",
			"Handoffs brain wrote by itself: a [checkpoint] handoff (compaction) is never a target (checkpoint_handoff); an [auto] handoff (session end) is a target only when someone reviewed it (a review date is set; else auto_handoff) and its summary is complete, not ending in \"…\" (else truncated_label). The prefix is removed from the answer. This narrows spec S6 §4: a reviewed auto handoff is used only when its summary is complete; checkpoints are never used.",
			"When no handoff of a session is usable, the skip reason is the one of its newest handoff.",
			"With several kept handoffs the newest (creation time, then id) is the target; the others are skipped (earlier_handoff).",
			fmt.Sprintf("Event excerpt: the first %d and the last %d prompt and tool events, each cut at a word boundary to %d runes and ended with %q (a word that straddles the cut is dropped whole, so a cut never leaves part of a single token: a key, an address, a URL; a trailing run of digits, such as a phone number, is dropped with it). Failing tool output is never quoted; without an event log the digest has no excerpt.",
				handoffExcerptHead, handoffExcerptTail, handoffEventRunes, cutMarker),
			"Tool calls that write memory (brain handoff or brain reflect under any launcher name ending in brain, MCP tools named brain_* and mem_save, mem_session_summary, mem_session_end, mem_session_finalize) are left out of the excerpt: they repeat the answer. An example is skipped (answer_in_input) when an uncut excerpt line or the input holds the handoff summary or next action, or when the kept text of a cut line is part of them.",
			fmt.Sprintf("At most %d records written in the session are listed (decisions, attempts, notes; superseded and rejected ones never).", handoffMaxRecords),
			"Skipped and counted: no_handoff, auto_handoff, checkpoint_handoff, truncated_label, earlier_handoff, events_unreadable, empty_digest, answer_in_input.",
			"Sub-agent tool calls are interleaved with the parent's events; a session's events may concern files of another project.",
			sharedSplitLimit,
			fmt.Sprintf("Version %d.", handoffSummarisationVersion),
		},
		Needs: []string{"S1"},
	}
}

// sharedSplitLimit is the card line of the three session recipes on the
// split they share.
const sharedSplitLimit = "Examples carry their session as a split key: the same session lands in the same split across recipes (with the same seed) only when its group contains no other session. A reinforced takeaway, a shared trigger or topic key joins sessions differently per recipe."

func (handoffSummarisation) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	written := writtenIndex(snap)
	for _, sess := range snap.Sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := sessionGroupKey(sess.ProjectID, sess.NativeID)
		target, reason := keptHandoff(snap, written.handoffs[key])
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		excerpt, full, err := eventExcerpt(ctx, snap, sess)
		if errors.Is(err, errEventsUnreadable) {
			snap.Skip(SkipEventsUnreadable)
			continue
		}
		if err != nil {
			return err
		}
		records := written.records[key]
		if digestEmpty(sess, records, excerpt) {
			snap.Skip(SkipEmptyDigest)
			continue
		}
		input := sessionDigest(sess, records, excerpt)
		if answerInInput(input, full, excerpt, target) {
			snap.Skip(SkipAnswerInInput)
			continue
		}
		sources := []domain.DatasetSourceRef{dataset.RefSession(sess), dataset.RefHandoff(target)}
		for _, r := range records {
			sources = append(sources, r.ref)
		}
		err = emit(domain.DatasetExample{
			Sources:     sources,
			GroupKeys:   nonEmpty([]string{key}),
			System:      handoffSystem,
			Instruction: handoffInstruction,
			Input:       input,
			Output:      handoffAnswer(target),
			Meta:        map[string]string{metaProject: sess.ProjectID},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// writtenRecord is a curated record written in a session, as the digest
// lists it.
type writtenRecord struct {
	ref   domain.DatasetSourceRef
	title string
}

type writtenRecords struct {
	handoffs map[string][]domain.Handoff
	records  map[string][]writtenRecord
}

// writtenIndex maps project + session id to the handoffs and the listable
// records written in that session, in snapshot order (decisions, attempts,
// notes; each by id). Pair-only records are left out.
func writtenIndex(snap *dataset.Snapshot) writtenRecords {
	idx := writtenRecords{handoffs: map[string][]domain.Handoff{}, records: map[string][]writtenRecord{}}
	for _, h := range snap.Handoffs {
		if key := sessionGroupKey(h.ProjectID, h.Session); key != "" && !snap.PairOnly(dataset.RefHandoff(h)) {
			idx.handoffs[key] = append(idx.handoffs[key], h)
		}
	}
	add := func(project, session string, ref domain.DatasetSourceRef, title string) {
		key := sessionGroupKey(project, session)
		title = strings.TrimSpace(title)
		if key == "" || title == "" || snap.PairOnly(ref) || len(idx.records[key]) >= handoffMaxRecords {
			return
		}
		idx.records[key] = append(idx.records[key], writtenRecord{ref: ref, title: ref.Kind + ": " + title})
	}
	for _, d := range snap.Decisions {
		add(d.ProjectID, d.Session, dataset.RefDecision(d), d.Title)
	}
	for _, a := range snap.Attempts {
		add(a.ProjectID, a.Session, dataset.RefAttempt(a), a.Title)
	}
	for _, n := range snap.Notes {
		add(n.ProjectID, n.Session, dataset.RefNote(n), n.Title)
	}
	return idx
}

// keptHandoff picks the newest usable handoff of a session: one brain did
// not write by itself, or a reviewed, complete auto handoff. Every other
// usable handoff is counted as earlier_handoff; with none usable, the reason
// is the one of the newest handoff.
func keptHandoff(snap *dataset.Snapshot, handoffs []domain.Handoff) (domain.Handoff, string) {
	if len(handoffs) == 0 {
		return domain.Handoff{}, SkipNoHandoff
	}
	var kept, refused []domain.Handoff
	reasons := map[string]string{}
	for _, h := range handoffs {
		if reason := unusableHandoff(h); reason != "" {
			refused = append(refused, h)
			reasons[h.ID] = reason
			continue
		}
		kept = append(kept, h)
	}
	if len(kept) == 0 {
		return domain.Handoff{}, reasons[newestHandoff(refused).ID]
	}
	for range len(kept) - 1 {
		snap.Skip(SkipEarlierHandoff)
	}
	return newestHandoff(kept), ""
}

// unusableHandoff returns why a handoff cannot be a target, or "".
func unusableHandoff(h domain.Handoff) string {
	s := strings.TrimSpace(h.Summary)
	switch {
	case strings.HasPrefix(s, checkpointHandoffMarker):
		return SkipCheckpoint
	case strings.HasPrefix(s, autoHandoffMarker) && h.ReviewedAt.IsZero():
		return SkipAutoHandoff
	case strings.HasPrefix(s, autoHandoffMarker) && strings.HasSuffix(s, cutMarker):
		return SkipTruncatedLabel
	case handoffSummary(h) == "":
		return SkipAutoHandoff
	default:
		return ""
	}
}

// newestHandoff returns the newest handoff by creation time, then id.
func newestHandoff(handoffs []domain.Handoff) domain.Handoff {
	newest := handoffs[0]
	for _, h := range handoffs[1:] {
		if h.CreatedAt.After(newest.CreatedAt) || (h.CreatedAt.Equal(newest.CreatedAt) && h.ID > newest.ID) {
			newest = h
		}
	}
	return newest
}

// handoffSummary returns the summary without an automatic prefix.
func handoffSummary(h domain.Handoff) string {
	s := strings.TrimSpace(h.Summary)
	for _, marker := range []string{autoHandoffMarker, checkpointHandoffMarker} {
		if strings.HasPrefix(s, marker) {
			return strings.TrimSpace(strings.TrimPrefix(s, marker))
		}
	}
	return s
}

var errEventsUnreadable = errors.New("session events are unreadable")

// eventExcerpt renders the excerpt lines of a session's event log, cut and
// uncut (for the answer_in_input check). A build without an event reader
// gives no excerpt; a log that cannot be read is errEventsUnreadable.
func eventExcerpt(ctx context.Context, snap *dataset.Snapshot, sess domain.Session) ([]string, []string, error) {
	events, err := snap.SessionEvents(ctx, sess, 0)
	switch {
	case errors.Is(err, domain.ErrUnsupported):
		return nil, nil, nil
	case errors.Is(err, domain.ErrNotFound) || errors.Is(err, dataset.ErrNotInSnapshot):
		return nil, nil, errEventsUnreadable
	case err != nil:
		return nil, nil, fmt.Errorf("handoff-summarisation: session events: %w", err)
	}
	var content []domain.SessionEvent
	for _, e := range events {
		switch {
		case e.Kind == domain.SessionEventPrompt:
			content = append(content, e)
		case e.Kind == domain.SessionEventTool && !isBrainMemoryCall(e.Tool, e.Target):
			content = append(content, e)
		}
	}
	if len(content) > handoffExcerptHead+handoffExcerptTail {
		content = append(content[:handoffExcerptHead:handoffExcerptHead], content[len(content)-handoffExcerptTail:]...)
	}
	lines := make([]string, 0, len(content))
	full := make([]string, 0, len(content))
	for _, e := range content {
		line := excerptLine(e)
		full = append(full, line)
		lines = append(lines, cutAtWord(line, handoffEventRunes, cutMarker))
	}
	return lines, full, nil
}

// excerptLine renders one prompt or tool event on one line.
func excerptLine(e domain.SessionEvent) string {
	if e.Kind == domain.SessionEventPrompt {
		text := oneLine(e.Text)
		if text == "" {
			text = eventNotRecorded
		}
		return eventUser + " " + text
	}
	line := eventTool + " " + oneLine(e.Tool)
	if target := oneLine(e.Target); target != "" {
		line += ": " + target
	}
	if e.Failed() {
		line += " " + eventFailed
	}
	return line
}

func digestEmpty(sess domain.Session, records []writtenRecord, excerpt []string) bool {
	return sess.Counters == (domain.SessionCounters{}) && sess.Git.Commits == 0 && len(records) == 0 && len(excerpt) == 0
}

// sessionDigest renders the input of a handoff example.
func sessionDigest(sess domain.Session, records []writtenRecord, excerpt []string) string {
	lines := []string{labelHarness + " " + oneLine(sess.Harness)}
	optional := []struct{ label, value string }{
		{labelModel, sess.Model}, {labelOutcome, sess.Outcome}, {labelBranch, sess.Git.Branch},
	}
	for _, o := range optional {
		if v := oneLine(o.value); v != "" {
			lines = append(lines, o.label+" "+v)
		}
	}
	c := sess.Counters
	lines = append(lines,
		fmt.Sprintf("%s %d prompts, %d tool calls (%d failed), %d files touched, %d subagents, %d compactions",
			labelCounters, c.Prompts, c.ToolCalls, c.ToolErrors, c.FilesTouched, c.Subagents, c.Compactions),
		fmt.Sprintf("%s %d", labelCommits, sess.Git.Commits),
		fmt.Sprintf("%s %d", labelRecords, c.RecordsWritten))
	for _, r := range records {
		lines = append(lines, listBullet+oneLine(r.title))
	}
	if len(excerpt) > 0 {
		lines = append(lines, labelEvents+":")
		for _, e := range excerpt {
			lines = append(lines, listBullet+e)
		}
	}
	return strings.Join(lines, "\n")
}

// answerInInput reports an example whose input gives the answer away
// (compared case-insensitively with white space folded; texts shorter than
// leakMinRunes are not looked for): the input or an uncut excerpt line holds
// the handoff summary or next action, or the kept text of a cut excerpt line
// (marker removed), from some word on, is part of one of them.
func answerInInput(input string, full, cut []string, h domain.Handoff) bool {
	answers := []string{normalizedText(handoffSummary(h)), normalizedText(h.NextAction)}
	haystacks := append([]string{normalizedText(input)}, mapStrings(full, normalizedText)...)
	for _, answer := range answers {
		if utf8.RuneCountInString(answer) < leakMinRunes {
			continue
		}
		for _, hay := range haystacks {
			if strings.Contains(hay, answer) {
				return true
			}
		}
		for i, line := range cut {
			if i >= len(full) || line == full[i] {
				continue
			}
			if cutLeaks(normalizedText(strings.TrimSuffix(line, cutMarker)), answer) {
				return true
			}
		}
	}
	return false
}

// cutLeaks reports whether the kept text of a cut line, from some word on
// to its end, is at least leakMinRunes long and part of the answer: the
// answer was quoted where the cut fell.
func cutLeaks(kept, answer string) bool {
	words := strings.Fields(kept)
	for i := range words {
		tail := strings.Join(words[i:], " ")
		if utf8.RuneCountInString(tail) < leakMinRunes {
			return false
		}
		if strings.Contains(answer, tail) {
			return true
		}
	}
	return false
}

func normalizedText(s string) string { return strings.ToLower(oneLine(s)) }

func mapStrings(in []string, f func(string) string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = f(s)
	}
	return out
}

// handoffAnswer renders the kept handoff, without an automatic prefix.
func handoffAnswer(h domain.Handoff) string {
	out := handoffSummary(h)
	if next := strings.TrimSpace(h.NextAction); next != "" {
		out += "\n\n" + labelNext + " " + next
	}
	return out
}

// brainCommand matches a shell command that runs handoff or reflect after a
// word ending in brain (brain, brain.exe/.cmd/.ps1/.js, lv24-brain, "$BRAIN",
// $(which brain)), optionally quoted. memoryTool matches an MCP tool that
// writes memory: brain_*, mem_save and the mem_session_* closers, with or
// without the mcp__<server>__ prefix.
var (
	brainCommand = regexp.MustCompile("(?i)(^|[\\s;&|(`])[^\\s;&|]*brain(\\.(exe|cmd|ps1|js))?[\"')]*\\s+(handoff|reflect)\\b")
	memoryTool   = regexp.MustCompile(`(?i)^(mcp__\S*__)?(brain_[a-z0-9_]+|mem_save|mem_session_summary|mem_session_end|mem_session_finalize)$`)
)

// isBrainMemoryCall reports a tool call that writes memory: a command running
// brain handoff or brain reflect, or a memory MCP tool (memoryTool). Such
// calls repeat handoffs and takeaways, so no recipe shows them.
func isBrainMemoryCall(tool, target string) bool {
	return memoryTool.MatchString(strings.TrimSpace(tool)) || brainCommand.MatchString(target)
}

// oneLine folds every run of white space into one space.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// cutAtWord keeps at most n runes of s, marker included. It cuts at the last
// white space that fits, so a word straddling the cut (a token, an address)
// is dropped whole and the detectors that run later never see a prefix of
// it; a trailing run of digits, spaces and +-() (a phone number split over
// words) is dropped too. When nothing is left, the result is the marker
// alone. Text within the budget is returned unchanged. Every recipe budget
// goes through it.
func cutAtWord(s string, n int, marker string) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	limit := max(n-utf8.RuneCountInString(marker), 0)
	for i := limit; i > 0; i-- {
		if unicode.IsSpace(runes[i]) {
			if kept := strings.TrimRightFunc(string(runes[:i]), phoneRune); kept != "" {
				return kept + marker
			}
			break
		}
	}
	return strings.TrimSpace(marker)
}

// phoneRune reports the runes of a phone number written over several words.
func phoneRune(r rune) bool {
	return unicode.IsDigit(r) || unicode.IsSpace(r) || strings.ContainsRune("+-()", r)
}
