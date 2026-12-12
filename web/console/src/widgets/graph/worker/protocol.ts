/** Messages between the graph widget and its layout worker. */

/** Iterations before the first layout is shown. */
export const FIRST_ITERATIONS = 60;
/** Iterations per refinement step after that (each step is posted). */
export const STEP_ITERATIONS = 15;
/** Iterations after which the layout stops on its own ("stable"). */
export const MAX_ITERATIONS = 240;
/** Iterations a "resume" adds. */
export const RESUME_ITERATIONS = 120;
/** Seed of the community detection (same graph, same colours). */
export const COMMUNITY_SEED = 20261206;

export type LayoutRequest =
  | { type: "start"; job: number; count: number; edges: Uint32Array }
  | { type: "freeze"; job: number }
  | { type: "resume"; job: number };

export type LayoutResponse =
  | { type: "communities"; job: number; communities: Int32Array; count: number }
  | { type: "positions"; job: number; positions: Float32Array; iterations: number; first: boolean; stable: boolean; elapsedMs: number }
  | { type: "frozen"; job: number; iterations: number }
  | { type: "error"; job: number; message: string };
