import { describe, expect, it } from "vitest";
import { menuFor } from "@/shared/config";
import { devPrincipal, devRoleFrom } from "./devPrincipal";

describe("development stub principal", () => {
  it("reads ?as= and falls back to member", () => {
    expect(devRoleFrom("?as=admin")).toBe("admin");
    expect(devRoleFrom("?as=superadmin&x=1")).toBe("superadmin");
    expect(devRoleFrom("?as=root")).toBe("member");
    expect(devRoleFrom("")).toBe("member");
  });

  it("gives each stub role a growing menu", () => {
    const sizes = (["member", "admin", "superadmin"] as const).map((role) => menuFor(devPrincipal(role)).length);
    expect(sizes).toEqual([10, 20, 23]);
  });
});
