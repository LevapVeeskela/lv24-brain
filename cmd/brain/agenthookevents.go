package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app"
	"github.com/levapveeskela/lv24-brain/internal/config"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// Internal hook events that "brain agents sync --hooks-events" selects, in
// the order the flag documents them (spec S1 §6.1, §6.4).
const (
	hookEventStart        = "start"
	hookEventEnd          = "end"
	hookEventCompact      = "compact"
	hookEventStop         = "stop"
	hookEventPrompt       = "prompt"
	hookEventTool         = "tool"
	hookEventSubagentStop = "subagent_stop"
)

// agentHookEventNames is every selectable internal event, in canonical order.
var agentHookEventNames = []string{
	hookEventStart, hookEventEnd, hookEventCompact, hookEventStop,
	hookEventPrompt, hookEventTool, hookEventSubagentStop,
}

// agentHookLegacyEvents is the footprint of an install made before the
// session events existed: only start and end.
var agentHookLegacyEvents = []string{hookEventStart, hookEventEnd}

// openCodeHookEvents are the events the OpenCode plugin can send. OpenCode
// has no stop or sub-agent stop signal of its own: session.idle keeps
// running `session end`.
var openCodeHookEvents = []string{hookEventStart, hookEventEnd, hookEventCompact, hookEventPrompt, hookEventTool}

// parseAgentHookEvents reads the comma list of --hooks-events. Names are
// trimmed and deduplicated; the result is in canonical order. An empty list
// or an unknown name is an error.
func parseAgentHookEvents(value string) ([]string, error) {
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if !slices.Contains(agentHookEventNames, name) {
			return nil, fmt.Errorf("unknown hook event %q (want %s)", name, strings.Join(agentHookEventNames, ","))
		}
		seen[name] = true
	}
	if len(seen) == 0 {
		return nil, fmt.Errorf("no hook events given (want a comma list of %s)", strings.Join(agentHookEventNames, ","))
	}
	return canonicalHookEvents(func(name string) bool { return seen[name] }), nil
}

// canonicalHookEvents returns the selectable events keep accepts, in order.
func canonicalHookEvents(keep func(string) bool) []string {
	out := []string{}
	for _, name := range agentHookEventNames {
		if keep(name) {
			out = append(out, name)
		}
	}
	return out
}

// defaultAgentHookEvents is the event set a capture level needs: every
// event from metadata up; at off only start (context) and end (handoff),
// which work without session capture.
func defaultAgentHookEvents(level domain.CaptureLevel) []string {
	if level == domain.CaptureOff {
		return slices.Clone(agentHookLegacyEvents)
	}
	return slices.Clone(agentHookEventNames)
}

// hostHookEvents is the part of events a host can install, in canonical order.
func hostHookEvents(t agentHookTarget, events []string) []string {
	return canonicalHookEvents(func(name string) bool {
		return slices.Contains(events, name) && hostSupportsHookEvent(t, name)
	})
}

func hostSupportsHookEvent(t agentHookTarget, name string) bool {
	if t.host == "opencode" {
		return slices.Contains(openCodeHookEvents, name)
	}
	return slices.ContainsFunc(t.allSpecs, func(s agentHookSpec) bool { return s.internal == name })
}

// specsForHookEvents keeps the specs whose internal event is in events.
func specsForHookEvents(all []agentHookSpec, events []string) []agentHookSpec {
	var out []agentHookSpec
	for _, spec := range all {
		if slices.Contains(events, spec.internal) {
			out = append(out, spec)
		}
	}
	return out
}

