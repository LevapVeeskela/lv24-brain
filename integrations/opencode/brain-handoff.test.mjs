import { test } from "node:test";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";

import plugin, { createServer, setupV2 } from "./brain-handoff.js";

const DIRECTORY = "/work/proj";
const CONFIG = "/brain/brain.yaml";
const BASE_DEPS = { bin: "brain", config: CONFIG };

/** Fake ctx whose session.hook records the "context" handler. */
function fakeCtx({ withHook = true } = {}) {
  const handlers = {};
  const state = { registrationDisposed: false };
  const ctx = { location: { directory: DIRECTORY } };
  if (withHook) {
    ctx.session = {
      hook: (name, fn) => {
        handlers[name] = fn;
        return Promise.resolve({
          dispose: () => {
            state.registrationDisposed = true;
          },
        });
      },
    };
    ctx.tool = {
      hook: (name, fn) => {
        handlers["tool:" + name] = fn;
        return Promise.resolve({ dispose: () => {} });
      },
    };
  }
  return { ctx, handlers, state };
}

/**
 * Fake V2 ctx: `push(event)` feeds the subscription, which stays open until
 * the cleanup aborts it (mirrors ctx.event.subscribe on a live server).
 */
function fakeV2Ctx({ withHook = true } = {}) {
  const base = fakeCtx({ withHook });
  const queue = [];
  const waiters = [];
  const stats = { subscriptions: 0 };
  let closed = false;

  base.ctx.event = {
    subscribe: ({ signal } = {}) => ({
      [Symbol.asyncIterator]() {
        stats.subscriptions += 1;
        return {
          async next() {
            if (closed || signal?.aborted) return { done: true, value: undefined };
            if (queue.length > 0) return { done: false, value: queue.shift() };
            await new Promise((resolve) => {
              waiters.push(resolve);
              signal?.addEventListener("abort", resolve, { once: true });
            });
            if (closed || signal?.aborted) return { done: true, value: undefined };
            return { done: false, value: queue.shift() };
          },
          async return() {
            closed = true;
            return { done: true, value: undefined };
          },
        };
      },
    }),
  };

  return {
    ...base,
    stats,
    push(event) {
      queue.push(event);
      waiters.splice(0).forEach((resolve) => resolve());
    },
  };
}

/** Lets the background subscription loop process queued events. */
async function flush(times = 4) {
  for (let i = 0; i < times; i += 1) {
    await new Promise((resolve) => setImmediate(resolve));
  }
}
function fakeSpawn(script) {
  const calls = [];
  const spawn = (bin, args, options) => {
    const child = new EventEmitter();
    child.stdout = new EventEmitter();
    child.stdin = new EventEmitter();
    child.stdin.chunks = [];
    child.stdin.end = (data) => {
      if (data !== undefined) child.stdin.chunks.push(String(data));
      child.stdin.emit("end", data);
    };
    child.killed = false;
    child.kill = () => {
      child.killed = true;
      return true;
    };
    calls.push({ bin, args, options, child });
    script(child, args);
    return child;
  };
  return { spawn, calls };
}

/** Parses the hook JSON a child received on stdin. */
function stdinJSON(call) {
  const raw = call.child.stdin.chunks.join("");
  return raw ? JSON.parse(raw) : null;
}

/** Child that writes `text` to stdout and exits with `code`. */
const exitsWith = (text, code = 0) => (child) =>
  setImmediate(() => {
    if (text) child.stdout.emit("data", Buffer.from(text, "utf8"));
    child.emit("exit", code);
    child.emit("close", code);
  });

const failsToStart = () => (child) =>
  setImmediate(() => child.emit("error", new Error("ENOENT")));

const startCalls = (calls) => calls.filter((c) => c.args[1] === "start");

const contextInput = (sessionID, system) => ({ sessionID, system });

function baseSystem() {
  return [{ type: "text", text: "base" }];
}

test("start context runs once per session and is appended on every call", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("Brain: project context"));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  const first = baseSystem();
  const second = baseSystem();
  await handlers.context(contextInput("s1", first));
  await handlers.context(contextInput("s1", second));

  assert.equal(startCalls(calls).length, 1);
  assert.deepEqual(startCalls(calls)[0].args, [
    "session",
    "start",
    "--hook",
    "opencode",
    "--cwd",
    DIRECTORY,
    "--config",
    CONFIG,
  ]);
  assert.equal(first[0].text, "base\n\nBrain: project context");
  assert.equal(second[0].text, "base\n\nBrain: project context");
});

