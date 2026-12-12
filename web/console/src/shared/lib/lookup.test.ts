import { describe, expect, it } from "vitest";
import { ownValue } from "./lookup";

describe("ownValue", () => {
  it("reads own keys only", () => {
    const table: Record<string, string> = { open: "Open" };
    expect(ownValue(table, "open")).toBe("Open");
    expect(ownValue(table, "constructor")).toBeUndefined();
    expect(ownValue(table, "toString")).toBeUndefined();
    expect(ownValue(table, "__proto__")).toBeUndefined();
    expect(ownValue(table, "closed")).toBeUndefined();
  });
});
