package main

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/levapveeskela/lv24-brain/internal/config"
)

// The session hook events need a 0.30 engine: an older binary answers
// `brain session event` with a usage error and exit 2, which Claude Code reads
// as "block". Before `brain update --rollback` restores the previous binary
// over the running one, the hooks are reduced to start and end, which every
// release with hooks understands. internal/update knows nothing of hooks; this
// runs at the command level.

// agentHookSessionEventMinVersion is the first engine with `session event`.
const agentHookSessionEventMinVersion = "0.30.0"

// agentHookRollbackWrite writes one reduced hook file. It is a variable so
// tests can make a single host fail.
var agentHookRollbackWrite = writeAgentHook

// prepareAgentHooksForRollback reduces the installed agent hooks to start and
// end before the previous binary is restored. It never fails the rollback:
// problems are printed as warnings and the caller's exit code is unchanged.
func prepareAgentHooksForRollback(cfg config.BrainConfig, stdout, stderr io.Writer) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	previous := exe + ".previous"
	if info, err := os.Stat(previous); err != nil || info.IsDir() {
		// Nothing to roll back to; the rollback itself reports it.
		return
	}
	home, err := agentHooksHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return
	}
	dataDir := ""
	if cfg.Mode != config.ModeServer && strings.TrimSpace(cfg.DataDir) != "" {
		if abs, err := filepath.Abs(cfg.DataDir); err == nil {
			dataDir = abs
		}
	}
	reduceAgentHooksForRollback(agentHookRollbackOptions{home: home, dataDir: dataDir, previous: previous}, stdout, stderr)
}

// agentHookRollbackOptions carries one rollback rewrite.
type agentHookRollbackOptions struct {
	home     string
	dataDir  string
	previous string
}

// reduceAgentHooksForRollback removes brain's `session event` hooks from every
// host that has them, keeps start and end (their commands untouched) and every
// foreign hook, writes the one-time backup first and records the set as not
// explicit, so a later plain `brain agents sync --hooks` restores the
// capture-level default. It skips the rewrite when the previous binary is
// known, without running it, to be 0.30 or newer.
func reduceAgentHooksForRollback(opts agentHookRollbackOptions, stdout, stderr io.Writer) {
	if v, ok := previousBinaryVersion(opts.previous); ok && versionAtLeast(v, agentHookSessionEventMinVersion) {
		return
	}
	trust := loadAgentHookTrust(opts.dataDir)
	changed := false
	for _, target := range agentHookBaseTargets(opts.home) {
		events, err := reduceHostHooksForRollback(target)
		if err != nil {
			fmt.Fprintf(stderr, "brain update: warning: could not reduce the %s hooks in %s to start,end (%s); "+
				"the previous binary blocks on them, so delete the hooks whose command contains "+
				"`session event --hook %s` by hand (see docs/hooks.md, Downgrade and rollback)\n",
				target.host, filepath.Base(target.path), hookFileErrorKind(err), target.host)
			continue
		}
		if events == nil {
			continue
		}
		fmt.Fprintf(stdout, "agent hooks: %s reduced to %s for the previous binary; after updating again restore them with: %s\n",
			target.host, strings.Join(events, ","), agentHookRefreshCommand(target.host))
		hash := ""
		if target.host != "opencode" {
			hash, _ = agentHookFileHash(target.path, target.host)
		}
		trust.Hosts[target.host] = agentHookTrustRecord{
			Path: target.path, Hash: hash, Events: events, UpdatedAt: time.Now().UTC(),
		}
		changed = true
	}
	if changed && opts.dataDir != "" {
		_ = saveAgentHookTrust(opts.dataDir, trust)
	}
}

