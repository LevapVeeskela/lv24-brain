// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, useLocation } from "react-router";
import { fakeApi, json, type SeenRequest } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import { AUDIT_STATE, auditState, linkConfirmationOf } from "@/widgets/sessions-list";
import { AdminSessionsPage } from "./AdminSessionsPage";

useDom(1280);

const USERS = [
  { id: "u-admin", login: "admin", displayName: "Admin", role: "admin" },
  { id: "u-erin", login: "erin", displayName: "Erin", role: "member" },
  { id: "u-carol", login: "carol", displayName: "Carol", role: "member" },
];
const session = (id: string, userId: string) => ({ id, userId, projectId: "apollo", harness: "claude", status: "closed", startedAt: "2026-12-01T10:00:00Z", revision: 1 });

/** The session detail's back link, reduced: back to the list with the confirmation it was handed. */
function DetailProbe() {
  const location = useLocation();
  const state = location.state as { back?: string } | null;
  return (
    <>
      <p data-testid="probe-detail">{JSON.stringify(location.state)}</p>
      <Link to={state?.back ?? "/admin/sessions"} state={auditState(linkConfirmationOf(location.state))} data-testid="probe-back-link">back</Link>
    </>
  );
}

function open(entry: string | { pathname: string; search: string; state: unknown }) {
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return json(200, { items: USERS });
    if (request.path === "/v1/sessions") {
      const user = request.query.get("user");
      return json(200, { items: user === "u-admin" ? [] : [session(`ses-${user ?? "all"}`, user ?? "u-erin")] });
    }
    if (request.path === "/v1/projects") return json(200, { items: [] });
    if (request.path === "/v1/machines") return json(200, { items: [] });
    return undefined;
  });
  const view = renderRoutes([
    { path: "/admin/sessions", element: <AdminSessionsPage /> },
    { path: "/sessions/:id", element: <DetailProbe /> },
  ], entry as string, api, { principal: { ...testPrincipal("admin"), id: "u-admin" } });
  return { ...view, requests };
}

const reads = (requests: SeenRequest[]) => requests.filter((request) => request.path === "/v1/sessions").map((request) => request.query.get("user") ?? "*");
const gate = () => screen.queryByTestId("sessions-audit-gate");
const pickUser = async (id: string) => {
  const picker = screen.getByTestId("admin-sessions-user-select") as HTMLSelectElement;
  await waitFor(() => expect([...picker.options].map((option) => option.value)).toContain(id));
  await userEvent.selectOptions(picker, id);
};
const confirm = async () => {
  await userEvent.click(await screen.findByTestId("sessions-audit-gate-btn"));
  await screen.findByTestId("sessions-table");
};

describe("admin sessions page: the audited-read gate", () => {
  it("reads nobody's sessions until the admin confirms every user", async () => {
    const { requests } = open("/admin/sessions");
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    await waitFor(() => expect(requests.some((request) => request.path === "/v1/users")).toBe(true));
    expect(reads(requests)).toEqual([]);
    await confirm();
    expect(reads(requests)).toEqual(["*"]);
    expect(screen.getByTestId("sessions-audit-notice")).toBeTruthy();
  });

  it("asks again when the target changes from every user to one user, and keeps the user in the address", async () => {
    const { router, requests } = open("/admin/sessions");
    await confirm();
    expect(screen.getByTestId("admin-sessions-user-select").textContent).toContain("Every user");
    await pickUser("u-erin");
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    expect(new URLSearchParams(router.state.location.search).get("user")).toBe("u-erin");
    expect(reads(requests)).toEqual(["*"]);
    await confirm();
    expect(reads(requests)).toEqual(["*", "u-erin"]);
    expect(screen.getByTestId("sessions-table").textContent).toContain("Erin");
  });

  it("starts on the own sessions without asking, then asks before another user's", async () => {
    const { requests } = open("/admin/sessions?user=u-admin");
    await screen.findByTestId("sessions-empty");
    expect(gate()).toBeNull();
    expect(reads(requests)).toEqual(["u-admin"]);
    await pickUser("u-erin");
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    expect(reads(requests)).toEqual(["u-admin"]);
    await confirm();
    expect(reads(requests)).toEqual(["u-admin", "u-erin"]);
  });

  it("asks again between two other users; a confirmation covers exactly one target", async () => {
    const { requests } = open("/admin/sessions?user=u-erin");
    await confirm();
    await pickUser("u-carol");
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    expect(reads(requests)).toEqual(["u-erin"]);
    await confirm();
    expect(reads(requests)).toEqual(["u-erin", "u-carol"]);
    // Another filter of the confirmed target does not ask.
    await userEvent.selectOptions(screen.getByTestId("sessions-status-select"), "open");
    await waitFor(() => expect(reads(requests)).toEqual(["u-erin", "u-carol", "u-carol"]));
    expect(gate()).toBeNull();
  });

  it("back and forward inside the page follow each entry's own confirmation", async () => {
    const { router, requests } = open("/admin/sessions?user=u-erin");
    await confirm();
    await pickUser("u-carol");
    await confirm();
    expect(reads(requests)).toEqual(["u-erin", "u-carol"]);
    await act(() => router.navigate(-1));
    await waitFor(() => expect(reads(requests)).toEqual(["u-erin", "u-carol", "u-erin"]));
    expect(gate()).toBeNull();
    await act(() => router.navigate(1));
    await waitFor(() => expect(reads(requests)).toEqual(["u-erin", "u-carol", "u-erin", "u-carol"]));
    expect(gate()).toBeNull();
  });
});

