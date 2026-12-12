import { describe, expect, it } from "vitest";
import { loginPathFor, safeExternalHref, safeInternalPath, safeReturnTo } from "./safeUrl";

const ORIGIN = "https://console.example.test";

describe("safeInternalPath", () => {
  it.each([
    "/\\evil.example", "/\\/evil.example", "\\/evil.example", "//evil.example", "///evil.example",
    // Paths that normalize to `//evil` (the review's regression cases).
    "/..//evil", "/.//evil", "/a/..//evil", "/%2e%2e//evil", "/%2E%2E//evil", "/.%2e//evil",
    // Unclean, encoded or malformed paths.
    "/a/../admin", "/a/./b", "/a//b", "/sessions/", "/%5Cevil.example", "/a%2fb", "/a%5cb", "/%2e/x",
    "/a%zzb", "/a%", "/a%00b", "/a%5C", "/a%0ab",
    "/ses\tsions", "/ses\nsions", "/sessions\r", "https:/evil.example", "https://evil.example/x",
    "javascript:alert(1)", "sessions", "", "/" + "a".repeat(3000), "/" + "é".repeat(1100),
  ])("rejects %j", (raw) => {
    expect(safeInternalPath(raw, ORIGIN)).toBeNull();
  });

  it("returns the validated input itself (path, search and hash), not a re-serialized form", () => {
    for (const raw of ["/knowledge/note/n1?tab=links#top", "/sessions?q=a b", "/a.b/c", "/sessions?next=..%2Fx", "/", "/graph#node"]) {
      expect(safeInternalPath(raw, ORIGIN)).toBe(raw);
    }
  });

  it("property: whatever it returns stays on the console's origin and never starts with two slashes", () => {
    const pieces = ["/", "\\", ".", "..", "%2e", "%2E", "%2f", "%5c", "%5C", "\t", "\n", "／", "⁄", "∕", "＼",
      "evil.example", "@evil.example", ":", "a", "%", "?", "#", "%40", "%3a"];
    const inputs = new Set<string>();
    for (const first of pieces) for (const second of pieces) {
      inputs.add(`/${first}${second}`);
      inputs.add(`${first}${second}/evil.example`);
      inputs.add(`/${first}/${second}evil.example`);
    }
    expect(inputs.size).toBeGreaterThanOrEqual(200);
    let accepted = 0;
    for (const raw of inputs) {
      const result = safeInternalPath(raw, ORIGIN);
      if (result === null) continue;
      accepted += 1;
      expect(new URL(result, ORIGIN).origin, raw).toBe(ORIGIN);
      expect(result, raw).not.toMatch(/^[\\/]{2}/);
    }
    expect(accepted).toBeGreaterThan(0);
  });
});

describe("safeExternalHref", () => {
  it.each(["javascript:alert(1)", "JaVaScRiPt:alert(1)", "java\tscript:alert(1)", "data:text/html,x", "vbscript:x",
    "https:/evil.example", "https:\\\\evil.example", "http:evil.example", "//evil.example", "/local", "ftp://example.test",
    "https://bank.example@evil.example", "https://user:pass@example.test/", "https://:pass@example.test/",
    "mailto:alice@example.test%0abcc:bob@example.test", "mailto:alice@example.test%0D%0Abcc:x", "mailto:", "mailto:not-an-address"])(
    "rejects %j", (raw) => {
      expect(safeExternalHref(raw)).toBeNull();
    });

  it("accepts http and https in any case", () => {
    expect(safeExternalHref("HTTPS://Example.test/Docs")).toBe("https://example.test/Docs");
    expect(safeExternalHref(" http://example.test ")).toBe("http://example.test/");
  });

  it("keeps only the address of a mailto link (no cc, bcc, subject or body prefill)", () => {
    expect(safeExternalHref("MailTo:alice@example.test")).toBe("mailto:alice@example.test");
    expect(safeExternalHref("mailto:alice@example.test?cc=bob@example.test&subject=hi&body=x")).toBe("mailto:alice@example.test");
  });
});

describe("safeReturnTo and loginPathFor", () => {
  // Inputs from the server's TestValidReturnToRefusesReservedPaths and TestValidReturnTo.
  it.each([
    "/v1", "/v1/auth/me", "/health", "/ready", "/version", "/openapi.json",
    "/healthz", "/metrics", "/api/x", "/.well-known/x", "/assets", "/assets/app.js", "/ASSETS/app.js",
    "/./health", "/x/../v1/auth/me", "/%2e%2e/v1", "/%2E%2E/v1", "/sessions/..", "/sessions/.",
    "/a//b", "/sessions/", "/a%2fb", "/a%2Fb", "/a%5cb", "/%2e/health", "/x/%2e%2e/health",
    "", "sessions", "//evil.example", "/\\evil.example", "https://evil.example", "/a\x00b", "/a\x7fb",
    // Reserved after decoding, malformed encoding, the sign-in page and the home page (the default).
    "/%761/x", "/%61ssets/x", "/log%69n", "/LOGIN", "/login/", "/login?return_to=/x", "/a%zz", "/", null,
  ])("rejects %j", (raw) => {
    expect(safeReturnTo(raw, ORIGIN)).toBeNull();
  });

  it.each(["/admin/health", "/sessions?tab=health", "/assets-library", "/sessions/s-1", "/a.b/c", "/sessions?next=..%2Fx",
    "/sessions/s-1?tab=x", "/graph#node", "/loginhelp", "/admin/users?q=a#top"])("accepts %j as given", (raw) => {
    expect(safeReturnTo(raw, ORIGIN)).toBe(raw);
  });

  it("measures the length limit in UTF-8 bytes, like the server", () => {
    expect(safeReturnTo(`/${"a".repeat(2047)}`, ORIGIN)).toBe(`/${"a".repeat(2047)}`);
    expect(safeReturnTo(`/${"a".repeat(2048)}`, ORIGIN)).toBeNull();
    expect(safeReturnTo(`/${"é".repeat(1024)}`, ORIGIN)).toBeNull();
  });

  it("builds the sign-in URL with an encoded return_to, or the bare sign-in path", () => {
    expect(loginPathFor("/login", "/admin/users?q=a#top", ORIGIN)).toBe("/login?return_to=%2Fadmin%2Fusers%3Fq%3Da%23top");
    expect(loginPathFor("/login", "/", ORIGIN)).toBe("/login");
    expect(loginPathFor("/login", "/login", ORIGIN)).toBe("/login");
  });
});
