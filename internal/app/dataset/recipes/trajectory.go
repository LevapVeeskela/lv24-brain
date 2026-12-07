package recipes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// session-trajectories (spec S6 §4): the redacted event log of a session
// captured at level full, as chat turns, with the outcome and the takeaways
// of the session as metadata.

const (
	sessionTrajectoriesName    = "session-trajectories"
	sessionTrajectoriesVersion = 1

	// Turn markers. The chat formats have no tool role: an assistant turn
	// lists the tool calls, and their results open the following user turn
	// as observations, so the model is never trained to predict the
	// environment.
	markerTool        = "[tool]"
	markerObservation = "[observation]"
	statusOK          = "(ok)"
	statusFailed      = "(failed)"
	markerCut         = " [truncated]"

	// Budgets of one trajectory. A session is one example, never split: a
	// strict scrub refusal then drops the whole session (spec S6 §9) instead
	// of leaving its other windows in the dataset. Past a budget the turns
	// are kept from the start and the example is marked meta.truncated.
	// Every cut is at a word boundary (cutAtWord).
	trajectoryMaxMessages = 256
	trajectoryMaxRunes    = 100_000
	trajectoryTurnRunes   = 8_000
	trajectoryTargetRunes = 500
	trajectoryOutputRunes = 300
	// trajectoryMinPromptRunes is the core's default minimum field length: a
	// user turn shorter than it would reject the whole trajectory, so it is
	// merged into a neighbour.
	trajectoryMinPromptRunes = dataset.DefaultMinFieldRunes

	// Variant and meta.set of a failed session (only with IncludeFailed).
	trajectoryFailedSet = "failed"
	trajectoryMainSet   = "main"
)

// Skip reasons of session-trajectories (no_outcome is SkipNoOutcome).
const (
	SkipCaptureNotFull    = "capture_not_full"
	SkipOutcomeOther      = "outcome_other"
	SkipOutcomeFailed     = "outcome_failed"
	SkipEventsUnavailable = "events_unavailable"
	SkipPromptTextMissing = "prompt_text_missing"
	SkipEmptyTranscript   = "empty_transcript"
)

// Meta keys of session-trajectories.
const (
	metaOutcome   = "outcome"
	metaSet       = "set"
	metaHarness   = "harness"
	metaTakeaways = "takeaways"
	metaTruncated = "truncated"
)

// TrajectoryOptions configure session-trajectories.
type TrajectoryOptions struct {
	// IncludeFailed emits failed sessions too, with the variant "failed"
	// and meta.set=failed, in the same data files. Off by default: spec S6
	// §4 keeps failed sessions out of the main files.
	IncludeFailed bool
}

// NewSessionTrajectories returns session-trajectories with options. The
// registry holds the default (failed sessions skipped).
func NewSessionTrajectories(opts TrajectoryOptions) dataset.Recipe {
	return sessionTrajectories{includeFailed: opts.IncludeFailed}
}

type sessionTrajectories struct {
	includeFailed bool
}

func init() { register(sessionTrajectories{}) }

func (sessionTrajectories) Name() string               { return sessionTrajectoriesName }
func (sessionTrajectories) Version() int               { return sessionTrajectoriesVersion }
func (sessionTrajectories) Shape() domain.DatasetShape { return domain.DatasetShapeConversation }