// reduceHostHooksForRollback rewrites one host. It returns the events left
// installed, or nil when the host has no `session event` hook (nothing done).
func reduceHostHooksForRollback(t agentHookTarget) ([]string, error) {
	orig, err := os.ReadFile(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(t.path)
	if err != nil {
		return nil, err
	}
	body, hasBOM := stripUTF8BOM(orig)
	var data []byte
	var events []string
	if t.host == "opencode" {
		data, events = reduceOpenCodePluginForRollback(body)
	} else {
		data, events, err = reduceJSONHooksForRollback(t, body)
		if err != nil {
			return nil, err
		}
	}
	if data == nil {
		return nil, nil
	}
	if hasBOM {
		data = append([]byte(agentsUTF8BOM), data...)
	}
	out := agentHookOutcome{status: agentsUpdated, data: data, perm: info.Mode().Perm(), existed: true, orig: orig}
	if err := agentHookRollbackWrite(t.path, out); err != nil {
		return nil, err
	}
	return events, nil
}

// reduceJSONHooksForRollback removes brain's hooks of every event that is not
// start or end. Codex Stop runs `session end` and belongs to end, so it stays.
func reduceJSONHooksForRollback(t agentHookTarget, body []byte) ([]byte, []string, error) {
	root, err := parseJSONObject(body)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", errHookFileInvalid, err)
	}
	if !hasSessionEventHook(brainHookLines(root, t.host), t.host) {
		return nil, nil, nil
	}
	for _, spec := range t.allSpecs {
		if !containsString(agentHookLegacyEvents, spec.internal) {
			removeBrainHook(root, spec)
		}
	}
	return encodeJSONObject(root), installedHookEvents(t.allSpecs, brainHookLines(root, t.host)), nil
}

// hasSessionEventHook reports whether any brain hook line runs `session event`.
func hasSessionEventHook(lines []string, host string) bool {
	marker := agentHookMarker(agentHookSpec{subcmd: "event", agent: host})
	for _, line := range lines {
		if _, command, _ := strings.Cut(line, "\x00"); hasHookMarker(command, marker) {
			return true
		}
	}
	return false
}

// reduceOpenCodePluginForRollback narrows the plugin's event list to the start
// and end it already enables, keeping the binary and config it names. A plugin
// that sends no session events is left alone (nil data).
func reduceOpenCodePluginForRollback(body []byte) ([]byte, []string) {
	current := openCodePluginEvents(body)
	var kept []string
	extra := false
	for _, name := range current {
		if containsString(agentHookLegacyEvents, name) {
			kept = append(kept, name)
		} else {
			extra = true
		}
	}
	if !extra {
		return nil, nil
	}
	if kept == nil {
		kept = []string{}
	}
	line := []byte(`const BRAIN_HOOK_EVENTS = "` + strings.Join(kept, ",") + `";`)
	normalized := normalizeOpenCodePlugin(body)
	loc := openCodeEventsLine.FindIndex(normalized)
	if loc == nil {
		return nil, nil
	}
	out := append(append(append([]byte{}, normalized[:loc[0]]...), line...), normalized[loc[1]:]...)
	return out, kept
}

// buildVersionFlag finds the -X value of internal/version.Version in the
// recorded -ldflags.
var buildVersionFlag = regexp.MustCompile(`internal/version\.Version=([0-9A-Za-z.+-]+)`)

// previousBinaryVersion reads the engine version of a binary without running
// it, from the -ldflags Go records in its build info. Release builds use
// -trimpath, which omits -ldflags, so this usually reports false.
func previousBinaryVersion(path string) (string, bool) {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", false
	}
	for _, setting := range info.Settings {
		if setting.Key != "-ldflags" {
			continue
		}
		if match := buildVersionFlag.FindStringSubmatch(setting.Value); match != nil {
			return match[1], true
		}
	}
	return "", false
}

// versionAtLeast compares the numeric major.minor.patch of v with floor. A
// version that does not parse is treated as older.
func versionAtLeast(v, floor string) bool {
	a, okA := versionCore(v)
	b, okB := versionCore(floor)
	if !okA || !okB {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}

func versionCore(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
