# {{ .ProjectName }}

This project is tracked by LV24 Brain. Shared knowledge lives in the private
brain data repository; secrets never do.

## Working agreement

- Read `state.md` before starting work.
- Record durable choices with `brain decision`.
- Record failed approaches with `brain attempt` so they are not repeated.
- End a session with `brain handoff` including the next action.
- Pass the `session_id` and `harness` values from the session-start attribution
  block to MCP writes (`brain_note`, `brain_decision`, `brain_attempt`,
  `brain_handoff`) or add `--session`/`--harness` to the CLI writes; a record
  without them is human, legacy, imported, a manual hook run without a session
  id, or a `brain_state` write (outside this pair); `brain_idea`/`brain_memo`
  writes accept it optionally.
- Run `brain doctor` before editing data after an engine update.
- Never write tokens, passwords, mail bodies, or machine-local paths into the
  brain data repository.

## Project

- ID: `{{ .ProjectID }}`
- Kind: `{{ .ProjectKind }}`
{{- if .RepoURL }}
- Repository: {{ .RepoURL }}
{{- end }}
