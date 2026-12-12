import { describe, expect, it } from "vitest";
import { apiError, fakeApi, json } from "@/shared/api/testing/fakeApi";
import { SettingsStore, groupOf, parseDraft, toSetting, weakenedProtection } from "./SettingsStore";

const LEVEL = { key: "capture.level", type: "enum", value: "metadata", default: "metadata", set: false, allowed: ["off", "metadata", "full"], capability: "settings.manage", description: "d" };
const DAYS = { key: "retention.audit_days", type: "int", value: 180, default: 180, set: true, min: 30, max: 3650, updatedBy: "u-root", updatedAt: "2026-12-01T10:00:00Z", capability: "settings.manage", description: "d" };

function setup(current = LEVEL) {
  let stored = current;
  const { api, requests } = fakeApi((request) => {
    if (request.path === "/v1/users") return json(200, { items: [] });
    if (request.method === "GET" && request.path === "/v1/settings") return json(200, { items: [stored, DAYS] });
    if (request.method === "GET" && request.path === "/v1/settings/capture.level") return json(200, stored);
    if (request.method === "PUT" && request.path === "/v1/settings/capture.level") {
      const value = (request.body as { value: unknown }).value;
      if (value === "bogus") return apiError(400, "invalid_argument", "capture.level: not allowed");
      stored = { ...stored, value: value === null ? stored.default : String(value), set: value !== null };
      return json(200, stored);
    }
    return undefined;
  });
  return { api, requests, change: (next: typeof LEVEL) => { stored = next; } };
}

describe("settings parsing", () => {
  it("validates editors by type and the server's range", () => {
    const days = toSetting(DAYS);
    expect(parseDraft(days, "29")).toEqual({ problem: "range" });
    expect(parseDraft(days, "1.5")).toEqual({ problem: "invalid" });
    expect(parseDraft(days, "90")).toEqual({ value: 90 });
    expect(parseDraft(toSetting(LEVEL), "full")).toEqual({ value: "full" });
    expect(parseDraft(toSetting(LEVEL), "loud")).toEqual({ problem: "invalid" });
  });

  it("names a change that weakens a protection", () => {
    const reads = toSetting({ key: "access.audit_admin_reads", type: "bool", value: true, default: true, set: false });
    expect(weakenedProtection(reads, false)).toBe("access.audit_admin_reads");
    expect(weakenedProtection(reads, true)).toBeNull();
    const reason = toSetting({ key: "access.require_reason", type: "bool", value: true, default: false, set: true });
    expect(weakenedProtection(reason, null)).toBe("access.require_reason");
    expect(weakenedProtection(toSetting(DAYS), 90)).toBe("retention.audit_days");
    expect(weakenedProtection(toSetting(DAYS), 365)).toBeNull();
    expect(weakenedProtection(toSetting(LEVEL), "off")).toBeNull();
  });

  it("groups keys by their prefix", () => {
    expect(groupOf("access.require_reason")).toBe("access");
    expect(groupOf("future.key")).toBe("other");
  });
});

describe("SettingsStore", () => {
  it("confirms with the old and the new value, then sends the change", async () => {
    const { api, requests } = setup();
    const store = new SettingsStore(api, true);
    await store.load();
    store.edit("capture.level", "full");
    store.propose("capture.level");
    expect(store.pending).toEqual({ key: "capture.level", from: "metadata", to: "full", changedMeanwhile: null });
    await store.confirm();
    expect(requests.find((request) => request.method === "PUT")?.body).toEqual({ value: "full" });
    expect(store.setting("capture.level")?.value).toBe("full");
    expect(store.pending).toBeNull();
  });

  it("holds the change when the key changed since the page read it", async () => {
    const { api, requests, change } = setup();
    const store = new SettingsStore(api, true);
    await store.load();
    change({ ...LEVEL, value: "off", set: true, updatedAt: "2026-12-12T09:00:00Z" } as typeof LEVEL);
    store.edit("capture.level", "full");
    store.propose("capture.level");
    await store.confirm();
    expect(requests.some((request) => request.method === "PUT")).toBe(false);
    expect(store.pending?.changedMeanwhile?.value).toBe("off");
    expect(store.pending?.from).toBe("off");
    await store.confirm();
    expect(requests.filter((request) => request.method === "PUT")).toHaveLength(1);
  });

  it("clears a key to its default with null", async () => {
    const { api, requests } = setup({ ...LEVEL, value: "full", set: true });
    const store = new SettingsStore(api, true);
    await store.load();
    store.proposeReset("capture.level");
    await store.confirm();
    expect(requests.find((request) => request.method === "PUT")?.body).toEqual({ value: null });
  });

  it("keeps the dialog open with the server's refusal", async () => {
    const { api } = setup({ ...LEVEL, allowed: ["off", "metadata", "bogus"] });
    const store = new SettingsStore(api, true);
    await store.load();
    store.edit("capture.level", "bogus");
    store.propose("capture.level");
    await store.confirm();
    expect(store.pending).not.toBeNull();
    expect(store.saveError).toMatchObject({ status: 400 });
  });

  it("proposes nothing without settings.manage", async () => {
    const { api } = setup();
    const store = new SettingsStore(api, false);
    await store.load();
    store.edit("capture.level", "full");
    store.propose("capture.level");
    expect(store.pending).toBeNull();
  });
});