test("the start hook receives the session id as JSON on stdin", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("Brain: project context"));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  await handlers.context(contextInput("ses_start", baseSystem()));

  const [call] = startCalls(calls);
  assert.deepEqual(call.options.stdio, ["pipe", "pipe", "ignore"]);
  assert.deepEqual(stdinJSON(call), {
    session_id: "ses_start",
    cwd: DIRECTORY,
    hook_event_name: "SessionStart",
    source: "startup",
  });
});

test("a stdin write failure never breaks the start context", async () => {
  const { spawn } = fakeSpawn((child) => {
    child.stdin.end = () => {
      throw new Error("EPIPE");
    };
    exitsWith("Brain: project context")(child);
  });
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await assert.doesNotReject(handlers.context(contextInput("s1", system)));

  assert.equal(system[0].text, "base\n\nBrain: project context");
});

test("each session gets its own start run", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  await handlers.context(contextInput("s1", baseSystem()));
  await handlers.context(contextInput("s2", baseSystem()));

  assert.equal(startCalls(calls).length, 2);
});

test("empty start output appends nothing and does not re-run", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("", 0));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await handlers.context(contextInput("s1", system));
  await handlers.context(contextInput("s1", system));

  assert.deepEqual(system, [{ type: "text", text: "base" }]);
  assert.equal(startCalls(calls).length, 1);
});

test("non-zero exit resolves to empty and appends nothing", async () => {
  const { spawn } = fakeSpawn(exitsWith("should be ignored", 1));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await handlers.context(contextInput("s1", system));

  assert.deepEqual(system, [{ type: "text", text: "base" }]);
});

test("spawn error resolves to empty without throwing", async () => {
  const { spawn } = fakeSpawn(failsToStart());
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await assert.doesNotReject(handlers.context(contextInput("s1", system)));

  assert.deepEqual(system, [{ type: "text", text: "base" }]);
});

test("timeout kills the child and resolves to empty", async () => {
  const { spawn, calls } = fakeSpawn(() => {});
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn, startTimeoutMs: 20 });

  const system = baseSystem();
  await handlers.context(contextInput("s1", system));

  assert.deepEqual(system, [{ type: "text", text: "base" }]);
  assert.equal(calls[0].child.killed, true);
});

test("missing ctx.session.hook skips injection and keeps the end handoff", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const { ctx } = fakeCtx({ withHook: false });
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  assert.equal(typeof server.event, "function");
  await server.event({ event: { type: "session.idle" } });

  assert.equal(startCalls(calls).length, 0);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].args[1], "end");
  assert.deepEqual(calls[0].options.stdio, ["pipe", "ignore", "ignore"]);
  assert.deepEqual(stdinJSON(calls[0]), {
    hook_event_name: "SessionEnd",
    session_id: "",
    cwd: DIRECTORY,
    last_assistant_message: "",
  });
});

test("non-array system or missing sessionID spawns nothing", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { ...BASE_DEPS, spawn });

  await handlers.context(contextInput("s1", "not-an-array"));
  await handlers.context({ system: baseSystem() });

  assert.equal(calls.length, 0);
});

test("unconfigured binary registers no hook and spawns nothing", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const { ctx, handlers } = fakeCtx();
  createServer(ctx, { bin: "__BRAIN_BIN__", config: CONFIG, spawn });

  assert.equal(handlers.context, undefined);
  assert.equal(calls.length, 0);
});

test("session.deleted drops the cached start context", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const { ctx, handlers } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  await handlers.context(contextInput("s1", baseSystem()));
  await server.event({
    event: { type: "session.deleted", properties: { sessionID: "s1" } },
  });
  await handlers.context(contextInput("s1", baseSystem()));

  assert.equal(startCalls(calls).length, 2);
});

test("session.idle still runs the end handoff with the expected args", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const { ctx } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  await server.event({ event: { type: "session.idle" } });

  assert.deepEqual(calls[0].args, [
    "session",
    "end",
    "--hook",
    "opencode",
    "--cwd",
    DIRECTORY,
    "--config",
    CONFIG,
  ]);
  assert.equal(calls[0].options.cwd, DIRECTORY);
});