describe("admin sessions page: returning from a session", () => {
  it("a row link carries the way back and the confirmation of that address", async () => {
    const { router } = open("/admin/sessions?user=u-erin&status=closed");
    await confirm();
    await userEvent.click(await screen.findByTestId("sessions-row-link"));
    expect(router.state.location.pathname).toBe("/sessions/ses-u-erin");
    expect(JSON.parse(screen.getByTestId("probe-detail").textContent ?? "{}")).toEqual({
      back: "/admin/sessions?user=u-erin&status=closed",
      audit: { target: "u-erin", search: "?user=u-erin&status=closed" },
    });
  });

  it("the back link returns without asking and reads the list exactly once", async () => {
    const { router, requests } = open("/admin/sessions?user=u-erin");
    await confirm();
    await userEvent.click(await screen.findByTestId("sessions-row-link"));
    await userEvent.click(screen.getByTestId("probe-back-link"));
    await screen.findByTestId("sessions-table");
    expect(router.state.location.search).toBe("?user=u-erin");
    expect(gate()).toBeNull();
    expect(reads(requests)).toEqual(["u-erin", "u-erin"]);
  });

  it("browser Back returns without asking: the list entry remembers the confirmation", async () => {
    const { router, requests } = open("/admin/sessions?user=u-erin");
    await confirm();
    expect(router.state.location.state).toEqual({ [AUDIT_STATE]: { target: "u-erin", search: "?user=u-erin" } });
    await userEvent.click(await screen.findByTestId("sessions-row-link"));
    await act(() => router.navigate(-1));
    await screen.findByTestId("sessions-table");
    expect(gate()).toBeNull();
    expect(reads(requests)).toEqual(["u-erin", "u-erin"]);
  });

  it("a reload keeps the confirmation only for the same user and filters", async () => {
    const kept = { [AUDIT_STATE]: { target: "u-erin", search: "?user=u-erin" } };
    const same = open({ pathname: "/admin/sessions", search: "?user=u-erin", state: kept });
    await screen.findByTestId("sessions-table");
    expect(reads(same.requests)).toEqual(["u-erin"]);
    same.unmount();

    const otherUser = open({ pathname: "/admin/sessions", search: "?user=u-carol", state: kept });
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    await waitFor(() => expect(otherUser.requests.some((request) => request.path === "/v1/users")).toBe(true));
    expect(reads(otherUser.requests)).toEqual([]);
    otherUser.unmount();

    const otherFilters = open({ pathname: "/admin/sessions", search: "?user=u-erin&status=open", state: kept });
    expect(await screen.findByTestId("sessions-audit-gate")).toBeTruthy();
    expect(reads(otherFilters.requests)).toEqual([]);
  });
});
