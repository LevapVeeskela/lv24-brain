import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json } from "@/entities/record/testing/fakeApi";
import { SessionChangingError } from "@/shared/api";
import { HomeStore, durationHours, toMyStats } from "./HomeStore";

const STATS = { records: { notes: 4, decisions: 1, attempts: 1, handoffs: 1 }, takeaways: 3, takeawaysProposed: 1, sessions: 3, sessionsSince: "2026-12-05T12:00:00Z" };

function server(overrides: Record<string, () => Response> = {}) {
  return fakeApi((request) => {
    const override = overrides[request.path];
    if (override) return override();
    switch (request.path) {
      case "/v1/sessions":
        return json(200, { items: [{ id: "s1", projectId: "apollo", harness: "claude", status: "closed" }] });
      case "/v1/stats/mine": return json(200, STATS);
      case "/v1/projects": return json(200, { items: [{ id: "apollo", name: "Apollo" }, { id: "borealis", name: "Borealis" }] });
      case "/v1/projects/apollo/handoffs": return json(200, { items: [{ id: "h1", projectId: "apollo", summary: "Wrapped up", createdAt: "2026-12-11T00:00:00Z" }] });
      case "/v1/projects/borealis/handoffs": return json(200, { items: [] });
      case "/v1/hooks/health": return json(200, { staleAfter: "24h0m0s", items: [
        { machineId: "m1", userId: "u1", name: "laptop", status: "active", engineVersion: "0.33.0", lastSeen: "2026-12-12T11:00:00Z", stale: false, harnesses: [{ harness: "claude" }] },
        { machineId: "m9", userId: "u9", name: "other", stale: true },
      ] });
      default: return undefined;
    }
  });
}

describe("HomeStore", () => {
  it("fills every block from its own request", async () => {
    const { api, requests } = server();
    const store = new HomeStore(api, "u1");
    await store.load();
    expect(store.stats.value).toMatchObject({ sessions: 3, recordsTotal: 7, takeawaysProposed: 1, records: { note: 4, handoff: 1 } });
    expect(store.lastSessions.value?.map((item) => item.id)).toEqual(["s1"]);
    expect(store.handoffs.value?.items.map((item) => [item.projectId, item.handoff?.title ?? null])).toEqual([["apollo", "Wrapped up"], ["borealis", null]]);
    expect(store.capture.value?.machines.map((machine) => machine.id)).toEqual(["m1"]);
    expect(store.capture.value?.staleAfterHours).toBe(24);
    // Nothing the home page reads may cover another user: every list asks for createdBy=me.
    const lists = requests.filter((request) => /^\/v1\/(sessions|takeaways|projects\/[^/]+\/handoffs)$/.test(request.path));
    expect(lists.length).toBe(3);
    expect(lists.some((request) => request.query.has("user"))).toBe(false);
    expect(requests.find((request) => request.path === "/v1/hooks/health")?.query.get("userId")).toBe("u1");
    expect(requests.some((request) => request.path === "/v1/graph" || request.path === "/v1/takeaways")).toBe(false);
    expect(lists.every((request) => request.query.get("createdBy") === "me")).toBe(true);
  });

  it("keeps the other blocks when one fails", async () => {
    const { api } = server({ "/v1/hooks/health": () => apiError(500, "internal"), "/v1/stats/mine": () => apiError(503, "unavailable") });
    const store = new HomeStore(api, "u1");
    await store.load();
    expect(store.capture.view).toBe("error");
    expect(store.stats.view).toBe("error");
    expect(store.lastSessions.view).toBe("ready");
    expect(store.handoffs.view).toBe("ready");
  });

  it("marks a project whose handoffs cannot be read instead of failing the block", async () => {
    const { api } = server({ "/v1/projects/borealis/handoffs": () => apiError(500, "internal") });
    const store = new HomeStore(api, "u1");
    await store.load();
    expect(store.handoffs.value?.items.find((item) => item.projectId === "borealis")?.failed).toBe(true);
  });

  it("keeps handoffs loading when a follow-up is stopped by a session change", async () => {
    const { api } = server();
    const stopped: string[] = [];
    api.use({
      onRequest({ request }) {
        const path = new URL(request.url).pathname;
        if (path === "/v1/projects/borealis/handoffs") {
          stopped.push(path);
          throw new SessionChangingError();
        }
      },
    });
    const store = new HomeStore(api, "u1");
    await store.handoffs.load();
    expect(stopped).toEqual(["/v1/projects/borealis/handoffs"]);
    expect(store.handoffs.view).toBe("loading");
    expect(store.handoffs.value).toBeNull();
  });

  it("reads stats tolerantly", () => {
    expect(toMyStats({ records: { notes: 2, decisions: -1 }, sessions: "x" })).toMatchObject({ recordsTotal: 2, sessions: 0, takeawaysProposed: 0 });
    expect(() => toMyStats(null)).toThrow();
  });

  it("reads Go durations", () => {
    expect(durationHours("24h0m0s")).toBe(24);
    expect(durationHours("90m")).toBe(1.5);
    expect(durationHours("")).toBeNull();
    expect(durationHours("soon")).toBeNull();
  });
});
