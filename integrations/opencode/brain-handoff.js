/**
 * LV24 Brain OpenCode hook template.
 *
 * One file for both OpenCode runtimes. V1 loads the default export and calls
 * `server(ctx)`; V2 requires `setup(ctx)` and ignores `server` (V1 does the
 * opposite). Two hooks in both runtimes:
 *
 *   - Session start: the first `context` call of a session runs
 *     `brain session start --hook opencode` once and appends its plain-text
 *     output to the system prompt. The session id is passed as JSON on stdin,
 *     so the output carries the attribution block (session_id/harness) the
 *     agent must send with its writes. Later calls of the same session append
 *     the cached text again (the system prompt is rebuilt every turn), but the
 *     command never runs twice for one session. Empty output, errors and a
 *     10 s timeout inject nothing.
 *   - Session end: the event stream runs `brain session end --hook opencode`
 *     when a session goes idle or closes. The final assistant text seen in the
 *     event stream is passed as JSON on stdin (the same contract as Claude Code
 *     and Codex), so the engine captures "Decision:" lines. The engine writes a
 *     handoff only when something was recorded since the latest one and no
 *     handoff was written in the last 30 minutes, so idle checkpoints no longer
 *     pile up placeholder handoffs.
 *
 *   - Session events (engine 0.30): a user prompt, a finished tool call and a
 *     compaction run `brain session event --hook opencode --event
 *     prompt|tool|compact`. OpenCode has no stdin protocol of its own, so the
 *     plugin builds the hook JSON with the Claude Code field names
 *     (session_id, cwd, prompt, tool_name, tool_input with command or
 *     file_path, error). These calls are fire-and-forget: the turn never
 *     waits for them. V2 uses the documented hooks ctx.session.hook("prompt"),
 *     ctx.tool.hook("execute.after") and ctx.session.hook("compaction"); V1
 *     uses the "tool.execute.after" hook and the session.compacted event (V1
 *     documents no user-prompt hook, so V1 sends no prompt events).
 *
 * Every failure is swallowed so the brain CLI can never break an OpenCode
 * session. Builds without `ctx.session.hook` skip injection and keep the end
 * handoff; V2 builds without `ctx.event.subscribe` keep the start injection.
 *
 * Placeholders (all three replaced by "brain agents sync --hooks" and by
 * installers/windows/install.ps1, which writes the full event list):
 *   __BRAIN_BIN__          absolute path to brain.exe (or `brain` on PATH)
 *   __BRAIN_CONFIG__       path to brain.yaml
 *   __BRAIN_HOOK_EVENTS__  comma list of enabled events (start, end, prompt,
 *                          tool, compact); a copy that leaves it unreplaced
 *                          (an older installer) enables all of them, and
 *                          "brain hooks status" reads it the same way
 *
 * Environment overrides are supported: BRAIN_BIN, BRAIN_CONFIG.
 *
 * Hook evidence:
 *   - OpenCode 2.1.4 (V1): default export { id, server(ctx) }; server returns
 *     { event: async ({ event }) => ..., dispose }; event types include
 *     session.idle, session.deleted, global.disposed; ctx.session.hook
 *     ("context", fn) receives { sessionID, system }.
 *   - OpenCode 2.2.x (V2): default export { id, setup(ctx) }; setup registers
 *     hooks on the context and returns a cleanup function; events come from
 *     ctx.event.subscribe({ signal }) as raw { type, data, location } values
 *     (session.idle / session.deleted stay, global.disposed is V1-only);
 *     ctx.session.hook("context", fn) receives { sessionID, system } and
 *     system is an array of { type: "text", text } parts.
 */

import { spawn } from "node:child_process";
import { resolve, sep } from "node:path";

const BRAIN_BIN = process.env.BRAIN_BIN || "__BRAIN_BIN__";
const BRAIN_CONFIG = process.env.BRAIN_CONFIG || "__BRAIN_CONFIG__";
const BRAIN_HOOK_EVENTS = "__BRAIN_HOOK_EVENTS__";

