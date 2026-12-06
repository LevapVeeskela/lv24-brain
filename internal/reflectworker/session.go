package reflectworker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/ports"
	"github.com/levapveeskela/lv24-brain/internal/takeawaysview"
)

// minWorkableInputTokens is the smallest max_input_tokens that is a
// workable configuration. Below it, a session whose minimal request (the
// instructions and the pack with no event) does not fit is a configuration
// error that stops the pass; at or above it, such a session is too large and
// is settled as a failure without a call.
const minWorkableInputTokens = 4000

// reflectOn handles one candidate. It returns the session's report and, when
// the pass must stop, the reason and (for a provider-wide or store-wide
// failure) the error. An error tied to the session only is reported in the
// session's result and never stops the pass.
func (r *run) reflectOn(ctx context.Context, candidate app.ReflectionCandidate) (SessionReport, StopReason, error) {
	report := SessionReport{SessionID: candidate.SessionID, ProjectID: candidate.ProjectID, Result: ResultPending}
	if r.worker.opts.RetryFailed {
		r.reopen(candidate.SessionID)
	}
	request, found, fits, code := r.request(ctx, candidate)
	switch {
	case code != "":
		return r.sessionError(ctx, report, code)
	case !found:
		report.Result = ResultSkipped
		return report, "", nil
	case !fits:
		return r.doesNotFit(ctx, report)
	}
	for r.entry(candidate.SessionID).Failures < maxAnswersPerSession {
		response, stop, err := r.generate(ctx, request, &report)
		if stop != "" {
			return report, stop, err
		}
		if errors.Is(err, errRequestRefused) {
			return r.refused(report, err)
		}
		var parsed answer
		if err == nil {
			parsed, err = parseAnswer(response.Text)
		}
		if err == nil {
			var done bool
			done, stop, err = r.submit(ctx, candidate, parsed, r.modelName(response.Model), &report)
			if stop != "" || done {
				return report, stop, err
			}
		}
		if err := r.recordFailure(candidate.SessionID); err != nil {
			return report, StopError, err
		}
	}
	return r.settleFailed(ctx, report)
}

// doesNotFit handles a session whose minimal request exceeds the input
// budget: with a budget below minWorkableInputTokens the configuration is
// at fault and the pass stops (no marker, no state change); otherwise the
// session is settled as a failure without a call.
func (r *run) doesNotFit(ctx context.Context, report SessionReport) (SessionReport, StopReason, error) {
	if budget := r.worker.opts.Reflection.Provider.EffectiveMaxInputTokens(); budget < minWorkableInputTokens {
		return report, StopProviderMisconfigured, fmt.Errorf(
			"reflection worker: reflection.provider.max_input_tokens is %d, too small for a reflection request; raise it to at least %d",
			budget, minWorkableInputTokens)
	}
	return r.settleFailed(ctx, report)
}

// refused handles a 4xx refusal: the cause may be the configuration, so the
// session is neither retried nor settled now. A later answer in this run
// confirms it as session-specific (confirmRefusals); a second refusal while
// one is unconfirmed stops the run and touches neither. A refusal still
// unconfirmed at the end of the pass puts the session off (backOffRefusals).
func (r *run) refused(report SessionReport, err error) (SessionReport, StopReason, error) {
	if len(r.unconfirmed) > 0 {
		return report, StopProviderRefusing, err
	}
	report.Result = ResultRefused
	return report, "", nil
}

// confirmRefusals settles the sessions refused earlier in this run once a
// later request got an answer past the provider: their refusal was about
// their own data. The answer also ends the run-level refusal backoff.
func (r *run) confirmRefusals(ctx context.Context) error {
	changed := r.state.Refusing != (runBackoff{})
	r.state.Refusing = runBackoff{}
	for _, index := range r.unconfirmed {
		session := &r.report.Sessions[index]
		r.settle(session.SessionID)
		changed = true
		session.Result = ResultFailed
		r.markBestEffort(ctx, session)
	}
	r.unconfirmed = nil
	if !changed {
		return nil
	}
	return r.save()
}

// backOffRefusals puts off the sessions whose 4xx refusal no answer of this
// pass confirmed: the n-th refusal waits min(1h * 2^(n-1), 24h), and the
// maxRefusalsPerSession-th settles the session.
func (r *run) backOffRefusals(ctx context.Context) error {
	if len(r.unconfirmed) == 0 {
		return nil
	}
	now := r.worker.opts.Now().UTC()
	for _, index := range r.unconfirmed {
		session := &r.report.Sessions[index]
		entry := r.entry(session.SessionID)
		entry.Refusals++
		entry.At = now
		entry.NextTry = now.Add(backoffDelay(entry.Refusals))
		r.state.Sessions[session.SessionID] = entry
		if entry.Refusals >= maxRefusalsPerSession {
			r.settle(session.SessionID)
			session.Result = ResultFailed
			r.markBestEffort(ctx, session)
		}
	}
	r.unconfirmed = nil
	return r.save()
}

