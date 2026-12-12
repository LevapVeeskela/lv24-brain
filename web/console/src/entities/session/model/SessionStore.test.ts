import { describe, expect, it, vi } from "vitest";
import { NetworkError } from "@/shared/api";
import { InMemorySessionGateway } from "./InMemorySessionGateway";
import { SessionStore } from "./SessionStore";
import type { Principal, SessionEvent, SessionGateway } from "./types";

const methods = async () => ({ password: true });
const alice: Principal = { id: "u1", login: "alice", displayName: "Alice", role: "member", capabilities: ["records.read_shared"] };

describe("SessionStore", () => {
  it("starts unknown and resolves to anonymous without a session", async () => {
    const store = new SessionStore(new InMemorySessionGateway());
    expect(store.status).toBe("unknown");
    await store.bootstrap();
    expect(store.status).toBe("anonymous");
    expect(store.principal).toBeNull();
  });

  it("resolves to authenticated with a principal and signs out", async () => {
    const store = new SessionStore(new InMemorySessionGateway(alice));
    await store.bootstrap();
    expect(store.status).toBe("authenticated");
    expect(store.principal?.login).toBe("alice");
    await store.signOut();
    expect(store.status).toBe("anonymous");
  });

  it("signs in through the gateway", async () => {
    const gateway: SessionGateway = { current: vi.fn(async () => null), methods, signIn: vi.fn(async () => alice), signOut: vi.fn(async () => undefined) };
    const store = new SessionStore(gateway);
    await store.signIn({ login: "alice", password: "example-password" });
    expect(gateway.signIn).toHaveBeenCalledOnce();
    expect(store.status).toBe("authenticated");
  });

  it("clears the session even when the server sign-out fails", async () => {
    const gateway: SessionGateway = { current: async () => alice, methods, signIn: async () => alice, signOut: async () => { throw new Error("offline"); } };
    const store = new SessionStore(gateway);
    await store.bootstrap();
    await expect(store.signOut()).rejects.toThrow("offline");
    expect(store.status).toBe("anonymous");
  });

  it("bootstrap never rejects: a failure becomes status error, and a retry recovers", async () => {
    const failure = new NetworkError();
    const current = vi.fn<SessionGateway["current"]>().mockRejectedValueOnce(failure).mockResolvedValueOnce(alice);
    const store = new SessionStore({ current, methods, signIn: async () => alice, signOut: async () => undefined });
    await expect(store.bootstrap()).resolves.toBeUndefined();
    expect([store.status, store.error, store.principal]).toEqual(["error", failure, null]);
    const retry = store.bootstrap();
    expect(store.status).toBe("unknown");
    await retry;
    expect([store.status, store.error, store.principal?.login]).toEqual(["authenticated", null, "alice"]);
  });

  it("a retry while a bootstrap is in flight joins it instead of racing", async () => {
    let finish: (principal: Principal | null) => void = () => undefined;
    const current = vi.fn<SessionGateway["current"]>(() => new Promise((resolve) => { finish = resolve; }));
    const store = new SessionStore({ current, methods, signIn: async () => alice, signOut: async () => undefined });
    const first = store.bootstrap();
    const second = store.bootstrap();
    expect(second).toBe(first);
    expect(current).toHaveBeenCalledOnce();
    finish(alice);
    await first;
    expect(store.status).toBe("authenticated");
    void store.bootstrap();
    expect(current).toHaveBeenCalledTimes(2);
  });

  it("the placeholder gateway resolves a lazily loaded principal and offers password sign-in", async () => {
    const gateway = new InMemorySessionGateway(Promise.resolve(alice));
    expect(await gateway.current()).toBe(alice);
    expect(await gateway.methods()).toEqual({ password: true });
  });

  it("refuses sign-in in the placeholder gateway", async () => {
    await expect(new InMemorySessionGateway().signIn({ login: "bob", password: "x" })).rejects.toThrow();
  });

  it("ignores switching and principal events unless the session is live", async () => {
    let send: (event: SessionEvent) => void = () => undefined;
    const gateway: SessionGateway = {
      current: vi.fn(async () => alice), methods, signIn: vi.fn(async () => alice), signOut: vi.fn(async () => undefined),
      subscribe: (listener) => {
        send = listener;
        return () => undefined;
      },
    };
    const store = new SessionStore(gateway);
    await store.bootstrap();
    await store.signOut();
    send({ type: "switching" });
    send({ type: "principal", principal: { ...alice, id: "u2", displayName: "Bob" } });
    expect(store.status).toBe("anonymous");
    expect(store.principal).toBeNull();
    expect(store.switching).toBe(false);
    expect(store.relocate).toBe(false);
  });

  it("a switch hides the signed-in area, then relocates once to the home page", async () => {
    let send: (event: SessionEvent) => void = () => undefined;
    const gateway: SessionGateway = {
      current: vi.fn(async () => alice), methods, signIn: vi.fn(async () => alice), signOut: vi.fn(async () => undefined),
      subscribe: (listener) => {
        send = listener;
        return () => undefined;
      },
    };
    const store = new SessionStore(gateway);
    await store.bootstrap();
    send({ type: "switching" });
    expect(store.switching).toBe(true);
    send({ type: "principal", principal: { ...alice, id: "u2", displayName: "Bob" } });
    expect(store.switching).toBe(false);
    expect(store.relocate).toBe(true);
    expect(store.notice).toEqual({ kind: "switched", name: "Bob" });
    store.relocated();
    expect(store.relocate).toBe(false);
  });
});
