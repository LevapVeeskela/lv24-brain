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
  id, or a `brain_state` write (outside this pair); `brain_memo` and the older
  `brain_idea` writes accept it optionally.
- The project's ideas are its backlog (engine 0.33+; people read it with
  `brain plan`):
  1. Read the `## Backlog` block at session start; once the task is known,
     `match` it (`brain idea match "<task>"`).
  2. An item in scope: `start` it with your session, do it with the task, then
     `done` it with the commit. Out of scope: leave it; mention it once if it is
     overdue or high.
  3. Real, not urgent work outside the task: `defer` it with one line of
     `--why`. Not for work you do now, vague wishes or what the owner declined;
     at most five per session.
  4. Never `add` (except on the owner's explicit request), `accept`, `confirm`
     or mark done on the owner's behalf; never defer secrets or personal data.
- Before the final message, reflect once: call `brain_reflect` with action
  `prepare`, then `submit`, passing `session_id` and `harness` (CLI:
  `brain reflect prepare --session "<id>" --harness "<h>"`, then
  `brain reflect submit --file - --session "<id>" --harness "<h>"`); zero
  takeaways is a valid answer.
- When a lesson from the `## Lessons` block helped or misled you, report it with
  `brain_reflect` action `feedback` (CLI: `brain reflect feedback <takeaway-id>
  --helpful|--unhelpful --session "<id>" --harness "<h>"`).
- Never accept, reject, retire or promote takeaways yourself; a person reviews
  them.
- Run `brain doctor` before editing data after an engine update.
- Never write tokens, passwords, mail bodies, or machine-local paths into the
  brain data repository.

## Project

- ID: `{{ .ProjectID }}`
- Kind: `{{ .ProjectKind }}`
{{- if .RepoURL }}
- Repository: {{ .RepoURL }}
{{- end }}
