import type { Page } from "@playwright/test";
import { Api } from "./support/api";
import { unique } from "./support/env";
import { expect, signIn, test } from "./support/fixtures";

// Scenario 2: S4 acceptance 2 through the interface. The console has no page
// that creates a note, so carol's notes are written through the API with her
// own session; everything a user sees is checked in the browser.

/** The record page's one read of a note the reader may not see answers 404. */
const notFound = (id: string) => ({ url: new RegExp(`/v1/notes/${id}$`), text: /404/, max: 1 });

const recordLink = (page: Page, id: string) => page.locator(`[data-testid=knowledge-record-link][href$="/${id}"]`);

async function listApolloNotes(page: Page, controlId: string): Promise<void> {
  await page.goto("/knowledge?project=apollo&kind=note&scope=all");
  // A record the reader can see: the list has loaded when it shows.
  await expect(recordLink(page, controlId)).toBeVisible();
}

const searchPath = (title: string, project?: string) =>
  `/knowledge?${project ? `project=${project}&` : ""}q=${encodeURIComponent(title)}`;

/** The search for `title` lists record `id` (the index may follow the write by a moment). */
async function searchFinds(page: Page, title: string, id: string, project?: string): Promise<void> {
  await expect(async () => {
    await page.goto(searchPath(title, project));
    await expect(recordLink(page, id)).toBeVisible({ timeout: 2_000 });
  }).toPass({ timeout: 15_000 });
}

test("a private note is absent for another member in list, search and by URL until it is shared; then it shows", async ({ guard }) => {
  const carol = await Api.as("carol");
  const erin = await Api.as("erin");
  const title = unique("private-note");
  const noteId = await carol.createNote("apollo", title, "private");
  guard.allowConsoleErrors(notFound(noteId));
  const controlId = await erin.createNote("apollo", unique("erin-control"), "project");

  const erinPage = await guard.newPage();
  await signIn(erinPage, "erin");
  await listApolloNotes(erinPage, controlId);
  await expect(recordLink(erinPage, noteId)).toHaveCount(0);
  // Positive control first: the search works and finds carol's note for carol.
  const carolPage = await guard.newPage();
  await signIn(carolPage, "carol");
  await searchFinds(carolPage, title, noteId, "apollo");
  await erinPage.goto(searchPath(title, "apollo"));
  await expect(erinPage.getByTestId("knowledge-no-results")).toBeVisible();
  await erinPage.goto(`/knowledge/note/${noteId}`);
  await expect(erinPage.getByTestId("knowledge-record-error")).toBeVisible();
  await expect(erinPage.getByTestId("knowledge-record-body")).toHaveCount(0);
  expect((await erin.call("GET", `/v1/notes/${noteId}`)).status).toBe(404);

  await carolPage.goto(`/knowledge/note/${noteId}`);
  await expect(carolPage.getByTestId("knowledge-record-body")).toBeVisible();
  await carolPage.getByTestId("knowledge-share-select").selectOption("project");
  await carolPage.getByTestId("knowledge-share-btn").click();
  await carolPage.getByTestId("knowledge-share-confirm-btn").click();
  await expect(carolPage.getByTestId("knowledge-share-dialog")).toBeHidden();
  await expect(carolPage.getByTestId("knowledge-share-select")).not.toHaveValue("project");

  await listApolloNotes(erinPage, controlId);
  await expect(recordLink(erinPage, noteId)).toBeVisible();
  // The same search that found nothing for erin now lists the note.
  await searchFinds(erinPage, title, noteId, "apollo");
  await erinPage.goto(`/knowledge/note/${noteId}`);
  await expect(erinPage.getByTestId("knowledge-record-body")).toBeVisible();
});

test("an admin reads a member's private record through the audited gate; the member sees that read on her access page", async ({ guard }) => {
  const carol = await Api.as("carol");
  const noteId = await carol.createNote("apollo", unique("audited-note"), "private");

  const bobPage = await guard.newPage();
  await signIn(bobPage, "bob");
  await bobPage.goto(`/knowledge/note/${noteId}`);
  const gate = bobPage.getByTestId("knowledge-record-reason-required");
  const read = bobPage.getByTestId("knowledge-record-audited-read");
  await expect(gate.or(read)).toBeVisible();
  // `access.require_reason` decides whether the server asks for a reason first.
  if (await gate.isVisible()) {
    // With access.require_reason on, the first read is refused until a reason comes.
    guard.allowConsoleErrors({ url: new RegExp(`/v1/notes/${noteId}$`), text: /4\d\d/, max: 1 });
    await bobPage.getByTestId("knowledge-record-reason-dialog-input").fill("End-to-end check of the audited read");
    await bobPage.getByTestId("knowledge-record-reason-dialog-confirm-btn").click();
  }
  await expect(read).toBeVisible();
  await expect(bobPage.getByTestId("knowledge-record-body")).toBeVisible();

  const carolPage = await guard.newPage();
  await signIn(carolPage, "carol");
  await carolPage.goto("/access");
  await expect(carolPage.getByTestId("access-table")).toBeVisible();
  const row = carolPage.locator(`[data-testid=access-row-link][href$="/${noteId}"]`);
  await expect(row).toHaveCount(1);
  const mine = await carol.ok<{ items: Array<{ entityId?: string; actorId?: string }> }>("GET", "/v1/access-audit/mine?limit=200");
  const bob = await Api.as("bob");
  expect(mine.items.filter((item) => item.entityId === noteId).map((item) => item.actorId)).toEqual([bob.userId]);
});

test("the restricted project cassini is invisible to a member who is not in it", async ({ page, guard }) => {
  const erin = await Api.as("erin");
  const title = unique("cassini-note");
  const noteId = await erin.createNote("cassini", title, "project");
  guard.allowConsoleErrors(notFound(noteId));

  // Positive control: erin, a member of cassini, finds the note by the same search.
  const erinPage = await guard.newPage();
  await signIn(erinPage, "erin");
  await searchFinds(erinPage, title, noteId);

  await signIn(page, "carol");
  await page.goto("/knowledge");
  const projects = page.getByTestId("knowledge-project-select");
  await expect(projects.locator("option[value=apollo]")).toBeAttached();
  await expect(projects.locator("option[value=cassini]")).toHaveCount(0);
  await page.goto(searchPath(title));
  await expect(page.getByTestId("knowledge-no-results")).toBeVisible();
  await page.goto(`/knowledge/note/${noteId}`);
  await expect(page.getByTestId("knowledge-record-error")).toBeVisible();
  await expect(page.getByTestId("knowledge-record-body")).toHaveCount(0);
  const carol = await Api.as("carol");
  expect((await carol.call("GET", `/v1/notes/${noteId}`)).status).toBe(404);
});