// Every event the plugin can run; "brain agents sync --hooks-events" narrows it.
const ALL_EVENTS = ["start", "end", "compact", "prompt", "tool"];

// Idle is a checkpoint; deleted/disposed are final signals.
const HANDOFF_EVENTS = new Set([
  "session.idle",
  "session.deleted",
  "global.disposed",
]);
const FINAL_EVENTS = new Set(["session.deleted", "global.disposed"]);

const IDLE_DEBOUNCE_MS = 10 * 60 * 1000;
const FINAL_DEBOUNCE_MS = 60 * 1000;
const HANDOFF_TIMEOUT_MS = 30 * 1000;
const START_TIMEOUT_MS = 10 * 1000;
const EVENT_TIMEOUT_MS = 10 * 1000;
const MAX_TRACKED_SESSIONS = 200;
// The engine reads at most 72 KiB of hook JSON from stdin. A prompt is cut
// so its JSON-encoded form stays within 60 KiB of UTF-8 (counted in bytes,
// not characters: a Cyrillic or CJK character takes 2-3 bytes), which leaves
// room for the other fields.
const PROMPT_MAX_BYTES = 60 * 1024;
// At most this many event processes run at once; further events are dropped
// (counted only) so a burst of tool calls cannot fork without bound.
const MAX_IN_FLIGHT_EVENTS = 8;

// V2 event streams end or throw when the shared server restarts; reconnect
// with a bounded doubling delay that resets once a real event arrives.
const V2_EVENT_RETRY_MIN_MS = 50;
const V2_EVENT_RETRY_MAX_MS = 5000;

const DEFAULT_DEPS = {
  spawn,
  bin: BRAIN_BIN,
  config: BRAIN_CONFIG,
  events: BRAIN_HOOK_EVENTS,
  startTimeoutMs: START_TIMEOUT_MS,
};

function isConfigured(bin) {
  return Boolean(bin) && !bin.startsWith("__");
}

/** Parses the enabled event list; an unreplaced placeholder enables all. */
function enabledEvents(value) {
  if (typeof value !== "string" || value.startsWith("__")) return new Set(ALL_EVENTS);
  return new Set(
    value
      .split(",")
      .map((name) => name.trim())
      .filter((name) => ALL_EVENTS.includes(name))
  );
}

function normalizePath(value) {
  try {
    return resolve(value).replace(/[\\/]+$/, "").toLowerCase();
  } catch {
    return "";
  }
}

function isRelatedLocation(eventDirectory, projectDirectory) {
  if (!eventDirectory || !projectDirectory) return true;
  const a = normalizePath(eventDirectory);
  const b = normalizePath(projectDirectory);
  if (!a || !b) return true;
  return a === b || a.startsWith(b + sep) || b.startsWith(a + sep);
}

function resolveProjectDirectory(ctx, event) {
  const fromContext = ctx?.location?.directory;
  if (typeof fromContext === "string" && fromContext) return fromContext;
  const fromEvent = event?.location?.directory;
  if (typeof fromEvent === "string" && fromEvent) return fromEvent;
  if (typeof ctx?.directory === "string" && ctx.directory) return ctx.directory;
  return process.cwd();
}

/**
 * Builds `brain session <subcommand> --hook opencode [extra...] --cwd <dir>
 * [--config cfg]`.
 */
function brainArgs(subcommand, directory, config, extra = []) {
  const args = ["session", subcommand, "--hook", "opencode", ...extra, "--cwd", directory];
  if (config && !config.startsWith("__")) {
    args.push("--config", config);
  }
  return args;
}

function killQuietly(child) {
  try {
    child?.kill?.();
  } catch {
    // Best effort only.
  }
}

/**
 * Runs the session-end command and writes the hook JSON to its stdin. The
 * engine reads the final message from there, exactly like the Claude Code and
 * Codex hooks, so "Decision:" lines become proposed decisions.
 */
