import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json, type FakeHandler } from "@/shared/api/testing/fakeApi";
import { TokensStore } from "./TokensStore";
import { UncertainTokenError, newTokenProblem, tokenState, toApiTokenRow } from "./tokens";

const SECRET = "brn_example_secret_value_0001";
const row = (id: string, extra: Record<string, unknown> = {}) => ({ id, name: `token ${id}`, role: "member", prefix: "brn_ex", createdAt: "2026-12-01T10:00:00Z", ...extra });

function tokens(handler: FakeHandler) {
  const { api, requests } = fakeApi((request) => (request.path === "/v1/projects" ? json(200, { items: [{ id: "apollo", name: "Apollo" }] }) : handler(request)));
  return { store: new TokensStore(api), requests };
}

/** Every string reachable from `root` through own properties. */
function strings(root: unknown): string[] {
  const seen = new Set<unknown>();
  const out: string[] = [];
  const queue: unknown[] = [root];
  while (queue.length > 0 && seen.size < 20_000) {
    const value = queue.shift();
    if (typeof value === "string") { out.push(value); continue; }
    if ((typeof value !== "object" && typeof value !== "function") || value === null || seen.has(value)) continue;
    seen.add(value);
    for (const name of Object.getOwnPropertyNames(value)) {
      const descriptor = Object.getOwnPropertyDescriptor(value, name);
      if (descriptor && "value" in descriptor) queue.push(descriptor.value);
    }
  }
  return out;
}

describe("tokens store", () => {
  it("lists every token at once and never offers a next page", async () => {
    const { store } = tokens(() => json(200, { items: [row("t1"), row("t2", { revokedAt: "2026-12-02T10:00:00Z" })] }));
    await store.load();
    expect(store.list.items).toHaveLength(2);
    expect(store.list.hasMore).toBe(false);
    expect(tokenState(store.list.items[1]!)).toBe("revoked");
  });

  it("returns the secret to the caller, keeps only the row, and sends only what was chosen", async () => {
    const { store, requests } = tokens((request) => (request.method === "POST"
      ? json(201, { token: SECRET, apiToken: row("t9") }) : json(200, { items: [row("t1")] })));
    await store.load();
    const secret = await store.create({ name: " ci ", expiresInDays: 30, scopes: ["read"], projectIds: [] });
    expect(secret).toBe(SECRET);
    expect(store.list.items.map((item) => item.id)).toEqual(["t9", "t1"]);
    expect(requests.find((request) => request.method === "POST")?.body).toEqual({ name: "ci", expiresInDays: 30, scopes: ["read"] });
    expect(strings(store).some((value) => value.includes(SECRET))).toBe(false);
    await store.create({ name: "never", expiresInDays: 0, scopes: [], projectIds: ["apollo"] });
    expect(requests.filter((request) => request.method === "POST")[1]?.body).toEqual({ name: "never", projectIds: ["apollo"] });
  });

  it("keeps a refused create as the create error", async () => {
    for (const [status, code] of [[400, "invalid_argument"], [403, "forbidden"]] as const) {
      const { store } = tokens((request) => (request.method === "POST" ? apiError(status, code) : json(200, { items: [] })));
      await store.load();
      expect(await store.create({ name: "x", expiresInDays: 0, scopes: [], projectIds: [] })).toBeNull();
      expect(store.createError).toMatchObject({ status });
      expect(store.list.view).toBe("empty");
    }
  });

  it("still returns the secret when the created row is unreadable, and reads the list again", async () => {
    const { store, requests } = tokens((request) => (request.method === "POST"
      ? json(201, { token: SECRET, apiToken: { name: 5 } }) : json(200, { items: [row("t1")] })));
    await store.load();
    expect(await store.create({ name: "ci", expiresInDays: 0, scopes: [], projectIds: [] })).toBe(SECRET);
    expect(store.createError).toBeNull();
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(requests.filter((request) => request.method === "GET" && request.path === "/v1/tokens")).toHaveLength(2);
  });

  it("says the token may exist when a success has no readable secret, and reads the list again", async () => {
    const { store, requests } = tokens((request) => (request.method === "POST"
      ? json(201, { apiToken: row("t9") }) : json(200, { items: [row("t1")] })));
    await store.load();
    expect(await store.create({ name: "ci", expiresInDays: 0, scopes: [], projectIds: [] })).toBeNull();
    expect(store.createError).toBeInstanceOf(UncertainTokenError);
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(requests.filter((request) => request.method === "GET" && request.path === "/v1/tokens")).toHaveLength(2);
  });

  it("revokes in place; a 404 stays as the revoke error", async () => {
    let answer = (): Response => new Response(null, { status: 204 });
    const { store, requests } = tokens((request) => (request.method === "DELETE" ? answer() : json(200, { items: [row("t1"), row("t2")] })));
    await store.load();
    expect(await store.revoke(store.list.items[0]!)).toBe(true);
    expect(requests.find((request) => request.method === "DELETE")?.path).toBe("/v1/tokens/t1");
    expect(tokenState(store.list.items[0]!)).toBe("revoked");
    answer = () => apiError(404, "not_found");
    expect(await store.revoke(store.list.items[1]!)).toBe(false);
    expect(store.revokeError).toMatchObject({ id: "t2", error: { status: 404 } });
  });

  it("checks the form before any request and reads the list rows at the boundary", () => {
    expect(newTokenProblem({ name: " ", expiresInDays: 0, scopes: [], projectIds: [] })).toBe("nameEmpty");
    expect(newTokenProblem({ name: "x".repeat(101), expiresInDays: 0, scopes: [], projectIds: [] })).toBe("nameTooLong");
    expect(newTokenProblem({ name: "x", expiresInDays: 0, scopes: [], projectIds: Array.from({ length: 101 }, (_, i) => `p${i}`) })).toBe("tooManyProjects");
    expect(toApiTokenRow({ id: "t1", expiresAt: "2020-01-01T00:00:00Z" }).expiresAt).toBe("2020-01-01T00:00:00Z");
    expect(tokenState(toApiTokenRow({ id: "t1", expiresAt: "2020-01-01T00:00:00Z" }))).toBe("expired");
    expect(() => toApiTokenRow({})).toThrow();
  });
});
