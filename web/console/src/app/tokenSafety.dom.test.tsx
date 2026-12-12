// @vitest-environment jsdom
import { screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiSessionGateway, SessionStore } from "@/entities/session";
import { ALICE_PASSWORD, FakeAuthServer, fakeLocks, tabDeps } from "@/entities/session/testing";
import { useDom } from "@/shared/lib/testing/dom";
import { renderApp } from "./testing/renderApp";

useDom(1280);

/** Every value reachable from `root` through properties (own, enumerable or not), symbols and prototypes excluded. */
function reachableStrings(root: unknown, limit = 20_000): string[] {
  const seen = new Set<unknown>();
  const strings: string[] = [];
  const queue: unknown[] = [root];
  while (queue.length > 0 && seen.size < limit) {
    const value = queue.shift();
    if (typeof value === "string") {
      strings.push(value);
      continue;
    }
    if ((typeof value !== "object" && typeof value !== "function") || value === null || seen.has(value)) continue;
    seen.add(value);
    if (value instanceof Map) queue.push(...value.keys(), ...value.values());
    if (value instanceof Set) queue.push(...value.values());
    for (const name of Object.getOwnPropertyNames(value)) {
      const descriptor = Object.getOwnPropertyDescriptor(value, name);
      if (descriptor && "value" in descriptor) queue.push(descriptor.value);
    }
  }
  return strings;
}

const gateways: ApiSessionGateway[] = [];
afterEach(() => {
  for (const gateway of gateways.splice(0)) gateway.dispose();
});

describe("the access token is held in memory only", () => {
  it("is not reachable from window, the stores or web storage, and is never logged", async () => {
    const log = vi.spyOn(console, "log");
    const warn = vi.spyOn(console, "warn");
    const error = vi.spyOn(console, "error");
    const server = new FakeAuthServer();
    const gateway = new ApiSessionGateway(tabDeps(server, { locks: fakeLocks(), channel: null }));
    gateways.push(gateway);
    const view = renderApp({ path: "/login", gateway });
    await view.session.signIn({ login: "alice", password: ALICE_PASSWORD });
    await screen.findByTestId("app-shell");
    const sent = server.seenAuthorization.filter((value): value is string => value !== null);
    const token = sent.at(-1)?.replace(/^Bearer /, "") ?? "";
    expect(token).toMatch(/^at-\d+$/);

    const leaks = (root: unknown) => reachableStrings(root).filter((value) => value.includes(token) || value.includes(ALICE_PASSWORD));
    // Self-check: the walk does find a token kept in an ordinary field.
    expect(leaks({ deep: { list: [new Map([["key", `Bearer ${token}`]])] } })).toHaveLength(1);
    expect(leaks(view.session)).toEqual([]);
    expect(leaks(view.preferences)).toEqual([]);
    expect(leaks(gateway)).toEqual([]);
    expect(JSON.stringify(view.session)).not.toContain(token);
    const windowValues = Object.getOwnPropertyNames(window).flatMap((name) => {
      try {
        const value: unknown = (window as unknown as Record<string, unknown>)[name];
        return typeof value === "string" ? [value] : [];
      } catch {
        return [];
      }
    });
    expect(windowValues.filter((value) => value.includes(token))).toEqual([]);
    expect(Object.values(localStorage).join("|")).not.toContain(token);
    expect(Object.values(sessionStorage).join("|")).not.toContain(token);
    expect(document.cookie).not.toContain(token);
    const logged = [...log.mock.calls, ...warn.mock.calls, ...error.mock.calls].map((call) => call.map(String).join(" ")).join("\n");
    expect(logged).not.toContain(token);
    expect(logged).not.toContain(ALICE_PASSWORD);
    expect(view.session).toBeInstanceOf(SessionStore);
  });
});
