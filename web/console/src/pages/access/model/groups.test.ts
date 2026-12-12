import { describe, expect, it } from "vitest";
import type { AccessRow } from "./AccessStore";
import { ACCESS_GROUP_WINDOW_MS, groupAccessRows } from "./groups";

const row = (id: string, at: string, extra: Partial<AccessRow> = {}): AccessRow => ({
  id, at, actorId: "u-bob", actorLogin: "bob", actorDisplayName: "Bob", entityKind: "session", entityId: "s1", action: "read", route: "GET /v1/sessions/{id}", reason: "r", count: 1, ...extra,
});

describe("access row groups", () => {
  it("joins consecutive rows of one reader, target and reason within the window", () => {
    const groups = groupAccessRows([
      row("5", "2026-12-12T11:09:00Z", { route: "GET /v1/sessions/{id}/records", action: "list" }),
      row("4", "2026-12-12T11:05:00Z", { route: "GET /v1/sessions/{id}/events" }),
      row("3", "2026-12-12T11:00:00Z"),
      row("2", "2026-12-12T10:40:00Z"),
      row("1", "2026-12-12T10:39:00Z", { reason: "other" }),
    ]);
    expect(groups.map((group) => group.rows.map((item) => item.id))).toEqual([["5", "4", "3"], ["2"], ["1"]]);
    expect(groups[0]?.newest.id).toBe("5");
    expect(groups[0]?.oldest.id).toBe("3");
  });

  it("keeps other readers and other targets apart, and drops nothing", () => {
    const rows = [
      row("4", "2026-12-12T11:03:00Z"),
      row("3", "2026-12-12T11:02:00Z", { actorId: "u-alice" }),
      row("2", "2026-12-12T11:01:00Z"),
      row("1", "2026-12-12T11:00:00Z", { entityId: "s2" }),
    ];
    const groups = groupAccessRows(rows);
    expect(groups).toHaveLength(4);
    expect(groups.flatMap((group) => group.rows)).toEqual(rows);
    expect(groupAccessRows([row("2", "2026-12-12T11:00:00Z"), row("1", new Date(Date.parse("2026-12-12T11:00:00Z") - ACCESS_GROUP_WINDOW_MS - 1).toISOString())])).toHaveLength(2);
  });
});
