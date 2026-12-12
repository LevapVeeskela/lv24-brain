import { describe, expect, it } from "vitest";
import { InvalidAnswerError, boolOf, fieldsOf, itemsOf, numberOf, textOf, textsOf, timeOf } from "./boundary";

const invalid = () => new InvalidAnswerError("thing");

describe("boundary readers", () => {
  it("read typed fields and fall back without throwing", () => {
    expect(textOf("a")).toBe("a");
    expect(textOf(1)).toBe("");
    expect(numberOf(2.5)).toBe(2.5);
    expect(numberOf(Number.NaN)).toBe(0);
    expect(numberOf("3")).toBe(0);
    expect(boolOf(true)).toBe(true);
    expect(boolOf("true")).toBe(false);
    expect(textsOf(["a", 1, "b"])).toEqual(["a", "b"]);
    expect(textsOf("a")).toEqual([]);
    expect(timeOf("0001-01-01T00:00:00Z")).toBe("");
    expect(timeOf("2026-12-12T10:00:00Z")).toBe("2026-12-12T10:00:00Z");
  });

  it("throw the parser's error for a non-object or a non-array items", () => {
    expect(() => fieldsOf(null, invalid)).toThrow(InvalidAnswerError);
    expect(() => fieldsOf([], invalid)).toThrow(InvalidAnswerError);
    expect(fieldsOf({ a: 1 }, invalid)).toEqual({ a: 1 });
    expect(itemsOf({}, invalid)).toEqual([]);
    expect(itemsOf({ items: null }, invalid)).toEqual([]);
    expect(itemsOf({ items: [1] }, invalid)).toEqual([1]);
    expect(() => itemsOf({ items: {} }, invalid)).toThrow(InvalidAnswerError);
  });
});
