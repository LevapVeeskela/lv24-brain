import { describe, expect, it } from "vitest";
import { csvCell, csvDocument } from "./csv";

describe("CSV", () => {
  it.each(["=SUM(A1:A9)", "+1", "-2", "@cmd", "\tx", "\rx"])("keeps %j as text (formula injection)", (value) => {
    expect(csvCell(value)).toBe(`"'${value}"`);
  });

  it.each([" =1+1", "\u00A0=cmd", "\u200B+1", "\u3000-2", "\uFF1DSUM(A1)", "\uFF0B1", "\uFF0D1", "\uFF20x", " \u200D@x"])(
    "guards %j: a formula sign after leading spaces or in full width", (value) => {
      expect(csvCell(value)).toBe(`"'${value}"`);
    });

  it("guards user-controlled logins and reasons in a whole row", () => {
    const row = csvDocument(["actor", "reason"], [["\u00A0=HYPERLINK(\"http://x\")", "\uFF20SUM(1)"]]).split("\r\n")[1];
    expect(row).toBe('"\'\u00A0=HYPERLINK(""http://x"")","\'\uFF20SUM(1)"');
  });

  it("quotes every cell and doubles quotes; separators and line breaks stay inside", () => {
    expect(csvCell('say "hi", then\nleave')).toBe('"say ""hi"", then\nleave"');
    expect(csvCell("plain")).toBe('"plain"');
    expect(csvCell("a=b")).toBe('"a=b"');
  });

  it("writes a UTF-8 byte-order mark and CRLF line ends", () => {
    expect(csvDocument(["a", "b"], [["1", "2"]])).toBe('﻿"a","b"\r\n"1","2"\r\n');
  });
});
