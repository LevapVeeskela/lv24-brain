# CLI

`brain` is the single command-line entry point. It works in `local` and `git` modes directly against
a data directory, and in `server` mode through the HTTP API. This page is a map; the generated
command reference lives at <https://brain.lv24.by/reference/cli/>.

## Configuration

Commands resolve `brain.yaml` in this order: `--config <path>`, `$BRAIN_CONFIG`, `./brain.yaml`,
then the pointer written by `brain config use <path>`. Local and git modes need `data_dir`; server
mode needs `server_url`.

```sh
brain init --mode local --data-dir ~/brain
brain config use ~/brain/brain.yaml
brain status
```

## Command groups

| Group | Commands |
|---|---|
| Start and onboard | `init`, `onboard`, `doctor`, `config`, `discover`, `project`, `agents` |
| Session context | `open`, `bootstrap`, `context`, `catchup`, `session`, `mcp` |
| Write records | `note`, `decision`, `attempt`, `handoff`, `state` |
| Ideas | `idea` (`add`, `list`, `show`, `edit`, `done`, `reopen`, `drop`, `rm`, `restore`, `brief`, `mute`, `ical`) |
| Curate and review | `review`, `duplicates`, `consolidate`, `promote`, `digest`, `record`, `prompt` |
| Read and navigate | `search`, `get`, `timeline`, `links`, `relation`, `journal`, `status` |
| Sync and index | `sync`, `index`, `hooks`, `event`, `graphs`, `code` |
| Connectors | `connection`, `connector`, `agent`, `secret` |
| Server mode | `login`, `logout`, `password`, `token`, `serve` |
| Portability | `migrate`, `export`, `import` |
| Maintenance | `update`, `eval`, `completion`, `version`, `help` |

`brain help` is authoritative for flags. Common task-shaped entry points:

```sh
brain open                                  # session-start brief for the current project
brain context "add retry to sync push"      # task-shaped context pack
brain search "checkpoint" --since 7d         # full-text search
brain review                                # stale knowledge and pending proposals
brain idea brief                            # today's ideas for the session block
brain sync --status --json                  # read-only sync state
brain sync --push                           # commit, rebase, push
brain record list --as-of 2026-11-01         # historical view
```

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Runtime failure |
| `2` | Usage or validation error |
| `3` | Unmerged git conflict (reported by `sync` and `onboard`) |

## Session attribution

`brain note`, `brain decision`, `brain attempt` and `brain handoff` accept
`--session <id>` and `--harness <name>`. Pass both or neither:

- both absent or blank: the write stays human (`origin: human`, `reviewed: true`,
  `trust: verified`), exactly as before.
- both present: the record is attributed with `origin: agent`, `session`,
  `harness` and the default `trust: verified`; it gets `reviewed: true` unless
  `security.quarantine_agent` is set, which writes `reviewed: false`.
- exactly one present: the command exits with code 2:
  `pass both --session and --harness`.

The session-start context prints the exact pair to pass in a
`## Session attribution` block; use the harness value it prints (`claude`,
`codex` and `opencode` are this release's hook names). The same pair is the
required `session_id`/`harness` arguments of the four MCP record writes
([mcp.md](mcp.md#64-session-attribution)).

## Agent surfaces

- MCP over stdio: `brain mcp` — see [mcp.md](mcp.md).
- Session hooks: `brain agents sync --hooks` installs the Claude Code, Codex and OpenCode hooks;
  `brain session start|end` is what the hooks call.
- Server client: `brain login` stores one OS-secret-store bundle bound to `server_url`; `BRAIN_TOKEN`
  overrides stored credentials for automation.

## See also

- [Quickstart](quickstart.md) — the full first-run walkthrough with expected output.
- [Architecture](ARCHITECTURE.md) — how commands map to use cases and adapters.
- [MCP](mcp.md) — the 18-tool agent surface.
- [Status](status.md) — what is shipped and what is still a gap.