function runBrainHandoff(deps, directory, sessionID, message) {
  return new Promise((resolvePromise) => {
    let child;
    try {
      child = deps.spawn(deps.bin, brainArgs("end", directory, deps.config), {
        cwd: directory,
        windowsHide: true,
        stdio: ["pipe", "ignore", "ignore"],
      });
    } catch {
      resolvePromise();
      return;
    }

    try {
      child.stdin?.on?.("error", () => {});
      child.stdin?.end?.(
        JSON.stringify({
          hook_event_name: "SessionEnd",
          session_id: sessionID || "",
          cwd: directory,
          last_assistant_message: message || "",
        })
      );
    } catch {
      // A child without a writable stdin still runs the handoff.
    }

    let settled = false;
    let timer = null;
    const finish = () => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      resolvePromise();
    };

    timer = setTimeout(() => {
      killQuietly(child);
      finish();
    }, HANDOFF_TIMEOUT_MS);

    child.once("error", finish);
    child.once("exit", finish);
  });
}

/**
 * Runs `brain session event --event <name>` with the hook JSON on stdin. The
 * returned promise settles when the child exits, fails or times out; hooks do
 * not await it, so a turn never waits for the engine.
 */
function runBrainEvent(deps, directory, name, payload) {
  return new Promise((resolvePromise) => {
    let child;
    try {
      child = deps.spawn(
        deps.bin,
        brainArgs("event", directory, deps.config, ["--event", name]),
        { cwd: directory, windowsHide: true, stdio: ["pipe", "ignore", "ignore"] }
      );
    } catch {
      resolvePromise();
      return;
    }

    try {
      child.stdin?.on?.("error", () => {});
      child.stdin?.end?.(JSON.stringify({ ...payload, cwd: directory }));
    } catch {
      // The engine skips an event without input.
    }

    let settled = false;
    const timer = setTimeout(() => {
      killQuietly(child);
      finish();
    }, EVENT_TIMEOUT_MS);
    timer.unref?.();
    function finish() {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolvePromise();
    }
    child.once("error", finish);
    child.once("exit", finish);
  });
}

/** Path-like tool argument keys, mapped to the Claude Code field names. */
const TOOL_PATH_KEYS = ["filePath", "file_path", "path"];

/**
 * Builds a Claude-style tool_input: `command` for a shell call, `file_path`
 * for a file tool. Other arguments are not forwarded.
 */
function toolInputFromArgs(args) {
  if (!args || typeof args !== "object") return {};
  if (typeof args.command === "string") return { command: args.command };
  for (const key of TOOL_PATH_KEYS) {
    if (typeof args[key] === "string") return { file_path: args[key] };
  }
  return {};
}

/** Builds the tool payload; an error marks the call as failed. */
function toolPayload(sessionID, toolName, args, errorText) {
  const payload = {
    hook_event_name: errorText ? "PostToolUseFailure" : "PostToolUse",
    session_id: sessionID || "",
    tool_name: typeof toolName === "string" ? toolName : "",
    tool_input: toolInputFromArgs(args),
  };
  if (errorText) payload.error = errorText;
  return payload;
}

/** Cuts a UTF-8 buffer to at most max bytes without splitting a character. */
function utf8Prefix(buffer, max) {
  if (buffer.length <= max) return buffer.toString("utf8");
  let end = Math.max(0, max);
  // Continuation bytes are 10xxxxxx: back off to a character boundary.
  while (end > 0 && (buffer[end] & 0xc0) === 0x80) end--;
  return buffer.subarray(0, end).toString("utf8");
}

/**
 * Cuts text so that JSON.stringify(text) takes at most maxBytes of UTF-8.
 * Escapes (quotes, backslashes, control characters) count too, so the cut
 * repeats with the overflow subtracted until the encoded form fits.
 */
function truncateForJSON(text, maxBytes) {
  const buffer = Buffer.from(text, "utf8");
  let limit = maxBytes;
  let cut = utf8Prefix(buffer, limit);
  let size = Buffer.byteLength(JSON.stringify(cut), "utf8");
  while (size > maxBytes && limit > 0) {
    limit -= size - maxBytes;
    cut = utf8Prefix(buffer, limit);
    size = Buffer.byteLength(JSON.stringify(cut), "utf8");
  }
  return cut;
}

