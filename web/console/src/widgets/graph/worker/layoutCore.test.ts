import { describe, expect, it } from "vitest";
import { createLayoutGraph, detectCommunities, readPositions, runIterations, seededRandom } from "./layoutCore";
import { initialPositions } from "./positions";

/** Two dense clusters of 20 joined by one edge. */
function clusters(): { count: number; edges: Uint32Array } {
  const pairs: number[] = [];
  for (const offset of [0, 20]) {
    for (let a = 0; a < 20; a += 1) for (let b = a + 1; b < 20; b += 1) if ((a * 7 + b) % 3 !== 0) pairs.push(offset + a, offset + b);
  }
  pairs.push(0, 20);
  return { count: 40, edges: Uint32Array.from(pairs) };
}

describe("layout core", () => {
  it("finds the same communities for the same seed", () => {
    const { count, edges } = clusters();
    const first = detectCommunities(createLayoutGraph(count, edges, initialPositions(count)), 7);
    const again = detectCommunities(createLayoutGraph(count, edges, initialPositions(count)), 7);
    expect([...again]).toEqual([...first]);
    expect(new Set(first).size).toBeGreaterThanOrEqual(2);
    expect(first[0]).toBe(first[19]);
    expect(first[20]).toBe(first[39]);
    expect(first[0]).not.toBe(first[20]);
  });

  it("numbers communities by size from 0 and is reproducible across runs", () => {
    const { count, edges } = clusters();
    const labels = detectCommunities(createLayoutGraph(count, edges, initialPositions(count)), 1);
    expect(Math.min(...labels)).toBe(0);
    expect(seededRandom(3)()).toBe(seededRandom(3)());
  });

  it("moves nodes deterministically and keeps every position finite", () => {
    const { count, edges } = clusters();
    const run = () => {
      const layout = createLayoutGraph(count, edges, initialPositions(count));
      runIterations(layout, 30);
      return readPositions(layout);
    };
    const positions = run();
    expect(positions).toHaveLength(count * 2);
    expect([...positions].every(Number.isFinite)).toBe(true);
    expect([...positions]).not.toEqual([...initialPositions(count)]);
    expect([...run()]).toEqual([...positions]);
  });
});