// removeBrainHook deletes brain's own hook for spec (recognised by its
// marker) from the event's groups. A group left without hooks and an event
// left without groups are removed too; foreign hooks are never touched. It
// reports whether anything changed.
func removeBrainHook(root *jObj, spec agentHookSpec) bool {
	hooks, ok := root.vals["hooks"].(*jObj)
	if !ok {
		return false
	}
	groups, ok := hooks.vals[spec.event].(jArr)
	if !ok {
		return false
	}
	changed := false
	kept := jArr{}
	for _, g := range groups {
		group, ok := g.(*jObj)
		inner, isArr := jArr(nil), false
		if ok {
			inner, isArr = group.vals["hooks"].(jArr)
		}
		if !isArr {
			kept = append(kept, g)
			continue
		}
		remaining := jArr{}
		for _, h := range inner {
			if isBrainHookEntry(h, spec) {
				changed = true
				continue
			}
			remaining = append(remaining, h)
		}
		switch {
		case len(remaining) == len(inner):
			kept = append(kept, g)
		case len(remaining) > 0:
			group.set("hooks", remaining)
			kept = append(kept, g)
		}
	}
	if !changed {
		return false
	}
	if len(kept) == 0 {
		hooks.remove(spec.event)
	} else {
		hooks.set(spec.event, kept)
	}
	return true
}

func isBrainHookEntry(h any, spec agentHookSpec) bool {
	hook, ok := h.(*jObj)
	if !ok {
		return false
	}
	command, ok := hook.vals["command"].(jStr)
	return ok && isBrainHookCommand(string(command), spec)
}

// agentHookSubcommands are the `brain session` subcommands a hook runs.
var agentHookSubcommands = []string{"start", "end", "event"}

// isBrainHookCommand reports whether command is brain's own hook for spec:
// it invokes the brain binary (first token, quoted or not, with base name
// brain or brain.exe) and carries the marker " session <sub> --hook <host>"
// followed by whitespace or the end of the command. A wrapper script, a
// chained command ("foo && brain ...") or a longer host name never matches,
// so brain never rewrites or removes it.
func isBrainHookCommand(command string, spec agentHookSpec) bool {
	return isBrainInvocation(command) && hasHookMarker(command, agentHookMarker(spec))
}

// isBrainHostCommand reports whether command is any brain hook of host.
func isBrainHostCommand(command, host string) bool {
	if !isBrainInvocation(command) {
		return false
	}
	for _, sub := range agentHookSubcommands {
		if hasHookMarker(command, agentHookMarker(agentHookSpec{subcmd: sub, agent: host})) {
			return true
		}
	}
	return false
}