test("dispose disposes the context hook registration", async () => {
  const { spawn } = fakeSpawn(exitsWith(""));
  const { ctx, state } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  server.dispose();
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(state.registrationDisposed, true);
});

test("default export keeps the V1 server and the V2 setup entrypoints", () => {
  assert.equal(plugin.id, "brain-handoff");
  assert.equal(typeof plugin.server, "function");
  assert.equal(typeof plugin.setup, "function");
});

test("V2 setup appends the start context to system parts", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("Brain: project context"));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await f.handlers.context(contextInput("s1", system));

  assert.equal(startCalls(calls).length, 1);
  assert.equal(system[0].text, "base\n\nBrain: project context");
  await cleanup();
});

test("V2 setup runs the end handoff from the event stream", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.push({ type: "session.idle", data: { sessionID: "s1" } });
  await flush();

  assert.equal(calls.length, 1);
  assert.equal(calls[0].args[1], "end");
  assert.equal(calls[0].args[5], DIRECTORY);
  assert.deepEqual(calls[0].options.stdio, ["pipe", "ignore", "ignore"]);
  await cleanup();
});

test("the final assistant text reaches the engine via stdin JSON", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.push({
    type: "message.part.updated",
    data: {
      properties: {
        sessionID: "s1",
        part: { type: "text", text: "Done.\nDecision: keep OpenCode on stdin JSON" },
      },
    },
  });
  f.push({ type: "session.idle", data: { properties: { sessionID: "s1" } } });
  await flush();

  assert.equal(calls.length, 1);
  assert.deepEqual(stdinJSON(calls[0]), {
    hook_event_name: "SessionEnd",
    session_id: "s1",
    cwd: DIRECTORY,
    last_assistant_message: "Done.\nDecision: keep OpenCode on stdin JSON",
  });
  await cleanup();
});

test("user text parts are never sent as the final message", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.push({
    type: "message.part.updated",
    data: {
      properties: {
        sessionID: "s1",
        part: { type: "text", role: "user", text: "please fix it" },
      },
    },
  });
  f.push({ type: "session.idle", data: { properties: { sessionID: "s1" } } });
  await flush();

  assert.equal(calls.length, 1);
  assert.equal(stdinJSON(calls[0]).last_assistant_message, "");
  await cleanup();
});

test("V2 setup drops the cached start context on session.deleted", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  await f.handlers.context(contextInput("s1", baseSystem()));
  f.push({ type: "session.deleted", data: { sessionID: "s1" } });
  await flush();
  await f.handlers.context(contextInput("s1", baseSystem()));

  assert.equal(startCalls(calls).length, 2);
  await cleanup();
});

test("V2 cleanup aborts the event stream and disposes the context hook", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  await cleanup();

  assert.equal(f.state.registrationDisposed, true);
  assert.equal(f.stats.subscriptions, 1);

  f.push({ type: "session.idle", data: { sessionID: "s1" } });
  await flush();
  assert.equal(calls.length, 0);
});

test("V2 without ctx.event.subscribe keeps the start hook and does no handoff", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith("ctx"));
  const { ctx, handlers, state } = fakeCtx();
  const cleanup = await setupV2(ctx, { ...BASE_DEPS, spawn });

  const system = baseSystem();
  await handlers.context(contextInput("s1", system));

  assert.equal(system[0].text, "base\n\nctx");
  await cleanup();
  assert.equal(state.registrationDisposed, true);
  assert.equal(calls.length, 1);
});

const eventCalls = (calls) => calls.filter((c) => c.args[1] === "event");

/** The `session event` args for an internal event. */
function eventArgs(name) {
  return [
    "session",
    "event",
    "--hook",
    "opencode",
    "--event",
    name,
    "--cwd",
    DIRECTORY,
    "--config",
    CONFIG,
  ];
}

test("V2 prompt hook sends a prompt event with Claude field names", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.handlers.prompt({ sessionID: "s1", prompt: { text: "fix the build" } });

  const [call] = eventCalls(calls);
  assert.deepEqual(call.args, eventArgs("prompt"));
  assert.deepEqual(call.options.stdio, ["pipe", "ignore", "ignore"]);
  assert.deepEqual(stdinJSON(call), {
    hook_event_name: "UserPromptSubmit",
    session_id: "s1",
    prompt: "fix the build",
    cwd: DIRECTORY,
  });
  await cleanup();
});