// backOffRun starts or extends the run-level backoff after a pass stopped
// with provider_refusing. The sessions of the pass are left as they were.
func (r *run) backOffRun() error {
	now := r.worker.opts.Now().UTC()
	r.state.Refusing.Count++
	r.state.Refusing.Until = now.Add(backoffDelay(r.state.Refusing.Count))
	r.report.RetryAt = r.state.Refusing.Until
	r.unconfirmed = nil
	return r.save()
}

// request builds the provider request of a candidate: the same pack as
// brain_reflect(prepare) plus the excerpt of its event log. found is false
// when the session record is gone; code names the step that failed.
func (r *run) request(ctx context.Context, candidate app.ReflectionCandidate) (ports.TextRequest, bool, bool, string) {
	opts := r.worker.opts
	pack, err := opts.App.PrepareReflection(ctx, app.ReflectionPackOptions{
		ReflectionSessionRef: r.ref(candidate), Events: opts.Events,
	})
	if err != nil {
		return ports.TextRequest{}, false, false, ErrorCodePack
	}
	if !pack.SessionFound {
		return ports.TextRequest{}, false, false, ""
	}
	events, err := opts.Events.ReadSessionEvents(ctx, candidate.SessionID, domain.MaxSessionEvents)
	if err != nil {
		return ports.TextRequest{}, false, false, ErrorCodeEvents
	}
	request, fits, err := buildRequest(pack, events, opts.Reflection.EffectiveMaxPerSession(),
		opts.Reflection.Provider.EffectiveMaxInputTokens())
	if err != nil {
		return ports.TextRequest{}, false, false, ErrorCodeRequest
	}
	return request, true, fits, ""
}

func (r *run) ref(candidate app.ReflectionCandidate) app.ReflectionSessionRef {
	return app.ReflectionSessionRef{
		ProjectID: candidate.ProjectID, SessionID: candidate.SessionID, Harness: candidate.Harness,
		Machine: r.worker.opts.Machine,
	}
}

// generate makes one provider call within the daily budget. The call is
// counted and the count saved before it is made (a blocked redirect still
// reached the configured host, so it counts too). A call the worker may
// retry (a filtered 2xx refusal, bad_response, a truncated answer) returns an
// error wrapping errUnusableAnswer and no stop reason; a 4xx refusal returns
// errRequestRefused.
func (r *run) generate(ctx context.Context, request ports.TextRequest, report *SessionReport) (ports.TextResponse, StopReason, error) {
	if r.state.Calls >= r.worker.budgetLimit() {
		return ports.TextResponse{}, StopBudgetExhausted, nil
	}
	if r.generator == nil {
		generator, err := r.worker.opts.Generator(ctx)
		if err != nil {
			return ports.TextResponse{}, providerStop(ctx, err), fmt.Errorf("reflection worker: provider: %w", err)
		}
		r.generator = generator
	}
	r.state.Calls++
	if err := r.save(); err != nil {
		r.state.Calls--
		return ports.TextResponse{}, StopError, err
	}
	report.Calls++
	response, err := r.generator.Generate(ctx, request)
	kind := ports.GeneratorErrorKindOf(err)
	if kind == ports.GeneratorRefused && !answeredRefusal(err) {
		return ports.TextResponse{}, "", fmt.Errorf("%w: session %s", errRequestRefused, report.SessionID)
	}
	if err != nil && kind != ports.GeneratorRefused && kind != ports.GeneratorBadResponse {
		return ports.TextResponse{}, providerStop(ctx, err), fmt.Errorf("reflection worker: session %s: %w", report.SessionID, err)
	}
	// The provider answered (2xx): earlier refusals of this run were about
	// their sessions, and the provider is not refusing everything.
	if confirmErr := r.confirmRefusals(ctx); confirmErr != nil {
		return ports.TextResponse{}, StopError, confirmErr
	}
	if err != nil {
		return ports.TextResponse{}, "", fmt.Errorf("%w: provider %s", errUnusableAnswer, kind)
	}
	if response.Truncated {
		return ports.TextResponse{}, "", fmt.Errorf("%w: the answer was cut at the output limit", errUnusableAnswer)
	}
	return response, "", nil
}

