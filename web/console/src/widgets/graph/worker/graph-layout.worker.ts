import { createLayoutGraph, detectCommunities, readPositions, runIterations, type LayoutGraph } from "./layoutCore";
import { initialPositions } from "./positions";
import {
  COMMUNITY_SEED, FIRST_ITERATIONS, MAX_ITERATIONS, RESUME_ITERATIONS, STEP_ITERATIONS, type LayoutRequest, type LayoutResponse,
} from "./protocol";

/**
 * The graph layout worker: a real same-origin script (bundled by Vite), since
 * the CSP blocks blob: and data: workers. It computes communities once, a
 * first layout, then refines in small steps until MAX_ITERATIONS or a freeze.
 */
interface Job {
  id: number;
  layout: LayoutGraph;
  iterations: number;
  budget: number;
  frozen: boolean;
  timer: ReturnType<typeof setTimeout> | undefined;
  started: number;
}

let current: Job | null = null;

// The app is typed with the DOM library; `postMessage(message, { transfer })` has the
// same shape on a Window and on a DedicatedWorkerGlobalScope.
const post = (message: LayoutResponse, transfer: Transferable[] = []) => self.postMessage(message, { transfer });

function postPositions(job: Job, first: boolean): void {
  const positions = readPositions(job.layout);
  const stable = job.iterations >= job.budget;
  post({ type: "positions", job: job.id, positions, iterations: job.iterations, first, stable, elapsedMs: performance.now() - job.started },
    [positions.buffer]);
}

function step(job: Job): void {
  job.timer = undefined;
  if (current !== job || job.frozen || job.iterations >= job.budget) return;
  const count = Math.min(STEP_ITERATIONS, job.budget - job.iterations);
  runIterations(job.layout, count);
  job.iterations += count;
  postPositions(job, false);
  schedule(job);
}

function schedule(job: Job): void {
  // A macrotask between steps lets a freeze message in.
  if (!job.frozen && job.iterations < job.budget) job.timer = setTimeout(() => step(job), 0);
}

function start(id: number, count: number, edges: Uint32Array): void {
  if (current?.timer !== undefined) clearTimeout(current.timer);
  const started = performance.now();
  const layout = createLayoutGraph(count, edges, initialPositions(count));
  const job: Job = { id, layout, iterations: 0, budget: MAX_ITERATIONS, frozen: false, timer: undefined, started };
  current = job;
  const communities = detectCommunities(layout, COMMUNITY_SEED);
  post({ type: "communities", job: id, communities, count: communities.reduce((max, value) => Math.max(max, value + 1), 0) },
    [communities.buffer]);
  runIterations(layout, FIRST_ITERATIONS);
  job.iterations = FIRST_ITERATIONS;
  postPositions(job, true);
  schedule(job);
}

self.onmessage = (event: MessageEvent<LayoutRequest>) => {
  const message = event.data;
  try {
    if (message.type === "start") {
      start(message.job, message.count, message.edges);
      return;
    }
    const job = current;
    if (!job || job.id !== message.job) return;
    if (message.type === "freeze") {
      job.frozen = true;
      if (job.timer !== undefined) clearTimeout(job.timer);
      job.timer = undefined;
      post({ type: "frozen", job: job.id, iterations: job.iterations });
    } else {
      job.frozen = false;
      job.budget = Math.max(job.budget, job.iterations) + RESUME_ITERATIONS;
      schedule(job);
    }
  } catch (failure) {
    post({ type: "error", job: message.job, message: failure instanceof Error ? failure.message : "layout failed" });
  }
};