// The engine reads at most 72 KiB of hook JSON from stdin.
const ENGINE_STDIN_CAP = 72 * 1024;
const PROMPT_BUDGET = 60 * 1024;

/** Sends one prompt through the V2 hook and returns the stdin bytes and prompt. */
async function sendPrompt(text) {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });
  f.handlers.prompt({ sessionID: "s1", prompt: { text } });
  const [call] = eventCalls(calls);
  const raw = call.child.stdin.chunks.join("");
  await cleanup();
  return { bytes: Buffer.byteLength(raw, "utf8"), prompt: JSON.parse(raw).prompt };
}

test("a long ASCII prompt is cut to 60 KiB of UTF-8", async () => {
  const { bytes, prompt } = await sendPrompt("x".repeat(70 * 1024));

  assert.equal(Buffer.byteLength(JSON.stringify(prompt), "utf8") <= PROMPT_BUDGET, true);
  assert.equal(prompt.length > PROMPT_BUDGET - 16, true, "the cut keeps nearly the whole budget");
  assert.equal(bytes < ENGINE_STDIN_CAP, true);
});

test("a long Cyrillic prompt is cut by bytes and stays under the engine stdin cap", async () => {
  // 2 bytes per character: 50 000 characters are ~98 KiB of UTF-8.
  const { bytes, prompt } = await sendPrompt("привет мир ".repeat(5000));

  assert.equal(bytes < ENGINE_STDIN_CAP, true, `stdin is ${bytes} bytes`);
  assert.equal(Buffer.byteLength(JSON.stringify(prompt), "utf8") <= PROMPT_BUDGET, true);
  assert.equal(prompt.includes("�"), false, "no character is split");
  assert.equal("привет мир ".repeat(5000).startsWith(prompt), true);
});

test("a prompt full of JSON escapes still fits the budget", async () => {
  const { bytes, prompt } = await sendPrompt('"\\'.repeat(40 * 1024));

  assert.equal(Buffer.byteLength(JSON.stringify(prompt), "utf8") <= PROMPT_BUDGET, true);
  assert.equal(bytes < ENGINE_STDIN_CAP, true);
});

test("the V2 prompt hook leaves the prompt draft unchanged and returns nothing", async () => {
  const { spawn } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });
  const draft = { sessionID: "s1", prompt: { text: "x".repeat(70 * 1024), extra: 1 } };
  const before = JSON.stringify(draft);

  const result = f.handlers.prompt(draft);

  assert.equal(result, undefined);
  assert.equal(JSON.stringify(draft), before);
  await cleanup();
});

test("at most 8 event processes run at once; the rest are dropped and counted", async () => {
  const { spawn, calls } = fakeSpawn(() => {}); // children never exit
  const drops = [];
  const { ctx } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn, onDrop: (n) => drops.push(n) });

  for (let i = 0; i < 12; i += 1) {
    await server["tool.execute.after"]({ tool: "read", sessionID: "s1" }, {});
  }

  assert.equal(eventCalls(calls).length, 8);
  assert.deepEqual(drops, [1, 2, 3, 4]);

  // A finished child frees a slot.
  calls[0].child.emit("exit", 0);
  await flush();
  await server["tool.execute.after"]({ tool: "read", sessionID: "s1" }, {});
  assert.equal(eventCalls(calls).length, 9);
});

test("V2 tool hook maps a shell command and a file path", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.handlers["tool:execute.after"]({
    sessionID: "s1",
    tool: "bash",
    input: { command: "go test ./..." },
    status: "completed",
  });
  f.handlers["tool:execute.after"]({
    sessionID: "s1",
    tool: "edit",
    input: { filePath: "/work/proj/a.go" },
    status: "error",
    error: { message: "patch failed" },
  });

  const [ok, failed] = eventCalls(calls);
  assert.deepEqual(ok.args, eventArgs("tool"));
  assert.deepEqual(stdinJSON(ok), {
    hook_event_name: "PostToolUse",
    session_id: "s1",
    tool_name: "bash",
    tool_input: { command: "go test ./..." },
    cwd: DIRECTORY,
  });
  assert.deepEqual(stdinJSON(failed), {
    hook_event_name: "PostToolUseFailure",
    session_id: "s1",
    tool_name: "edit",
    tool_input: { file_path: "/work/proj/a.go" },
    error: "patch failed",
    cwd: DIRECTORY,
  });
  await cleanup();
});