function decodeStdout(chunks) {
  return Buffer.concat(chunks).toString("utf8").trim();
}

/**
 * Runs the session-start command and writes the hook JSON to its stdin. The
 * engine needs the session id to print the attribution block that tells the
 * agent which session_id/harness pair to pass to its writes.
 */
function runBrainStart(deps, directory, sessionID) {
  return new Promise((resolvePromise) => {
    const chunks = [];
    let settled = false;
    let timer = null;
    const finish = (text) => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      resolvePromise(text);
    };

    let child;
    try {
      child = deps.spawn(deps.bin, brainArgs("start", directory, deps.config), {
        cwd: directory,
        windowsHide: true,
        stdio: ["pipe", "pipe", "ignore"],
      });
    } catch {
      finish("");
      return;
    }

    try {
      child.stdin?.on?.("error", () => {});
      child.stdin?.end?.(
        JSON.stringify({
          session_id: sessionID || "",
          cwd: directory,
          hook_event_name: "SessionStart",
          source: "startup",
        })
      );
    } catch {
      // A child without a writable stdin still runs the start hook.
    }

    timer = setTimeout(() => {
      killQuietly(child);
      finish("");
    }, deps.startTimeoutMs);

    child.stdout?.on("data", (chunk) => chunks.push(Buffer.from(chunk)));
    child.once("error", () => finish(""));
    child.once("close", (code) => finish(code === 0 ? decodeStdout(chunks) : ""));
  });
}

/**
 * Append text to the last system text part, or push a new part when the
 * last part is missing or not text. Mirrors the engram plugin: some models
 * accept only a single system block, so text is concatenated onto it.
 */
function appendSystemText(system, text) {
  const last = system[system.length - 1];
  if (last && last.type === "text" && typeof last.text === "string") {
    last.text = last.text + "\n\n" + text;
    return;
  }
  system.push({ type: "text", text });
}

function rememberSession(map, sessionID, value) {
  map.set(sessionID, value);
  while (map.size > MAX_TRACKED_SESSIONS) {
    map.delete(map.keys().next().value);
  }
}

function deletedSessionId(event) {
  if (event?.type !== "session.deleted") return "";
  const id =
    event.properties?.sessionID ?? event.data?.sessionID ?? event.sessionID;
  return typeof id === "string" ? id : "";
}

/** Reads the session id from either event shape (V1 and V2). */
function eventSessionId(event) {
  const data = event?.data ?? {};
  const properties = data.properties ?? event?.properties ?? {};
  const id = properties.sessionID ?? data.sessionID ?? event?.sessionID;
  return typeof id === "string" ? id : "";
}

/**
 * Extracts the final assistant text carried by an event, if any. Handles the
 * explicit `last_assistant_message` field and text parts of message events;
 * user parts are ignored so the prompt never becomes the handoff.
 */
function assistantTextFromEvent(event) {
  const data = event?.data ?? {};
  const properties = data.properties ?? event?.properties ?? {};
  const direct =
    properties.lastAssistantMessage ??
    data.lastAssistantMessage ??
    event?.lastAssistantMessage;
  if (typeof direct === "string" && direct.trim()) return direct;

  const part = properties.part ?? data.part;
  if (!part || part.type !== "text" || typeof part.text !== "string") return "";
  if (part.role === "user" || properties.role === "user") return "";
  return part.text;
}

function sessionIdOf(value) {
  return typeof value === "string" ? value : "";
}

/**
 * Builds the shared plugin core. `deps` is a test seam:
 * { spawn, bin, config, events, startTimeoutMs, v2, onDrop }; defaults come from the
 * template. `v2` registers the V2 prompt, tool and compaction hooks and
 * leaves compaction to them instead of the session.compacted event.
 */
