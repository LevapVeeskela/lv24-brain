# OpenCode brain hook

`brain-handoff.js` is an OpenCode plugin template with three parts.

**Session start (context injection).** The first `context` call of each
OpenCode session runs `brain session start --hook opencode --cwd <dir>` once
and appends its plain-text project context to the system prompt. The text is
cached per session, so later turns append the same context without running the
command again. This is the OpenCode equivalent of the Claude SessionStart hook.
The command is killed after 10 seconds; empty output, a non-zero exit or an
error injects nothing. The context is not refreshed after a compaction.
Older OpenCode builds without `ctx.session.hook` skip injection silently.

**Session end (handoff).** On `session.idle` (10-minute debounce),
`session.deleted`, and — on V1 only — `global.disposed` (1-minute debounce) it
runs `brain session end --hook opencode --cwd <dir>` with a JSON hook payload on
stdin (`hook_event_name`, `session_id`, `cwd`, `last_assistant_message`). That is
the same contract as the Claude Code and Codex hooks, so `Decision:` lines in
the final assistant message become proposed decisions. The engine writes an
`[auto]` handoff summarizing what was recorded since the latest handoff, and
skips it when nothing was recorded or a handoff is less than 30 minutes old. A
`session.deleted` event also drops that session's cached start context.

**Session events (engine 0.32).** A user prompt, a finished tool call and a
compaction run `brain session event --hook opencode --event prompt|tool|compact
--cwd <dir>` with a hook JSON built from the Claude Code field names
(`session_id`, `cwd`, `prompt`, `tool_name`, `tool_input` with `command` or
`file_path`, `error`). The calls are fire-and-forget, so a turn never waits for
them. V2 uses `ctx.session.hook("prompt")`, `ctx.tool.hook("execute.after")` and
`ctx.session.hook("compaction")`; V1 uses the `"tool.execute.after"` hook and the
`session.compacted` event and sends no prompt events (V1 documents no prompt
hook). `session.idle` keeps running `session end`. What is stored depends on
`capture.level`; see [docs/hooks.md](../../docs/hooks.md).

`brain agents sync --hooks-events <list>` renders the enabled events into the
plugin (`const BRAIN_HOOK_EVENTS = "start,end,compact,prompt,tool";`); the
Windows installer writes the full list. An unreplaced `__BRAIN_HOOK_EVENTS__`
placeholder (a copy made by an older installer) enables every event, and
`brain hooks status --agents` reads it the same way.

A prompt is cut to 60 KiB of UTF-8 (counted in bytes after JSON encoding),
and at most 8 event processes run at once; further events are dropped and
only counted. The V2 prompt hook never edits the prompt draft.

Every hook invocation appends one JSON line to `<data_dir>/index/hooks.log`
(host, event, duration, exit, first stderr line). The log is local to the
machine and disabled with `BRAIN_HOOK_OFF=1`; `brain hooks status --agents`
reads it.

One file supports both runtimes. V1 (1.18.29–2.1.x) loads the default export
and calls `server(ctx)`; V2 (2.2.x) requires an `id` and calls `setup(ctx)`, so
the V2 entrypoint subscribes to `ctx.event.subscribe({ signal })` and forwards
events to the same handler. V2 streams end when the shared server restarts, so
the subscription reconnects with a bounded backoff and the cleanup returned by
`setup` aborts it. All failures are swallowed, so a missing binary or config can
never break an OpenCode session.

Tests: `node --test integrations/opencode/brain-handoff.test.mjs` (no dependencies).

## Install

The Windows installer copies and configures the hook:

```powershell
.\installers\windows\install.ps1 -Mode local -InstallOpenCodeHook
```

Manual install: copy `brain-handoff.js` to
`%USERPROFILE%\.config\opencode\plugins\brain-handoff.js` and replace the
placeholders:

| Placeholder | Value |
|---|---|
| `__BRAIN_BIN__` | absolute path to `brain.exe`, or `brain` on PATH |
| `__BRAIN_CONFIG__` | absolute path to `brain.yaml` |
| `__BRAIN_HOOK_EVENTS__` | optional comma list of `start,end,compact,prompt,tool`; leave it to enable all |

Environment overrides take precedence: `BRAIN_BIN`, `BRAIN_CONFIG`.

No secrets belong in the hook or in `brain.yaml`. Authentication for server
mode comes from BRAIN_TOKEN or the OS secret `server-token`; no token is stored in this file.
