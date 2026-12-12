import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { MAX_MACHINE_NAME_BYTES, toMachine } from "@/entities/machine";
import { MachinesStore, machineNameProblem } from "./MachinesStore";

const raw = (id: string, extra: Record<string, unknown> = {}) => ({ id, userId: "u-member", name: `box-${id}`, status: "active", revision: 1, ...extra });

function machines(handler: FakeHandler) {
  const { api, requests } = fakeApi(handler);
  return { store: new MachinesStore(api, "u-member"), requests };
}

describe("machines store", () => {
  it("lists the caller's own machines with their user id", async () => {
    const { store, requests } = machines(() => json(200, { items: [raw("m1")] }));
    await store.load();
    expect(store.list.view).toBe("filled");
    expect(requests[0]?.query.get("userId")).toBe("u-member");
  });

  it("renames in place; 403 and validation stay as the action error", async () => {
    let answer = (): Response => json(200, raw("m1", { name: "desk", revision: 2 }));
    const { store, requests } = machines((request) => (request.method === "GET" ? json(200, { items: [raw("m1"), raw("m2")] }) : answer()));
    await store.load();
    const first = store.list.items[0]!;
    expect(await store.rename(first, "  desk ")).toBe(true);
    expect(requests[1]?.body).toEqual({ name: "desk", revision: 1 });
    expect(store.list.items.map((item) => item.name)).toEqual(["desk", "box-m2"]);
    for (const [status, code] of [[403, "forbidden"], [400, "invalid_argument"]] as const) {
      answer = () => apiError(status, code);
      expect(await store.rename(store.list.items[1]!, "x")).toBe(false);
      expect(store.actionError).toMatchObject({ id: "m2", action: "rename", error: { status } });
      expect(store.list.items[1]?.name).toBe("box-m2");
    }
  });

  it("reads the list again on a 409 rename and keeps the fresh row for a retry", async () => {
    let fresh = false;
    let answer = (): Response => apiError(409, "revision_conflict");
    const { store, requests } = machines((request) => {
      if (request.method === "GET") return json(200, { items: [fresh ? raw("m1", { name: "elsewhere", revision: 3 }) : raw("m1")] });
      fresh = true;
      return answer();
    });
    await store.load();
    expect(await store.rename(store.list.items[0]!, "desk")).toBe(false);
    expect(store.renameConflict).toEqual({ id: "m1" });
    expect(store.actionError).toBeNull();
    expect(store.machine("m1")).toMatchObject({ name: "elsewhere", revision: 3 });
    answer = () => json(200, raw("m1", { name: "desk", revision: 4 }));
    expect(await store.rename(store.machine("m1")!, "desk")).toBe(true);
    expect(requests.filter((request) => request.method === "PATCH")[1]?.body).toEqual({ name: "desk", revision: 3 });
    expect(store.renameConflict).toBeNull();
  });

  it("after a 409 on a machine of page 2 reads every loaded page again and finds its fresh row", async () => {
    let fresh = false;
    const all = () => Array.from({ length: 60 }, (_, i) => (i === 55 && fresh ? raw(`m${i}`, { name: "elsewhere", revision: 5 }) : raw(`m${i}`)));
    const { store, requests } = machines((request) => {
      if (request.method === "GET") {
        const offset = Number(request.query.get("offset"));
        const limit = Number(request.query.get("limit"));
        return json(200, { items: all().slice(offset, offset + limit) });
      }
      fresh = true;
      return apiError(409, "revision_conflict");
    });
    await store.load();
    await store.list.loadMore();
    expect(store.list.items).toHaveLength(60);
    expect(await store.rename(store.machine("m55")!, "desk")).toBe(false);
    const reload = requests.filter((request) => request.method === "GET").at(-1);
    expect(reload?.query.get("offset")).toBe("0");
    expect(Number(reload?.query.get("limit"))).toBeGreaterThanOrEqual(60);
    expect(store.machine("m55")).toMatchObject({ name: "elsewhere", revision: 5 });
    expect(store.list.items).toHaveLength(60);
  });

  it("revokes in place and shows the new state", async () => {
    const { store } = machines((request) => (request.method === "GET" ? json(200, { items: [raw("m1")] }) : json(200, raw("m1", { status: "revoked" }))));
    await store.load();
    expect(await store.revoke(store.list.items[0]!)).toBe(true);
    expect(store.list.items[0]?.status).toBe("revoked");
    expect(store.busy).toBeNull();
  });

  it("checks a typed name before any request", () => {
    expect(machineNameProblem("  ")).toBe("empty");
    expect(machineNameProblem("ж".repeat(MAX_MACHINE_NAME_BYTES / 2 + 1))).toBe("tooLong");
    expect(machineNameProblem("desk")).toBeNull();
    expect(toMachine(raw("m1")).name).toBe("box-m1");
  });
});