function createCore(ctx, deps = {}) {
  const d = { ...DEFAULT_DEPS, ...deps };
  const enabled = enabledEvents(d.events);
  let disposed = false;
  let lastHandoffAt = 0;
  // sessionID -> Promise<string> of the start context (run once per session).
  const startContexts = new Map();
  // sessionID -> newest assistant text seen in the event stream.
  const lastMessages = new Map();
  // Promises of hook registrations, disposed together.
  const registrations = [];
  // Event processes still running, and events dropped over the cap.
  let inFlight = 0;
  let dropped = 0;

  const register = (target, name, fn) => {
    if (typeof target?.hook !== "function") return;
    try {
      registrations.push(Promise.resolve(target.hook(name, fn)).catch(() => null));
    } catch {
      // A host that refuses the hook keeps the other hooks.
    }
  };

  const getStartContext = (directory, sessionID) => {
    let pending = startContexts.get(sessionID);
    if (!pending) {
      pending = runBrainStart(d, directory, sessionID);
      rememberSession(startContexts, sessionID, pending);
    }
    return pending;
  };

  const onSystemContext = async (event) => {
    try {
      if (disposed || !isConfigured(d.bin)) return;
      const system = event?.system;
      const sessionID = event?.sessionID;
      if (!Array.isArray(system)) return;
      if (typeof sessionID !== "string" || !sessionID) return;

      const directory = resolveProjectDirectory(ctx, event);
      const text = await getStartContext(directory, sessionID);
      if (text) appendSystemText(system, text);
    } catch {
      // Never let context injection break an OpenCode session.
    }
  };

  /**
   * Starts one session event without waiting for it. At most
   * MAX_IN_FLIGHT_EVENTS run at once; an event beyond that is dropped and
   * only counted (its content is never logged).
   */
  const sendEvent = (name, event, payload) => {
    if (disposed || !isConfigured(d.bin) || !enabled.has(name)) return;
    if (inFlight >= MAX_IN_FLIGHT_EVENTS) {
      dropped++;
      if (typeof d.onDrop === "function") d.onDrop(dropped);
      return;
    }
    const directory = resolveProjectDirectory(ctx, event);
    inFlight++;
    runBrainEvent(d, directory, name, payload)
      .catch(() => {})
      .finally(() => {
        inFlight--;
      });
  };

  /**
   * V2 prompt hook. OpenCode hands the hook a mutable draft of the user
   * input and persists whatever the hook leaves in it; the return value is
   * not used. This observer only reads: it never edits event.prompt and
   * returns nothing, so the prompt reaches the model unchanged.
   */
  const onPrompt = (event) => {
    try {
      const text = event?.prompt?.text;
      if (typeof text !== "string" || !text) return;
      sendEvent("prompt", event, {
        hook_event_name: "UserPromptSubmit",
        session_id: sessionIdOf(event?.sessionID),
        prompt: truncateForJSON(text, PROMPT_MAX_BYTES),
      });
    } catch {
      // Prompt capture never breaks a turn.
    }
  };

  const onToolAfter = (event) => {
    try {
      const failed = event?.status === "error";
      const errorText = failed ? sessionIdOf(event?.error?.message) || "error" : "";
      sendEvent("tool", event, toolPayload(event?.sessionID, event?.tool, event?.input, errorText));
    } catch {
      // Tool capture never breaks a tool call.
    }
  };

  const onCompaction = (event) => {
    try {
      sendEvent("compact", event, {
        hook_event_name: "PreCompact",
        session_id: sessionIdOf(event?.sessionID),
      });
    } catch {
      // A checkpoint failure never blocks a compaction.
    }
  };

  if (isConfigured(d.bin)) {
    if (enabled.has("start")) register(ctx?.session, "context", onSystemContext);
    if (d.v2 && enabled.has("prompt")) register(ctx?.session, "prompt", onPrompt);
    if (d.v2 && enabled.has("tool")) register(ctx?.tool, "execute.after", onToolAfter);
    if (d.v2 && enabled.has("compact")) register(ctx?.session, "compaction", onCompaction);
  }

  const hooks = {
    event: async (input) => {
      try {
        const event = input?.event;
        const forgotten = deletedSessionId(event);
        const sessionID = eventSessionId(event) || forgotten;
        const message = assistantTextFromEvent(event);
        if (sessionID && message) rememberSession(lastMessages, sessionID, message);
        if (forgotten) startContexts.delete(forgotten);

        if (disposed || !isConfigured(d.bin)) return;
        if (!d.v2 && event?.type === "session.compacted") {
          sendEvent("compact", event, { hook_event_name: "PreCompact", session_id: sessionID });
          return;
        }
        if (!enabled.has("end") || !HANDOFF_EVENTS.has(event?.type)) return;

        const projectDirectory = resolveProjectDirectory(ctx, event);
        if (!projectDirectory) return;

        const eventDirectory = event?.location?.directory;
        if (!isRelatedLocation(eventDirectory, projectDirectory)) return;

        const now = Date.now();
        const debounceMs = FINAL_EVENTS.has(event.type)
          ? FINAL_DEBOUNCE_MS
          : IDLE_DEBOUNCE_MS;
        if (now - lastHandoffAt < debounceMs) return;

        lastHandoffAt = now;
        await runBrainHandoff(
          d,
          projectDirectory,
          sessionID,
          sessionID ? lastMessages.get(sessionID) ?? "" : ""
        );
      } catch {
        // Handoff failures are never surfaced to OpenCode.
      } finally {
        const event = input?.event;
        const forgotten = deletedSessionId(event);
        if (forgotten) lastMessages.delete(forgotten);
      }
    },

    // V1 tool hook: (input, output) with input.tool and input.sessionID.
    "tool.execute.after": async (input, output) => {
      try {
        sendEvent("tool", null, toolPayload(input?.sessionID, input?.tool, input?.args ?? output?.args, ""));
      } catch {
        // Tool capture never breaks a tool call.
      }
    },

    dispose: () => {
      disposed = true;
      startContexts.clear();
      lastMessages.clear();
      for (const registration of registrations) {
        registration.then((r) => r?.dispose?.()).catch(() => {});
      }
    },
  };
  return hooks;
}

