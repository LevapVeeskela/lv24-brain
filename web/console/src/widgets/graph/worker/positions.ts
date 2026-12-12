/** Start positions of the layout; also the fallback when the layout worker fails. Pure, no graph library. */

/** Golden-angle spiral: deterministic, spread out, no two nodes on one point. */
export function initialPositions(count: number): Float32Array {
  const positions = new Float32Array(count * 2);
  const angle = Math.PI * (3 - Math.sqrt(5));
  for (let index = 0; index < count; index += 1) {
    const radius = 10 * Math.sqrt(index + 0.5);
    positions[2 * index] = radius * Math.cos(index * angle);
    positions[2 * index + 1] = radius * Math.sin(index * angle);
  }
  return positions;
}
