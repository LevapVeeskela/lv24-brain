# Backlog rules for the shared agent instructions (engine 0.33+)

This is the proposed replacement for the "Ideas (agent-first TODO layer…)" section of the owner's
shared agent instructions (`global/AGENTS.md` in the brain data repository, copied to every machine
by `brain agents sync`). That file lives outside this repository: only the owner changes it, or
someone acting on the owner's word, and only once engine 0.33 is installed on every machine. On an
engine older than 0.33 the old section stays in force. The rules are those of
[ideas-contract.md §19](ideas-contract.md#19-backlog-in-the-agent-loop-033).

The text to paste starts below the line.

---

### Ideas: the project backlog (engine 0.33+)

The session context shows the project backlog as `## Backlog — <project>: …` (or `## Ideas` at the
workspace root). Use it instead of running `brain idea brief` again; on an engine without
`brain idea match`, skip this section silently.

- Greeting: show at most three items, overdue or due today first, and ask once whether to start one.
  Never ask again after "no" or after a compaction. Do not propose unrelated backlog work on your
  own initiative later; you may mention one overdue or high item once.
- Once the task is known: `brain idea match "<task>"`. An item in scope: `brain idea start <id>
  --session <id> --harness <h>`, do it with the task, then `brain idea done <id> --commit <sha>
  --session <id> --harness <h>`. Leave out-of-scope items alone.
- Real, not urgent work you notice outside the task: `brain idea defer "<title>" --why "<one line>"
  --session <id> --harness <h>`. Not for work you do in this task anyway, vague wishes or what the
  owner declined; at most five per session.
- Never: `brain idea add` without the owner's explicit intent ("запомни идею", "добавь в туду",
  "не забыть"); `accept` or `confirm`; marking an idea done on the owner's behalf; deferring
  secrets, tokens or personal data; inventing a project (use the current project or an exact
  registry id).
- Release what you started and did not finish: `brain idea release <id> --session <id>`.
- The owner reviews with `brain plan`; `brain idea mute --days 7` (or `--off`) silences the
  greeting.