// isBrainInvocation reports whether the first token of command, quoted or
// not, is a brain binary (see isBrainBinaryName).
func isBrainInvocation(command string) bool {
	rest := strings.TrimLeft(command, " \t")
	var first string
	if quote := rest[:min(1, len(rest))]; quote == `"` || quote == "'" {
		end := strings.Index(rest[1:], quote)
		if end < 0 {
			return false
		}
		first = rest[1 : 1+end]
	} else {
		first = rest
		if i := strings.IndexAny(rest, " \t"); i >= 0 {
			first = rest[:i]
		}
	}
	return isBrainBinaryName(first[strings.LastIndexAny(first, `/\`)+1:])
}

// isBrainBinaryName reports whether base is the name of a brain binary.
// Compared case-insensitively without ".exe", it is "brain" (installer, npm,
// the Desktop sidecar once bundled), starts with "brain_" (release assets
// brain_<version>_<os>_<arch>) or "brain-" (the Desktop sidecar before
// bundling, brain-<target-triple>), or it is the running executable, which
// writes its own path into the hooks whatever it is called.
func isBrainBinaryName(base string) bool {
	name := strings.TrimSuffix(strings.ToLower(base), ".exe")
	switch {
	case name == "brain", strings.HasPrefix(name, "brain_"), strings.HasPrefix(name, "brain-"):
		return true
	}
	return runningBinaryName != "" && strings.EqualFold(base, runningBinaryName)
}

// runningBinaryName is the base name of the running executable, or "".
var runningBinaryName = func() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Base(exe)
}()

// hasHookMarker reports whether marker occurs in command followed by
// whitespace or the end of the string.
func hasHookMarker(command, marker string) bool {
	for from := 0; from < len(command); {
		i := strings.Index(command[from:], marker)
		if i < 0 {
			return false
		}
		end := from + i + len(marker)
		if end == len(command) || command[end] == ' ' || command[end] == '\t' {
			return true
		}
		from += i + 1
	}
	return false
}

// brainHookLines returns "event\x00command" for every brain hook of one host
// in a parsed JSON hook file.
func brainHookLines(root *jObj, host string) []string {
	hooks, ok := root.vals["hooks"].(*jObj)
	if !ok {
		return nil
	}
	var lines []string
	for _, event := range hooks.keys {
		groups, ok := hooks.vals[event].(jArr)
		if !ok {
			continue
		}
		for _, g := range groups {
			group, ok := g.(*jObj)
			if !ok {
				continue
			}
			inner, ok := group.vals["hooks"].(jArr)
			if !ok {
				continue
			}
			for _, h := range inner {
				hook, ok := h.(*jObj)
				if !ok {
					continue
				}
				command, ok := hook.vals["command"].(jStr)
				if !ok || !isBrainHostCommand(string(command), host) {
					continue
				}
				lines = append(lines, event+"\x00"+string(command))
			}
		}
	}
	return lines
}

// specInstalled reports whether a brain hook for spec exists among lines, and
// whether one exists with exactly the wanted command.
func specInstalled(lines []string, spec agentHookSpec, command string) (found, exact bool) {
	for _, line := range lines {
		event, cmd, _ := strings.Cut(line, "\x00")
		if event != spec.event || !isBrainHookCommand(cmd, spec) {
			continue
		}
		found = true
		if cmd == command {
			exact = true
		}
	}
	return found, exact
}

// installedHookEvents lists the internal events that have at least one brain
// hook among lines, in canonical order.
func installedHookEvents(all []agentHookSpec, lines []string) []string {
	return canonicalHookEvents(func(name string) bool {
		for _, spec := range all {
			if spec.internal != name {
				continue
			}
			if found, _ := specInstalled(lines, spec, ""); found {
				return true
			}
		}
		return false
	})
}

// agentHookEventReport says, per host, which events a sync installs (new or
// refreshed), finds already present, removes, or cannot install.
type agentHookEventReport struct {
	installed   []string
	present     []string
	removed     []string
	unsupported []string
	// kept marks a recorded --hooks-events subset reused by a sync without
	// the flag.
	kept bool
}

// planHookEventReport compares the current file (orig, nil when missing) with
// the selected events. It reads only; a file that does not parse yields an
// empty report (the plan reports the parse error).
func planHookEventReport(t agentHookTarget, orig []byte, exe, cfg string, events []string) agentHookEventReport {
	var report agentHookEventReport
	body, _ := stripUTF8BOM(orig)
	installed, exact := currentHookEvents(t, body, exe, cfg)
	for _, name := range agentHookEventNames {
		selected := slices.Contains(events, name)
		switch {
		case selected && !hostSupportsHookEvent(t, name):
			report.unsupported = append(report.unsupported, name)
		case selected && exact[name]:
			report.present = append(report.present, name)
		case selected:
			report.installed = append(report.installed, name)
		case slices.Contains(installed, name):
			report.removed = append(report.removed, name)
		}
	}
	return report
}

// currentHookEvents returns the events brain hooks already cover in a file
// and, per event, whether every one of its hooks already has the wanted
// command.
func currentHookEvents(t agentHookTarget, body []byte, exe, cfg string) ([]string, map[string]bool) {
	exact := map[string]bool{}
	if t.host == "opencode" {
		events := openCodePluginEvents(body)
		upToDate := bytes.Equal(normalizeOpenCodePlugin(body), openCodePluginRendered(exe, cfg, events))
		for _, name := range events {
			exact[name] = upToDate
		}
		return events, exact
	}
	root, err := parseJSONObject(body)
	if err != nil {
		return nil, exact
	}
	lines := brainHookLines(root, t.host)
	for _, name := range agentHookEventNames {
		specs := specsForHookEvents(t.allSpecs, []string{name})
		ok := len(specs) > 0
		for _, spec := range specs {
			if _, hit := specInstalled(lines, spec, brainHookCommand(exe, cfg, spec)); !hit {
				ok = false
			}
		}
		exact[name] = ok
	}
	return installedHookEvents(t.allSpecs, lines), exact
}

// openCodeEventsLine matches the rendered event list of the OpenCode plugin.
var openCodeEventsLine = regexp.MustCompile(`(?m)^const BRAIN_HOOK_EVENTS = "([a-z_,]*)";`)

// openCodeEventsPlaceholderLine is the event list of a plugin copied without
// replacing __BRAIN_HOOK_EVENTS__ (installers before 0.30 replaced only the
// binary and config). The plugin then enables every event.
var openCodeEventsPlaceholderLine = []byte(`const BRAIN_HOOK_EVENTS = "__BRAIN_HOOK_EVENTS__";`)

// normalizeOpenCodePlugin rewrites an unreplaced event placeholder to the
// full event list it stands for, so status and sync compare an installer copy
// with the plugin brain renders for every event.
func normalizeOpenCodePlugin(body []byte) []byte {
	full := []byte(`const BRAIN_HOOK_EVENTS = "` + strings.Join(openCodeHookEvents, ",") + `";`)
	return bytes.Replace(body, openCodeEventsPlaceholderLine, full, 1)
}

// openCodePluginEvents reads the event list of an installed plugin. An
// unreplaced placeholder means every OpenCode event. A brain plugin without
// the list predates the session events and sends start and end only; a
// missing or foreign file sends nothing.
func openCodePluginEvents(body []byte) []string {
	body = normalizeOpenCodePlugin(body)
	if match := openCodeEventsLine.FindSubmatch(body); match != nil {
		listed := strings.Split(string(match[1]), ",")
		return canonicalHookEvents(func(name string) bool { return slices.Contains(listed, name) })
	}
	text := string(body)
	if strings.Contains(text, "brain") && strings.Contains(text, `"end"`) && strings.Contains(text, "session") {
		return slices.Clone(agentHookLegacyEvents)
	}
	return []string{}
}

// writeHookEventReport prints one line per processed host. In check mode the
// changes are prefixed with "would".
func writeHookEventReport(w io.Writer, host string, r agentHookEventReport, check bool) {
	verb := func(word string) string {
		if check {
			return "would " + word
		}
		return word
	}
	var parts []string
	add := func(label string, names []string) {
		if len(names) > 0 {
			parts = append(parts, label+" "+strings.Join(names, ","))
		}
	}
	add(verb("install"), r.installed)
	add("present", r.present)
	add(verb("remove"), r.removed)
	add("not supported by "+host, r.unsupported)
	if len(parts) > 0 {
		fmt.Fprintf(w, "  %s events: %s\n", host, strings.Join(parts, "; "))
	}
	if r.kept {
		fmt.Fprintf(w, "  %s events: kept the set chosen earlier with --hooks-events; "+
			"pass --hooks-events default to return to the capture.level default\n", host)
	}
}

// agentHookRefreshCommand is the exact command that refreshes one host.
func agentHookRefreshCommand(host string) string {
	return "brain agents sync --hooks --host " + host
}

// hookEventsOutdatedDetail describes an install that is missing events. A
// host without a recorded event set and with nothing beyond the legacy
// start/end footprint predates the session events; anything else is an
// incomplete install of a recorded set.
func hookEventsOutdatedDetail(host string, recorded bool, missing []string) (string, string) {
	if !recorded && !slices.ContainsFunc(missing, func(name string) bool {
		return slices.Contains(agentHookLegacyEvents, name)
	}) {
		return fmt.Sprintf("predates the session hook events (missing %s); refresh with: %s",
			strings.Join(missing, ","), agentHookRefreshCommand(host)), hookProblemOutdated
	}
	return fmt.Sprintf("incomplete (missing %s); run %s", strings.Join(missing, ","), agentHookRefreshCommand(host)),
		hookProblemIncomplete
}

// notCapturedNote names the events the capture-level default would install
// on a host that its recorded event set leaves out. It is informational: a
// deliberate subset is not a problem and changes no exit code.
func notCapturedNote(t agentHookTarget, rec agentHookTrustRecord, defaults []string) string {
	if rec.Events == nil {
		return ""
	}
	var left []string
	for _, name := range hostHookEvents(t, defaults) {
		if !slices.Contains(rec.Events, name) {
			left = append(left, name)
		}
	}
	if len(left) == 0 {
		return ""
	}
	return fmt.Sprintf("not captured: %s (left out by the recorded event set; brain agents sync --hooks-events default --host %s installs them)",
		strings.Join(left, ","), t.host)
}

// expectedHookEvents is the event set status compares an install against:
// the set the last sync recorded, else the default of the capture level.
func expectedHookEvents(rec agentHookTrustRecord, defaults []string) ([]string, bool) {
	if rec.Events != nil {
		return rec.Events, true
	}
	return defaults, false
}

// agentHookEventsChanged reports whether a sync changes the recorded event
// set of a host (an old install has no recorded set).
func agentHookEventsChanged(rec agentHookTrustRecord, events []string) bool {
	return rec.Events == nil || !slices.Equal(rec.Events, events)
}

// agentHooksDoctorCodePrefix starts the doctor code of each hook problem:
// agent-hooks-outdated, agent-hooks-incomplete, agent-hooks-stale and
// agent-hooks-unreadable.
const agentHooksDoctorCodePrefix = "agent-hooks-"

// agentHookProblemOrder is the order doctor reports hook problems in.
var agentHookProblemOrder = []string{
	hookProblemOutdated, hookProblemIncomplete, hookProblemStale, hookProblemUnreadable,
}

// agentHooksHomeDir resolves the home directory doctor inspects. It is a
// variable so tests point it at a temporary directory and never read the
// real home.
var agentHooksHomeDir = os.UserHomeDir

// agentHooksDoctorChecks reports agent hook installs that predate the session
// events, miss recorded events, run a moved binary or cannot be read: one
// warning per kind of problem, else one ok line. It returns nothing in server
// mode, without a data directory, without a home directory, or when no host
// carries brain hooks.
func agentHooksDoctorChecks(cfgPath string, cfg config.BrainConfig, home string) []app.DoctorCheck {
	if cfg.Mode == config.ModeServer || strings.TrimSpace(cfg.DataDir) == "" || strings.TrimSpace(home) == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	dataDir, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return nil
	}
	cfgAbs, err := filepath.Abs(cfgPath)
	if err != nil {
		return nil
	}
	return agentHooksDoctorResult(collectAgentHooksStatus(agentHookStatusOptions{
		home: home, exe: exe, cfg: cfgAbs, dataDir: dataDir,
		defaultEvents: defaultAgentHookEvents(cfg.EffectiveCapture().Level),
	}))
}

// agentHooksDoctorResult turns the hooks status into doctor checks: a warning
// with its own code per kind of problem, or one ok line. Hosts without brain
// hooks are left out unless their hook file cannot be read.
func agentHooksDoctorResult(report agentHooksStatusReport) []app.DoctorCheck {
	var installed []string
	byProblem := map[string][]string{}
	for _, host := range report.Hosts {
		if host.Installed {
			installed = append(installed, host.Host)
		}
		if host.Problem != "" {
			byProblem[host.Problem] = append(byProblem[host.Problem], host.Host+": "+host.Detail)
		}
	}
	var checks []app.DoctorCheck
	for _, problem := range agentHookProblemOrder {
		if found := byProblem[problem]; len(found) > 0 {
			checks = append(checks, app.DoctorCheck{Name: "agent hooks", Status: "warn",
				Code: agentHooksDoctorCodePrefix + problem, Message: strings.Join(found, "; ")})
		}
	}
	if len(checks) == 0 && len(installed) > 0 {
		checks = append(checks, app.DoctorCheck{Name: "agent hooks", Status: "ok",
			Message: "brain hooks installed for " + strings.Join(installed, ", ")})
	}
	return checks
}