func (r sessionTrajectories) Info() dataset.RecipeInfo {
	failed := "Failed sessions are skipped (outcome_failed)."
	if r.includeFailed {
		failed = "Failed sessions are included in the same files with meta.set=failed; formats without meta (sharegpt) cannot tell them apart."
	}
	return dataset.RecipeInfo{
		Summary: "One work session captured at level full: its prompts as user turns, its tool calls as assistant turns.",
		Labels: []string{
			"messages: a user turn holds the observations of the previous tool calls (\"[observation] <tool> (ok)\" or \"[observation] <tool> (failed): <output>\") then the prompts, joined by a blank line; an assistant turn lists only tool calls, one per line: \"[tool] <name>: <target>\"",
			"meta.outcome: success or partial (failed only with the include-failed option); meta.set: main, or failed",
			"meta.takeaways: the accepted takeaways born in the session, one per line (\"do: <recommendation>\", \"avoid: <trigger> -> <recommendation>\")",
			"meta.project, meta.harness; meta.truncated is \"true\" when a budget cut the session",
			"Meta is written by the chat format only.",
		},
		Limits: []string{
			"Sources are sessions at capture level full with outcome success or partial. " + failed,
			"The event log holds prompts and tool calls, not the assistant's own text: the machine-local transcript copy is not read, so assistant turns hold tool calls only, and two prompts with no tool call between them are joined into one user turn. No system prompt is ever included.",
			"Tool calls before the first prompt, prompts after the last tool call and the observations after the last assistant turn are dropped; other events (start, stop, compaction, subagent and marker events) are not turns.",
			"Tool calls that write memory (brain handoff or brain reflect under any launcher name ending in brain, MCP tools named brain_* and mem_save, mem_session_summary, mem_session_end, mem_session_finalize) are left out, because they repeat takeaways and handoffs; a turn they empty merges with its neighbours.",
			fmt.Sprintf("A user turn under %d runes (\"ok\") is merged into the next user turn, or into the previous one when it is the last; its tool calls join the previous assistant turn. A short first turn whose calls reported a result is dropped with them, so an observation never precedes the call it reports; a session whose only user turn is short is skipped (empty_transcript).", trajectoryMinPromptRunes),
			fmt.Sprintf("Budgets: %d turns, %d runes in all, %d runes per turn, %d runes per tool target, %d runes per tool output; cuts are at word boundaries and never leave part of a single token (a key, an address, a URL), a trailing run of digits (a phone number) is dropped with the cut, a cut text ends with %q, past the turn or rune total the turns are kept from the start, and meta.truncated is true.",
				trajectoryMaxMessages, trajectoryMaxRunes, trajectoryTurnRunes, trajectoryTargetRunes, trajectoryOutputRunes, strings.TrimSpace(markerCut)),
			"One session is one example, never split into windows, so a strict scrub refusal drops the whole session.",
			"Sub-agent tool calls are interleaved into the parent's assistant turns; a session's events may concern files of another project.",
			"Skipped and counted: capture_not_full, no_outcome, outcome_other (abandoned), outcome_failed, events_unavailable (no event reader), events_unreadable, prompt_text_missing, empty_transcript.",
			sharedSplitLimit,
			fmt.Sprintf("Version %d.", sessionTrajectoriesVersion),
		},
		Needs: []string{"S1"},
	}
}

func (r sessionTrajectories) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	born := takeawaysBySession(snap)
	for _, sess := range snap.Sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		set, reason := r.trajectorySet(sess)
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		events, err := snap.SessionEvents(ctx, sess, 0)
		switch {
		case errors.Is(err, domain.ErrUnsupported):
			snap.Skip(SkipEventsUnavailable)
			continue
		case errors.Is(err, domain.ErrNotFound) || errors.Is(err, dataset.ErrNotInSnapshot):
			snap.Skip(SkipEventsUnreadable)
			continue
		case err != nil:
			return fmt.Errorf("session-trajectories: session events: %w", err)
		}
		messages, truncated, reason := transcript(events)
		if reason != "" {
			snap.Skip(reason)
			continue
		}
		if err := emit(trajectoryExample(sess, set, messages, truncated, born[sessionGroupKey(sess.ProjectID, sess.NativeID)])); err != nil {
			return err
		}
	}
	return nil
}

func (r sessionTrajectories) trajectorySet(sess domain.Session) (string, string) {
	if sess.Capture != domain.CaptureFull {
		return "", SkipCaptureNotFull
	}
	switch domain.SessionOutcome(sess.Outcome) {
	case domain.SessionOutcomeSuccess, domain.SessionOutcomePartial:
		return trajectoryMainSet, ""
	case domain.SessionOutcomeFailed:
		if !r.includeFailed {
			return "", SkipOutcomeFailed
		}
		return trajectoryFailedSet, ""
	case "":
		return "", SkipNoOutcome
	default:
		return "", SkipOutcomeOther
	}
}

