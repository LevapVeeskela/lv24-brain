// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { fakeApi, json } from "@/shared/api/testing/fakeApi";
import { useDom } from "@/shared/lib/testing/dom";
import { renderRoutes, testPrincipal } from "@/entities/session/testing/renderRoutes";
import type { EventSourceLike } from "../model/LogTail";
import { AdminLogsPage } from "./AdminLogsPage";

useDom(1280);

class FakeSource implements EventSourceLike {
  onopen: ((event: Event) => void) | null = null;
  onerror: ((event: Event) => void) | null = null;
  closed = false;
  readonly listeners = new Map<string, (event: MessageEvent<string>) => void>();
  constructor(readonly url: string) {}
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void) { this.listeners.set(type, listener); }
  close() { this.closed = true; }
  send(data: unknown, type = "log") { this.listeners.get(type)?.(new MessageEvent(type, { data: JSON.stringify(data) })); }
}

const record = (seq: number, msg: string) => ({ seq, time: new Date(Date.UTC(2026, 11, 12, 10, 0, seq)).toISOString(), level: "INFO", msg, attrs: { path: "/v1/x" } });

function open(path = "/admin/logs") {
  const sources: FakeSource[] = [];
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/logs") return json(200, { items: [record(1, "<b>started</b>")], epoch: "e1", oldestSeq: 1, latestSeq: 1, missed: 0, reset: false });
    if (request.path === "/v1/events/ticket") return json(201, { ticket: "secret-ticket", expiresAt: "2026-12-12T10:01:00Z" });
    return undefined;
  });
  const factory = (url: string) => { const source = new FakeSource(url); sources.push(source); return source; };
  const view = renderRoutes([{ path: "/admin/logs", element: <AdminLogsPage eventSource={factory} /> }], path, api, { principal: testPrincipal("admin") });
  return { ...view, requests, sources };
}

describe("admin logs page", () => {
  it("shows lines as text only and tails new ones", async () => {
    const { sources } = open();
    const first = await screen.findByTestId("admin-logs-line");
    expect(first.textContent).toContain("<b>started</b>");
    expect(first.querySelector("b")).toBeNull();
    await waitFor(() => expect(sources).toHaveLength(1));
    expect(new URL(sources[0]?.url ?? "", "http://x").searchParams.get("ticket")).toBe("secret-ticket");
    act(() => { sources[0]?.onopen?.(new Event("open")); });
    act(() => { sources[0]?.send(record(2, "second")); });
    await waitFor(() => expect(screen.getAllByTestId("admin-logs-line")).toHaveLength(2));
  });

  it("holds lines while paused and shows how many are new", async () => {
    const { sources } = open();
    await screen.findByTestId("admin-logs-line");
    await waitFor(() => expect(sources).toHaveLength(1));
    act(() => { sources[0]?.onopen?.(new Event("open")); });
    await userEvent.click(screen.getByTestId("admin-logs-pause-btn"));
    act(() => { sources[0]?.send(record(3, "held")); });
    expect(screen.getAllByTestId("admin-logs-line")).toHaveLength(1);
    expect(screen.getByTestId("admin-logs-new-lines-btn").textContent).toMatch(/One new line/);
    await userEvent.click(screen.getByTestId("admin-logs-new-lines-btn"));
    expect(screen.queryByTestId("admin-logs-resume-btn")).toBeNull();
    expect(screen.getAllByTestId("admin-logs-line")).toHaveLength(2);
  });

  it("marks a gap inline and starts over with a notice when the server restarted", async () => {
    const { sources } = open();
    await screen.findByTestId("admin-logs-line");
    await waitFor(() => expect(sources).toHaveLength(1));
    expect(new URL(sources[0]?.url ?? "", "http://x").searchParams.get("after")).toBe("1");
    act(() => { sources[0]?.send({ after: 1, oldestSeq: 40, missed: 38 }, "gap"); });
    expect(screen.getByTestId("admin-logs-gap").textContent).toContain("38 records were not kept");
    act(() => { sources[0]?.send({ epoch: "e2", oldestSeq: 1, latestSeq: 1 }, "epoch"); });
    expect(screen.queryByTestId("admin-logs-line")).toBeNull();
    expect(screen.queryByTestId("admin-logs-gap")).toBeNull();
    expect(screen.getByTestId("admin-logs-restart-notice").textContent).toContain("The server restarted");
    act(() => { sources[0]?.send(record(1, "fresh process")); });
    expect(screen.getByTestId("admin-logs-line").textContent).toContain("fresh process");
    await userEvent.click(screen.getByTestId("admin-logs-restart-dismiss-btn"));
    expect(screen.queryByTestId("admin-logs-restart-notice")).toBeNull();
  });

  it("closes the stream when the page unmounts", async () => {
    const { sources, unmount } = open();
    await waitFor(() => expect(sources).toHaveLength(1));
    unmount();
    expect(sources[0]?.closed).toBe(true);
  });

  it("refuses an unknown level in the address", async () => {
    open("/admin/logs?level=loud");
    expect(await screen.findByTestId("admin-logs-invalid-address")).toBeTruthy();
  });
});
