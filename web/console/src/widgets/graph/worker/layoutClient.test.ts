import { describe, expect, it } from "vitest";
import type { LayoutListener } from "./layoutClient";
import { WorkerLayoutClient } from "./layoutClient";
import type { LayoutRequest, LayoutResponse } from "./protocol";

/** A worker double: records what is posted and delivers answers by hand. */
class FakeWorker {
  readonly posted: LayoutRequest[] = [];
  terminated = false;
  onmessage: ((event: MessageEvent<LayoutResponse>) => void) | null = null;
  onerror: ((event: ErrorEvent) => void) | null = null;

  postMessage(request: LayoutRequest): void {
    this.posted.push(request);
  }

  terminate(): void {
    this.terminated = true;
  }

  answer(message: LayoutResponse): void {
    this.onmessage?.(new MessageEvent("message", { data: message }));
  }
}

function listener(): LayoutListener & { log: string[] } {
  const log: string[] = [];
  return {
    log,
    communities: (_communities, count) => log.push(`communities:${count}`),
    positions: (_positions, info) => log.push(`positions:${info.iterations}`),
    frozen: (iterations) => log.push(`frozen:${iterations}`),
    failed: (message) => log.push(`failed:${message}`),
  };
}

function client() {
  const workers: FakeWorker[] = [];
  const layout = new WorkerLayoutClient(() => {
    const worker = new FakeWorker();
    workers.push(worker);
    return worker as unknown as Worker;
  });
  return { layout, workers };
}

const positions = (job: number, iterations: number): LayoutResponse => ({
  type: "positions", job, positions: new Float32Array(4), iterations, first: iterations === 60, stable: false, elapsedMs: 5,
});

describe("WorkerLayoutClient", () => {
  it("ignores answers of a job that a newer start replaced", () => {
    // Arrange
    const { layout, workers } = client();
    const first = listener();
    const second = listener();
    layout.start(2, new Uint32Array([0, 1]), first);
    // Act: a new graph arrives while the first layout is still running.
    layout.start(2, new Uint32Array([0, 1]), second);
    const worker = workers[0];
    worker?.answer(positions(1, 60));
    worker?.answer(positions(2, 60));
    // Assert
    expect(workers).toHaveLength(1);
    expect(worker?.posted.map((request) => `${request.type}:${request.job}`)).toEqual(["start:1", "start:2"]);
    expect(first.log).toEqual([]);
    expect(second.log).toEqual(["positions:60"]);
  });

  it("sends freeze and resume for the current job", () => {
    const { layout, workers } = client();
    const events = listener();
    layout.start(1, new Uint32Array(0), events);
    layout.freeze();
    layout.resume();
    workers[0]?.answer({ type: "frozen", job: 1, iterations: 75 });
    expect(workers[0]?.posted.map((request) => request.type)).toEqual(["start", "freeze", "resume"]);
    expect(events.log).toEqual(["frozen:75"]);
  });

  it("delivers nothing after terminate", () => {
    const { layout, workers } = client();
    const events = listener();
    layout.start(1, new Uint32Array(0), events);
    const worker = workers[0];
    layout.dispose();
    worker?.answer(positions(1, 60));
    worker?.answer({ type: "communities", job: 1, communities: new Int32Array(1), count: 1 });
    expect(worker?.terminated).toBe(true);
    expect(events.log).toEqual([]);
  });

  it("reports a worker error and an error answer as a failed layout", () => {
    const { layout, workers } = client();
    const events = listener();
    layout.start(1, new Uint32Array(0), events);
    let prevented = false;
    const event = { message: "boom", preventDefault: () => { prevented = true; } } as unknown as ErrorEvent;
    workers[0]?.onerror?.(event);
    workers[0]?.answer({ type: "error", job: 1, message: "bad graph" });
    expect(prevented).toBe(true);
    expect(events.log).toEqual(["failed:boom", "failed:bad graph"]);
  });

  it("reports a worker that cannot start as failed instead of throwing", () => {
    const layout = new WorkerLayoutClient(() => {
      throw new Error("blocked");
    });
    const events = listener();
    expect(() => layout.start(1, new Uint32Array(0), events)).not.toThrow();
    expect(events.log).toEqual(["failed:blocked"]);
  });

  it("starts a new worker after dispose", () => {
    const { layout, workers } = client();
    layout.start(1, new Uint32Array(0), listener());
    layout.dispose();
    const events = listener();
    layout.start(1, new Uint32Array(0), events);
    workers[1]?.answer(positions(2, 60));
    expect(workers).toHaveLength(2);
    expect(events.log).toEqual(["positions:60"]);
  });
});