func trajectoryExample(sess domain.Session, set string, messages []domain.DatasetMessage, truncated bool, born []domain.Takeaway) domain.DatasetExample {
	sources := []domain.DatasetSourceRef{dataset.RefSession(sess)}
	lessons := make([]string, 0, len(born))
	for _, t := range born {
		sources = append(sources, dataset.RefTakeaway(t))
		lessons = append(lessons, lessonLine(t))
	}
	meta := map[string]string{metaProject: sess.ProjectID, metaOutcome: sess.Outcome, metaSet: set,
		metaHarness: sess.Harness}
	if len(lessons) > 0 {
		meta[metaTakeaways] = strings.Join(lessons, "\n")
	}
	if truncated {
		meta[metaTruncated] = "true"
	}
	variant := ""
	if set == trajectoryFailedSet {
		variant = trajectoryFailedSet
	}
	return domain.DatasetExample{
		Sources:   sources,
		Variant:   variant,
		GroupKeys: nonEmpty([]string{sessionGroupKey(sess.ProjectID, sess.NativeID)}),
		Messages:  messages,
		Meta:      meta,
	}
}

// takeawaysBySession maps project + session id to the accepted takeaways
// first produced in that session, in snapshot order.
func takeawaysBySession(snap *dataset.Snapshot) map[string][]domain.Takeaway {
	out := map[string][]domain.Takeaway{}
	for _, t := range snap.Takeaways {
		key := sessionGroupKey(t.ProjectID, t.Session)
		if key == "" || !usableTakeaway(snap, t) || strings.TrimSpace(t.Trigger) == "" || strings.TrimSpace(t.Recommendation) == "" {
			continue
		}
		out[key] = append(out[key], t)
	}
	return out
}

// lessonLine renders a takeaway as the session-start lessons do.
func lessonLine(t domain.Takeaway) string {
	if t.Polarity == domain.TakeawayNegative {
		return "avoid: " + oneLine(t.Trigger) + " -> " + oneLine(t.Recommendation)
	}
	return "do: " + oneLine(t.Recommendation)
}

// exchange is one user turn (observations of the previous tool calls, then
// prompts) and the tool calls that followed it.
type exchange struct {
	user  []string
	calls []string
}

func (x exchange) userText() string {
	var b strings.Builder
	for i, part := range x.user {
		if i > 0 {
			sep := "\n\n"
			if strings.HasPrefix(part, markerObservation) && strings.HasPrefix(x.user[i-1], markerObservation) {
				sep = "\n"
			}
			b.WriteString(sep)
		}
		b.WriteString(part)
	}
	return b.String()
}

// transcript turns the events into alternating user and assistant turns
// within the budgets. It reports whether a budget cut the session, or a skip
// reason.
func transcript(events []domain.SessionEvent) ([]domain.DatasetMessage, bool, string) {
	exchanges, reason := collectExchanges(events)
	if reason != "" {
		return nil, false, reason
	}
	exchanges = mergeShortPrompts(exchanges)
	turns := make([]domain.DatasetMessage, 0, 2*len(exchanges))
	for _, x := range exchanges {
		turns = append(turns, domain.DatasetMessage{Role: domain.DatasetRoleUser, Content: x.userText()},
			domain.DatasetMessage{Role: domain.DatasetRoleAssistant, Content: strings.Join(x.calls, "\n")})
	}
	turns, truncated := budgetTurns(turns)
	if len(turns) < 2 {
		return nil, false, SkipEmptyTranscript
	}
	return turns, truncated, ""
}

// collectExchanges groups the prompt and tool events. Brain memory calls and
// tool calls before the first prompt are left out; a trailing exchange
// without tool calls (and the observations it would carry) is dropped.
func collectExchanges(events []domain.SessionEvent) ([]exchange, string) {
	var out []exchange
	var cur *exchange
	var observations []string
	for _, e := range events {
		switch e.Kind {
		case domain.SessionEventPrompt:
			text := strings.TrimSpace(normalizeNewlines(e.Text))
			if text == "" {
				return nil, SkipPromptTextMissing
			}
			if cur != nil && len(cur.calls) > 0 {
				out = append(out, *cur)
				cur = &exchange{user: observations}
				observations = nil
			}
			if cur == nil {
				cur = &exchange{}
			}
			cur.user = append(cur.user, text)
		case domain.SessionEventTool:
			if cur == nil || isBrainMemoryCall(e.Tool, e.Target) {
				continue
			}
			cur.calls = append(cur.calls, toolCall(e))
			if obs := observation(e); obs != "" {
				observations = append(observations, obs)
			}
		}
	}
	if cur != nil && len(cur.calls) > 0 {
		out = append(out, *cur)
	}
	return out, ""
}