test("V2 compaction hook sends one compact event and ignores session.compacted", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  f.handlers.compaction({ sessionID: "s1", messages: [] });
  f.push({ type: "session.compacted", data: { properties: { sessionID: "s1" } } });
  await flush();

  const events = eventCalls(calls);
  assert.equal(events.length, 1);
  assert.deepEqual(events[0].args, eventArgs("compact"));
  assert.deepEqual(stdinJSON(events[0]), {
    hook_event_name: "PreCompact",
    session_id: "s1",
    cwd: DIRECTORY,
  });
  await cleanup();
});

test("V1 sends compaction from session.compacted and tools from tool.execute.after", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const { ctx, handlers } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  await server.event({ event: { type: "session.compacted", properties: { sessionID: "s1" } } });
  await server["tool.execute.after"](
    { tool: "bash", sessionID: "s1", callID: "c1", args: { command: "ls" } },
    { title: "", output: "", metadata: {} }
  );

  const [compact, tool] = eventCalls(calls);
  assert.deepEqual(compact.args, eventArgs("compact"));
  assert.equal(stdinJSON(compact).session_id, "s1");
  assert.deepEqual(stdinJSON(tool), {
    hook_event_name: "PostToolUse",
    session_id: "s1",
    tool_name: "bash",
    tool_input: { command: "ls" },
    cwd: DIRECTORY,
  });
  assert.equal(handlers.prompt, undefined, "V1 registers no V2 prompt hook");
});

test("event hooks return before the engine finishes", async () => {
  const { spawn, calls } = fakeSpawn(() => {});
  const { ctx } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn });

  await server["tool.execute.after"]({ tool: "read", sessionID: "s1" }, {});

  assert.equal(eventCalls(calls).length, 1);
  assert.equal(calls[0].child.killed, false);
});

test("start,end keeps the pre-0.30 footprint", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn, events: "start,end" });

  assert.equal(typeof f.handlers.context, "function");
  assert.equal(f.handlers.prompt, undefined);
  assert.equal(f.handlers.compaction, undefined);
  assert.equal(f.handlers["tool:execute.after"], undefined);
  f.push({ type: "session.idle", data: { sessionID: "s1" } });
  await flush();

  assert.equal(calls.length, 1);
  assert.equal(calls[0].args[1], "end");
  await cleanup();
});

test("a subset without start and end injects nothing and hands off nothing", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const { ctx, handlers } = fakeCtx();
  const server = createServer(ctx, { ...BASE_DEPS, spawn, events: "tool" });

  assert.equal(handlers.context, undefined);
  await server.event({ event: { type: "session.idle" } });
  await server.event({ event: { type: "session.compacted", properties: { sessionID: "s1" } } });
  await server["tool.execute.after"]({ tool: "read", sessionID: "s1" }, {});

  assert.equal(calls.length, 1);
  assert.deepEqual(calls[0].args, eventArgs("tool"));
});

test("an unreplaced event placeholder enables every event", async () => {
  const { spawn, calls } = fakeSpawn(exitsWith(""));
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn, events: "__BRAIN_HOOK_EVENTS__" });

  for (const name of ["context", "prompt", "compaction", "tool:execute.after"]) {
    assert.equal(typeof f.handlers[name], "function", name);
  }
  assert.equal(calls.length, 0);
  await cleanup();
});

test("a spawn failure in an event hook never throws", async () => {
  const spawn = () => {
    throw new Error("ENOENT");
  };
  const f = fakeV2Ctx();
  const cleanup = await setupV2(f.ctx, { ...BASE_DEPS, spawn });

  assert.doesNotThrow(() => f.handlers.prompt({ sessionID: "s1", prompt: { text: "hi" } }));
  assert.doesNotThrow(() => f.handlers["tool:execute.after"]({ tool: "bash", status: "completed" }));
  await cleanup();
});
