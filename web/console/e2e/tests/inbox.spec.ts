import { createHash } from "node:crypto";
import { Api } from "./support/api";
import { unique } from "./support/env";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 6: promote a proposal from the inbox; the record opens; a replay
// of the same promotion (a second tab that still shows it pending) answers
// "already promoted" with a link to the same record. The proposal is this
// test's own, written through the API like a connector would.

async function createProposal(carol: Api, title: string): Promise<string> {
  const externalId = unique("e2e-proposal");
  const id = `proposal-github-${createHash("sha256").update(`apollo\0github\0${externalId}`).digest("hex").slice(0, 12)}`;
  await carol.ok("PUT", `/v1/proposals/${id}`, {
    schemaVersion: 1, projectId: "apollo", id, kind: "note", rule: "e2e", confidence: 0.6, connectionId: "github",
    externalId, title, body: `Body of ${title}.`, payloadHash: "", status: "pending",
  });
  return id;
}

test("promote opens the new record; a replay from a second tab says already promoted", async ({ page, guard }) => {
  const carol = await Api.as("carol");
  const title = unique("promote-me");
  await createProposal(carol, title);

  await signIn(page, "carol");
  const second = await guard.newPage();
  await signIn(second, "carol");
  for (const tab of [page, second]) {
    await tab.goto("/inbox?project=apollo");
    await expect(tab.getByTestId("inbox-card").filter({ hasText: title })).toBeVisible();
  }

  const card = page.getByTestId("inbox-card").filter({ hasText: title });
  await card.getByTestId("inbox-promote-btn").click();
  await page.getByTestId("inbox-promote-confirm-btn").click();
  const promoted = page.getByTestId("inbox-promoted");
  await expect(promoted).toBeVisible();
  await expect(promoted).not.toHaveAttribute("data-already", /.+/);
  const link = promoted.getByTestId("inbox-record-link");
  const href = await link.getAttribute("href");
  expect(href).toMatch(/^\/knowledge\/note\/[\w-]+$/);
  await link.click();
  await expect(page.getByTestId("knowledge-record-page-root")).toBeVisible();
  await expect(page.getByTestId("knowledge-record-body")).toBeVisible();

  const stale = second.getByTestId("inbox-card").filter({ hasText: title });
  await stale.getByTestId("inbox-promote-btn").click();
  await second.getByTestId("inbox-promote-confirm-btn").click();
  const replay = second.getByTestId("inbox-promoted");
  await expect(replay).toHaveAttribute("data-already", "true");
  await expect(replay.getByTestId("inbox-record-link")).toHaveAttribute("href", href ?? "");
});