/** OpenCode V1 entrypoint: the hooks object `server(ctx)` returns. */
export function createServer(ctx, deps = {}) {
  return createCore(ctx, deps);
}

function delayUnlessAborted(ms, signal) {
  return new Promise((resolvePromise) => {
    if (signal.aborted) {
      resolvePromise();
      return;
    }
    const done = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolvePromise();
    };
    const timer = setTimeout(done, ms);
    signal.addEventListener("abort", done, { once: true });
  });
}

/**
 * OpenCode V2 entrypoint. V2 calls `setup(ctx)` and registers hooks on the
 * context instead of accepting a `{ event }` object, so the same core runs
 * behind an event subscription. Returns the cleanup V2 expects.
 */
export async function setupV2(ctx, deps = {}) {
  const server = createCore(ctx, { ...deps, v2: true });
  const controller = new AbortController();

  if (typeof ctx?.event?.subscribe !== "function") {
    return () => server.dispose();
  }

  const listening = (async () => {
    let retryMs = V2_EVENT_RETRY_MIN_MS;
    while (!controller.signal.aborted) {
      try {
        for await (const event of ctx.event.subscribe({ signal: controller.signal })) {
          if (controller.signal.aborted) break;
          // Every subscription opens with a handshake; only a real event
          // proves the stream is healthy enough to reset the backoff.
          if (event?.type !== "server.connected") retryMs = V2_EVENT_RETRY_MIN_MS;
          await server.event({ event });
        }
      } catch {
        // The shared server went away; reconnect below.
      }
      if (controller.signal.aborted) break;
      await delayUnlessAborted(retryMs, controller.signal);
      retryMs = Math.min(retryMs * 2, V2_EVENT_RETRY_MAX_MS);
    }
  })();

  return async () => {
    controller.abort();
    await listening;
    server.dispose();
  };
}

export default {
  id: "brain-handoff",
  server: (ctx) => createServer(ctx),
  setup: (ctx) => setupV2(ctx),
};
