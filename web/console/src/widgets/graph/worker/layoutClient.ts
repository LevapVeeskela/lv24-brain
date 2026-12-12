import type { LayoutRequest, LayoutResponse } from "./protocol";

export interface LayoutListener {
  communities(communities: Int32Array, count: number): void;
  positions(positions: Float32Array, info: { iterations: number; first: boolean; stable: boolean; elapsedMs: number }): void;
  frozen(iterations: number): void;
  failed(message: string): void;
}

/** The layout off the main thread, behind an interface so tests use a fake. */
export interface LayoutClient {
  /** Starts a new layout; the previous job's messages are ignored from now on. */
  start(count: number, edges: Uint32Array, listener: LayoutListener): void;
  freeze(): void;
  resume(): void;
  /** Terminates the worker. */
  dispose(): void;
}

export type LayoutClientFactory = () => LayoutClient;

/** Starts the bundled module worker; a same-origin script URL, never blob: or data:. */
function startWorker(): Worker {
  return new Worker(new URL("./graph-layout.worker.ts", import.meta.url), { type: "module", name: "graph-layout" });
}

export class WorkerLayoutClient implements LayoutClient {
  #worker: Worker | null = null;
  #job = 0;
  #listener: LayoutListener | null = null;
  readonly #create: () => Worker;

  constructor(create: () => Worker = startWorker) {
    this.#create = create;
  }

  start(count: number, edges: Uint32Array, listener: LayoutListener): void {
    this.#job += 1;
    this.#listener = listener;
    let worker: Worker;
    try {
      worker = this.#ensure();
    } catch (error) {
      // A worker that cannot start (blocked by policy, no module workers): the graph keeps its start positions.
      listener.failed(error instanceof Error ? error.message : "layout worker failed");
      return;
    }
    const request: LayoutRequest = { type: "start", job: this.#job, count, edges };
    worker.postMessage(request, [edges.buffer]);
  }

  freeze(): void {
    this.#send({ type: "freeze", job: this.#job });
  }

  resume(): void {
    this.#send({ type: "resume", job: this.#job });
  }

  dispose(): void {
    this.#worker?.terminate();
    this.#worker = null;
    this.#listener = null;
  }

  #send(request: LayoutRequest): void {
    this.#worker?.postMessage(request);
  }

  #ensure(): Worker {
    if (this.#worker) return this.#worker;
    const worker = this.#create();
    worker.onmessage = (event: MessageEvent<LayoutResponse>) => this.#receive(event.data);
    worker.onerror = (event) => {
      event.preventDefault();
      this.#listener?.failed(event.message || "layout worker failed");
    };
    this.#worker = worker;
    return worker;
  }

  #receive(message: LayoutResponse): void {
    const listener = this.#listener;
    if (!listener || message.job !== this.#job) return;
    switch (message.type) {
      case "communities":
        listener.communities(message.communities, message.count);
        break;
      case "positions":
        listener.positions(message.positions, message);
        break;
      case "frozen":
        listener.frozen(message.iterations);
        break;
      case "error":
        listener.failed(message.message);
        break;
    }
  }
}
