import type { Page } from "@playwright/test";
import { Api } from "./support/api";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 3: the 2,000-node fixture (seeded by `npm run e2e`) on alice's graph.

/** Generous ceilings: they catch a hang or a broken renderer, not the spec's 30 fps target. */
const LOAD_CEILING_MS = 30_000;
const FRAME_P95_CEILING_MS = 1000;
const GRAPH_URL = "/graph?project=graph-fixture";

/** A fixture note whose label is unique, so a search has one clear answer. */
async function uniqueFixtureLabel(): Promise<string> {
  const alice = await Api.as("alice");
  const graph = await alice.ok<{ nodes: Array<{ kind: string; label: string; project?: string }> }>("GET", "/v1/graph?scope=me&limit=5000");
  const counts = new Map<string, number>();
  for (const node of graph.nodes) counts.set(node.label, (counts.get(node.label) ?? 0) + 1);
  const label = graph.nodes.find((node) => node.project === "graph-fixture" && node.kind === "note" && counts.get(node.label) === 1)?.label;
  if (!label) throw new Error("the graph fixture has no note with a unique label");
  return label;
}

/** Distinct colours and the share of pixels unlike the most common one, decoded by the browser. */
async function pixelStats(page: Page, png: Buffer): Promise<{ colours: number; drawn: number }> {
  return page.evaluate(async (base64) => {
    const image = new Image();
    image.src = `data:image/png;base64,${base64}`;
    await image.decode();
    const canvas = document.createElement("canvas");
    canvas.width = image.width;
    canvas.height = image.height;
    const context = canvas.getContext("2d");
    if (!context) return { colours: 0, drawn: 0 };
    context.drawImage(image, 0, 0);
    const data = context.getImageData(0, 0, canvas.width, canvas.height).data;
    const counts = new Map<number, number>();
    for (let i = 0; i < data.length; i += 4) {
      const key = ((data[i] ?? 0) << 16) | ((data[i + 1] ?? 0) << 8) | (data[i + 2] ?? 0);
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
    const background = Math.max(...counts.values());
    const total = data.length / 4;
    return { colours: counts.size, drawn: (total - background) / total };
  }, png.toString("base64"));
}

test("the 2,000-node graph loads, draws, can be searched, and stays responsive", async ({ page }, testInfo) => {
  const label = await uniqueFixtureLabel();
  await signIn(page, "alice");
  const started = Date.now();
  await page.goto(GRAPH_URL);
  const canvas = page.getByTestId("graph-canvas");
  await expect(canvas).toHaveAttribute("data-first-layout-ms", /^\d+(\.\d+)?$/, { timeout: LOAD_CEILING_MS });
  const loadMs = Date.now() - started;
  const firstLayoutMs = Number(await canvas.getAttribute("data-first-layout-ms"));
  await expect(page.getByTestId("graph-webgl-unavailable")).toHaveCount(0);
  await expect(page.getByTestId("graph-renderer-failed")).toHaveCount(0);

  // The WebGL stage alone: the 2D labels layer above it is hidden for the
  // check, so labels cannot stand in for nodes and edges that were not drawn.
  const hidden = await canvas.evaluate((root) => {
    const stage = root.querySelector("canvas.sigma-stage");
    const others = [...root.querySelectorAll("canvas")].filter((layer) => layer !== stage);
    for (const layer of others) layer.style.visibility = "hidden";
    return stage ? others.length : -1;
  });
  expect(hidden, "the WebGL stage canvas exists").toBeGreaterThanOrEqual(0);
  const pixels = await pixelStats(page, await canvas.screenshot());
  await canvas.evaluate((root) => root.querySelectorAll("canvas").forEach((layer) => layer.style.removeProperty("visibility")));
  testInfo.annotations.push({ type: "webgl stage", description: `${pixels.colours} colours, ${(pixels.drawn * 100).toFixed(2)} % drawn, ${hidden} 2D layers hidden` });
  expect(pixels.colours, "distinct colours drawn by WebGL").toBeGreaterThan(8);
  expect(pixels.drawn, "share of pixels drawn by WebGL").toBeGreaterThan(0.005);

  // Frame time while the camera moves: wheel zoom in and out over the canvas.
  const box = await canvas.boundingBox();
  if (!box) throw new Error("graph canvas has no box");
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.evaluate(() => {
    const frames: number[] = [];
    (window as unknown as { __e2eFrames: number[] }).__e2eFrames = frames;
    let last = performance.now();
    const tick = (now: number) => {
      frames.push(now - last);
      last = now;
      if (frames.length < 100_000 && (window as unknown as { __e2eFrames?: number[] }).__e2eFrames === frames) requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  });
  for (let step = 0; step < 30; step += 1) await page.mouse.wheel(0, step < 15 ? -120 : 120);
  const frames = await page.evaluate(() => {
    const own = window as unknown as { __e2eFrames?: number[] };
    const taken = own.__e2eFrames ?? [];
    delete own.__e2eFrames;
    return taken.slice(1);
  });
  const sorted = [...frames].sort((a, b) => a - b);
  const pick = (q: number) => sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))] ?? 0;
  const median = pick(0.5);
  const p95 = pick(0.95);
  testInfo.annotations.push({
    type: "graph",
    description: `load ${loadMs} ms (first layout ${firstLayoutMs} ms), ${frames.length} frames, median ${median.toFixed(1)} ms, p95 ${p95.toFixed(1)} ms, max ${(sorted.at(-1) ?? 0).toFixed(1)} ms; canvas ${pixels.colours} colours, ${(pixels.drawn * 100).toFixed(1)}% drawn`,
  });
  console.log(`graph: ${testInfo.annotations.at(-1)?.description}`);
  expect(frames.length).toBeGreaterThan(5);
  expect(p95, "95th percentile frame time while zooming").toBeLessThan(FRAME_P95_CEILING_MS);

  await page.getByTestId("graph-search-input").fill(label);
  const result = page.getByTestId("graph-search-result-btn").filter({ hasText: label });
  await expect(result).toHaveCount(1);
  await result.click();
  await expect(page.getByTestId("graph-node-title")).toHaveText(label);
});

test("at phone width the graph is a list that can be walked", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  await signIn(page, "alice");
  await page.goto(GRAPH_URL);
  await expect(page.getByTestId("graph-list")).toBeVisible({ timeout: LOAD_CEILING_MS });
  await expect(page.getByTestId("graph-canvas")).toHaveCount(0);
  const nodes = page.getByTestId("graph-list-node-btn");
  await expect(nodes.first()).toBeVisible();
  await nodes.first().click();
  await expect(page.getByTestId("graph-list-back-btn")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
});