// errRequestRefused is a refusal with a 4xx (or no) status: the request or
// the configuration, which one is not known yet.
var errRequestRefused = errors.New("reflection worker: the provider refused the request")

// answeredRefusal reports a refusal that came with a 2xx status: the
// provider answered and filtered the content, which is about the session.
func answeredRefusal(err error) bool {
	var generatorErr *ports.GeneratorError
	return errors.As(err, &generatorErr) && generatorErr.Status >= 200 && generatorErr.Status < 300
}

// providerStop maps a failed provider call or build to the reason the run
// stops for.
func providerStop(ctx context.Context, err error) StopReason {
	switch ports.GeneratorErrorKindOf(err) {
	case ports.GeneratorUnavailable:
		return StopProviderUnavailable
	case ports.GeneratorUnauthorized:
		return StopProviderUnauthorized
	case ports.GeneratorBlocked:
		return StopProviderBlocked
	case ports.GeneratorMisconfigured:
		return StopProviderMisconfigured
	}
	if ctx.Err() != nil {
		return StopCanceled
	}
	return StopError
}

// submit stores a usable answer with origin worker. done is true when the
// session needs no further call in this pass: reflected, skipped because
// the agent reflected meanwhile, or failed in a way a new answer would not
// fix. A validation refusal of the whole call (too many items, a bad outcome
// note) is an unusable answer: done false, an error wrapping
// errUnusableAnswer. Every other failure is tied to the session and never
// stops the pass; only a state write does.
func (r *run) submit(ctx context.Context, candidate app.ReflectionCandidate, parsed answer, model string,
	report *SessionReport) (bool, StopReason, error) {
	opts := r.worker.opts
	// The agent may have reflected while the provider answered: then the
	// worker's answer is dropped and nothing is written.
	current, err := opts.App.GetSession(ctx, candidate.ProjectID, candidate.SessionID)
	if err != nil {
		*report, _, err = r.sessionError(ctx, *report, ErrorCodeSession)
		return true, stopOf(err), err
	}
	if current.Outcome != "" {
		return true, "", r.skipReflected(report)
	}
	result, err := opts.App.SubmitReflection(ctx, app.ReflectSubmitOptions{
		ReflectionSessionRef: r.ref(candidate),
		Outcome:              domain.SessionOutcome(parsed.Outcome),
		OutcomeNote:          parsed.OutcomeNote,
		Takeaways:            takeawaysview.Submissions(parsed.Takeaways),
		// Trusted: only the worker submits as worker.
		Origin: domain.TakeawayOriginWorker,
		Model:  model,
	})
	countItems(result, report)
	written := report.Created+report.Reinforced > 0
	switch {
	case err == nil:
	case submitCode(err) == app.ReflectCodeAlreadyReflected:
		return true, "", r.skipReflected(report)
	case written:
		// Takeaways are stored: another call would only repeat them.
		err := r.settleWritten(ctx, report)
		return true, stopOf(err), err
	case errors.Is(err, domain.ErrValidation) && len(result.Items) == 0:
		return false, "", fmt.Errorf("%w: the submit refused the call", errUnusableAnswer)
	default:
		*report, _, err = r.sessionError(ctx, *report, ErrorCodeSubmit)
		return true, stopOf(err), err
	}
	report.Result, report.OutcomeStored = ResultReflected, result.OutcomeStored
	if result.OutcomeStored || result.OutcomeSkipped == app.ReflectOutcomeHasOutcome {
		// The record holds an outcome now: the session is no candidate.
		r.forget(candidate.SessionID)
		return true, "", r.save()
	}
	// Without a stored outcome the session would stay a candidate: settle it.
	r.settle(candidate.SessionID)
	if err := r.save(); err != nil {
		return true, StopError, err
	}
	r.markBestEffort(ctx, report)
	return true, "", nil
}

// submitCode is the stable code of a call-level submit refusal.
func submitCode(err error) app.ReflectRefusalCode {
	var callErr *app.ReflectCallError
	if errors.As(err, &callErr) {
		return callErr.Code
	}
	return ""
}

// stopOf turns a state-write error into the stop of the pass.
func stopOf(err error) StopReason {
	if err != nil {
		return StopError
	}
	return ""
}

// skipReflected drops the answer of a session the agent reflected on.
func (r *run) skipReflected(report *SessionReport) error {
	report.Result = ResultSkipped
	r.forget(report.SessionID)
	return r.save()
}

