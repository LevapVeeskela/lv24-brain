import { describe, expect, it } from "vitest";
import { isOidcStartPath, oidcStartPath } from "./oidc";

describe("oidcStartPath", () => {
  it("follows a clean start path under /v1/auth/ with client=web and a safe return_to", () => {
    expect(oidcStartPath("/v1/auth/oidc/login", "/knowledge?q=1")).toBe("/v1/auth/oidc/login?client=web&return_to=%2Fknowledge%3Fq%3D1");
    expect(oidcStartPath("/v1/auth/oidc/login", "https://evil.example.test/")).toBe("/v1/auth/oidc/login?client=web");
  });

  it("refuses any other start path (no button)", () => {
    for (const path of [
      "https://evil.example.test/v1/auth/oidc", "//evil.example.test/v1/auth/x", "/v1/users", "/login", "/v1/auth",
      "/v1/auth/oidc?client=desktop", "/v1/auth/oidc#x", "/v1/auth/../users", "/v1/auth/\\evil", "v1/auth/oidc",
    ]) {
      expect(isOidcStartPath(path)).toBe(false);
      expect(oidcStartPath(path, null)).toBeNull();
    }
  });
});
