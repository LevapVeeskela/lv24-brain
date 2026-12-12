import { describe, expect, it } from "vitest";
import { ACCESS_REASON_HEADER, accessReasonHeaders } from "@/entities/record";
import { MAX_REASON_LENGTH, normalizeReason, validReason } from "@/shared/ui";

const sent = (reason: string) => decodeURIComponent(accessReasonHeaders(reason)[ACCESS_REASON_HEADER] ?? "");

describe("access reason header", () => {
  it("encodes any reason, a lone surrogate included, without throwing", () => {
    expect(accessReasonHeaders("Разбор 42")).toEqual({ [ACCESS_REASON_HEADER]: encodeURIComponent("Разбор 42") });
    expect(() => accessReasonHeaders("broken \uD83D paste")).not.toThrow();
    expect(sent("broken \uD83D paste")).toBe("broken � paste");
    expect(sent("\uDE00 tail")).toBe("� tail");
    expect(sent("pair 😀")).toBe("pair 😀");
    expect(accessReasonHeaders("   ")).toEqual({});
  });

  it("sends one line: newlines, tabs, U+2028 and U+2029 become single spaces", () => {
    expect(sent("Incident 42\r\n\r\nsecond line")).toBe("Incident 42 second line");
    expect(sent("a\tb \t c")).toBe("a b c");
    expect(sent("a b c")).toBe("a b c");
  });

  it("drops control and format characters but keeps ZWNJ and ZWJ", () => {
    expect(sent("evil ‮txt.exe‬ name")).toBe("evil txt.exe name");
    expect(sent("bell\u0007 nul\u0000 bom﻿")).toBe("bell nul bom");
    expect(sent("family 👩‍👩‍👧 ok")).toBe("family 👩‍👩‍👧 ok");
    expect(sent("می‌خواهم")).toBe("می‌خواهم");
  });

  it("cuts at the server's 200 code points", () => {
    const long = "😀".repeat(MAX_REASON_LENGTH + 1);
    expect([...sent(long)]).toHaveLength(MAX_REASON_LENGTH);
    expect([...normalizeReason("a".repeat(MAX_REASON_LENGTH))]).toHaveLength(MAX_REASON_LENGTH);
  });

  it("validates the length as it will be sent", () => {
    expect(validReason("😀".repeat(MAX_REASON_LENGTH), 10)).not.toBeNull();
    expect(validReason("😀".repeat(MAX_REASON_LENGTH + 1), 10)).toBeNull();
    expect(validReason("two\nlines here", 10)).toBe("two lines here");
    expect(validReason("‮‮‮‮‮short", 10)).toBeNull();
  });
});