// settleWritten settles a session whose submit failed after takeaways were
// stored (for example the outcome write): the session is reported as an
// error and never called again. Only a state write failure is returned.
func (r *run) settleWritten(ctx context.Context, report *SessionReport) error {
	report.Result, report.Error = ResultError, ErrorCodeWrittenSubmit
	entry := r.entry(report.SessionID)
	entry.Errors++
	r.state.Sessions[report.SessionID] = entry
	r.settle(report.SessionID)
	if err := r.save(); err != nil {
		return err
	}
	r.markBestEffort(ctx, report)
	report.Result, report.Error = ResultError, ErrorCodeWrittenSubmit
	return nil
}

func countItems(result app.ReflectSubmitResult, report *SessionReport) {
	for _, item := range result.Items {
		switch item.Status {
		case app.ReflectItemCreated:
			report.Created++
		case app.ReflectItemReinforced:
			report.Reinforced++
		case app.ReflectItemRefused:
			report.Refused++
		}
	}
}

// maxModelBytes mirrors the domain limit of takeaway.model.
const maxModelBytes = 256

// unknownModel is the model name of last resort; it passes validation.
const unknownModel = "unknown-model"

// modelName is the model a takeaway records: the name the provider
// reported, else the configured model, else unknownModel, whichever is the
// first that passes the takeaway.model rule.
func (r *run) modelName(reported string) string {
	for _, name := range []string{reported, r.worker.opts.Reflection.Provider.Model} {
		if name = strings.TrimSpace(name); validModelName(name) {
			return name
		}
	}
	return unknownModel
}

func validModelName(name string) bool {
	return name != "" && len(name) <= maxModelBytes && utf8.ValidString(name) &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

// entry is the state record of a session (zero when there is none).
func (r *run) entry(id string) sessionState { return r.state.Sessions[id] }

// reopen clears what keeps a session from a call, for --retry-failed: the
// failure count, the wait and the settled flag. The refusal and error
// counts stay.
func (r *run) reopen(id string) {
	entry, ok := r.state.Sessions[id]
	if !ok {
		return
	}
	entry.Failures, entry.NextTry, entry.Settled = 0, time.Time{}, false
	r.state.Sessions[id] = entry
}

// settle marks a session settled in the state (not saved yet).
func (r *run) settle(id string) {
	entry := r.entry(id)
	entry.Settled, entry.NextTry, entry.At = true, time.Time{}, r.worker.opts.Now().UTC()
	r.state.Sessions[id] = entry
}

// forget drops the state record of a session that is no candidate anymore.
func (r *run) forget(id string) { delete(r.state.Sessions, id) }

func (r *run) save() error { return saveState(r.worker.statePath(), r.state) }

// recordFailure counts one unusable answer of a session in the state.
func (r *run) recordFailure(id string) error {
	entry := r.entry(id)
	entry.Failures++
	entry.At = r.worker.opts.Now().UTC()
	r.state.Sessions[id] = entry
	return r.save()
}

// sessionError reports an error tied to one session (code only) and counts
// it; the maxErrorsPerSession-th settles the session. Only a state write
// failure stops the pass.
func (r *run) sessionError(ctx context.Context, report SessionReport, code string) (SessionReport, StopReason, error) {
	report.Result, report.Error = ResultError, code
	entry := r.entry(report.SessionID)
	entry.Errors++
	entry.At = r.worker.opts.Now().UTC()
	r.state.Sessions[report.SessionID] = entry
	if entry.Errors >= maxErrorsPerSession {
		r.settle(report.SessionID)
	}
	if err := r.save(); err != nil {
		return report, StopError, err
	}
	if entry.Errors >= maxErrorsPerSession {
		r.markBestEffort(ctx, &report)
		report.Result, report.Error = ResultError, code
	}
	return report, "", nil
}

// settleFailed settles a session that will not get another call: the state
// first (enough to skip it), then the reflection_failed marker. A marker
// that cannot be appended (a full log, a read-only log) leaves the session
// settled in the state and reports it as an error.
func (r *run) settleFailed(ctx context.Context, report SessionReport) (SessionReport, StopReason, error) {
	r.settle(report.SessionID)
	if err := r.save(); err != nil {
		return report, StopError, err
	}
	report.Result = ResultFailed
	r.markBestEffort(ctx, &report)
	return report, "", nil
}

// markBestEffort appends the reflection_failed marker to a settled session;
// a failure turns the report into an error with code marker.
func (r *run) markBestEffort(ctx context.Context, report *SessionReport) {
	marker := domain.SessionEvent{At: r.worker.opts.Now().UTC(), Kind: domain.SessionEventReflectionFailed}
	if err := r.worker.opts.Events.AppendSessionEvent(ctx, report.SessionID, marker); err != nil {
		report.Result, report.Error = ResultError, ErrorCodeMarker
	}
}