// mergeShortPrompts merges an exchange whose user turn is shorter than
// trajectoryMinPromptRunes, so that an observation never precedes the
// assistant turn that made its call:
//   - in the middle, its user text joins the next user turn and its tool
//     calls the previous assistant turn;
//   - when it is the last, its prompts join the previous user turn and its
//     calls the previous assistant turn; the observations it carried come
//     after the last assistant turn and are dropped;
//   - when it is the first, it merges forward only when the next user turn
//     holds no observation of its calls; otherwise it is dropped with its
//     calls and their observations.
//
// A single exchange that stays short is returned as none (empty_transcript).
func mergeShortPrompts(xs []exchange) []exchange {
	for i := 0; i < len(xs) && len(xs) > 1; {
		if !xs[i].short() {
			i++
			continue
		}
		switch {
		case i > 0 && i+1 < len(xs):
			xs[i+1].user = append(slices.Clone(xs[i].user), xs[i+1].user...)
			xs[i-1].calls = append(xs[i-1].calls, xs[i].calls...)
		case i > 0:
			xs[i-1].user = append(xs[i-1].user, prompts(xs[i].user)...)
			xs[i-1].calls = append(xs[i-1].calls, xs[i].calls...)
		case len(prompts(xs[1].user)) == len(xs[1].user):
			xs[1].user = append(slices.Clone(xs[0].user), xs[1].user...)
			xs[1].calls = append(slices.Clone(xs[0].calls), xs[1].calls...)
		default:
			xs[1].user = prompts(xs[1].user)
		}
		xs = slices.Delete(xs, i, i+1)
		i = max(i-1, 0)
	}
	if len(xs) == 1 && xs[0].short() {
		return nil
	}
	return xs
}

// short reports an exchange whose prompts, observations aside, are shorter
// than trajectoryMinPromptRunes.
func (x exchange) short() bool {
	return utf8.RuneCountInString(strings.TrimSpace(strings.Join(prompts(x.user), "\n\n"))) < trajectoryMinPromptRunes
}

// prompts returns the parts of a user turn that are not observations.
func prompts(user []string) []string {
	out := make([]string, 0, len(user))
	for _, part := range user {
		if !strings.HasPrefix(part, markerObservation) {
			out = append(out, part)
		}
	}
	return out
}

// toolCall renders one tool call for the assistant turn.
func toolCall(e domain.SessionEvent) string {
	line := markerTool + " " + oneLine(e.Tool)
	if target := oneLine(e.Target); target != "" {
		line += ": " + cutAtWord(target, trajectoryTargetRunes, markerCut)
	}
	return line
}

// observation renders the result of a tool call for the next user turn, or
// "" when the harness did not report one.
func observation(e domain.SessionEvent) string {
	switch {
	case e.Failed():
		line := markerObservation + " " + oneLine(e.Tool) + " " + statusFailed
		if out := oneLine(e.Output); out != "" {
			line += ": " + cutAtWord(out, trajectoryOutputRunes, markerCut)
		}
		return line
	case e.OK != nil:
		return markerObservation + " " + oneLine(e.Tool) + " " + statusOK
	default:
		return ""
	}
}

// budgetTurns cuts each turn to trajectoryTurnRunes and keeps turns from the
// start while the turn count and the rune total fit, ending on an assistant
// turn.
func budgetTurns(turns []domain.DatasetMessage) ([]domain.DatasetMessage, bool) {
	truncated := false
	total := 0
	var out []domain.DatasetMessage
	for _, t := range turns {
		if utf8.RuneCountInString(t.Content) > trajectoryTurnRunes {
			t.Content = cutAtWord(t.Content, trajectoryTurnRunes, markerCut)
			truncated = true
		}
		n := utf8.RuneCountInString(t.Content)
		if len(out) == trajectoryMaxMessages || total+n > trajectoryMaxRunes {
			truncated = true
			break
		}
		total += n
		out = append(out, t)
	}
	if n := len(out); n > 0 && out[n-1].Role == domain.DatasetRoleUser {
		out = out[:n-1]
	}
	return out, truncated
}
