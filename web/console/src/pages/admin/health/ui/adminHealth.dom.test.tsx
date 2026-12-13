// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AdminHealthPage } from "./AdminHealthPage";

useDom(1280);

const REMOVED = { audit_events: 12, access_audit: 3, revisions: 0, auth_revocations: 1, refresh_tokens: 40, api_tokens: 0 };

function open(schemaVersion = 21, ready = true, extra: Record<string, unknown> = {}) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/admin/status") return json(200, { build: { version: "0.34.0", commit: "abc", date: "2026-12-12", go: "go1.26" }, ready, schemaVersion, supportedSchemaVersion: 21, ...extra });
    if (request.path === "/ready") return ready ? json(200, { status: "ready" }) : apiError(503, "not_ready", "database unreachable");
    return undefined;
  });
  const view = renderRoutes([{ path: "/admin/health", element: <AdminHealthPage /> }], "/admin/health", api, { principal: testPrincipal("admin") });
  return { ...view, requests };
}

describe("admin health page", () => {
  it("shows version, schema and readiness, and reads again only on refresh", async () => {
    const { requests } = open();
    await screen.findByTestId("admin-health-status");
    expect(screen.getByTestId("admin-health-version").textContent).toContain("0.34.0");
    expect(screen.getByTestId("admin-health-schema").textContent).toContain("21");
    expect(screen.getByTestId("admin-health-ready").textContent).toContain("Ready");
    expect(screen.queryByTestId("admin-health-schema-mismatch")).toBeNull();
    const reads = requests.length;
    await userEvent.click(screen.getByTestId("admin-health-refresh-btn"));
    await waitFor(() => expect(requests.length).toBe(reads + 2));
  });

  it("shows the retention job's last run and bounded counts with their age", async () => {
    open(21, true, {
      retention: { enabled: true, intervalSeconds: 21600, nextRunAt: "2026-12-12T18:00:00Z",
        lastRun: { startedAt: "2026-12-12T12:00:00Z", finishedAt: "2026-12-12T12:00:02Z", outcome: "completed", removed: REMOVED } },
      counts: { limit: 100000, countedAt: "2026-12-12T12:30:00Z", ageSeconds: 7,
        tables: [{ table: "users", rows: 4, atLeast: false }, { table: "session_events", rows: 100000, atLeast: true }, { table: "revisions", rows: 0, atLeast: false, unknown: true }] },
    });
    const retention = await screen.findByTestId("admin-health-retention");
    expect(retention.dataset.state).toBe("completed");
    expect(screen.getByTestId("admin-health-retention-last").textContent).toContain("Completed");
    expect(screen.getByTestId("admin-health-retention-removed-refresh_tokens").textContent).toContain("40");
    expect(screen.getByTestId("admin-health-retention-schedule").textContent).toContain("Runs every");
    expect(screen.getByTestId("admin-health-counts-age").textContent).toContain("Counted 7 sec ago");
    expect(screen.getByTestId("admin-health-count-users").textContent).toContain("4");
    expect(screen.getByTestId("admin-health-count-session_events").textContent).toContain("100,000+");
    expect(screen.getByTestId("admin-health-count-revisions").textContent).toContain("Unknown");
  });

  it("shows a table the latest pass could not count with its earlier count and age, large ages in hours, and unknown removed tables", async () => {
    open(21, true, {
      retention: { enabled: true, intervalSeconds: 21600,
        lastRun: { startedAt: "2026-12-12T12:00:00Z", finishedAt: "2026-12-12T12:00:02Z", outcome: "completed", removed: { ...REMOVED, webhooks: 3 } } },
      counts: { limit: 100000, countedAt: "2026-12-12T12:30:00Z", ageSeconds: 7500,
        tables: [{ table: "users", rows: 4, atLeast: false }, { table: "notes", rows: 250, atLeast: false, stale: true, ageSeconds: 600 }] },
    });
    await screen.findByTestId("admin-health-counts");
    expect(screen.getByTestId("admin-health-counts-age").textContent).toContain("Counted 2 hr, 5 min ago");
    const stale = screen.getByTestId("admin-health-count-notes");
    expect(stale.textContent).toContain("250");
    expect(stale.textContent).toContain("Earlier count");
    expect(stale.textContent).toContain("Counted 10 min ago");
    expect(screen.getByTestId("admin-health-count-users").textContent).not.toContain("Earlier count");
    expect(screen.getByTestId("admin-health-retention-removed-webhooks").textContent).toContain("3");
  });

  it("shows a failed run with its stored message, a job that never ran, and counts not yet made", async () => {
    open(21, true, { retention: { enabled: true, intervalSeconds: 3600,
      lastRun: { startedAt: "2026-12-12T12:00:00Z", finishedAt: "2026-12-12T12:00:02Z", outcome: "failed", removed: REMOVED, error: "statement timeout [redacted]" } } });
    expect((await screen.findByTestId("admin-health-retention")).dataset.state).toBe("failed");
    expect(screen.getByTestId("admin-health-retention-error").textContent).toBe("statement timeout [redacted]");
    expect(screen.getByTestId("admin-health-counts-absent")).toBeTruthy();
  });

  it("says when the job has never run and when the server reports no retention", async () => {
    open(21, true, { retention: { enabled: false, intervalSeconds: 0 } });
    expect((await screen.findByTestId("admin-health-retention")).dataset.state).toBe("never");
    expect(screen.getByTestId("admin-health-retention-schedule").textContent).toContain("Turned off");
  });

  it("explains a schema the build does not match and a server that is not ready", async () => {
    open(20, false);
    await screen.findByTestId("admin-health-status");
    expect(screen.getByTestId("admin-health-schema-mismatch")).toBeTruthy();
    expect(screen.getByTestId("admin-health-ready").textContent).toContain("database unreachable");
    expect(screen.getByTestId("admin-health-retention").dataset.state).toBe("absent");
  });
});
