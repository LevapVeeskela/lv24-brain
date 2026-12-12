import { describe, expect, it } from "vitest";
import { renderStatic } from "@/shared/lib/testing";
import { ForbiddenState } from "./AppLayout";

describe("forbidden state", () => {
  it("renders the API's 403 as not available for the role", () => {
    const en = renderStatic(<ForbiddenState />);
    expect(en).toContain('data-testid="app-forbidden-state"');
    expect(en).toContain("Not available for your role");
    expect(renderStatic(<ForbiddenState />, { locale: "ru" })).toContain("Недоступно для вашей роли");
  });
});
