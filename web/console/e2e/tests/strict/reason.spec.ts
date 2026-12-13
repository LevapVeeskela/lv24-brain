import type { Page } from "@playwright/test";
import { Api } from "../support/api";
import { unique } from "../support/env";
import { expect, signIn, test } from "../support/fixtures";
import { createSubject, readsOf, type Subject } from "./subject";

// Scenario: the audited read with a required reason, on the strict stand
// (access.require_reason on). An admin opening another user's private record,
// private session and account counts is asked for a reason; cancelling sends
// nothing and records nothing; a reason of 10 to 200 characters lets the read
// through, and the owner sees it with that reason on "Who looked at my data".

/** The console's own rule: at least 10 characters (the server needs a non-empty reason). */
const TOO_SHORT = "too short";

interface Gate {
  /** The page that asks. */
  path: (subject: Subject) => string;
  /** Opens the gate where the page needs a click first (the counts). */
  open?: (page: Page) => Promise<void>;
  /** The test-id prefix of the page's notice, button and dialog. */
  prefix: string;
  /** What shows once the read went through. */
  done: string;
  /** The reads the page sends before it asks: each is refused with 400 once. */
  refused: (subject: Subject) => RegExp[];
  /** The entity every access-audit row of the read names. */
  entity: (subject: Subject) => { kind: string; id: string };
  /** The routes of those rows, sorted: one `read` row per request that read the entity. */
  routes: string[];
}

const GATES: Record<string, Gate> = {
  record: {
    path: (subject) => `/knowledge/note/${subject.noteId}`,
    prefix: "knowledge-record",
    done: "knowledge-record-audited-read",
    refused: (subject) => [new RegExp(`/v1/notes/${subject.noteId}$`)],
    entity: (subject) => ({ kind: "note", id: subject.noteId }),
    routes: ["GET /v1/notes/{id}"],
  },
  session: {
    path: (subject) => `/sessions/${subject.sessionId}`,
    prefix: "session",
    done: "session-audited-read",
    refused: (subject) => [new RegExp(`/v1/sessions/${subject.sessionId}$`)],
    entity: (subject) => ({ kind: "session", id: subject.sessionId }),
    // The session and each of its sub-resources read the session (docs/security.md, audit of reads).
    routes: ["GET /v1/sessions/{id}", "GET /v1/sessions/{id}/events", "GET /v1/sessions/{id}/records", "GET /v1/takeaways"],
  },
  counts: {
    path: (subject) => `/admin/users/${subject.userId}`,
    open: (page) => page.getByTestId("admin-user-stats-show-btn").click(),
    prefix: "admin-user-stats",
    done: "admin-user-stats-counts",
    refused: (subject) => [new RegExp(`/v1/users/${subject.userId}/stats$`)],
    entity: (subject) => ({ kind: "user_stats", id: subject.userId }),
    routes: ["GET /v1/users/{id}/stats"],
  },
};

for (const [name, gate] of Object.entries(GATES)) {
  test(`${name}: an admin must give a reason; cancel reads nothing, a reason reads and the owner sees it`, async ({ guard }) => {
    const subject = await createSubject();
    // The first read of the page, refused once with 400 access_reason_required.
    guard.allowConsoleErrors(...gate.refused(subject).map((url) => ({ url, text: /400/, max: 1, min: 1 })));
    const bobPage = await guard.newPage();
    await signIn(bobPage, "bob");
    const sentWithReason: string[] = [];
    bobPage.on("request", (request) => {
      if (request.headers()["x-access-reason-encoded"] !== undefined || request.headers()["x-access-reason"] !== undefined) {
        sentWithReason.push(new URL(request.url()).pathname);
      }
    });

    await bobPage.goto(gate.path(subject));
    await gate.open?.(bobPage);
    await expect(bobPage.getByTestId(`${gate.prefix}-reason-required`)).toBeVisible();
    await expect(bobPage.getByTestId(gate.done)).toHaveCount(0);

    // The page opens the reason dialog by itself. Cancel: no read with a reason is sent and nothing is recorded.
    const dialog = bobPage.getByTestId(`${gate.prefix}-reason-dialog`);
    await expect(dialog).toBeVisible();
    await bobPage.getByTestId(`${gate.prefix}-reason-dialog-input`).fill(TOO_SHORT);
    await expect(bobPage.getByTestId(`${gate.prefix}-reason-dialog-confirm-btn`)).toBeDisabled();
    await bobPage.getByTestId(`${gate.prefix}-reason-dialog-cancel-btn`).click();
    await expect(dialog).toBeHidden();
    await expect(bobPage.getByTestId(`${gate.prefix}-reason-required`)).toBeVisible();
    expect(sentWithReason).toEqual([]);
    expect(await readsOf(subject)).toEqual([]);

    // A reason of 10 characters or more lets the read through.
    const reason = `E2E check ${unique("reason")}`;
    await bobPage.getByTestId(`${gate.prefix}-reason-btn`).click();
    await bobPage.getByTestId(`${gate.prefix}-reason-dialog-input`).fill(reason);
    await bobPage.getByTestId(`${gate.prefix}-reason-dialog-confirm-btn`).click();
    await expect(bobPage.getByTestId(gate.done)).toBeVisible();
    expect(sentWithReason.length).toBeGreaterThan(0);

    // The owner: exactly the rows of this read, each with bob's id and the reason.
    const bob = await Api.as("bob");
    const entity = gate.entity(subject);
    const rows = await readsOf(subject);
    expect(rows.map((row) => row.route).sort()).toEqual(gate.routes);
    for (const row of rows) {
      expect(row).toMatchObject({ entityKind: entity.kind, entityId: entity.id, action: "read", actorId: bob.userId, reason });
    }

    const ownerPage = await guard.newPage();
    await signIn(ownerPage, subject.login, subject.password);
    await ownerPage.goto("/access");
    await expect(ownerPage.getByTestId("access-table")).toBeVisible();
    await expect(ownerPage.getByTestId("access-row-reason").filter({ hasText: reason }).first()).toBeVisible();
  });
}
