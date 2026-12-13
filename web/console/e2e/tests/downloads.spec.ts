import { readFile } from "node:fs/promises";
import type { Locator, Page } from "@playwright/test";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 7: downloads under the CSP. Each is a real `download` event with a
// non-empty file; the shared guard fails the test on any CSP violation.

/** Entry names from a zip's central directory (found through its end record). */
function zipEntries(bytes: Buffer): string[] {
  const end = bytes.lastIndexOf(Buffer.from([0x50, 0x4b, 0x05, 0x06]));
  expect(end, "end of central directory record").toBeGreaterThanOrEqual(0);
  const count = bytes.readUInt16LE(end + 10);
  let offset = bytes.readUInt32LE(end + 16);
  const names: string[] = [];
  for (let index = 0; index < count; index += 1) {
    expect(bytes.readUInt32LE(offset), "central directory header").toBe(0x02014b50);
    const nameLength = bytes.readUInt16LE(offset + 28);
    const extraLength = bytes.readUInt16LE(offset + 30);
    const commentLength = bytes.readUInt16LE(offset + 32);
    names.push(bytes.subarray(offset + 46, offset + 46 + nameLength).toString("utf8"));
    offset += 46 + nameLength + extraLength + commentLength;
  }
  return names;
}

/** A naive CSV split (the audit export quotes fields; no field of these rows holds a comma). */
const csvRows = (text: string) => text.replace(/^\uFEFF/, "").split("\r\n").filter((line) => line.length > 0);

async function download(page: Page, button: Locator): Promise<{ name: string; bytes: Buffer }> {
  const pending = page.waitForEvent("download");
  await button.click();
  const file = await pending;
  const path = await file.path();
  const bytes = await readFile(path);
  expect(bytes.length, `${file.suggestedFilename()} is empty`).toBeGreaterThan(0);
  return { name: file.suggestedFilename(), bytes };
}

test("audit CSV: UTF-8 BOM and CRLF line ends", async ({ page }) => {
  await signIn(page, "bob");
  await page.goto("/admin/audit");
  await expect(page.getByTestId("admin-audit-table")).toBeVisible();
  const { name, bytes } = await download(page, page.getByTestId("admin-audit-export-btn"));
  expect(name).toMatch(/\.csv$/);
  expect([...bytes.subarray(0, 3)]).toEqual([0xef, 0xbb, 0xbf]);
  const text = bytes.toString("utf8");
  expect(text).toContain("\r\n");
  expect(text.replace(/\r\n/g, "")).not.toMatch(/(?<!\r)\n/);
  const rows = csvRows(text);
  expect(rows.length, "a header and at least one audit row").toBeGreaterThanOrEqual(2);
  const header = (rows[0] ?? "").split(",").map((cell) => cell.replace(/^"|"$/g, "").trim().toLowerCase());
  expect(header.length, "header columns").toBeGreaterThanOrEqual(3);
  expect(header.some((cell) => /time|date|at$/.test(cell)), `a time column in ${header.join(",")}`).toBe(true);
  expect(header.some((cell) => /action|event|kind/.test(cell)), `an action column in ${header.join(",")}`).toBe(true);
});

test("exchange export: a zip archive", async ({ page }) => {
  await signIn(page, "alice");
  await page.goto("/admin/exchange");
  await page.getByTestId("admin-exchange-scope-select").selectOption("me");
  const { name, bytes } = await download(page, page.getByTestId("admin-exchange-export-btn"));
  expect(name).toMatch(/\.zip$/);
  expect(bytes.subarray(0, 4).toString("latin1")).toBe("PK\u0003\u0004");
  const entries = zipEntries(bytes);
  expect(entries.length, "entries in the archive").toBeGreaterThan(0);
  expect(entries.some((entry) => entry.endsWith("manifest.json")), `a manifest among ${entries.join(", ")}`).toBe(true);
});

test("graph PNG and JSON", async ({ page }) => {
  await signIn(page, "carol");
  // One small project (the default scope is every project carol reads, the
  // 2,000-node fixture included): this test is about the files, not the load.
  await page.goto("/graph?project=apollo");
  const canvas = page.getByTestId("graph-canvas");
  // A state other than the canvas fails here with its own test id in the message.
  const settled = canvas.or(page.locator("[data-testid=graph-error], [data-testid=graph-empty], [data-testid=graph-webgl-unavailable], [data-testid=graph-renderer-failed], [data-testid=graph-layout-failed]"));
  await expect(settled).toBeVisible({ timeout: 30_000 });
  await expect(canvas, `graph state: ${await settled.first().getAttribute("data-testid")}`).toBeVisible();
  await expect(canvas).toHaveAttribute("data-first-layout-ms", /^\d+(\.\d+)?$/, { timeout: 30_000 });
  const png = await download(page, page.getByTestId("graph-export-png-btn"));
  expect(png.name).toMatch(/\.png$/);
  expect([...png.bytes.subarray(0, 8)]).toEqual([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  // IHDR is the first chunk: width and height follow its type.
  expect(png.bytes.subarray(12, 16).toString("latin1")).toBe("IHDR");
  expect(png.bytes.readUInt32BE(16), "PNG width").toBeGreaterThan(0);
  expect(png.bytes.readUInt32BE(20), "PNG height").toBeGreaterThan(0);
  // A drawn 2,000-node graph, not an empty frame (a blank PNG of this size is a few KB).
  expect(png.bytes.length, "PNG size").toBeGreaterThan(20_000);
  const json = await download(page, page.getByTestId("graph-export-json-btn"));
  expect(json.name).toMatch(/\.json$/);
  const parsed = JSON.parse(json.bytes.toString("utf8")) as { nodes?: unknown[]; edges?: unknown[] };
  // The canvas names its counts ("Graph with 1,234 nodes and 56 relations."): the export holds the same graph.
  const label = (await page.getByTestId("graph-canvas").getAttribute("aria-label")) ?? "";
  const [nodes, edges] = (label.match(/[\d,]+/g) ?? []).map((count) => Number(count.replace(/,/g, "")));
  expect(nodes, `node count in "${label}"`).toBeGreaterThan(0);
  expect(parsed.nodes?.length, "nodes in the export").toBe(nodes);
  expect(parsed.edges?.length, "edges in the export").toBe(edges);
});
